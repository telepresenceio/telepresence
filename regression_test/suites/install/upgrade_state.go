package install

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
)

const (
	helmFieldManager = "telepresence"
	testFieldManager = "traffic-manager-test"
	agentStateKey    = "agent-state.yaml"
)

// HelmUpgradeState upgrades a release after another field manager has changed
// an object of the chart, in a PrivateUnmanagedNamespace of its own.
type HelmUpgradeState struct {
	rt.Suite
}

func init() {
	rt.Register(&HelmUpgradeState{}, rt.InArea("install"))
}

// Test_ManagerOwnedField patches the agent state in the traffic-manager
// ConfigMap, a key that the chart declares too. The API server then has
// another owner for the field, and an upgrade must still succeed and restore
// the chart's value.
func (s *HelmUpgradeState) Test_ManagerOwnedField() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	if !r.UsesBuiltVersions() {
		t.Skip("the field ownership is that of the built client and manager")
	}
	ns := rt.PrivateUnmanagedNamespace(rt.Env{Ctx: ctx, T: t, R: r}, "upgrade-state")

	_, stderr, err := s.CLI().Run(ctx, helmInstallArgs(r, ns)...)
	t.Cleanup(func() {
		_, _, _ = s.CLI().Run(ctx, "helm", "uninstall", "--manager-namespace", ns)
	})
	s.Require().NoError(err, "helm install: %s", stderr)
	requireManagerReady(t, ctx, r, ns)
	s.Require().Contains(agentStateOwners(t, ctx, r, ns), fieldOwner{Manager: helmFieldManager, Operation: "Apply"})

	patch, err := json.Marshal(map[string]any{
		"data": map[string]string{agentStateKey: "AgentStates:\n  written-by-test: {}\n"},
	})
	s.Require().NoError(err)
	_, err = r.Kubectl(ctx, ns, "patch", "configmap", managerReleaseName,
		"--type", "strategic", "--field-manager", testFieldManager, "-p", string(patch))
	s.Require().NoError(err, "patching the traffic-manager configmap")
	s.Require().Contains(agentStateOwners(t, ctx, r, ns), fieldOwner{Manager: testFieldManager, Operation: "Update"})

	_, stderr, err = s.CLI().Run(ctx, "helm", "upgrade", "--manager-namespace", ns, "--reuse-values", "--set", "logLevel=debug")
	s.Require().NoError(err, "helm upgrade after another field manager changed the ConfigMap: %s", stderr)
	requireManagerReady(t, ctx, r, ns)
	s.Equal("debug", managerLogLevel(t, ctx, r, ns))
	s.NotContains(agentState(t, ctx, r, ns), "written-by-test")
}

// agentState returns the agent state in the traffic-manager ConfigMap in ns.
func agentState(t testing.TB, ctx context.Context, r *rt.Runtime, ns string) string {
	t.Helper()
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if err := r.KubectlJSON(ctx, ns, &cm, "get", "configmap", managerReleaseName); err != nil {
		t.Fatalf("reading the traffic-manager configmap in %s: %v", ns, err)
	}
	return cm.Data[agentStateKey]
}

type fieldOwner struct {
	Manager   string
	Operation string
}

// agentStateOwners returns the field managers of the agent state in the
// traffic-manager ConfigMap in ns.
func agentStateOwners(t testing.TB, ctx context.Context, r *rt.Runtime, ns string) []fieldOwner {
	t.Helper()
	var cm struct {
		Metadata struct {
			ManagedFields []struct {
				Manager   string `json:"manager"`
				Operation string `json:"operation"`
				FieldsV1  struct {
					Data map[string]json.RawMessage `json:"f:data"`
				} `json:"fieldsV1"`
			} `json:"managedFields"`
		} `json:"metadata"`
	}
	if err := r.KubectlJSON(ctx, ns, &cm, "get", "configmap", managerReleaseName, "--show-managed-fields"); err != nil {
		t.Errorf("reading the traffic-manager configmap in %s: %v", ns, err)
		return nil
	}
	var owners []fieldOwner
	for _, mf := range cm.Metadata.ManagedFields {
		if _, ok := mf.FieldsV1.Data["f:"+agentStateKey]; ok {
			owners = append(owners, fieldOwner{Manager: mf.Manager, Operation: mf.Operation})
		}
	}
	return owners
}
