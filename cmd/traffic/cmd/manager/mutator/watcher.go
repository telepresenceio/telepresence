package mutator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/puzpuzpuz/xsync/v4"
	core "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/v2/cmd/traffic/cmd/manager/managerutil"
	"github.com/telepresenceio/telepresence/v2/cmd/traffic/cmd/manager/namespaces"
	"github.com/telepresenceio/telepresence/v2/pkg/agentconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/agentmap"
	"github.com/telepresenceio/telepresence/v2/pkg/annotation"
	"github.com/telepresenceio/telepresence/v2/pkg/backoffutil"
	"github.com/telepresenceio/telepresence/v2/pkg/errcat"
	"github.com/telepresenceio/telepresence/v2/pkg/informer"
	"github.com/telepresenceio/telepresence/v2/pkg/k8sapi"
	"github.com/telepresenceio/telepresence/v2/pkg/workload"
)

type Map interface {
	Get(string, string) *agentconfig.Sidecar
	GetOrGenerate(context.Context, k8sapi.Workload) (*agentconfig.Sidecar, error)
	Store(*agentconfig.Sidecar)
	Start(context.Context)
	StartWatchers(context.Context) error
	Wait(context.Context) error
	DeleteMapsAndRolloutAll(context.Context)
	IsInactive(podID types.UID) bool
	// RefuseAgent reports whether the pod is inactive. When the pod is pending eviction, its refused
	// agent will not return, so the pod is queued for immediate eviction.
	RefuseAgent(podID types.UID) bool
	Inactivate(podID types.UID)
	EvictPodsWithAgentConfig(ctx context.Context, wl k8sapi.Workload) error
	EvictPodsWithAgentConfigMismatch(ctx context.Context, wl k8sapi.Workload, sc *agentconfig.Sidecar) error
	EvictAllPodsWithAgentConfig(ctx context.Context, namespace string) error

	RegenerateAgentMaps(ctx context.Context, s string) error

	Delete(name, namespace string)
	Update(name, namespace string, updater func(cm *agentconfig.Sidecar) (*agentconfig.Sidecar, error)) (*agentconfig.Sidecar, error)
	SetConfigured()
	// SetRevealHandler sets the function that is called when a pod that was hidden pending its
	// eviction becomes visible again.
	SetRevealHandler(func(podID types.UID))
}

type configWatcher struct {
	cancel          context.CancelFunc
	agentConfigs    *xsync.Map[string, *xsync.Map[string, *agentconfig.Sidecar]]
	informers       *xsync.Map[string, *informersWithCancel]
	inactivePods    *xsync.Map[types.UID, inactivation]
	evictionStates  *xsync.Map[WorkloadKey, *workloadEvictionState]
	evictionQueue   evictionQueue
	pendingRequests atomic.Int32
	deferralNotice  time.Duration
	deferralCeiling time.Duration
	budgetGrace     time.Duration
	startedAt       time.Time
	configured      atomic.Bool
	running         atomic.Bool
	revealHandler   atomic.Pointer[func(types.UID)]
}

// workloadEvictionState serializes the eviction passes for one workload and carries what they must
// remember between passes.
type workloadEvictionState struct {
	sync.Mutex
	requested bool
	// wanted is the agent config the pods must carry; nil means no agent.
	wanted *agentconfig.Sidecar
	// rolloutGeneration is the workload's generation when a pass restarted it through its controller.
	// It stays set until the controller has observed a later generation and finished.
	rolloutGeneration  int64
	failures           int
	deferredSince      time.Time
	deferralNoticed    bool
	budgetRefusedSince time.Time
}

func (c *configWatcher) lockEvictionState(key WorkloadKey) *workloadEvictionState {
	state, _ := c.evictionStates.LoadOrCompute(key, func() (*workloadEvictionState, bool) {
		return &workloadEvictionState{}, false
	})
	state.Lock()
	return state
}

func (c *configWatcher) deleteEvictionState(key WorkloadKey) {
	if state, ok := c.evictionStates.LoadAndDelete(key); ok {
		state.Lock()
		c.finishRequest(state)
		state.Unlock()
	}
}

func (c *configWatcher) deleteNamespaceEvictionStates(namespace string) {
	c.evictionStates.Range(func(key WorkloadKey, _ *workloadEvictionState) bool {
		if key.Namespace == namespace {
			c.deleteEvictionState(key)
		}
		return true
	})
}

type mapKey struct{}

func WithMap(ctx context.Context, m Map) context.Context {
	return context.WithValue(ctx, mapKey{}, m)
}

func GetMap(ctx context.Context) Map {
	if m, ok := ctx.Value(mapKey{}).(Map); ok {
		return m
	}
	return nil
}

func Load(ctx context.Context) Map {
	cw := NewWatcher()
	cw.Start(ctx)
	return cw
}

func (c *configWatcher) SetConfigured() {
	c.configured.Store(true)
}

// RestoreAgentConfig recovers a missing configuration from a surviving pod without
// overwriting a configuration that another request has already restored. The annotation only
// supplies the replace policies; the stored configuration is generated.
func RestoreAgentConfig(ctx context.Context, wl k8sapi.Workload) error {
	mm := GetMap(ctx)
	if mm.Get(wl.GetName(), wl.GetNamespace()) != nil {
		return nil
	}
	pods, err := workloadPods(ctx, wl)
	if err != nil {
		return err
	}
	for _, pod := range pods {
		sc := ownedAgentConfig(ctx, pod, wl)
		if sc == nil {
			continue
		}
		gc, err := managerutil.GetEnv(ctx).GeneratorConfig(managerutil.GetAgentImage(ctx))
		if err != nil {
			return err
		}
		_, err = mm.Update(wl.GetName(), wl.GetNamespace(), func(existing *agentconfig.Sidecar) (*agentconfig.Sidecar, error) {
			if existing != nil {
				return existing, nil
			}
			return gc.Generate(ctx, wl, sc)
		})
		return err
	}
	return nil
}

// ownedAgentConfig returns the agent config that the pod's annotation carries, or nil if the pod has
// none, or if the config doesn't describe the pod's own owner workload wl.
func ownedAgentConfig(ctx context.Context, pod *core.Pod, wl k8sapi.Workload) *agentconfig.Sidecar {
	if pod.DeletionTimestamp != nil {
		return nil
	}
	cfgJSON, ok := pod.Annotations[annotation.Config]
	if !ok || cfgJSON == "" {
		return nil
	}
	sc, err := agentconfig.UnmarshalJSON(cfgJSON)
	if err != nil {
		clog.Errorf(ctx, "unable to unmarshal agent config from annotation in pod %s.%s: %v", pod.Name, pod.Namespace, err)
		return nil
	}
	if slices.Contains(sc.Containers, nil) || slices.ContainsFunc(sc.Containers, func(cc *agentconfig.Container) bool {
		return slices.Contains(cc.Intercepts, nil)
	}) {
		clog.Warnf(ctx, "ignoring agent config annotation in pod %s.%s: it has a null container or intercept", pod.Name, pod.Namespace)
		return nil
	}
	if sc.Namespace != pod.Namespace || sc.Namespace != wl.GetNamespace() ||
		sc.WorkloadName != wl.GetName() || sc.AgentName != wl.GetName() || sc.WorkloadKind != wl.GetKind() {
		clog.Warnf(ctx, "ignoring agent config annotation in pod %s.%s: it names %s %s.%s, but the pod belongs to %s",
			pod.Name, pod.Namespace, sc.WorkloadKind, sc.WorkloadName, sc.Namespace, wl)
		return nil
	}
	if !PodControlledBy(ctx, pod, wl) {
		clog.Warnf(ctx, "ignoring agent config annotation in pod %s.%s: its owner references don't lead to %s", pod.Name, pod.Namespace, wl)
		return nil
	}
	return sc
}

// PodControlledBy reports whether the pod's controller owner references lead to wl by kind, name,
// and UID, and whether the pod's labels match the selector of wl. A ReplicaSet or a StatefulSet
// owns its pods directly. A Deployment or a Rollout owns them through a ReplicaSet that it
// controls.
func PodControlledBy(ctx context.Context, pod *core.Pod, wl k8sapi.Workload) bool {
	ref := controllerRef(pod.OwnerReferences)
	if ref == nil {
		return false
	}
	switch wl.GetKind() {
	case k8sapi.ReplicaSetKind, k8sapi.StatefulSetKind:
		if !refersTo(ref, wl) {
			return false
		}
	case k8sapi.DeploymentKind, k8sapi.RolloutKind:
		if ref.Kind != string(k8sapi.ReplicaSetKind) {
			return false
		}
		rs, err := getReplicaSet(ctx, ref.Name, pod.Namespace)
		if err != nil || rs.GetUID() != ref.UID {
			return false
		}
		rsRef := controllerRef(rs.GetOwnerReferences())
		if rsRef == nil || !refersTo(rsRef, wl) {
			return false
		}
	default:
		return false
	}
	selector, err := wl.Selector()
	return err == nil && selector.Matches(labels.Set(pod.Labels))
}

// getReplicaSet reads a ReplicaSet from the informer cache when ReplicaSets are an enabled
// workload kind, and with a direct API call otherwise, because no informer can sync then.
func getReplicaSet(ctx context.Context, name, namespace string) (k8sapi.Workload, error) {
	if managerutil.GetEnv(ctx).EnabledWorkloadKinds.Contains(k8sapi.ReplicaSetKind) {
		return agentmap.GetWorkload(ctx, name, namespace, k8sapi.ReplicaSetKind)
	}
	return k8sapi.GetWorkload(ctx, name, namespace, k8sapi.ReplicaSetKind)
}

func controllerRef(refs []meta.OwnerReference) *meta.OwnerReference {
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	return nil
}

func refersTo(ref *meta.OwnerReference, wl k8sapi.Workload) bool {
	return ref.Kind == string(wl.GetKind()) && ref.Name == wl.GetName() && ref.UID != "" && ref.UID == wl.GetUID()
}

// RegenerateAgentMaps regenerates all agent configurations and requests the replacement of every pod
// whose agent config annotation differs from the generated one.
func (c *configWatcher) RegenerateAgentMaps(ctx context.Context, agentImage string) error {
	gc, err := managerutil.GetEnv(ctx).GeneratorConfig(agentImage)
	if err != nil {
		return err
	}
	nss := namespaces.GetOrGlobal(ctx)
	for _, ns := range nss {
		if err = c.regenerateAgentConfigs(ctx, ns, gc); err != nil {
			return err
		}
	}
	return nil
}

func (c *configWatcher) regenerateAgentConfigs(ctx context.Context, ns string, gc *agentmap.GeneratorConfig) error {
	clog.Debugf(ctx, "regenerate agent maps %s", whereWeWatch(ns))
	evictMap, err := podList(ctx, ns)
	if err != nil {
		return err
	}

	configured := c.configured.Load()
	enabledKinds := managerutil.GetEnv(ctx).EnabledWorkloadKinds
	for _, wp := range evictMap {
		wl := wp.wl
		var sc *agentconfig.Sidecar
		for _, pod := range wp.pods {
			if sc = ownedAgentConfig(ctx, pod, wl); sc != nil {
				break
			}
		}
		if sc == nil {
			continue
		}
		var newSc *agentconfig.Sidecar
		if enabledKinds.Contains(sc.WorkloadKind) {
			if newSc, err = gc.Generate(ctx, wl, sc); err != nil {
				clog.Errorf(ctx, "unable to update config for %s: %v", wl, err)
				continue
			}
			c.Store(newSc)
		}
		if configured {
			c.requestEviction(ctx, wl, newSc)
		}
	}
	return nil
}

type WorkloadKey struct {
	Name      string
	Namespace string
	Kind      k8sapi.Kind
}

func (workloadKey WorkloadKey) String() string {
	return fmt.Sprintf("%s.%s.%s", workloadKey.Kind, workloadKey.Name, workloadKey.Namespace)
}

const (
	serviceWatcher = iota
	deploymentWatcher
	replicaSetWatcher
	statefulSetWatcher
	rolloutWatcher
	podWatcher
	watcherMax
)

type informersWithCancel struct {
	cancel    context.CancelFunc
	informers [watcherMax]cache.SharedIndexInformer
	eventRegs [watcherMax]cache.ResourceEventHandlerRegistration
}

type inactivation struct {
	time.Time
	deleted bool
	// pending is set while a reconcile pass is still to evict the pod.
	pending bool
	// refused is set when the agent of a pending pod was refused.
	refused bool
	// key is the workload of a pending pod.
	key WorkloadKey
}

func (c *configWatcher) namespaceAgentConfigs(namespace string) *xsync.Map[string, *agentconfig.Sidecar] {
	scMap, _ := c.agentConfigs.LoadOrCompute(namespace, func() (*xsync.Map[string, *agentconfig.Sidecar], bool) {
		return xsync.NewMap[string, *agentconfig.Sidecar](), false
	})
	return scMap
}

func (c *configWatcher) Delete(name, namespace string) {
	if scMap, ok := c.agentConfigs.Load(namespace); ok {
		scMap.Delete(name)
	}
}

func (c *configWatcher) deleteNamespaceAgentConfigs(namespace string) {
	c.agentConfigs.Delete(namespace)
}

func (c *configWatcher) Update(name, namespace string, updater func(*agentconfig.Sidecar) (*agentconfig.Sidecar, error)) (*agentconfig.Sidecar, error) {
	var err error
	var sc *agentconfig.Sidecar
	c.namespaceAgentConfigs(namespace).Compute(name, func(existing *agentconfig.Sidecar, loaded bool) (*agentconfig.Sidecar, xsync.ComputeOp) {
		if loaded {
			sc = existing.Clone()
		}
		sc, err = updater(sc)
		switch {
		case err != nil:
			return existing, xsync.CancelOp
		case sc == nil:
			return nil, xsync.DeleteOp
		default:
			return sc, xsync.UpdateOp
		}
	})
	return sc, err
}

func (c *configWatcher) Store(sc *agentconfig.Sidecar) {
	c.namespaceAgentConfigs(sc.Namespace).Store(sc.AgentName, sc)
}

func NewWatcher() Map {
	w := &configWatcher{
		cancel:          func() {},
		informers:       xsync.NewMap[string, *informersWithCancel](),
		inactivePods:    xsync.NewMap[types.UID, inactivation](),
		evictionStates:  xsync.NewMap[WorkloadKey, *workloadEvictionState](),
		evictionQueue:   newEvictionQueue(evictionRequeueBase, evictionRequeueMax),
		deferralNotice:  evictionDeferralNotice,
		deferralCeiling: evictionDeferralCeiling,
		budgetGrace:     evictionBudgetGrace,
		agentConfigs:    xsync.NewMap[string, *xsync.Map[string, *agentconfig.Sidecar]](),
	}
	return w
}

func (c *configWatcher) startInformers(ctx context.Context, ns string) (iwc *informersWithCancel, err error) {
	defer c.running.Store(true)
	cancel := context.CancelFunc(func() {})
	if ns != "" {
		// The cluster-wide informers are shared and can't be restarted, so they run until ctx is done.
		ctx, cancel = context.WithCancel(ctx)
	}
	defer func() {
		if err != nil {
			cancel()
		}
	}()

	ifns := [watcherMax]cache.SharedIndexInformer{}
	ifns[serviceWatcher] = c.startServices(ctx, ns)
	for _, wlKind := range managerutil.GetEnv(ctx).EnabledWorkloadKinds {
		switch wlKind {
		case k8sapi.DeploymentKind:
			ifns[deploymentWatcher] = workload.StartDeployments(ctx, ns)
		case k8sapi.ReplicaSetKind:
			ifns[replicaSetWatcher] = workload.StartReplicaSets(ctx, ns)
		case k8sapi.StatefulSetKind:
			ifns[statefulSetWatcher] = workload.StartStatefulSets(ctx, ns)
		case k8sapi.RolloutKind:
			ifns[rolloutWatcher] = workload.StartRollouts(ctx, ns)
		}
	}
	ifns[podWatcher] = c.startPods(ctx, ns)
	c.startIngresses(ctx, ns)
	kf := informer.GetK8sFactory(ctx, ns)
	kf.Start(ctx.Done())
	kf.WaitForCacheSync(ctx.Done())
	if ifns[rolloutWatcher] != nil {
		rf := informer.GetArgoRolloutsFactory(ctx, ns)
		rf.Start(ctx.Done())
		rf.WaitForCacheSync(ctx.Done())
	}

	return &informersWithCancel{
		cancel:    cancel,
		informers: ifns,
	}, nil
}

func (c *configWatcher) startWatchers(ctx context.Context, iwc *informersWithCancel) (err error) {
	ifns := iwc.informers
	iwc.eventRegs[serviceWatcher], err = c.watchServices(ctx, ifns[serviceWatcher])
	if err != nil {
		return err
	}
	for i := deploymentWatcher; i <= rolloutWatcher; i++ {
		if ifn := ifns[i]; ifn != nil {
			iwc.eventRegs[i], err = c.watchWorkloads(ctx, ifn)
			if err != nil {
				return err
			}
		}
	}
	iwc.eventRegs[podWatcher], err = c.watchPods(ctx, ifns[podWatcher])
	return err
}

func (c *configWatcher) StartWatchers(ctx context.Context) error {
	defer c.running.Store(true)
	c.startedAt = time.Now()
	ctx, c.cancel = context.WithCancel(ctx)
	c.startEvictionWorkers(ctx)
	var errs error
	c.informers.Range(func(ns string, iwc *informersWithCancel) bool {
		if err := c.startWatchers(ctx, iwc); err != nil {
			errs = errors.Join(errs, err)
			return false
		}
		return true
	})
	return errs
}

func (c *configWatcher) Wait(ctx context.Context) error {
	if err := c.StartWatchers(ctx); err != nil {
		return err
	}
	return c.namespacesChangeWatcher(ctx)
}

// Get returns the Sidecar configuration that for the given key and namespace.
// If no configuration is found, this function returns nil, nil.
// An error is only returned when the configmap holding the configuration could not be loaded for
// other reasons than it did not exist.
func (c *configWatcher) Get(key, ns string) (ac *agentconfig.Sidecar) {
	if scMap, ok := c.agentConfigs.Load(ns); ok {
		ac, _ = scMap.Load(key)
	}
	return ac
}

// GetOrGenerate returns the Sidecar configuration for the given workload, generating and caching a
// new one if none exists yet.
//
// Generation runs outside the per-namespace lock so that simultaneous injections of different
// workloads in the same namespace don't serialize on one another, and it is retried for a short
// while on transient errors. The traffic-manager's informer caches can briefly lag the API server,
// in particular right after startup or a burst of workload creations; retrying lets the config be
// produced within this single admission call instead of denying the pod, which would otherwise
// trigger ReplicaSet back-off and stall the workload's rollout.
//
// Only errors categorized as User errors (such as a malformed annotation) are terminal and skipped
// by the retry. Service-discovery failures are deliberately left retryable: a manifest may apply a
// referenced Service together with the workload, so a Service that is missing at admission time may
// simply not have been created yet and is expected to appear within the retry window.
func (c *configWatcher) GetOrGenerate(ctx context.Context, wl k8sapi.Workload) (*agentconfig.Sidecar, error) {
	if ac := c.Get(wl.GetName(), wl.GetNamespace()); ac != nil {
		return ac, nil
	}

	clog.Debugf(ctx, "GetOrGenerate generates config for workload %s.%s", wl.GetName(), wl.GetNamespace())
	ac, err := generateWithRetry(ctx, wl)
	if err != nil {
		return nil, err
	}

	// Store the generated config, unless another goroutine generated it concurrently.
	c.namespaceAgentConfigs(wl.GetNamespace()).Compute(wl.GetName(), func(existing *agentconfig.Sidecar, loaded bool) (*agentconfig.Sidecar, xsync.ComputeOp) {
		if loaded && existing != nil {
			ac = existing
			return existing, xsync.CancelOp
		}
		return ac, xsync.UpdateOp
	})
	return ac, nil
}

// generateWithRetry generates a config for wl without storing it, and retries transient errors as
// described for GetOrGenerate.
func generateWithRetry(ctx context.Context, wl k8sapi.Workload) (*agentconfig.Sidecar, error) {
	gc, err := managerutil.GetEnv(ctx).GeneratorConfig(managerutil.GetAgentImage(ctx))
	if err != nil {
		return nil, err
	}
	ac, err := backoff.Retry(ctx, func() (*agentconfig.Sidecar, error) {
		ac, err := gc.Generate(ctx, wl, nil)
		if err != nil && errcat.GetCategory(err) == errcat.User {
			err = backoff.Permanent(err)
		}
		return ac, err
	}, backoff.WithBackOff(backoff.NewConstantBackOff(200*time.Millisecond)), backoff.WithMaxTries(11), backoff.WithMaxElapsedTime(0))
	return ac, backoffutil.LastError(ctx, err)
}

func whereWeWatch(ns string) string {
	if ns == "" {
		return "cluster wide"
	}
	return "in namespace " + ns
}

func (c *configWatcher) startPods(ctx context.Context, ns string) cache.SharedIndexInformer {
	f := informer.GetK8sFactory(ctx, ns)
	ix := f.Core().V1().Pods().Informer()
	_ = ix.SetTransform(func(o any) (any, error) {
		if pod, ok := o.(*core.Pod); ok {
			pod.ManagedFields = nil
			pod.Finalizers = nil

			ps := &pod.Status
			// Strip everything but the State from the container statuses. We need
			// the state to determine if a pod is running.
			cns := ps.ContainerStatuses
			for i := range cns {
				cns[i] = core.ContainerStatus{
					State: cns[i].State,
				}
			}
			// Eviction pacing counts ready pods.
			ps.Conditions = slices.DeleteFunc(ps.Conditions, func(condition core.PodCondition) bool {
				return condition.Type != core.PodReady
			})
			ps.EphemeralContainerStatuses = nil
			ps.HostIPs = nil
			ps.HostIP = ""
			ps.InitContainerStatuses = nil
			ps.Message = ""
			ps.ResourceClaimStatuses = nil
			ps.NominatedNodeName = ""
			ps.Reason = ""
			ps.Resize = ""
		}
		return o, nil
	})
	_ = ix.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		clog.Errorf(ctx, "Watcher for pods %s: %v", whereWeWatch(ns), err)
	})
	return ix
}

func (c *configWatcher) startIngresses(ctx context.Context, ns string) {
	f := informer.GetK8sFactory(ctx, ns)
	ix := f.Networking().V1().Ingresses().Informer()
	_ = ix.SetTransform(func(o any) (any, error) {
		if ing, ok := o.(*netv1.Ingress); ok {
			ing.ManagedFields = nil
			ing.Finalizers = nil
			ing.OwnerReferences = nil
		}
		return o, nil
	})
	_ = ix.SetWatchErrorHandler(func(_ *cache.Reflector, err error) {
		clog.Errorf(ctx, "Watcher for ingresses %s: %v", whereWeWatch(ns), err)
	})
}

func (c *configWatcher) Start(ctx context.Context) {
	go c.runInactivePodsGC(ctx)

	for _, ns := range namespaces.GetOrGlobal(ctx) {
		clog.Debugf(ctx, "Adding watchers for namespace %s", ns)
		iwc, err := c.startInformers(ctx, ns)
		if err != nil {
			clog.Errorf(ctx, "Failed to create watchers namespace %s: %v", ns, err)
			continue
		}
		c.informers.Store(ns, iwc)
	}
}

func (c *configWatcher) namespacesChangeWatcher(ctx context.Context) error {
	sid, nsChanges := namespaces.Subscribe(ctx)
	defer namespaces.Unsubscribe(ctx, sid)
	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-nsChanges:
			if !ok {
				return nil
			}
			nss := namespaces.GetOrGlobal(ctx)

			// Start informers for added namespaces
			for _, ns := range nss {
				c.informers.LoadOrCompute(ns, func() (*informersWithCancel, bool) {
					clog.Debugf(ctx, "Adding watchers for namespace %s", ns)
					iwc, err := c.startInformers(ctx, ns)
					if err != nil {
						clog.Errorf(ctx, "Failed to create watchers for namespace %s: %v", ns, err)
						return nil, true
					}
					if err = c.startWatchers(ctx, iwc); err != nil {
						clog.Errorf(ctx, "Failed to start watchers for namespace %s: %v", ns, err)
						return nil, true
					}
					return iwc, false
				})
			}

			// Stop informers for namespaces that are no longer managed
			c.informers.Range(func(ns string, iwc *informersWithCancel) bool {
				if !slices.Contains(nss, ns) {
					c.deleteMapsAndRolloutNS(ctx, ns, iwc)
				}
				return true
			})
		}
	}
}

func (c *configWatcher) DeleteMapsAndRolloutAll(ctx context.Context) {
	if c.running.CompareAndSwap(true, false) {
		c.cancel() // No more updates from watcher
		c.informers.Range(func(ns string, iwc *informersWithCancel) bool {
			c.deleteMapsAndRolloutNS(ctx, ns, iwc)
			return true
		})
	}
}

func (c *configWatcher) deleteMapsAndRolloutNS(ctx context.Context, ns string, iwc *informersWithCancel) {
	defer func() {
		iwc.cancel()
		c.informers.Delete(ns)
		c.deleteNamespaceEvictionStates(ns)
		informer.DropFactory(ctx, ns)
	}()

	clog.Debugf(ctx, "Removing workload handlers for namespace %s", ns)
	for i := 0; i < watcherMax; i++ {
		if reg := iwc.eventRegs[i]; reg != nil {
			_ = iwc.informers[i].RemoveEventHandler(reg)
		}
	}

	if err := c.EvictAllPodsWithAgentConfig(ctx, ns); err != nil {
		clog.Errorf(ctx, "unable to delete agents in namespace %s: %v", ns, err)
	}
}

func (c *configWatcher) SetRevealHandler(h func(types.UID)) {
	c.revealHandler.Store(&h)
}

// revealed calls the reveal handler, if any. It must not be called while holding a lock that the
// handler's subscribers may need.
func (c *configWatcher) revealed(podIDs []types.UID) {
	if h := c.revealHandler.Load(); h != nil {
		for _, id := range podIDs {
			(*h)(id)
		}
	}
}

func (c *configWatcher) runInactivePodsGC(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.expireInactivePods(time.Minute)
		}
	}
}

// expireInactivePods drops the entries older than maxAge. The reveal handler is called for the dropped
// entries that were pending, after the drop.
func (c *configWatcher) expireInactivePods(maxAge time.Duration) {
	var revealed []types.UID
	c.inactivePods.Range(func(id types.UID, v inactivation) bool {
		if time.Since(v.Time) > maxAge {
			c.inactivePods.Delete(id)
			if v.pending && !v.deleted {
				revealed = append(revealed, id)
			}
		}
		return true
	})
	c.revealed(revealed)
}

func (c *configWatcher) Inactivate(podID types.UID) {
	c.inactivePods.LoadOrCompute(podID, func() (inactivation, bool) {
		return inactivation{Time: time.Now()}, false
	})
}

func (c *configWatcher) IsInactive(podID types.UID) bool {
	_, ok := c.inactivePods.Load(podID)
	return ok
}

func (c *configWatcher) RefuseAgent(podID types.UID) bool {
	var (
		inactive bool
		queue    bool
		key      WorkloadKey
	)
	c.inactivePods.Compute(podID, func(v inactivation, loaded bool) (inactivation, xsync.ComputeOp) {
		inactive = loaded
		if !loaded || !v.pending || v.deleted {
			return v, xsync.CancelOp
		}
		v.refused = true
		queue, key = true, v.key
		return v, xsync.UpdateOp
	})
	if queue {
		c.evictionQueue.Add(key)
	}
	return inactive
}

func (c *configWatcher) isEvicted(podID types.UID) bool {
	v, ok := c.inactivePods.Load(podID)
	return ok && v.deleted
}
