package install

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/blang/semver/v4"
	core "k8s.io/api/core/v1"

	"github.com/telepresenceio/telepresence/v2/pkg/annotation"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

// upgradeFromEnv names the released client version that HelmUpgradeRelease
// installs the traffic-manager with.
const upgradeFromEnv = "RTEST_UPGRADE_FROM"

const (
	agentReplaceTimeout = 3 * time.Minute
	agentReplacePoll    = 2 * time.Second
)

// HelmUpgradeRelease upgrades a release that a released client installed, with
// an agent of that release in a workload, in a PrivateUnmanagedNamespace of its
// own.
type HelmUpgradeRelease struct {
	rt.Suite
}

func init() {
	rt.Register(&HelmUpgradeRelease{}, rt.InArea("install"), rt.NeedsManager(managers.Default))
}

// Test_ReleasedClientInstall installs with the released client, then upgrades,
// attaches and uninstalls with the built client. The release was made with
// client-side apply, and the upgrade keeps it.
func (s *HelmUpgradeRelease) Test_ReleasedClientInstall() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	fromVersion := os.Getenv(upgradeFromEnv)
	if fromVersion == "" {
		t.Skipf("%s is not set to a released version to upgrade from", upgradeFromEnv)
	}
	if !r.UsesBuiltVersions() {
		t.Skip("the upgrade is from a released client to the built client and manager")
	}
	from, err := semver.Parse(strings.TrimPrefix(fromVersion, "v"))
	s.Require().NoError(err, "parsing %s", upgradeFromEnv)
	released, err := r.ReleasedCLI(ctx, from)
	s.Require().NoError(err)
	ns := rt.PrivateUnmanagedNamespace(rt.Env{Ctx: ctx, T: t, R: r}, "upgrade-release")

	// The connection identity needs the chart's client RBAC in ns, before and
	// after the upgrade.
	rbacArgs := []string{
		"--set", "clientRbac.create=true",
		"--set", "clientRbac.subjects[0].kind=ServiceAccount",
		"--set", "clientRbac.subjects[0].name=" + managers.TestServiceAccount,
		"--set", "clientRbac.subjects[0].namespace=" + managers.ManagerNamespace,
	}

	installArgs := slices.Concat([]string{
		"helm", "install", "--manager-namespace", ns, "--set", "namespaces={" + ns + "}",
	}, rbacArgs)
	_, stderr, err := released.Run(ctx, installArgs...)
	t.Cleanup(func() {
		_, _, _ = s.CLI().Run(ctx, "helm", "uninstall", "--manager-namespace", ns)
	})
	s.Require().NoError(err, "helm install with client %s: %s", from, stderr)
	requireManagerReady(t, ctx, r, ns)
	s.Require().True(strings.HasSuffix(managerImage(t, ctx, r, ns), "/tel2:"+from.String()), "image before the upgrade")

	before := latestRelease(t, ctx, r, ns)
	s.Require().Equal("deployed", before.Info.Status)
	s.Require().Equal(from.String(), before.Chart.Metadata.Version)
	s.Require().Empty(before.ApplyMethod, "%s must name a version whose client uses Helm 3", upgradeFromEnv)

	tpl := workloads.Echo("upgrade-release-wl")
	tpl.Annotations = map[string]string{annotation.InjectTrafficAgent: "enabled"}
	wl := rt.Get(t, rt.WorkloadFixture(ns, tpl))
	s.Require().Eventually(func() bool {
		return strings.HasSuffix(settledAgentImage(ctx, r, ns, wl.Name), "/tel2:"+from.String())
	}, agentReplaceTimeout, agentReplacePoll, "%s should carry a traffic-agent of version %s", wl.Name, from)

	upgradeArgs := slices.Concat([]string{"helm", "upgrade", "--manager-namespace", ns}, helmSetArgs(r, ns, ""), rbacArgs)
	_, stderr, err = s.CLI().Run(ctx, upgradeArgs...)
	s.Require().NoError(err, "helm upgrade: %s", stderr)
	s.NotContains(stderr, "Warning")
	requireManagerReady(t, ctx, r, ns)
	version := r.Version().String()
	s.True(strings.HasSuffix(managerImage(t, ctx, r, ns), "/tel2:"+version), "image after the upgrade")

	after := latestRelease(t, ctx, r, ns)
	s.Equal("deployed", after.Info.Status)
	s.Equal(version, after.Chart.Metadata.Version)
	s.Equal("csa", after.ApplyMethod)

	// The upgraded manager replaces the pod that has the released agent.
	s.Require().Eventually(func() bool {
		return strings.HasSuffix(settledAgentImage(ctx, r, ns, wl.Name), "/tel2:"+version)
	}, agentReplaceTimeout, agentReplacePoll, "the traffic-agent of %s should be replaced by version %s", wl.Name, version)

	conn := rt.Mutate(t, rt.ConnectionFixture(ns, rt.ConnManagerNamespace(ns)))
	connected := true
	t.Cleanup(func() {
		if connected {
			conn.Disconnect(t)
		}
	})
	ls := s.LocalEcho()
	a := conn.Intercept(t, wl, rt.ToLocal(ls, "http"), cli.MountFalse())
	rt.RoutedToLocal(t, wl.ServiceURL(), ls)
	a.Detach(t)
	conn.Disconnect(t)
	connected = false

	_, stderr, err = s.CLI().Run(ctx, "helm", "uninstall", "--manager-namespace", ns)
	s.Require().NoError(err, "helm uninstall: %s", stderr)
	s.NotContains(stderr, "Warning")
	requireManagerAbsent(t, ctx, r, ns)
}

// releaseInfo is the part of a stored Helm release that describes how it was
// applied. ApplyMethod is empty for a release that Helm 3 made.
type releaseInfo struct {
	ApplyMethod string `json:"apply_method"`
	Info        struct {
		Status string `json:"status"`
	} `json:"info"`
	Chart struct {
		Metadata struct {
			Version string `json:"version"`
		} `json:"metadata"`
	} `json:"chart"`
}

// latestRelease returns the highest revision of the traffic-manager release in
// ns, as Helm stores it: gzipped JSON, base64 encoded inside the secret's data.
func latestRelease(t testing.TB, ctx context.Context, r *rt.Runtime, ns string) releaseInfo {
	t.Helper()
	var secrets struct {
		Items []struct {
			Metadata struct {
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Data map[string][]byte `json:"data"`
		} `json:"items"`
	}
	if err := r.KubectlJSON(ctx, ns, &secrets, "get", "secret", "-l", "owner=helm,name="+managerReleaseName); err != nil {
		t.Fatalf("reading the helm release secrets in %s: %v", ns, err)
	}
	var latest []byte
	revision := 0
	for _, s := range secrets.Items {
		if v, err := strconv.Atoi(s.Metadata.Labels["version"]); err == nil && v > revision {
			revision, latest = v, s.Data["release"]
		}
	}
	if revision == 0 {
		t.Fatalf("no helm release secret in %s", ns)
	}
	zr, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(latest)))
	if err != nil {
		t.Fatalf("decompressing helm release revision %d in %s: %v", revision, ns, err)
	}
	data, err := io.ReadAll(zr)
	if err != nil {
		t.Fatalf("decompressing helm release revision %d in %s: %v", revision, ns, err)
	}
	var ri releaseInfo
	if err := json.Unmarshal(data, &ri); err != nil {
		t.Fatalf("decoding helm release revision %d in %s: %v", revision, ns, err)
	}
	return ri
}

// settledAgentImage returns the traffic-agent image of the workload name once
// it has exactly one pod and that pod is ready, and the empty string otherwise.
func settledAgentImage(ctx context.Context, r *rt.Runtime, ns, name string) string {
	var pods core.PodList
	if err := r.KubectlJSON(ctx, ns, &pods, "get", "pod", "-l", "app="+name); err != nil || len(pods.Items) != 1 {
		return ""
	}
	pod := &pods.Items[0]
	ready := slices.ContainsFunc(pod.Status.Conditions, func(c core.PodCondition) bool {
		return c.Type == core.PodReady && c.Status == core.ConditionTrue
	})
	if pod.DeletionTimestamp != nil || !ready {
		return ""
	}
	for _, c := range pod.Spec.Containers {
		if c.Name == "traffic-agent" {
			return c.Image
		}
	}
	return ""
}
