package helm

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/blang/semver/v4"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/cli/values"
	"helm.sh/helm/v4/pkg/getter"
	"helm.sh/helm/v4/pkg/kube"
	rcommon "helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	events "k8s.io/api/events/v1"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/kubernetes"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/rpc/v2/connector"
	"github.com/telepresenceio/telepresence/v2/pkg/agentconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/client/k8s"
	"github.com/telepresenceio/telepresence/v2/pkg/dos"
	"github.com/telepresenceio/telepresence/v2/pkg/errcat"
	"github.com/telepresenceio/telepresence/v2/pkg/eventwatch"
	"github.com/telepresenceio/telepresence/v2/pkg/ioutil"
	"github.com/telepresenceio/telepresence/v2/pkg/version"
)

const trafficManagerReleaseName = agentconfig.ManagerAppName

var GetValuesFunc = GetValues //nolint:gochecknoglobals // extension point

type RequestType int32

const (
	Install RequestType = iota
	Upgrade
	Uninstall
	Lint
)

type Request struct {
	values.Options
	Type        RequestType
	ValuesJson  []byte
	ReuseValues bool
	ResetValues bool

	// ResetThenReuseValues is set when an upgrade has neither values nor an explicit reuse or reset
	// flag: the new chart's defaults apply, with the values supplied to the existing release on top.
	ResetThenReuseValues bool

	CreateNamespace bool
	NoHooks         bool
	Version         string
	KubeVersion     *common.KubeVersion
}

// ManagerNamespace returns the namespace that `telepresence helm install`
// installs the traffic-manager in for cr: --manager-namespace, then
// --namespace, then "ambassador". Nothing is looked up in the cluster.
func ManagerNamespace(cr *connector.ConnectRequest) string {
	if cr.ManagerNamespace != "" {
		return cr.ManagerNamespace
	}
	if ns, ok := cr.KubeFlags["namespace"]; ok {
		return ns
	}
	return "ambassador"
}

func (hr *Request) Run(ctx context.Context, cr *connector.ConnectRequest) (err error) {
	defer func() {
		if err != nil {
			err = errcat.NoDaemonLogs.New(err)
		}
	}()
	if hr.ReuseValues && hr.ResetValues { // checked before coalesceValues derives ResetThenReuseValues
		return errors.New("--reset-values and --reuse-values are mutually exclusive")
	}

	cr.ManagerNamespace = ManagerNamespace(cr)
	clog.Debugf(ctx, "using manager namespace %q", cr.ManagerNamespace)

	allValues, err := hr.MergeValues(getter.All(cli.New()))
	if err != nil {
		return err
	}

	hr.ValuesJson, err = json.Marshal(allValues)
	if err != nil {
		return err
	}

	var config *k8s.Kubeconfig
	config, err = k8s.DaemonKubeconfig(ctx, cr)
	if err != nil {
		return err
	}

	var cluster *k8s.Cluster
	cluster, err = k8s.ConnectCluster(cr, config)
	if err != nil {
		return err
	}

	mgrNs := k8s.GetManagerNamespace(cluster)
	switch hr.Type {
	case Uninstall:
		err = DeleteTrafficManager(ctx, cluster.Kubeconfig, mgrNs, false, hr)
	case Lint:
		err = lint(ctx, cluster.Kubeconfig, mgrNs, hr)
	default:
		clog.Debug(ctx, "ensuring that traffic-manager exists")
		err = EnsureTrafficManager(cluster.Context, cluster.Kubeconfig, mgrNs, hr)
	}
	if err != nil {
		return err
	}

	var msg string
	switch hr.Type {
	case Install:
		msg = "installed"
	case Upgrade:
		msg = "upgraded"
	case Uninstall:
		msg = "uninstalled"
	case Lint:
		return nil
	}

	updatedResource := "Traffic Manager"
	ioutil.Printf(dos.Stdout(ctx), "\n%s %s successfully\n", updatedResource, msg)
	return nil
}

func GetValues(ctx context.Context, req *Request) *Values {
	clientConfig := client.GetConfig(ctx)
	imgConfig := clientConfig.Images()
	imageRegistry := imgConfig.Registry(ctx)
	imageTag := req.Version
	if imageTag == "" {
		imageTag = strings.TrimPrefix(client.Version(), "v")
	}
	vs := &Values{
		Image: Image{
			Registry: new(imageRegistry),
			Tag:      new(imageTag),
		},
	}
	if maxReceiveSize := clientConfig.Grpc().MaxReceiveSizeV; !maxReceiveSize.IsZero() {
		vs.Grpc = Grpc{MaxReceiveSize: new(maxReceiveSize)}
	}
	if wai, wr := imgConfig.AgentImage(ctx), imgConfig.WebhookRegistry(ctx); wai != "" || wr != "" {
		image := AgentImage{}
		if wai != "" {
			i := strings.LastIndexByte(wai, '/')
			if i >= 0 {
				if wr == "" {
					wr = wai[:i]
				}
				wai = wai[i+1:]
			}
			parts := strings.Split(wai, ":")
			name := wai
			tag := ""
			if len(parts) > 1 {
				name = parts[0]
				tag = parts[1]
			}
			image.Name = new(name)
			image.Tag = new(tag)
		}
		if wr != "" {
			image.Registry = new(wr)
		}
		vs.Agent = Agent{Image: image}
	}
	return vs
}

// timedRun returns when run ends, or when the context that it passes to run is
// cancelled or reaches the TimeoutHelm timeout. In the latter case, run may
// still be active.
func timedRun[T any](ctx context.Context, run func(context.Context, time.Duration) (T, error)) (T, error) {
	timeouts := client.GetConfig(ctx).Timeouts()
	ctx, cancel := timeouts.TimeoutContext(ctx, client.TimeoutHelm)
	defer cancel()

	type result struct {
		value T
		err   error
	}
	runResult := make(chan result, 1)
	go func() {
		value, err := run(ctx, timeouts.Get(client.TimeoutHelm))
		runResult <- result{value: value, err: err}
	}()

	select {
	case <-ctx.Done():
		var zero T
		return zero, client.CheckTimeout(ctx, ctx.Err())
	case r := <-runResult:
		if r.err != nil {
			r.err = client.CheckTimeout(ctx, r.err)
		}
		return r.value, r.err
	}
}

func installNew(
	ctx context.Context,
	ki kubernetes.Interface,
	chrt *chart.Chart,
	helmConfig *action.Configuration,
	releaseName, namespace string,
	req *Request,
	vals *Values,
) error {
	clog.Infof(ctx, "No existing %s found in namespace %s, installing %s...", releaseName, namespace, chrt.Metadata.Version)
	m, err := vals.ToMap()
	if err != nil {
		return err
	}
	install := action.NewInstall(helmConfig)
	install.ReleaseName = releaseName
	install.Namespace = namespace
	install.RollbackOnFailure = true
	install.WaitStrategy = kube.StatusWatcherStrategy
	install.ForceConflicts = true // applies to leftover objects that the install adopts
	install.CreateNamespace = req.CreateNamespace
	install.DisableHooks = req.NoHooks
	install.KubeVersion = req.KubeVersion
	install.Version = chrt.Metadata.Version
	return runManagerHelm(ctx, ki, namespace, releaseName, func(c context.Context, timeout time.Duration) error {
		install.Timeout = timeout
		// Only the install's own wait ends with c. The uninstall that follows a
		// failure gets the same options, and its waits must outlive c.
		install.WaitOptions = []kube.WaitOption{kube.WithWaitMethodContext(c)}
		_, err := install.RunWithContext(c, chrt, m)
		return err
	})
}

func upgradeExisting(
	ctx context.Context,
	ki kubernetes.Interface,
	existing *release.Release,
	chrt *chart.Chart,
	helmConfig *action.Configuration,
	releaseName, ns string,
	req *Request,
	vals *Values,
) error {
	clog.Infof(ctx, "Existing Traffic Manager %s found in namespace %s, upgrading to %s...", releaseVer(existing), ns, chrt.Metadata.Version)
	m, err := vals.ToMap()
	if err != nil {
		return err
	}
	upgrade := action.NewUpgrade(helmConfig)
	upgrade.RollbackOnFailure = true
	// No wait context is set here. Helm gives the wait options to the rollback
	// of a failed upgrade too, and a context that has ended would fail it.
	upgrade.WaitStrategy = kube.StatusWatcherStrategy
	// The chart wins over other field managers. The upgrade keeps the apply
	// method of the release, and Helm rejects this flag for client-side apply.
	upgrade.ForceConflicts = existing.ApplyMethod == string(release.ApplyMethodServerSideApply)
	upgrade.Namespace = ns
	upgrade.ResetValues = req.ResetValues
	upgrade.ReuseValues = req.ReuseValues
	upgrade.ResetThenReuseValues = req.ResetThenReuseValues
	upgrade.DisableHooks = req.NoHooks
	upgrade.Version = chrt.Metadata.Version
	return runManagerHelm(ctx, ki, ns, releaseName, func(c context.Context, timeout time.Duration) error {
		upgrade.Timeout = timeout
		_, err := upgrade.RunWithContext(c, releaseName, chrt, m)
		return err
	})
}

// runManagerHelm runs a traffic-manager install/upgrade under a TimeoutHelm
// context while watching the manager namespace for Warning events. If the
// traffic-manager pod hits a terminal failure (ImagePullBackOff,
// FailedScheduling, ...), the operation is canceled — so Helm aborts the wait and
// rolls back immediately instead of waiting out the timeout — and the returned
// error names that reason rather than the opaque rollback error. If ki is nil
// (no usable cluster client) the watch is skipped and the raw error is returned.
func runManagerHelm(
	ctx context.Context,
	ki kubernetes.Interface,
	namespace, releaseName string,
	run func(context.Context, time.Duration) error,
) error {
	timeouts := client.GetConfig(ctx).Timeouts()
	ctx, cancel := timeouts.TimeoutContext(ctx, client.TimeoutHelm)
	defer cancel()

	var (
		mu       sync.Mutex
		fes      []*events.Event
		terminal *events.Event
	)
	if ki != nil {
		if ec, err := eventwatch.WatchWarnings(ctx, ki, namespace, releaseName); err != nil {
			clog.Debugf(ctx, "unable to watch %s events in %s: %v", releaseName, namespace, err)
		} else {
			go func() {
				for {
					select {
					case <-ctx.Done():
						return
					case e, ok := <-ec:
						if !ok {
							return
						}
						mu.Lock()
						fes = append(fes, e)
						abort := terminal == nil && eventwatch.IsTerminal(e)
						if abort {
							terminal = e
						}
						mu.Unlock()
						if abort {
							clog.Infof(ctx, "Aborting helm operation; traffic-manager pod %s: %s", e.Reason, e.Note)
							cancel()
						}
					}
				}
			}()
		}
	}

	err := run(ctx, timeouts.Get(client.TimeoutHelm))
	if err == nil {
		return nil
	}
	err = client.CheckTimeout(ctx, err)

	mu.Lock()
	defer mu.Unlock()
	if terminal != nil {
		return errcat.User.Newf(
			"traffic-manager pod is not ready: %s: %s\nFor more detail, run: kubectl describe pod -n %s -l app=traffic-manager",
			terminal.Reason, terminal.Note, namespace)
	}
	if len(fes) > 0 {
		bf := &strings.Builder{}
		fmt.Fprintf(bf, "%s\nEvents that may be relevant:\n", err.Error())
		eventwatch.WriteList(bf, fes)
		return errcat.User.New(bf.String())
	}
	return err
}

// uninstallExisting returns Helm's description of the resources that it left in
// the cluster, which is empty when there are none.
func uninstallExisting(
	ctx context.Context, helmConfig *action.Configuration, releaseName, namespace string, req *Request,
) (leftovers string, err error) {
	clog.Infof(ctx, "Uninstalling %s in namespace %s", releaseName, namespace)
	uninstall := action.NewUninstall(helmConfig)
	uninstall.DisableHooks = req.NoHooks
	uninstall.WaitStrategy = kube.StatusWatcherStrategy
	return timedRun(ctx, func(ctx context.Context, timeout time.Duration) (string, error) {
		uninstall.Timeout = timeout
		uninstall.WaitOptions = []kube.WaitOption{kube.WithWaitContext(ctx)}
		rsp, err := uninstall.Run(releaseName)
		if rsp == nil {
			return "", err
		}
		return rsp.Info, err
	})
}

var errStuck = errors.New("stuck in pending state") //nolint:gochecknoglobals // constant

func isInstalled(
	ctx context.Context,
	timeout time.Duration,
	clientGetter genericclioptions.RESTClientGetter,
	releaseName, namespace string,
) (*release.Release, *action.Configuration, error) {
	clog.Debug(ctx, "getHelmConfig")
	helmConfig, err := getHelmConfig(ctx, clientGetter, namespace)
	if err != nil {
		err = fmt.Errorf("failed to initialize helm config: %w", err)
		return nil, nil, err
	}

	var existing *release.Release
	transitionStart := time.Now()
	for time.Since(transitionStart) < timeout {
		clog.Debugf(ctx, "getHelmRelease")
		if existing, err = getHelmRelease(ctx, releaseName, helmConfig); err != nil {
			// If we weren't able to get the helm release at all, there's no hope for installing it
			// This could have happened because the user doesn't have the requisite permissions, or because there was some
			// kind of issue communicating with kubernetes. Let's hope it's the former and let's hope the traffic manager
			// is already set up. If it's the latter case (or the traffic manager isn't there), we'll be alerted by
			// a subsequent error anyway.
			return nil, nil, err
		}
		if existing == nil {
			clog.Infof(ctx, "isInstalled(namespace=%q): current install: none", namespace)
			return nil, helmConfig, nil
		}
		st := existing.Info.Status
		if !(st.IsPending() || st == rcommon.StatusUninstalling) {
			owner := "unknown"
			if ow, ok := existing.Config["createdBy"]; ok {
				owner = ow.(string)
			}
			clog.Infof(ctx, "isInstalled(namespace=%q): current install: version=%q, owner=%q, state.status=%q, state.desc=%q",
				namespace, releaseVer(existing), owner, st, existing.Info.Description)
			return existing, helmConfig, nil
		}
		clog.Infof(ctx, "isInstalled(namespace=%q): current install is in a pending or uninstalling state, waiting for it to transition...",
			namespace)
		time.Sleep(1 * time.Second)
	}
	return existing, helmConfig, errStuck
}

func EnsureTrafficManager(ctx context.Context, clientGetter genericclioptions.RESTClientGetter, namespace string, req *Request) (err error) {
	return ensureIsInstalled(ctx, clientGetter, trafficManagerReleaseName, namespace, req)
}

// EnsureTrafficManager ensures the traffic manager is installed.
func ensureIsInstalled(
	ctx context.Context, clientGetter genericclioptions.RESTClientGetter,
	releaseName, namespace string, req *Request,
) error {
	cleanFailedState := func(helmConfig *action.Configuration) error {
		urq := Request{
			Type:    Uninstall,
			NoHooks: true,
		}
		_, err := uninstallExisting(ctx, helmConfig, releaseName, namespace, &urq)
		if err != nil {
			err = fmt.Errorf("failed to clean up leftover release history: %w", err)
		}
		return err
	}

	timeout := client.GetConfig(ctx).Timeouts().Get(client.TimeoutHelm)
	existing, helmConfig, err := isInstalled(ctx, timeout, clientGetter, releaseName, namespace)
	if err != nil {
		if !(errors.Is(err, errStuck) && req.Type == Install) {
			return err
		}
		clog.Infof(ctx, "ensureIsInstalled(namespace=%q): current install is has been in a pending state for longer than `timeouts.helm` (%v); "+
			"assuming it's stuck and will attempt uninstall", namespace, timeout)
		err = cleanFailedState(helmConfig)
		if err != nil {
			return err
		}
		existing = nil
	}

	// Under various conditions, helm can leave the release history hanging around after the release is gone.
	// In those cases, uninstalling should clean everything up and leave us ready to install again
	if existing != nil && (existing.Info.Status != rcommon.StatusDeployed) {
		clog.Infof(ctx, "ensureIsInstalled(namespace=%q): current status (status=%q, desc=%q) is not %q, so assuming it's corrupt or stuck; removing it...",
			namespace, existing.Info.Status, existing.Info.Description, rcommon.StatusDeployed)
		err = cleanFailedState(helmConfig)
		if err != nil {
			return err
		}
		existing = nil
	}

	chrt, vals, err := loadOrPullChart(ctx, helmConfig, req)
	if err != nil {
		return err
	}

	// Build a cluster client so that, if the traffic-manager pod fails to become ready, we can report
	// the Kubernetes reason (ImagePullBackOff, FailedScheduling, ...) instead of an opaque Helm timeout.
	// Best-effort: a failure here just disables that diagnostic.
	var ki kubernetes.Interface
	if cfg, cErr := clientGetter.ToRESTConfig(); cErr == nil {
		if ki, cErr = kubernetes.NewForConfig(cfg); cErr != nil {
			clog.Debugf(ctx, "traffic-manager event diagnostics disabled: %v", cErr)
			ki = nil
		}
	} else {
		clog.Debugf(ctx, "traffic-manager event diagnostics disabled: %v", cErr)
	}

	switch {
	case existing == nil && req.Type == Upgrade: // fresh install
		err = fmt.Errorf("%s is not installed, use 'telepresence setup' to configure and install it, or 'telepresence helm install' for a plain install", releaseName)
	case existing == nil:
		clog.Infof(ctx, "ensureIsInstalled(namespace=%q): performing fresh install...", namespace)
		err = installNew(ctx, ki, chrt, helmConfig, releaseName, namespace, req, vals)
	case req.Type == Upgrade: // replace existing install
		clog.Infof(ctx, "ensureIsInstalled(namespace=%q): replacing %s from %q to %q...",
			namespace, releaseName, releaseVer(existing), chrt.Metadata.AppVersion)
		err = upgradeExisting(ctx, ki, existing, chrt, helmConfig, releaseName, namespace, req, vals)
	default:
		err = fmt.Errorf(
			"%s version %q is already installed, use 'telepresence helm upgrade' instead to replace it",
			releaseName, releaseVer(existing))
	}
	return err
}

// DeleteTrafficManager deletes the traffic manager.
func DeleteTrafficManager(
	ctx context.Context, clientGetter genericclioptions.RESTClientGetter, namespace string, errOnFail bool, req *Request,
) error {
	err := ensureIsDeleted(ctx, clientGetter, trafficManagerReleaseName, namespace, errOnFail, req)
	if err != nil {
		return err
	}
	return nil
}

func ensureIsDeleted(
	ctx context.Context,
	clientGetter genericclioptions.RESTClientGetter,
	releaseName, namespace string,
	errOnFail bool,
	req *Request,
) error {
	helmConfig, err := getHelmConfig(ctx, clientGetter, namespace)
	if err != nil {
		return fmt.Errorf("failed to initialize helm config: %w", err)
	}

	existing, err := getHelmRelease(ctx, releaseName, helmConfig)
	if err != nil {
		err := fmt.Errorf("unable to look for existing helm release in namespace %s: %w", namespace, err)
		if errOnFail {
			return err
		}
		clog.Infof(ctx, "%s. Assuming it's already gone...", err.Error())
		return nil
	}
	if existing == nil {
		err := fmt.Errorf("%s in namespace %s already deleted", releaseName, namespace)
		if errOnFail {
			return err
		}
		clog.Info(ctx, err.Error())
		return nil
	}
	leftovers, err := uninstallExisting(ctx, helmConfig, releaseName, namespace, req)
	if leftovers != "" {
		ioutil.Printf(dos.Stderr(ctx), "Warning: some resources were left in the cluster\n%s", leftovers)
	}
	return err
}

// TrafficManagerVersion resolves the chart/manager version the values imply:
// the client's own version, after validating that an image.tag, when set,
// parses as a version.
func (v *Values) TrafficManagerVersion() (semver.Version, error) {
	if v.Image.Tag != nil {
		if _, err := semver.ParseTolerant(*v.Image.Tag); err != nil {
			return semver.Version{}, fmt.Errorf("unable to parse chart value image.tag %q to a version: %w", *v.Image.Tag, err)
		}
	}
	return version.Structured, nil
}
