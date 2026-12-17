package namespaces

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	// defaultMaxNamespaceWatchers is the chart's maxNamespaceSpecificWatchers default.
	defaultMaxNamespaceWatchers = 10
	namespaceDeleteTimeout      = 3 * time.Minute
)

// NamespaceChurn proves the manager keeps serving namespaces that are added
// after others were deleted, and across the switch between per-namespace and
// cluster-wide informers.
type NamespaceChurn struct {
	rt.Suite
}

func init() {
	rt.Register(&NamespaceChurn{}, rt.InArea("namespaces"), rt.NeedsManager(managers.Default))
}

// Test_AddedAfterDeleted restarts the manager, then adds a managed
// namespace, deletes it, and adds two more: one with a new name and one that
// reuses the deleted name. Each must list its workload, and the new-named
// one must be interceptable.
func (s *NamespaceChurn) Test_AddedAfterDeleted() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	s.Manager()

	env := rt.Env{Ctx: ctx, T: t, R: r}
	freeDefaultConnection(t, s.AppNamespace())
	quitDefensively(t, r, ctx, "NamespaceChurn")

	// With the default limit the manager must stay in per-namespace mode.
	s.Require().NoError(rt.RestartManager(env))
	count := s.waitManagedNamespaces(env)
	if count+2 > defaultMaxNamespaceWatchers {
		t.Skipf("%d managed namespaces exist; the manager would switch to cluster-wide informers", count)
	}

	nsA := rt.PrivateNamespace(env, "churn-a")
	wlA := rt.Get(t, rt.WorkloadFixture(nsA, workloads.Echo("churn-a-wl")))
	s.awaitListed(env, nsA, wlA).Disconnect(t)
	s.deleteNamespace(env, nsA)

	nsB := rt.PrivateNamespace(env, "churn-b")
	wlB := rt.Get(t, rt.WorkloadFixture(nsB, workloads.Echo("churn-b-wl")))
	conn := s.awaitListed(env, nsB, wlB)
	ls := s.LocalEcho()
	a := conn.Intercept(t, wlB, rt.ToLocal(ls, "http"), cli.MountFalse())
	s.Eventually(func() bool {
		return attached(conn.List(t), wlB.Name, wlB.Namespace)
	}, attachPollTimeout, attachPollInterval, "intercept of %s did not show up in list", wlB.Name)
	a.Detach(t)
	conn.Disconnect(t)

	s.createManagedNamespace(env, nsA)
	wlA2 := rt.Get(t, rt.WorkloadFixture(nsA, workloads.Echo("churn-a2-wl")))
	s.awaitListed(env, nsA, wlA2).Disconnect(t)
}

// Test_CrossingTheWatcherLimit sets maxNamespaceSpecificWatchers so that one
// more managed namespace makes the manager go cluster-wide. It adds a
// namespace (up), deletes it (back down), and adds another (up again). The
// namespace that stayed and the added ones must list their workloads, and
// the one that stayed must be interceptable.
func (s *NamespaceChurn) Test_CrossingTheWatcherLimit() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	s.Manager()

	env := rt.Env{Ctx: ctx, T: t, R: r}
	freeDefaultConnection(t, s.AppNamespace())
	quitDefensively(t, r, ctx, "NamespaceChurn")

	// Created before counting, so that the limit equals the number of
	// managed namespaces and exactly one more crosses it.
	nsKeep := rt.PrivateNamespace(env, "cross-keep")
	wlKeep := rt.Get(t, rt.WorkloadFixture(nsKeep, workloads.Echo("cross-keep-wl")))
	limit := s.waitManagedNamespaces(env)
	rt.Mutate(t, rt.ManagerFixture(managers.MaxNamespaceWatchers(limit)))

	nsUp := rt.PrivateNamespace(env, "cross-up")
	wlUp := rt.Get(t, rt.WorkloadFixture(nsUp, workloads.Echo("cross-up-wl")))
	s.awaitListed(env, nsUp, wlUp).Disconnect(t)
	s.deleteNamespace(env, nsUp)

	conn := s.awaitListed(env, nsKeep, wlKeep)
	ls := s.LocalEcho()
	a := conn.Intercept(t, wlKeep, rt.ToLocal(ls, "http"), cli.MountFalse())
	s.Eventually(func() bool {
		return attached(conn.List(t), wlKeep.Name, wlKeep.Namespace)
	}, attachPollTimeout, attachPollInterval, "intercept of %s did not show up in list", wlKeep.Name)
	a.Detach(t)
	conn.Disconnect(t)

	nsAgain := rt.PrivateNamespace(env, "cross-again")
	wlAgain := rt.Get(t, rt.WorkloadFixture(nsAgain, workloads.Echo("cross-again-wl")))
	s.awaitListed(env, nsAgain, wlAgain).Disconnect(t)
}

// awaitListed waits until the manager admits connections to ns, then until
// wl is listed there. It returns the connection to ns.
func (s *NamespaceChurn) awaitListed(env rt.Env, ns string, wl *rt.Workload) *rt.Conn {
	t := s.T()
	s.Eventually(func() bool {
		ok, _ := probeConnect(t, env.R, env.Ctx, ns)
		return ok
	}, labelPollTimeout, labelPollInterval, "connect to %s did not succeed", ns)
	conn := rt.Mutate(t, rt.ConnectionFixture(ns))
	s.Eventually(func() bool {
		return present(conn.List(t), wl.Name, wl.Namespace)
	}, attachPollTimeout, attachPollInterval, "workload %s/%s is not listed", wl.Namespace, wl.Name)
	return conn
}

// deleteNamespace deletes ns and waits until it is gone.
func (s *NamespaceChurn) deleteNamespace(env rt.Env, ns string) {
	_, err := env.R.Kubectl(env.Ctx, "", "delete", "namespace", ns, "--wait=true", "--timeout="+namespaceDeleteTimeout.String())
	s.Require().NoError(err)
	_, err = env.R.Kubectl(env.Ctx, "", "get", "namespace", ns)
	s.Require().Error(err, "namespace %s should be gone", ns)
}

// createManagedNamespace creates a namespace labelled like the framework's
// private namespaces. It is removed when the test ends.
func (s *NamespaceChurn) createManagedNamespace(env rt.Env, ns string) {
	t := s.T()
	_, err := env.R.Kubectl(env.Ctx, "", "create", "namespace", ns)
	s.Require().NoError(err)
	registerNamespaceCleanup(t, env, ns)
	_, err = env.R.Kubectl(env.Ctx, "", "label", "namespace", ns, "purpose=tp-rtest", managers.ManagedNamespaceLabel+"=true")
	s.Require().NoError(err)
}

func registerNamespaceCleanup(t *testing.T, env rt.Env, ns string) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := env.R.Kubectl(context.WithoutCancel(env.Ctx), "", "delete", "namespace", ns, "--ignore-not-found", "--wait=false"); err != nil {
			env.R.Infof("[rtest] namespaces: delete namespace %s: %v", ns, err)
		}
	})
}

// waitManagedNamespaces waits until no managed namespace is terminating,
// and then returns the number of managed namespaces.
func (s *NamespaceChurn) waitManagedNamespaces(env rt.Env) int {
	var count int
	s.Eventually(func() bool {
		out, err := env.R.Kubectl(env.Ctx, "", "get", "namespace", "-l", managers.ManagedNamespaceLabel+"=true",
			"-o", `jsonpath={range .items[*]}{.status.phase}{"\n"}{end}`)
		if err != nil {
			return false
		}
		phases := strings.Fields(out)
		for _, p := range phases {
			if p == "Terminating" {
				return false
			}
		}
		count = len(phases)
		return true
	}, namespaceDeleteTimeout, labelPollInterval, "terminating managed namespaces did not go away")
	return count
}
