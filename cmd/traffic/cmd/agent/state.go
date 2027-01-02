package agent

import (
	"context"
	"net/http"
	"sync/atomic"

	"github.com/blang/semver/v4"
	"github.com/puzpuzpuz/xsync/v4"
	"google.golang.org/grpc"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/rpc/v2/agent"
	rpc "github.com/telepresenceio/telepresence/rpc/v2/manager"
	"github.com/telepresenceio/telepresence/v2/cmd/traffic/cmd/agent/fwd"
	"github.com/telepresenceio/telepresence/v2/cmd/traffic/cmd/agent/sftpserver"
	"github.com/telepresenceio/telepresence/v2/cmd/traffic/cmd/agent/tls"
	"github.com/telepresenceio/telepresence/v2/pkg/agentconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/dnsproxy"
	"github.com/telepresenceio/telepresence/v2/pkg/log"
	"github.com/telepresenceio/telepresence/v2/pkg/restapi"
	"github.com/telepresenceio/telepresence/v2/pkg/tunnel"
	"github.com/telepresenceio/telepresence/v2/pkg/types"
)

// State reflects the current state of the agent.
type State interface {
	Config
	agent.AgentServer
	tunnel.ClientStreamProvider
	AddInterceptState(is InterceptState)
	AgentState() restapi.AgentState
	ContainerStates() map[string]ContainerState
	InterceptStates() []InterceptState
	HandleIntercepts(ctx context.Context, cepts []*rpc.InterceptInfo) []*rpc.ReviewInterceptRequest
	ManagerClient() rpc.ManagerClient
	ManagerVersion() semver.Version
	SessionInfo() *rpc.SessionInfo
	SetFileSharingPorts(ftp uint16, sftp uint16)
	SetSftpServer(srv *sftpserver.Server)
	SetManager(sessionInfo *rpc.SessionInfo, manager rpc.ManagerClient, version semver.Version)

	// ResetSessionAuthorizer replaces the session authorizer with an empty one for the current manager session.
	ResetSessionAuthorizer()

	// SetGRPCServer records the agent's gRPC server so that RefreshQuicAgentListener
	// can serve it over the QUIC listener as well as the plain TCP one.
	SetGRPCServer(svc *grpc.Server)

	// RefreshQuicAgentListener is called at the start of each manager session and
	// after every ReconnectAgent. It always fetches this agent's QUIC agent
	// certificate over the just-(re)established session (fetchCtx bounds that RPC),
	// which -- when the manager has QUIC enabled -- also carries the
	// session-credential material FileShareAuth uses to authenticate FTP and SFTP
	// connections, and the manager's current authentication mode. Only when
	// AGENT_QUIC_PORT is set does it go on to either start the QUIC listener -- the
	// first time this is called with a manager that has QUIC enabled -- or, if the
	// listener is already running, atomically swap in the freshly fetched TLS
	// material. processCtx bounds the listener's own lifetime, which spans manager
	// reconnects; it is not the same context as fetchCtx. See "Agent connections
	// over QUIC" in docs/reference/quic-transport-architecture.md and "Traffic-agent
	// ports" in docs/reference/authentication.md. It returns the error of a failed
	// RPC (other than codes.Unimplemented) so the caller can retry; every other
	// outcome returns nil.
	RefreshQuicAgentListener(processCtx, fetchCtx context.Context) error

	FtpPort() uint16
	SftpPort() uint16

	// FileShareAuth returns the holder StartServices passes to the FTP and SFTP
	// listeners so they can authenticate connections against the session credential
	// RefreshQuicAgentListener keeps populated.
	FileShareAuth() *fileShareAuth
	TLSManager() tls.Manager
	NewInterceptState(forwarder fwd.Interceptor, target agentconfig.InterceptTarget, container string) InterceptState
	NewContainerState(s State, cn *agentconfig.Container, mountPoint string, env map[string]string) ContainerState
	AddContainerState(containerName string, containerState ContainerState)
}

type ContainerState interface {
	State
	Container() *agentconfig.Container
	GlobalState() State
	HandleContainer(ctx context.Context, cepts []*rpc.InterceptInfo) []*rpc.ReviewInterceptRequest
	Name() string
	ReplaceContainer() bool
	MountPoint() string
	Mounts() types.MountPolicies
	Env() map[string]string
	AddPortHandler(g log.Group, pp types.PortAndProto, it agentconfig.InterceptTarget)
}

// An InterceptState implements what's needed to intercept one target port.
type InterceptState interface {
	State
	Target() agentconfig.InterceptTarget
	HandlePort(ctx context.Context, cepts []*rpc.InterceptInfo) []*rpc.ReviewInterceptRequest
	InterceptInfo(ctx context.Context, callerID, path string, containerPort uint16, headers http.Header) (*restapi.InterceptInfo, error)
}

// State of the Traffic Agent.
type state struct {
	Config
	ftpPort          uint16
	sftpPort         uint16
	sftpSrv          *sftpserver.Server
	dialWatchers     *xsync.Map[tunnel.SessionID, chan *rpc.DialRequest]
	awaitingForwards *xsync.Map[tunnel.SessionID, *xsync.Map[tunnel.ConnID, *awaitingForward]]
	tlsManager       tls.Manager

	// The sessionInfo and manager client are needed when forwarders establish their
	// tunnel to the traffic-manager.
	sessionInfo *rpc.SessionInfo
	manager     rpc.ManagerClient
	mgrVer      semver.Version

	// resolver is replaced for each connection to the traffic-manager.
	resolver atomic.Pointer[dnsproxy.Resolver]

	// grpcServer is the agent's gRPC server, recorded by SetGRPCServer once it is
	// created. RefreshQuicAgentListener serves it a second time, over the QUIC
	// listener, once a manager session confirms QUIC is enabled.
	grpcServer *grpc.Server

	// quicAgent guards the QUIC listener across manager reconnects: created once,
	// its TLS material refreshed (never replaced) on every subsequent successful
	// RefreshQuicAgentListener call.
	quicAgent *quicAgentState

	// fileShareAuth holds the session-credential material the FTP and SFTP listeners
	// authenticate connections against; populated by RefreshQuicAgentListener.
	fileShareAuth *fileShareAuth

	interceptStates []InterceptState
	containerStates map[string]ContainerState
	agent.UnimplementedAgentServer
}

func (s *state) ManagerClient() rpc.ManagerClient {
	return s.manager
}

func (s *state) ManagerVersion() semver.Version {
	return s.mgrVer
}

func (s *state) SetFileSharingPorts(ftp uint16, sftp uint16) {
	s.ftpPort = ftp
	s.sftpPort = sftp
}

func (s *state) SetSftpServer(srv *sftpserver.Server) {
	s.sftpSrv = srv
}

func (s *state) SessionInfo() *rpc.SessionInfo {
	return s.sessionInfo
}

func NewState(ctx context.Context, config Config) (State, error) {
	tlsManager, err := tls.NewManager(ctx, config.AgentConfig(), config.AppPodIP(), config.DialerFactory(), config.Annotations())
	if err != nil {
		return nil, err
	}
	s := &state{
		Config:           config,
		tlsManager:       tlsManager,
		containerStates:  make(map[string]ContainerState),
		dialWatchers:     xsync.NewMap[tunnel.SessionID, chan *rpc.DialRequest](),
		awaitingForwards: xsync.NewMap[tunnel.SessionID, *xsync.Map[tunnel.ConnID, *awaitingForward]](),
		quicAgent:        &quicAgentState{},
		fileShareAuth:    &fileShareAuth{},
	}
	s.resolver.Store(dnsproxy.NewResolver(""))
	return s, nil
}

func (s *state) AddInterceptState(is InterceptState) {
	s.interceptStates = append(s.interceptStates, is)
}

func (s *state) AddContainerState(containerName string, containerState ContainerState) {
	s.containerStates[containerName] = containerState
}

func (s *state) AgentState() restapi.AgentState {
	return s
}

func (s *state) ContainerStates() map[string]ContainerState {
	return s.containerStates
}

func (s *state) InterceptStates() []InterceptState {
	return s.interceptStates
}

func (s *state) TLSManager() tls.Manager {
	return s.tlsManager
}

func (s *state) HandleIntercepts(ctx context.Context, iis []*rpc.InterceptInfo) []*rpc.ReviewInterceptRequest {
	var rs []*rpc.ReviewInterceptRequest

	// Keep track of all InterceptInfos handled by interceptStates
	handled := make([]bool, len(iis))
	for _, ist := range s.interceptStates {
		ms := make([]*rpc.InterceptInfo, 0, len(iis))
		for i, ii := range iis {
			if !handled[i] {
				ic := ist.Target()
				if ic.MatchForSpec(ii.Spec) {
					clog.Debugf(ctx, "intercept id %s svc=%q, portId=%q matches target protocol=%s, agentPort=%d, containerPort=%d",
						ii.Id, ii.Spec.ServiceName, ii.Spec.PortIdentifier, ic.Protocol(), ic.AgentPort(), ic.ContainerPort())
					ms = append(ms, ii)
					handled[i] = true
				}
			}
		}
		rs = append(rs, ist.HandlePort(ctx, ms)...)
	}

	// Collect InterceptInfos weren't handled by interceptStates
	var unhandled []*rpc.InterceptInfo
	for i, ok := range handled {
		if !ok {
			unhandled = append(unhandled, iis[i])
		}
	}
	if len(unhandled) > 0 {
		// Let containerStates handle the rest.
		for _, cn := range s.containerStates {
			rs = append(rs, cn.HandleContainer(ctx, unhandled)...)
		}
	}
	return rs
}

func (s *state) InterceptInfo(ctx context.Context, callerID, path string, containerPort uint16, headers http.Header) (*restapi.InterceptInfo, error) {
	clog.Debugf(ctx, "State with %d interceptStates. InterceptInfo for callerID %q, path %q, port %d, headers %s", len(s.interceptStates), callerID, path, containerPort, headers)
	for _, is := range s.interceptStates {
		ic := is.Target()
		if (containerPort == 0 || containerPort == ic.ContainerPort()) && ic.Protocol() == types.ProtoTCP {
			return is.InterceptInfo(ctx, callerID, path, containerPort, headers)
		}
	}

	return &restapi.InterceptInfo{}, nil
}

func (s *state) SetManager(sessionInfo *rpc.SessionInfo, manager rpc.ManagerClient, version semver.Version) {
	// The cluster domain is cleared so that later calls don't send it back.
	s.resolver.Store(dnsproxy.NewResolver(sessionInfo.GetClusterDomain()))
	sessionInfo.ClusterDomain = nil
	s.manager = manager
	s.sessionInfo = sessionInfo
	s.mgrVer = version
	s.fileShareAuth.authorizer.Store(newSessionAuthorizer(manager, sessionInfo))
}

func (s *state) ResetSessionAuthorizer() {
	s.fileShareAuth.authorizer.Store(newSessionAuthorizer(s.manager, s.sessionInfo))
}

func (s *state) SetGRPCServer(svc *grpc.Server) {
	s.grpcServer = svc
}

func (s *state) FtpPort() uint16 {
	return s.ftpPort
}

func (s *state) SftpPort() uint16 {
	return s.sftpPort
}

func (s *state) FileShareAuth() *fileShareAuth {
	return s.fileShareAuth
}
