package namespaces

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/telepresenceio/telepresence/v2/pkg/tmconfig"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

// StaticList proves a managers.StaticNamespaces spec manages exactly the
// namespaces it names, ignoring the managed label entirely: both listed
// namespaces are attachable, and a third, labeled-but-unlisted namespace is
// refused. The chart forbids namespaces and namespaceSelector together, so
// StaticNamespaces fully replaces the default selector rather than adding to
// it (managers.Merge nulls NamespaceSelector when Namespaces is set).
type StaticList struct {
	rt.Suite
}

func init() {
	rt.Register(&StaticList{}, rt.InArea("namespaces"), rt.NeedsManager(managers.Default))
}

// Test_ScopedToListedNamespaces switches the shared release to
// StaticNamespaces(nsA, nsB) (over two PrivateUnmanagedNamespace namespaces:
// a static list needs no managed label) and checks connect/list/attach
// against nsA and nsB, then that a third, managed-labeled namespace left out
// of the list is refused. The spec switch is acquired via rt.Mutate, so a
// later area re-provisions Default.
func (s *StaticList) Test_ScopedToListedNamespaces() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	// Ensure Default is the live spec (self-contained: correct even if this
	// suite runs without SelectorSemantics/MappedNamespaces beforehand), so
	// freeing the default connection below is safe.
	s.Manager()

	env := rt.Env{Ctx: ctx, T: t, R: r}
	nsA := rt.PrivateUnmanagedNamespace(env, "static-a")
	nsB := rt.PrivateUnmanagedNamespace(env, "static-b")
	// Labeled managed, but left out of the static list below: proves the
	// list, not the label, decides membership once namespaces is set.
	nsC := rt.PrivateNamespace(env, "static-c")

	freeDefaultConnection(t, s.AppNamespace())
	rt.Mutate(t, rt.ManagerFixture(managers.StaticNamespaces(nsA, nsB)))
	quitDefensively(t, r, ctx, "StaticList")

	connA := rt.Mutate(t, rt.ConnectionFixture(nsA))
	wlA := rt.Get(t, rt.WorkloadFixture(nsA, workloads.Echo("static-a-wl")))
	s.True(present(connA.List(t), wlA.Name, wlA.Namespace), "nsA's workload should be listed")

	ls := s.LocalEcho()
	a := connA.Intercept(t, wlA, rt.ToLocal(ls, "http"), cli.MountFalse())
	s.Eventually(func() bool {
		return attached(connA.List(t), wlA.Name, wlA.Namespace)
	}, attachPollTimeout, attachPollInterval, "intercept of %s did not show up in list", wlA.Name)
	a.Detach(t)
	connA.Disconnect(t)

	connB := rt.Mutate(t, rt.ConnectionFixture(nsB))
	wlB := rt.Get(t, rt.WorkloadFixture(nsB, workloads.Echo("static-b-wl")))
	s.True(present(connB.List(t), wlB.Name, wlB.Namespace), "nsB's workload should be listed")
	connB.Disconnect(t)

	ok, stderr := probeConnect(t, r, ctx, nsC)
	s.False(ok, "connect to a namespace outside the static list should be refused")
	s.Contains(strings.ToLower(stderr), "not managed")
}

// revokeGrantManifest lets the ServiceAccount %[1]s in namespace %[2]s write
// admin commands to the ConfigMap %[3]s, which `revoke` requires.
const revokeGrantManifest = `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: rtest-revoke
  namespace: %[2]s
rules:
  - apiGroups: [""]
    resources: ["configmaps"]
    resourceNames: ["%[3]s"]
    verbs: ["get", "update"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: rtest-revoke
  namespace: %[2]s
subjects:
  - kind: ServiceAccount
    name: %[1]s
    namespace: %[2]s
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: rtest-revoke
`

// Test_RevokeClearsAdminCommand revokes an intercept while the manager has a
// static namespace list. The command leaves the manager ConfigMap only if the
// manager is allowed to update that ConfigMap.
func (s *StaticList) Test_RevokeClearsAdminCommand() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	s.Manager()

	ns := rt.PrivateUnmanagedNamespace(rt.Env{Ctx: ctx, T: t, R: r}, "static-revoke")

	freeDefaultConnection(t, s.AppNamespace())
	rt.Mutate(t, rt.ManagerFixture(managers.StaticNamespaces(ns)))
	quitDefensively(t, r, ctx, "StaticList")

	manifest := filepath.Join(r.ArtifactDir("manifests"), "static-list-revoke.yaml")
	s.Require().NoError(os.WriteFile(manifest, fmt.Appendf(nil, revokeGrantManifest,
		managers.TestServiceAccount, managers.ManagerNamespace, tmconfig.CfgConfigMapName), 0o644))
	_, err := r.Kubectl(ctx, "", "apply", "-f", manifest)
	s.Require().NoError(err)
	t.Cleanup(func() {
		if _, err := r.Kubectl(ctx, "", "delete", "--ignore-not-found", "-f", manifest); err != nil {
			r.Infof("[rtest] StaticList: delete revoke grant: %v", err)
		}
	})

	conn := rt.Mutate(t, rt.ConnectionFixture(ns))
	wl := rt.Get(t, rt.WorkloadFixture(ns, workloads.Echo("static-revoke-wl")))
	a := conn.Intercept(t, wl, rt.ToLocal(s.LocalEcho(), "http"), cli.MountFalse())
	s.Require().NotNil(a.Intercept, "intercept of %s returned no info", wl.Name)
	s.Require().Eventually(func() bool {
		return attached(conn.List(t), wl.Name, wl.Namespace)
	}, attachPollTimeout, attachPollInterval, "intercept of %s did not show up in list", wl.Name)

	// The intercept ID has the form <session_id>:<intercept_name>.
	r.CLI().OK(t, "revoke", a.Intercept.ID)

	s.Eventually(func() bool {
		return !attached(conn.List(t), wl.Name, wl.Namespace)
	}, attachPollTimeout, attachPollInterval, "revoked intercept of %s is still listed", wl.Name)

	s.Eventually(func() bool {
		var cm struct {
			Data map[string]string `json:"data"`
		}
		if err := r.KubectlJSON(ctx, managers.ManagerNamespace, &cm, "get", "configmap", tmconfig.CfgConfigMapName); err != nil {
			r.Infof("[rtest] StaticList: get configmap: %v", err)
			return false
		}
		var commands tmconfig.AdminCommandList
		if data := cm.Data[tmconfig.AdminCommandsFileName]; data != "" {
			if err := commands.UnmarshalYAML([]byte(data)); err != nil {
				r.Infof("[rtest] StaticList: parse %s: %v", tmconfig.AdminCommandsFileName, err)
				return false
			}
		}
		return len(commands) == 0
	}, attachPollTimeout, attachPollInterval, "the revoke command was not removed from the ConfigMap")
}
