package setup

import (
	"context"
	"fmt"

	auth "k8s.io/api/authorization/v1"

	"github.com/telepresenceio/telepresence/v2/pkg/client/cli/helm"
	"github.com/telepresenceio/telepresence/v2/pkg/client/cli/rbacgen"
)

// probeRBAC checks the lifecycle install set for the candidate values and,
// when cluster-wide access is not confirmed, for a manager-namespace install.
func (p *Prober) probeRBAC(ctx context.Context) PrivilegeFacts {
	facts := PrivilegeFacts{}

	facts.X509KubeSystem = p.singleAccessCheck(ctx, &auth.ResourceAttributes{
		Verb:      "create",
		Group:     "rbac.authorization.k8s.io",
		Resource:  "rolebindings",
		Namespace: "kube-system",
		Name:      fmt.Sprintf("traffic-manager-x509-auth-%s", p.ManagerNamespace),
	})

	facts.CertManagerCertificate = p.singleAccessCheck(ctx, &auth.ResourceAttributes{
		Verb:      "create",
		Group:     "cert-manager.io",
		Resource:  certManagerResource,
		Namespace: p.ManagerNamespace,
	})

	clusterWide, missing, attrs := p.evaluateChartAccess(ctx, p.candidateValues())
	facts.ClusterWide = clusterWide
	facts.Missing = missing
	facts.MissingAttributes = attrs

	if clusterWide.Verdict == VerdictYes {
		facts.Namespaced = Finding{Verdict: VerdictYes, Evidence: []string{"implied by cluster-wide result"}}
		return facts
	}

	nsValues := p.candidateValues().DeepCopy()
	nsValues.Namespaces = []string{p.ManagerNamespace}
	namespaced, missingNs, nsAttrs := p.evaluateChartAccess(ctx, nsValues)
	facts.Namespaced = namespaced
	facts.MissingNamespaced = missingNs
	facts.MissingNamespacedAttributes = nsAttrs
	return facts
}

// evaluateChartAccess sweeps the lifecycle install set for values. The formatted
// and structured denials come from the same sorted result, one-to-one.
func (p *Prober) evaluateChartAccess(ctx context.Context, values *helm.Values) (Finding, []string, []rbacgen.DeniedAttribute) {
	// setup installs and upgrades, so it needs the lifecycle set.
	set, err := rbacgen.BuildInstallSet(ctx, p.ManagerNamespace, values, rbacgen.VerbsLifecycle)
	if err != nil {
		return Finding{Verdict: VerdictUnknown, Evidence: []string{err.Error()}}, nil, nil
	}

	denied, err := set.Sweep(ctx, p.KubeClient)
	if err != nil {
		return Finding{Verdict: VerdictUnknown, Evidence: []string{err.Error()}}, nil, nil
	}
	if len(denied) == 0 {
		return Finding{Verdict: VerdictYes}, nil, nil
	}
	missing := make([]string, len(denied))
	attrs := make([]rbacgen.DeniedAttribute, len(denied))
	for i, ra := range denied {
		missing[i] = rbacgen.FormatAttributes(ra)
		attrs[i] = rbacgen.ToDeniedAttribute(ra)
	}
	return Finding{Verdict: VerdictNo}, missing, attrs
}

// singleAccessCheck issues one SelfSubjectAccessReview and reports the result
// as a Finding.
func (p *Prober) singleAccessCheck(ctx context.Context, ra *auth.ResourceAttributes) Finding {
	allowed, err := rbacgen.Allowed(ctx, p.KubeClient, ra)
	if err != nil {
		return Finding{Verdict: VerdictUnknown, Evidence: []string{err.Error()}}
	}
	if allowed {
		return Finding{Verdict: VerdictYes}
	}
	return Finding{Verdict: VerdictNo, Evidence: []string{rbacgen.FormatAttributes(ra)}}
}
