package managers

import (
	"strconv"
	"strings"
)

// Default is the manager configuration used by suites with no special
// requirements: Baseline, with no overlay values. It sets no
// security.authentication.mode, so the release runs in the chart's default
// mode.
//
//nolint:gochecknoglobals // catalog entry
var Default = Spec{Key: "default"}

// InjectorDisabled returns a manager spec with the agent-injector webhook
// (agentInjector.enabled) turned off entirely: no workload in any managed
// namespace can be intercepted, since no agent can be injected.
func InjectorDisabled() Spec {
	disabled := false
	return Spec{
		Key:    "injector-disabled",
		Values: Values{AgentInjector: AgentInjector{Enabled: &disabled}},
	}
}

// InjectPolicy returns a manager spec overriding agentInjector.injectPolicy
// to p (one of the values.schema.yaml enum: "OnDemand" or "WhenEnabled").
// The Key is parameterized so specs for different policies hash (and hence
// helm-release) differently.
func InjectPolicy(p string) Spec {
	return Spec{
		Key:    "inject-policy/" + p,
		Values: Values{AgentInjector: AgentInjector{InjectPolicy: p}},
	}
}

// MutationAware returns a manager spec setting agentInjector.mutationAware to
// aware. When false, the injector builds its patch from the workload's pod
// template instead of from the admitted pod.
func MutationAware(aware bool) Spec {
	return Spec{
		Key:    "mutation-aware/" + strconv.FormatBool(aware),
		Values: Values{AgentInjector: AgentInjector{MutationAware: &aware}},
	}
}

// CertRegen returns a manager spec that forces the mutating webhook's
// certificate to be regenerated (agentInjector.certificate.regenerate=true)
// using accessMethod ("watch" or "mount") to read it
// (agentInjector.certificate.accessMethod).
func CertRegen(accessMethod string) Spec {
	return Spec{
		Key: "cert-regen/" + accessMethod,
		Values: Values{AgentInjector: AgentInjector{
			Certificate: Certificate{AccessMethod: accessMethod, Regenerate: true},
		}},
	}
}

// AgentImage returns a manager spec that injects traffic-agents from the
// given image (agent.image.registry, name and tag) instead of the build's
// own, always with pullPolicy IfNotPresent so that a released image is
// pulled even when the run's registry is local (pullPolicy Never).
func AgentImage(registry, name, tag string) Spec {
	return Spec{
		Key: "agent-image/" + registry + "/" + name + ":" + tag,
		Values: Values{Agent: AgentValues{Image: Image{
			Registry:   registry,
			Name:       name,
			Tag:        tag,
			PullPolicy: "IfNotPresent",
		}}},
	}
}

// AgentArrivalTimeout returns a manager spec that sets timeouts.agentArrival
// to d (a Go duration string such as "5s"). The Key is parameterized so
// specs with different timeouts hash differently.
func AgentArrivalTimeout(d string) Spec {
	return Spec{
		Key:    "agent-arrival-timeout/" + d,
		Values: Values{Timeouts: Timeouts{AgentArrival: d}},
	}
}

// StaticNamespaces returns a manager spec that manages exactly ns via a
// static namespaces list instead of the default namespaceSelector; Merge
// nulls NamespaceSelector when Namespaces is set (see values.go), so this
// spec fully replaces Baseline's selector rather than adding to it.
func StaticNamespaces(ns ...string) Spec {
	return Spec{
		Key:    "static-namespaces/" + strings.Join(ns, ","),
		Values: Values{Namespaces: ns},
	}
}

// MaxNamespaceWatchers returns a manager spec that switches the manager to
// cluster-wide informers once it manages more than n namespaces
// (maxNamespaceSpecificWatchers=n). The Key is parameterized so specs with
// different limits hash differently.
func MaxNamespaceWatchers(n int) Spec {
	return Spec{
		Key:    "max-namespace-watchers/" + strconv.Itoa(n),
		Values: Values{MaxNamespaceSpecificWatchers: &n},
	}
}

// ClusterWide returns a manager spec with no namespace restriction at all:
// the non-nil empty Namespaces list makes Merge null Baseline's
// namespaceSelector, and omitempty then keeps the empty list itself out of
// the values file, so neither key reaches the chart and the manager manages
// every namespace in the cluster except kube-system and kube-node-lease,
// which the chart's dynamic selector always rejects (_helpers.tpl's
// traffic-manager.namespaceSelector).
func ClusterWide() Spec {
	return Spec{
		Key:    "cluster-wide",
		Values: Values{Namespaces: []string{}},
	}
}

// NodeAgent returns a manager spec with node-hosted traffic-agent mode
// enabled (nodeAgent.enabled=true) and the sidecar's H2C probing turned off
// (agent.enableH2cProbing=false: a node-agent Job enters an existing pod's
// namespaces and has no sidecar of its own to probe, so the probe is
// disabled the same way the superseded suite disabled it for every
// sidecar-carrying workload it shared a manager with).
func NodeAgent() Spec {
	disableH2c := false
	return Spec{
		Key: "node-agent",
		Values: Values{
			NodeAgent: NodeAgentValues{Enabled: true},
			Agent:     AgentValues{EnableH2cProbing: &disableH2c},
		},
	}
}

// NodeAgentNoInjector returns a manager spec with the agent-injector webhook
// disabled entirely (agentInjector.enabled=false) and node-hosted
// traffic-agent mode enabled (nodeAgent.enabled=true): no sidecar can ever
// be injected, but node-agent attaches (intercept/ingest) still work.
func NodeAgentNoInjector() Spec {
	disabled := false
	return Spec{
		Key: "node-agent-no-injector",
		Values: Values{
			AgentInjector: AgentInjector{Enabled: &disabled},
			NodeAgent:     NodeAgentValues{Enabled: true},
		},
	}
}

// NodeAgentClientDefault returns a manager spec with node-hosted
// traffic-agent mode enabled cluster-wide AND served to connecting clients
// as their --node-agent default (client.nodeAgent.enabled=true): a flagless
// intercept/ingest/wiretap uses node-agent mode without --node-agent, while
// --node-agent=false still overrides it back to a sidecar. H2C probing is
// disabled for the same reason as NodeAgent().
func NodeAgentClientDefault() Spec {
	disableH2c := false
	return Spec{
		Key: "node-agent-client-default",
		Values: Values{
			NodeAgent: NodeAgentValues{Enabled: true},
			Client:    Client{NodeAgent: ClientNodeAgent{Enabled: true}},
			Agent:     AgentValues{EnableH2cProbing: &disableH2c},
		},
	}
}

// QuicNodePortPort is the fixed NodePort the QUIC tunnel Service is pinned
// to. It has to be a known, static value rather than a Kubernetes-assigned
// one: the quicTunnel.service.nodePort Helm value must be set before the
// Service exists.
const QuicNodePortPort = 30777

// QuicNodePort returns a manager spec with the QUIC tunnel enabled behind a
// NodePort Service pinned to QuicNodePortPort, and node-hosted
// traffic-agent mode enabled (a node-agent attach is also exercised over the
// transport). quicTunnel.externalHost/externalPort are left unset, so the
// traffic-manager self-discovers the advertised endpoint from the cluster's
// Node addresses and the Service's assigned port: the only
// externally-reachable-host strategy that doesn't require a live cluster
// lookup at spec-construction time. A suite that needs an explicit
// externalHost/externalPort instead -- e.g. to force a specific unreachable
// endpoint for a fallback scenario -- layers its own
// quicTunnel.externalHost/externalPort overlay with Merge on top of this
// spec's Values rather than going through a separate catalog entry.
func QuicNodePort() Spec {
	return Spec{
		Key: "quic-nodeport",
		Values: Values{
			NodeAgent: NodeAgentValues{Enabled: true},
			QuicTunnel: QuicTunnel{
				Enabled: true,
				Service: QuicTunnelService{Type: "NodePort", NodePort: QuicNodePortPort},
			},
		},
	}
}

// QuicRelay returns the same manager spec as QuicNodePort. The relay
// scenario installs no manager-side configuration beyond the regular
// NodePort QUIC release; it forces client traffic to relay through the
// manager entirely via the connecting client's own local
// cluster.agentPortForward=false setting (pkg/client/config.go's
// Cluster.AgentPortForward), which has no chart equivalent -- client.* only
// seeds the config a connecting client starts from, not this kind of
// per-session override. QuicRelay exists so a suite can name the manager
// spec the relay scenario depends on without reaching for QuicNodePort
// directly; reusing its Key (rather than minting a new one) also means
// Mutate-ing between the two scenarios costs no extra helm upgrade.
func QuicRelay() Spec {
	return QuicNodePort()
}

// QuicNodePortAuthEnforcing returns a manager spec combining QuicNodePort's
// QUIC tunnel with AuthEnforcing's security.authentication.mode=enforcing,
// so a suite can prove a QUIC tunnel is still accepted once every RPC call
// requires a verified identity.
func QuicNodePortAuthEnforcing() Spec {
	return Spec{
		Key:    "quic-nodeport-auth-enforcing",
		Values: Merge(QuicNodePort().Values, AuthEnforcing().Values),
	}
}

// AuthPermissive returns a manager spec that explicitly sets
// security.authentication.mode to "permissive": a caller without a
// verifiable token is still served. A suite that sends raw gRPC calls
// without a token (or that drives an agent port directly) declares it so
// the manager runs in the mode the suite needs, whatever the chart default
// is.
func AuthPermissive() Spec {
	return Spec{
		Key:    "auth-permissive",
		Values: Values{Security: Security{Authentication: Authentication{Mode: "permissive"}}},
	}
}

// NodeAgentAuthPermissive returns a manager spec combining NodeAgent's
// node-hosted traffic-agent mode with security.authentication.mode=
// permissive, for suites that talk to a node-agent's ports without a
// session credential.
func NodeAgentAuthPermissive() Spec {
	return Spec{
		Key:    "node-agent-auth-permissive",
		Values: Merge(NodeAgent().Values, AuthPermissive().Values),
	}
}

// QuicNodePortAuthPermissive returns a manager spec combining QuicNodePort's
// QUIC tunnel with security.authentication.mode=permissive, for suites that
// open a raw manager session without a token.
func QuicNodePortAuthPermissive() Spec {
	return Spec{
		Key:    "quic-nodeport-auth-permissive",
		Values: Merge(QuicNodePort().Values, AuthPermissive().Values),
	}
}

// AuthEnforcing returns a manager spec with
// security.authentication.mode=enforcing: only a caller whose identity is
// both authenticated and authorized may use the traffic-manager. A suite
// exercising the x509-disabled variant
// (Test_EnforcingRejectsCertOnlyClientWhenX509Disabled) layers
// Security{Authentication{X509: X509{Enabled: &falseVal}}} on top with
// Merge rather than going through a separate catalog entry.
func AuthEnforcing() Spec {
	return Spec{
		Key:    "auth-enforcing",
		Values: Values{Security: Security{Authentication: Authentication{Mode: "enforcing"}}},
	}
}

// NodeAgentAuthEnforcing returns a manager spec combining NodeAgent's
// node-hosted traffic-agent mode with security.authentication.mode=
// enforcing: a node-agent attach must authenticate to the manager the same
// way a sidecar traffic-agent does.
func NodeAgentAuthEnforcing() Spec {
	disableH2c := false
	return Spec{
		Key: "node-agent-auth-enforcing",
		Values: Values{
			NodeAgent: NodeAgentValues{Enabled: true},
			Agent:     AgentValues{EnableH2cProbing: &disableH2c},
			Security:  Security{Authentication: Authentication{Mode: "enforcing"}},
		},
	}
}

// UsageTo returns a manager spec with usage reporting enabled and pointed
// at addr (a host:port), dialed without TLS: the local usage collector
// (rt.NewUsageCollector) or any other plain-text gRPC usg-service listener
// (usage.enabled=true, usage.collectorAddress=addr, usage.insecure=true).
func UsageTo(addr string) Spec {
	return Spec{
		Key: "usage-to/" + addr,
		Values: Values{Usage: Usage{
			Enabled:          true,
			CollectorAddress: addr,
			Insecure:         true,
		}},
	}
}

// Compat returns a manager spec with compatibility.version set to version:
// for testing only, it emulates an older manager toward clients by returning
// Unimplemented for every client RPC introduced after that version (see
// checkCompat in cmd/traffic/cmd/manager/service.go), exercising the client's
// fallback paths against a manager that never shipped the newer RPC surface.
func Compat(version string) Spec {
	return Spec{
		Key:    "compat/" + version,
		Values: Values{Compatibility: Compatibility{Version: version}},
	}
}

// CompatAgents returns a manager spec with compatibility.agentVersion set to
// version. It makes the manager return Unimplemented for the RPCs that
// traffic-agents call and that are newer than version (see checkAgentCompat).
func CompatAgents(version string) Spec {
	return Spec{
		Key:    "compat-agents/" + version,
		Values: Values{Compatibility: Compatibility{AgentVersion: version}},
	}
}

// ClientConfig returns a manager spec identified by key, applying v as the
// full overlay: a generic constructor for cluster-served client.* config
// combinations (dns.includeSuffixes, routing.*, nodeAgent.enabled,
// logLevels.*) that don't warrant their own named catalog entry. key
// distinguishes the resulting release from every other spec (including
// other ClientConfig calls); callers building a client-config-only overlay
// typically pass Values{Client: Client{...}}, but v is not restricted to
// the Client field, so this doubles as the general "or equivalent
// parameterized spec" escape hatch for combinations the catalog doesn't
// name.
func ClientConfig(key string, v Values) Spec {
	return Spec{
		Key:    "client-config/" + key,
		Values: v,
	}
}
