package auth

import (
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/admission"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	injectorReachTimeout = 2 * time.Minute
	injectorReachPoll    = 2 * time.Second
)

// Test_TunneledAdmissionInUngrantedNamespace connects as an identity with a
// grant in the app namespace only, and sends the agent-injector Service,
// through the client's tunnel, an admission request for a hand-made pod that
// names a workload of another managed namespace by labels. It is answered,
// admitted, and carries no patch.
func (s *AuthEnforcing) Test_TunneledAdmissionInUngrantedNamespace() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	ns := s.AppNamespace()
	s.Manager()
	env := rt.Env{Ctx: ctx, T: t, R: r}
	otherNS := rt.PrivateNamespace(env, "auth-injector")
	wl := rt.Get(t, rt.WorkloadFixture(otherNS, workloads.Echo("auth-injector-other")))

	clusterIP, err := r.Kubectl(ctx, managers.ManagerNamespace, "get", "service", "agent-injector",
		"-o", "jsonpath={.spec.clusterIP}")
	s.Require().NoError(err)
	svcPort, err := r.Kubectl(ctx, managers.ManagerNamespace, "get", "service", "agent-injector",
		"-o", "jsonpath={.spec.ports[0].port}")
	s.Require().NoError(err)
	addr := net.JoinHostPort(strings.TrimSpace(clusterIP), strings.TrimSpace(svcPort))

	const name = "rtest-auth-injector-scoped"
	tp := connectOnlyIdentity(t, ctx, r, name)
	grantInNamespace(t, ctx, r, name, ns, appNamespaceAttachmentRules)

	freeDefaultConnection(t, ns)
	quitDefensively(t, r, ctx, "AuthEnforcing:TunneledAdmissionInUngrantedNamespace")

	_, stderr, err := tp.Run(ctx, connectArgs(ns)...)
	s.Require().NoError(err, "connect: %s", stderr)

	// A copy of a live pod gets a patch, which shows that the tunnel reaches
	// the webhook and that the webhook serves the other namespace.
	live, err := admission.LivePodCopy(ctx, r, wl)
	s.Require().NoError(err)
	s.Require().Eventually(func() bool {
		code, _, answer, err := admission.Send(ctx, addr, admission.Review(otherNS, live))
		return err == nil && code == http.StatusOK && len(answer.Patch) > 0
	}, injectorReachTimeout, injectorReachPoll, "a copy of a live pod should get a patch from %s", addr)

	pod := admission.Pod(wl, admission.WorkloadLabels(wl))
	code, body, answer, err := admission.Send(ctx, addr, admission.Review(otherNS, pod))
	s.Require().NoError(err)
	s.Require().Equal(http.StatusOK, code, "%s", body)
	s.Require().True(answer.Allowed, "the request should be admitted: %s", body)
	s.Require().Empty(answer.Patch, "the request should be admitted unchanged: %s", answer.Patch)
}
