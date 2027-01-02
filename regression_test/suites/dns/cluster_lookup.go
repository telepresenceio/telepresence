package dns

import (
	"context"
	"net"
	"time"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	hostAliasIP = "192.0.2.10"

	// resolverReadyTimeout is how long the root daemon is given to send
	// lookups to the expected resolver.
	resolverReadyTimeout = 30 * time.Second

	// includedSuffix is a DNS include suffix that neither public DNS nor a
	// local network's DNS server knows.
	includedSuffix = ".tel2-rtest-loop"
)

// ClusterLookup proves how the traffic-manager and a traffic-agent resolve
// names for a client. The root daemon asks any traffic-agent that the
// connection has, so the suite uses two private namespaces and connects with
// --mapped-namespaces set to one of them: one namespace never gets a
// traffic-agent, and the other holds a single workload.
type ClusterLookup struct {
	rt.Suite

	managerNS string
	agentNS   string
}

func init() {
	rt.Register(&ClusterLookup{}, rt.InArea("dns"), rt.NeedsManager(managers.Default))
}

// Test_UnknownNameViaTrafficManager proves that a name that does not exist is
// answered "not found" at once when the traffic-manager resolves it.
func (s *ClusterLookup) Test_UnknownNameViaTrafficManager() {
	s.namespaces()
	s.connect(s.managerNS)
	s.awaitResolver(viaManager, s.managerNS)
	s.requireUnknownNames(viaManager, s.managerNS)
}

// Test_UnknownNameViaTrafficAgent proves that a name that does not exist is
// answered "not found" at once when a traffic-agent resolves it.
func (s *ClusterLookup) Test_UnknownNameViaTrafficAgent() {
	s.namespaces()
	s.attachAgent()
	s.requireUnknownNames(viaAgent, s.agentNS)
}

// Test_UnknownNameWithIncludeSuffix proves that a name that does not exist
// under a DNS include suffix is answered "not found" within includedNameLimit.
// The cluster's DNS server may forward such a name back to the workstation.
func (s *ClusterLookup) Test_UnknownNameWithIncludeSuffix() {
	s.namespaces()
	s.connect(s.managerNS, s.withIncludedSuffix())
	s.awaitResolver(viaManager, s.managerNS)
	s.requireUnknownIncludedName(viaManager)
}

// Test_UnknownNameWithIncludeSuffixViaTrafficAgent is
// Test_UnknownNameWithIncludeSuffix with a traffic-agent as the resolver.
func (s *ClusterLookup) Test_UnknownNameWithIncludeSuffixViaTrafficAgent() {
	s.namespaces()
	s.attachAgent(s.withIncludedSuffix())
	s.requireUnknownIncludedName(viaAgent)
}

// Test_HostAliasViaTrafficAgent proves that a traffic-agent resolves a name
// from its pod's hostAliases.
func (s *ClusterLookup) Test_HostAliasViaTrafficAgent() {
	s.namespaces()
	s.attachAgent()

	alias := s.hostAlias()
	var addrs []string
	s.Require().Eventually(func() bool {
		lctx, cancel := context.WithTimeout(s.Ctx(), lookupProbeTimeout)
		defer cancel()
		var err error
		addrs, err = net.DefaultResolver.LookupHost(lctx, alias)
		return err == nil
	}, lookupPollTimeout, lookupPollInterval, "host alias %s did not resolve", alias)
	s.Equal([]string{hostAliasIP}, addrs)
	s.True(daemonAsked(s.R(), viaAgent, alias), "the root daemon did not ask a traffic-agent for %s", alias)
}

// namespaces creates the suite's namespaces on first use. The shared manager
// sees a new namespace only after a restart, which ends every connection.
func (s *ClusterLookup) namespaces() {
	if s.agentNS != "" {
		return
	}
	s.Manager()
	env := rt.Env{Ctx: s.Ctx(), T: s.T(), R: s.R()}
	managerNS := rt.PrivateNamespace(env, "dns-tm")
	agentNS := rt.PrivateNamespace(env, "dns-ta")
	_, stderr, err := s.CLI().Run(s.Ctx(), "quit", "-s")
	s.Require().NoError(err, "quit -s: %s", stderr)
	s.R().ForgetConnections()
	s.Require().NoError(rt.RestartManager(env))
	s.managerNS, s.agentNS = managerNS, agentNS
}

// connect connects to ns with no other namespace mapped, for the duration of
// the test.
func (s *ClusterLookup) connect(ns string, opts ...rt.ConnOpt) *rt.Conn {
	t := s.T()
	opts = append(opts, rt.ConnExtraArgs("--mapped-namespaces", ns))
	conn := rt.Mutate(t, rt.ConnectionFixture(ns, opts...))
	t.Cleanup(func() { conn.Disconnect(t) })
	return conn
}

func (s *ClusterLookup) hostAlias() string {
	return "rtest-host-alias." + s.agentNS
}

// withIncludedSuffix connects with includedSuffix as a DNS include suffix.
func (s *ClusterLookup) withIncludedSuffix() rt.ConnOpt {
	path, err := rt.WithKubeConfigExtension(rt.Env{Ctx: s.Ctx(), T: s.T(), R: s.R()}, map[string]any{
		"dns": map[string]any{"includeSuffixes": []string{includedSuffix}},
	})
	s.Require().NoError(err)
	return rt.ConnWithKubeconfig(path)
}

// requireUnknownIncludedName requires "not found" within includedNameLimit for
// a name under includedSuffix that does not exist.
func (s *ClusterLookup) requireUnknownIncludedName(via string) {
	name := freshLabel() + includedSuffix
	requireNotFoundWithin(s.Ctx(), s.T(), lookupHost(name), name, includedNameLimit, includedNameDeadline)
	s.True(daemonAsked(s.R(), via, name), "the root daemon did not ask the %s for %s", via, name)
}

// attachAgent connects to the agent namespace and ingests its only workload,
// which gives the connection exactly one traffic-agent.
func (s *ClusterLookup) attachAgent(opts ...rt.ConnOpt) {
	t := s.T()
	tpl := workloads.Echo("dns-agent-echo")
	tpl.HostAliases = []workloads.HostAlias{{IP: hostAliasIP, Hostnames: []string{s.hostAlias()}}}
	wl := rt.Get(t, rt.WorkloadFixture(s.agentNS, tpl))
	conn := s.connect(s.agentNS, opts...)
	a := conn.Ingest(t, wl, cli.MountFalse())
	t.Cleanup(func() { a.Detach(t) })
	s.awaitResolver(viaAgent, s.agentNS)
}

// awaitResolver waits until the root daemon sends the lookup of a name in ns
// to via. It looks at the daemon's log only, not at the answers.
func (s *ClusterLookup) awaitResolver(via, ns string) {
	s.Require().Eventually(func() bool {
		name := freshLabel() + "." + ns
		lookupSucceeds(s.Ctx(), name)
		return daemonAsked(s.R(), via, name)
	}, resolverReadyTimeout, lookupPollInterval, "the root daemon did not send a lookup in %s to the %s", ns, via)
}

// requireUnknownNames requires a prompt "not found" for a qualified and for a
// single-label name that does not exist.
func (s *ClusterLookup) requireUnknownNames(via, ns string) {
	s.Run("qualified", func() {
		name := freshLabel() + "." + ns
		requireNotFound(s.Ctx(), s.T(), lookupHost(name), name)
		s.True(daemonAsked(s.R(), via, name), "the root daemon did not ask the %s for %s", via, name)
	})

	// A host resolver may try other sources after the root daemon has answered
	// "not found" for a single label, so the time is taken from the daemon's
	// log.
	s.Run("single-label", func() {
		label := freshLabel()
		if !s.sendToDaemon(label) {
			s.T().Skip("the host resolver does not send a single label to the root daemon")
		}
		queries := pollQueries(s.R(), label, lookupPollTimeout, allAnswered)
		for _, q := range queries {
			s.Require().Falsef(q.answered.IsZero(), "the root daemon did not answer the %s query for %s", q.qtype, label)
			s.Equalf("NXDOMAIN", q.result, "%s query for %s", q.qtype, label)
			s.Lessf(q.answered.Sub(q.asked), unknownNameLimit, "the %s query for %s took too long", q.qtype, label)
		}
		s.True(daemonAsked(s.R(), via, label), "the root daemon did not ask the %s for %s", via, label)
	})
}

// sendToDaemon looks label up until the root daemon's log shows a query for
// it, and reports whether it does. The outcome of a lookup is ignored.
func (s *ClusterLookup) sendToDaemon(label string) bool {
	// Go's resolver reads /etc/resolv.conf only, while getent uses the search
	// domains that are registered with the system resolver.
	lookups := []func(context.Context) error{
		lookupHost(label),
		func(ctx context.Context) error {
			_, err := getentHosts(ctx, label)
			return err
		},
	}
	seen := func(qs []dnsQuery) bool { return len(qs) > 0 }
	for _, lookup := range lookups {
		lctx, cancel := context.WithTimeout(s.Ctx(), unknownNameDeadline)
		_ = lookup(lctx)
		cancel()
		if seen(pollQueries(s.R(), label, lookupPollInterval, seen)) {
			return true
		}
	}
	return false
}
