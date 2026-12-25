package injector

import (
	"net/http"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/admission"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	injhardTemplateEnvName  = "INJHARD_TEMPLATE_MARKER"
	injhardTemplateEnvValue = "injhard-template-only-value"
)

// injhardTemplate calls the webhook of a traffic-manager that builds its patch
// from the workload's pod template.
type injhardTemplate struct {
	rt.Suite
}

func init() {
	rt.Register(&injhardTemplate{}, rt.InArea("injector"), rt.NeedsManager(managers.MutationAware(false)))
}

// Test_UnownedPodGetsNoTemplateEnv sends an admission request for a hand-made
// pod that names a workload by labels alone. It is admitted without a patch,
// and the answer holds no environment value of the workload's pod template,
// while the patch for a copy of a live pod of the workload holds it.
func (s *injhardTemplate) Test_UnownedPodGetsNoTemplateEnv() {
	ctx := s.Ctx()
	r := s.R()
	ns := s.AppNamespace()

	tpl := workloads.Echo("injhard-template-victim")
	tpl.Env = map[string]string{injhardTemplateEnvName: injhardTemplateEnvValue}
	wl := s.Workload(tpl)
	port, _ := injhardCaller(&s.Suite)

	live, err := admission.LivePodCopy(ctx, r, wl)
	s.Require().NoError(err)
	code, body, answer, err := admission.Send(ctx, injhardLocal(port), admission.Review(ns, live))
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, code, "%s", body)
	s.Require().Contains(string(answer.Patch), injhardTemplateEnvValue,
		"the patch for a copy of a live pod should hold the template's environment")

	pod := admission.Pod(wl, admission.WorkloadLabels(wl))
	code, body, answer, err = admission.Send(ctx, injhardLocal(port), admission.Review(ns, pod))
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, code, "%s", body)
	s.Require().True(answer.Allowed, "the request should be admitted: %s", body)
	s.Require().Empty(answer.Patch, "the request should be admitted unchanged: %s", answer.Patch)
	s.Require().NotContains(string(body), injhardTemplateEnvValue)
}
