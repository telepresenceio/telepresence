package trafficmgr

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/user"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/blang/semver/v4"
	"github.com/cenkalti/backoff/v7"
	"github.com/google/uuid"
	"github.com/puzpuzpuz/xsync/v4"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	empty "google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	k8sTypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/yaml"

	"github.com/telepresenceio/clog"
	rpc "github.com/telepresenceio/telepresence/rpc/v2/connector"
	rootdRpc "github.com/telepresenceio/telepresence/rpc/v2/daemon"
	"github.com/telepresenceio/telepresence/rpc/v2/manager"
	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/client/cli/daemon"
	"github.com/telepresenceio/telepresence/v2/pkg/client/k8s"
	"github.com/telepresenceio/telepresence/v2/pkg/client/remotefs"
	"github.com/telepresenceio/telepresence/v2/pkg/client/rootd"
	"github.com/telepresenceio/telepresence/v2/pkg/client/sessioncred"
	"github.com/telepresenceio/telepresence/v2/pkg/client/userd"
	"github.com/telepresenceio/telepresence/v2/pkg/errcat"
	"github.com/telepresenceio/telepresence/v2/pkg/grpc/watcher"
	"github.com/telepresenceio/telepresence/v2/pkg/json"
	"github.com/telepresenceio/telepresence/v2/pkg/k8sapi"
	"github.com/telepresenceio/telepresence/v2/pkg/log"
	"github.com/telepresenceio/telepresence/v2/pkg/matcher"
	"github.com/telepresenceio/telepresence/v2/pkg/proc"
	"github.com/telepresenceio/telepresence/v2/pkg/restapi"
	"github.com/telepresenceio/telepresence/v2/pkg/subnet"
	"github.com/telepresenceio/telepresence/v2/pkg/tmconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/tunnel"
	"github.com/telepresenceio/telepresence/v2/pkg/types"
	"github.com/telepresenceio/telepresence/v2/pkg/workload"
)

type apiServer struct {
	restapi.Server
	cancel context.CancelFunc
}

type apiMatcher struct {
	requestMatcher matcher.Request
	metadata       map[string]string
}

type workloadInfoKey struct {
	kind manager.WorkloadInfo_Kind
	name string
}

type workloadInfo struct {
	uid              k8sTypes.UID
	state            workload.State
	agentState       manager.WorkloadInfo_AgentState
	interceptClients []string
	desiredReplicas  int32
	readyReplicas    int32
	services         []*manager.ServiceAssociation
}

type workloadWatch struct {
	ready chan struct{}
	// Closing ready publishes err to all waiting snapshot callers.
	err error
}

type session struct {
	targetsPublisher interceptTargetsPublisher

	*k8s.Cluster
	service            userd.Service
	subnetViaWorkloads []*rootdRpc.SubnetViaWorkload

	// closing is set when the session is being cancelled, before the root daemon
	// is told to disconnect, so the activity watcher does not treat the resulting
	// EOF as a lost connection and reconnect.
	closing atomic.Bool

	rootDaemonLock          sync.RWMutex
	rootDaemon              rootdRpc.DaemonClient
	rootDaemonConn          *grpc.ClientConn
	rootDaemonConfig        *rootdRpc.NetworkConfig
	rootCreds               *rootCredentials
	rootDaemonIsPodDaemon   bool
	rootDaemonGeneration    uint64
	rootDaemonReconnectLock sync.Mutex
	dialRootDaemon          func(context.Context, bool) (*grpc.ClientConn, error)
	rootDaemonRunning       func(context.Context) bool

	// local information
	installID string // telepresence's install ID
	clientID  string // "laptop-username@laptop-hostname"

	// manager client connection and metadata. A failed watcher and Remain can
	// both notice the same broken transport, so keep replacements serialized
	// and let later repairs observe that an earlier one already won.
	managerLock          sync.RWMutex
	managerReconnectLock sync.Mutex
	managerConn          *grpc.ClientConn
	managerGeneration    uint64

	// restoreFailed ensures that a final ReconnectClient failure ends the session once.
	restoreFailed sync.Once

	consecutiveRemainFailures int
	remainFailureGeneration   uint64

	// name reported by the manager
	managerName string

	// version reported by the manager
	managerVersion semver.Version

	// The identifier for this daemon
	daemonID *daemon.Identifier

	sessionInfo *manager.SessionInfo // sessionInfo returned by the traffic-manager

	// sessionCredential caches the session-scoped credential fetched from the
	// manager; see SessionCredential.
	sessionCredential sessioncred.Cache

	workloadsLock sync.Mutex

	// Map of manager.WorkloadInfo split into namespace, key of kind and name, and workloadInfo
	workloads map[string]map[workloadInfoKey]workloadInfo

	workloadWatchers map[string]*workloadWatch

	workloadSubscribers map[uuid.UUID]chan struct{}

	// currentIngests is tracks the ingests that are active in this session.
	currentIngests *xsync.Map[ingestKey, *ingest]

	ingestTracker *podAccessTracker

	// currentInterceptsLock ensures that all accesses to currentAgentPods, currentIntercepts, currentMatchers,
	// currentAPIServers, interceptWaiters, and ingressInfo are synchronized
	//
	currentInterceptsLock sync.Mutex

	// currentAgentPods is the latest agent-pod snapshot: built from AgentPodInfo in
	// combined mode, projected from AgentInfo in legacy fallback mode.
	currentAgentPods []agentPod

	// currentIntercepts is the latest snapshot returned by the intercept watcher. It
	// is keyeed by the intercept ID
	currentIntercepts map[string]*intercept

	// currentMatches hold the matchers used when using the APIServer.
	currentMatchers map[string]*apiMatcher

	// currentAPIServers contains the APIServer in use. Typically zero or only one, but since the
	// port is determined by the intercept, there might theoretically be serveral.
	currentAPIServers map[int]*apiServer

	// Map of desired awaited intercepts. Keyed by intercept name, because it
	// is filled in prior to the intercept being created. Entries are short lived. They
	// are deleted as soon as the intercept arrives and gets stored in currentIntercepts
	interceptWaiters map[string]*awaitIntercept

	// agentless holds the ids of established intercepts whose traffic-agent is gone, so the
	// loss and the later re-attach are each logged once. Only the session-events loop touches it.
	agentless map[string]struct{}

	isPodDaemon bool

	// Synthetic IPs are generated when the targetIP is a hostname, so that we can defer the
	// lookup of that host until the time when it is dialed.
	syntheticIPs map[netip.Addr]string

	// lastActivity is set when something happens to the session that counts as proof that the
	// client is in use. All gRPC calls involving a session will update this timestamp, and
	// the root daemon will also update this timestamp when a new TCP tunnel is created to
	// a traffic-agent. The root daemon will not update this timestamp when resolving DNS
	// calls because they often arrive sporadically due to activity that isn't related to
	// Telepresence at all.
	lastActivity int64

	// rootEndMetricsMu protects rootEndMetrics.
	rootEndMetricsMu sync.Mutex
	// rootEndMetrics is the last terminal Activity message received from the
	// root daemon. Captured here so the usage reporter can read it when the
	// session itself shuts down.
	rootEndMetrics *rootdRpc.Activity

	// podRelay accumulates the agent-pod projection and relays it to the root
	// daemon. Only driven when agentPodWatchNamespaces is non-empty.
	podRelay *podRelay

	// agentPodWatchNamespacesOnce and agentPodWatchNamespacesValue memoize
	// agentPodWatchNamespaces; the mapped namespace set is fixed after the
	// session is constructed.
	agentPodWatchNamespacesOnce  sync.Once
	agentPodWatchNamespacesValue []string

	// namespaceWatchOnce guards the choice between the manager's WatchNamespaces RPC and
	// the client-side Kubernetes namespace watcher: whichever is selected the first time
	// the client watches all namespaces is the one used for the rest of the session.
	namespaceWatchOnce sync.Once
}

// agentPodWatchNamespaces returns the namespaces in which this client watches agent pods:
// nil when cluster.agentPortForward is off, otherwise every mapped namespace. Whether a
// namespace yields a direct connection is decided per agent when it is dialed. The result
// goes to both the traffic-manager (SessionEventsRequest) and the root daemon (NetworkConfig).
func (s *session) agentPodWatchNamespaces() []string {
	s.agentPodWatchNamespacesOnce.Do(func() {
		if client.GetConfig(s).Cluster().AgentPortForward {
			s.agentPodWatchNamespacesValue = s.GetCurrentNamespaces(true)
		}
	})
	return s.agentPodWatchNamespacesValue
}

func (s *session) RevokeIntercept(ctx context.Context, interceptID string) error {
	if client.GetConfig(s).Cluster().UsesExternalManager() {
		return errcat.User.New("revoking an intercept requires cluster access to the traffic-manager's ConfigMap, " +
			"which this external connection does not have")
	}
	return tmconfig.AddCommand(s, k8s.GetManagerNamespace(ctx), tmconfig.AdminCommand{
		Name:      tmconfig.RemoveIntercept,
		Args:      []string{interceptID},
		Timestamp: time.Now().UnixNano(),
	})
}

func NewSession(
	service userd.Service,
	ctx context.Context,
	cr *rpc.ConnectRequest,
	config *k8s.Kubeconfig,
	wg *sync.WaitGroup,
) (session userd.Session, info *rpc.ConnectInfo, err error) {
	clog.Info(config, "-- Starting new session")

	clog.Infof(config, "Connecting to k8s context %s (%s) ...", config.KubeContext, config.Server)

	cluster, err := k8s.ConnectCluster(cr, config)
	if err != nil {
		clog.Errorf(config, "unable to track k8s cluster: %+v", err)
		return nil, nil, err
	}
	clog.Infof(cluster, "Connected to context %s, namespace %s (%s)", cluster.KubeContext, cluster.Namespace, cluster.Server)

	clog.Info(cluster, "Connecting to traffic manager...")
	installID, err := client.InstallID(cluster)
	if err != nil {
		return nil, nil, err
	}
	cfg := client.GetConfig(cluster)
	tos := cfg.Timeouts()
	managerCtx, managerCancel := tos.TimeoutContext(ctx, client.TimeoutTrafficManagerConnect)

	tmgr, err := connectMgr(managerCtx, service, cluster, installID, cr)
	managerCancel()
	if err != nil {
		clog.Errorf(config, "Unable to connect to session: %s", err)
		return nil, nil, err
	}
	if tmgr.compareFinalizedManagerVersion(2, 21, 0) < 0 {
		return nil, nil,
			fmt.Errorf("traffic manager version %s is too old. Minimum supported version is 2.21.0, please upgrade", tmgr.ManagerVersion())
	}
	configCtx, configCancel := tos.TimeoutContext(ctx, client.TimeoutTrafficManagerConnect)
	tmgr.updateClientConfig(configCtx, cr.MappedNamespaces)
	configCancel()

	rootInProc := service.RootSessionInProcess()
	oi, err := tmgr.getNetworkInfo(cr, !rootInProc)
	if err != nil {
		return nil, nil, err
	}
	if !rootInProc {
		// The root daemon neither reads files nor runs programs. It gets a final kubeconfig, and the user
		// runs the credential plugin. The root daemon gets the first credential here and asks for more using
		// the credential stream.
		if oi.KubeconfigData, tmgr.rootCreds, err = rootKubeconfig(tmgr.Context, config, tmgr.KubeContext); err != nil {
			return nil, nil, err
		}
		if tmgr.rootCreds != nil {
			if oi.ExecCredential, err = tmgr.rootCreds.credential(ctx); err != nil {
				return nil, nil, fmt.Errorf("unable to get the cluster credentials: %w", err)
			}
		}
	}

	tmgr.Context = tunnel.WithSyntheticIPResolver(tmgr.Context, tmgr)

	// The root daemon establishes its own manager connection, so give that phase
	// a fresh timeout instead of reusing the budget spent by the user daemon.
	rootCtx, rootCancel := tos.TimeoutContext(ctx, client.TimeoutTrafficManagerConnect)
	defer rootCancel()
	if err = tmgr.connectRootDaemon(rootCtx, oi, wg, cr.IsPodDaemon); err != nil {
		_ = tmgr.managerConnection().Close()
		return nil, nil, err
	}

	// Collect data on how long connection time took
	clog.Debug(tmgr, "Finished connecting to traffic manager")

	tmgr.AddNamespaceEventHandler(tmgr.updateDaemonNamespaces)
	ci, err := tmgr.status(rootCtx, true)
	return tmgr, ci, err
}

func (s *session) GetService() userd.Service {
	return s.service
}

// Run (1) starts up with ensuring that the manager is installed and running,
// but then for most of its life
//   - (2) calls manager.ArriveAsClient and then periodically calls manager.Remain
//   - run the intercepts (manager.WatchIntercepts) and then
//   - (3) listen on the appropriate local ports and forward them to the intercepted
//     Services, and
//   - (4) mount the appropriate remote volumes.
func (s *session) Run() {
	started := time.Now()
	g := log.NewGroup(s)
	defer func() {
		_ = s.WithRootClient(context.WithoutCancel(s), func(ctx context.Context, rd rootdRpc.DaemonClient) error {
			_, _ = rd.Disconnect(ctx, &empty.Empty{})
			return nil
		})
		s.closeRootDaemon()
		clog.Info(s, "-- session ended")
	}()
	s.startServices(g)
	err := g.Wait()
	elapsed := time.Since(started).Round(time.Millisecond)
	switch {
	case err != nil && !errors.Is(err, context.Canceled):
		clog.Errorf(s, "session ended after %s with error: %v context=%v cause=%v", elapsed, err, s.Err(), context.Cause(s))
	case s.Err() != nil || err != nil:
		clog.Infof(s, "session context ended after %s: context=%v cause=%v", elapsed, s.Err(), context.Cause(s))
	default:
		clog.Infof(s, "session services stopped cleanly after %s", elapsed)
	}
}

func (s *session) WithRootClient(ctx context.Context, f func(context.Context, rootdRpc.DaemonClient) error) error {
	rd, _ := s.getRootDaemon()
	if rd == nil {
		return status.Error(codes.FailedPrecondition, "root daemon is reconnecting")
	}
	return f(ctx, rd)
}

func (s *session) managerSnapshot() (*grpc.ClientConn, string, semver.Version, uint64) {
	s.managerLock.RLock()
	defer s.managerLock.RUnlock()
	return s.managerConn, s.managerName, s.managerVersion, s.managerGeneration
}

func (s *session) managerConnection() *grpc.ClientConn {
	s.managerLock.RLock()
	defer s.managerLock.RUnlock()
	return s.managerConn
}

func (s *session) currentManagerGeneration() uint64 {
	s.managerLock.RLock()
	defer s.managerLock.RUnlock()
	return s.managerGeneration
}

func (s *session) invalidateManagerConnection() *grpc.ClientConn {
	s.managerLock.Lock()
	defer s.managerLock.Unlock()
	s.managerGeneration++
	return s.managerConn
}

func (s *session) managerClient() (manager.ManagerClient, uint64) {
	s.managerLock.RLock()
	defer s.managerLock.RUnlock()
	return manager.NewManagerClient(s.managerConn), s.managerGeneration
}

func (s *session) ManagerClient() manager.ManagerClient {
	mClient, _ := s.managerClient()
	return mClient
}

func (s *session) ManagerName() string {
	s.managerLock.RLock()
	defer s.managerLock.RUnlock()
	return s.managerName
}

func (s *session) ManagerVersion() semver.Version {
	s.managerLock.RLock()
	defer s.managerLock.RUnlock()
	return s.managerVersion
}

func (s *session) MarkActivity() {
	atomic.StoreInt64(&s.lastActivity, time.Now().UnixNano())
}

// connectMgr returns a session for the given cluster that is connected to the traffic-manager.
func connectMgr(
	timeoutCtx context.Context,
	service userd.Service,
	cluster *k8s.Cluster,
	installID string,
	cr *rpc.ConnectRequest,
) (*session, error) {
	cfg := client.GetConfig(cluster)
	mgrNs := k8s.GetManagerNamespace(cluster)
	conn, managerName, managerVersion, err := cluster.ConnectToManager(timeoutCtx, mgrNs)
	if err != nil {
		return nil, err
	}
	if sdc := cfg.Grpc().SimulateDisconnect; sdc > 0 {
		time.AfterFunc(sdc, func() {
			clog.Info(cluster, "Simulated disconnect from manager")
			conn.Close()
		})
	}

	clientID := cr.ClientId
	if clientID == "" {
		userinfo, err := user.Current()
		if err != nil {
			return nil, fmt.Errorf("unable to obtain current user: %w", err)
		}
		host, err := os.Hostname()
		if err != nil {
			return nil, fmt.Errorf("unable to obtain hostname: %w", err)
		}

		clientID = fmt.Sprintf("%s@%s", userinfo.Username, host)
	}

	daemonID := daemon.NewIdentifier(cr.Name, cluster.KubeContext, cluster.Namespace, proc.RunningInContainer())
	si, err := LoadSessionInfoFromUserCache(cluster, daemonID)
	if err != nil {
		return nil, err
	}

	mClient := manager.NewManagerClient(conn)
	if si != nil {
		// Check if the session is still valid in the traffic-manager by calling Remain
		_, err = mClient.Remain(timeoutCtx, &manager.RemainRequest{Session: si})
		if err == nil {
			if timeoutCtx.Err() != nil {
				// Call timed out, so the traffic-manager isn't responding at all
				return nil, timeoutCtx.Err()
			}
			clog.Debugf(cluster, "traffic-manager port-forward established, client was already known to the traffic-manager as %q", clientID)
		} else {
			si = nil
		}
	}

	if si == nil {
		clog.Debugf(cluster, "traffic-manager port-forward established, making client known to the traffic-manager as %q", clientID)
		si, err = mClient.ArriveAsClient(timeoutCtx, &manager.ClientInfo{
			Name:                     clientID,
			Namespace:                cluster.Namespace,
			InstallId:                installID,
			Product:                  "telepresence",
			Version:                  client.Version(),
			SupportsCompactAgentInfo: true,
		})
		if err != nil {
			if st, ok := status.FromError(err); ok && st.Code() == codes.FailedPrecondition {
				return nil, errcat.User.New(st.Message())
			}
			return nil, err
		}
		if err = saveSessionInfoToUserCache(timeoutCtx, daemonID, si); err != nil {
			return nil, err
		}
	}

	sess := &session{
		Cluster:            cluster,
		service:            service,
		installID:          installID,
		daemonID:           daemonID,
		clientID:           clientID,
		managerConn:        conn,
		managerName:        managerName,
		managerVersion:     managerVersion,
		sessionInfo:        si,
		currentIngests:     xsync.NewMap[ingestKey, *ingest](),
		ingestTracker:      newPodAccessTracker(),
		workloads:          make(map[string]map[workloadInfoKey]workloadInfo),
		interceptWaiters:   make(map[string]*awaitIntercept),
		isPodDaemon:        cr.IsPodDaemon,
		subnetViaWorkloads: cr.SubnetViaWorkloads,
		podRelay:           newPodRelay(),
	}
	sess.Context = withSession(sess.Context, sess)
	return sess, nil
}

func (s *session) reconnectManager(failedGeneration uint64) error {
	return s.reconnectManagerWith(failedGeneration, func(ctx context.Context) (*grpc.ClientConn, string, semver.Version, error) {
		return s.ConnectToManager(ctx, k8s.GetManagerNamespace(s))
	})
}

func (s *session) reconnectManagerWith(
	failedGeneration uint64,
	connect func(context.Context) (*grpc.ClientConn, string, semver.Version, error),
) (returnedErr error) {
	s.managerReconnectLock.Lock()
	defer s.managerReconnectLock.Unlock()

	generation := s.currentManagerGeneration()
	if generation != failedGeneration {
		return nil
	}

	cfg := client.GetConfig(s)
	tos := cfg.Timeouts()
	tc, cancel := tos.TimeoutContext(s, client.TimeoutTrafficManagerConnect)
	defer cancel()

	conn, managerName, managerVersion, err := connect(tc)
	if err != nil {
		return err
	}
	defer func() {
		if returnedErr != nil {
			conn.Close()
		}
	}()

	// Agents is intentionally left empty: traffic-agents hold their own manager
	// sessions and re-arrive on their own within seconds of a manager restart;
	// intercepts are restored in full below.
	_, err = manager.NewManagerClient(conn).ReconnectClient(tc, &manager.ReconnectClientRequest{
		Session: s.sessionInfo,
		Client: &manager.ClientInfo{
			Name:                     s.clientID,
			Namespace:                s.Namespace,
			InstallId:                s.installID,
			Product:                  "telepresence",
			Version:                  client.Version(),
			SupportsCompactAgentInfo: true,
		},
		Intercepts: s.getCurrentInterceptInfos(),
	})
	if err != nil {
		if restoreFailureIsFinal(err) {
			s.endUnrestorableSession(err)
		}
		return fmt.Errorf("unable to reconnect client: %w", err)
	}

	s.managerLock.Lock()
	if s.managerGeneration != failedGeneration {
		s.managerLock.Unlock()
		_ = conn.Close()
		return nil
	}
	// The replaced connection is pinned to a manager pod that is gone or no
	// longer accepts this client; close it so its transport stops redialing.
	old := s.managerConn
	s.managerConn = conn
	s.managerName = managerName
	s.managerVersion = managerVersion
	s.managerGeneration++
	s.managerLock.Unlock()
	s.sessionCredential.Reset()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

// restoreFailureIsFinal reports whether a ReconnectClient error will not go away by waiting. The
// traffic-manager answers FailedPrecondition when it no longer manages the client's namespace.
// NotFound is final for the same reason. PermissionDenied can mean either a session bound to
// another identity or a grant that an administrator may add later, so it is not final.
func restoreFailureIsFinal(err error) bool {
	switch status.Code(err) {
	case codes.FailedPrecondition, codes.NotFound:
		return true
	}
	return false
}

// endUnrestorableSession disconnects the session, as a Disconnect request does, so that the
// root daemon tears down its routes, rules and DNS. It acts once per session.
func (s *session) endUnrestorableSession(cause error) {
	if s.closing.Load() || s.Err() != nil || s.service == nil {
		return
	}
	s.restoreFailed.Do(func() {
		clog.Errorf(s, "the traffic-manager cannot restore this session; disconnecting: %v", cause)
		go func() {
			_, _ = s.service.ConnectorServer().Disconnect(context.WithoutCancel(s), &empty.Empty{})
		}()
	})
}

const remainReconnectFailureThreshold = 3

func (s *session) remain() error {
	return s.remainWith(s.reconnectManager)
}

func (s *session) remainWith(reconnect func(uint64) error) error {
	ctx, cancel := client.GetConfig(s).Timeouts().TimeoutContext(s, client.TimeoutTrafficManagerAPI)
	defer cancel()
	var lastActivity *timestamppb.Timestamp
	ln := atomic.LoadInt64(&s.lastActivity)
	if ln != 0 {
		lastActivity = timestamppb.New(time.Unix(0, ln))
	}
	mClient, managerGeneration := s.managerClient()
	if s.remainFailureGeneration != managerGeneration {
		s.consecutiveRemainFailures = 0
		s.remainFailureGeneration = managerGeneration
	}
	_, err := mClient.Remain(ctx, &manager.RemainRequest{
		Session:      s.SessionInfo(),
		LastActivity: lastActivity,
	})
	if err == nil {
		s.consecutiveRemainFailures = 0
		return nil
	}

	checkedErr := client.CheckTimeout(ctx, err)
	clog.Errorf(ctx, "error calling Remain: %v", checkedErr)

	code := status.Code(err)
	if code == codes.Unknown && errors.Is(err, context.DeadlineExceeded) {
		code = codes.DeadlineExceeded
	}
	switch code {
	case codes.NotFound:
		s.consecutiveRemainFailures = 0
	case codes.DeadlineExceeded, codes.Unavailable:
		s.consecutiveRemainFailures++
		if s.consecutiveRemainFailures < remainReconnectFailureThreshold {
			return nil
		}
	default:
		s.consecutiveRemainFailures = 0
		return nil
	}

	clog.Warnf(ctx, "reconnecting after Remain failed: %v", checkedErr)
	if err = reconnect(managerGeneration); err != nil {
		// A reconnect can fail while the laptop is waking, the network is
		// returning, or the manager is still restarting. Keep the session and
		// its intercepts alive so the next Remain tick gets another chance.
		clog.Errorf(ctx, "unable to reconnect after Remain failed: %v", err)
		return nil
	}
	s.consecutiveRemainFailures = 0
	return nil
}

// updateDaemonNamespacesLocked will create a new DNS search path from the given namespaces and
// send it to the DNS-resolver in the daemon.
func (s *session) updateDaemonNamespaces() {
	const svcDomain = "svc"

	domains := s.GetCurrentNamespaces(false)
	if !slices.Contains(domains, svcDomain) {
		domains = append(domains, svcDomain)
	}
	clog.Debugf(s, "posting top-level domains %v to root daemon", domains)

	err := s.WithRootClient(s, func(ctx context.Context, rd rootdRpc.DaemonClient) (err error) {
		_, err = rd.SetDNSTopLevelDomains(ctx, &rootdRpc.Domains{Domains: domains})
		return err
	})
	if err != nil {
		clog.Errorf(s, "error posting domains %v to root daemon: %v", domains, err)
	}
	clog.Debug(s, "domains posted successfully")
}

func cloneNetworkConfig(nc *rootdRpc.NetworkConfig) *rootdRpc.NetworkConfig {
	if nc == nil {
		return nil
	}
	return proto.Clone(nc).(*rootdRpc.NetworkConfig)
}

func (s *session) getRootDaemon() (rootdRpc.DaemonClient, uint64) {
	s.rootDaemonLock.RLock()
	defer s.rootDaemonLock.RUnlock()
	return s.rootDaemon, s.rootDaemonGeneration
}

func (s *session) setRootDaemon(rd rootdRpc.DaemonClient, conn *grpc.ClientConn, nc *rootdRpc.NetworkConfig, isPodDaemon bool) uint64 {
	s.rootDaemonLock.Lock()
	oldConn := s.rootDaemonConn
	s.rootDaemon = rd
	s.rootDaemonConn = conn
	if nc != nil {
		s.rootDaemonConfig = cloneNetworkConfig(nc)
	}
	s.rootDaemonIsPodDaemon = isPodDaemon
	s.rootDaemonGeneration++
	generation := s.rootDaemonGeneration
	s.rootDaemonLock.Unlock()

	if oldConn != nil && oldConn != conn {
		go oldConn.Close()
	}
	return generation
}

func (s *session) clearRootDaemonIfGeneration(generation uint64) bool {
	s.rootDaemonLock.Lock()
	if s.rootDaemonGeneration != generation {
		s.rootDaemonLock.Unlock()
		return false
	}
	oldConn := s.rootDaemonConn
	s.rootDaemon = nil
	s.rootDaemonConn = nil
	s.rootDaemonGeneration++
	s.rootDaemonLock.Unlock()

	if oldConn != nil {
		go oldConn.Close()
	}
	return true
}

func (s *session) closeRootDaemon() {
	s.rootDaemonLock.Lock()
	oldConn := s.rootDaemonConn
	s.rootDaemon = nil
	s.rootDaemonConn = nil
	s.rootDaemonConfig = nil
	s.rootDaemonGeneration++
	s.rootDaemonLock.Unlock()

	if oldConn != nil {
		oldConn.Close()
	}
}

func (s *session) rootDaemonReconnectConfig() (*rootdRpc.NetworkConfig, bool) {
	s.rootDaemonLock.RLock()
	nc := cloneNetworkConfig(s.rootDaemonConfig)
	isPodDaemon := s.rootDaemonIsPodDaemon
	s.rootDaemonLock.RUnlock()
	if nc == nil {
		return nil, isPodDaemon
	}

	nc.Namespace = s.Namespace
	nc.ManagerNamespace = k8s.GetManagerNamespace(s)
	nc.MappedNamespaces = s.GetCurrentNamespaces(true)
	nc.Session = s.sessionInfo
	nc.SubnetViaWorkloads = s.subnetViaWorkloads
	if jsonCfg, err := s.rootClientConfig(!s.GetService().RootSessionInProcess()); err == nil {
		nc.ClientConfig = jsonCfg
	}
	nc.AgentPodNamespaces = s.agentPodWatchNamespaces()
	return nc, isPodDaemon
}

func (s *session) startServices(g log.Group) {
	g.Go("remain", s.remainLoop)
	g.Go("session-events", s.sessionEventsHandler)
	if len(s.agentPodWatchNamespaces()) > 0 {
		g.Go("agent-pods-relay", func(ctx context.Context) error { return s.podRelay.run(ctx, s) })
	}
}

func runWithRetry(ctx context.Context, f func(context.Context) error) error {
	if ctx.Err() != nil {
		return nil
	}
	b := backoff.NewExponentialBackOff()
	b.InitialInterval = 100 * time.Millisecond
	b.RandomizationFactor = 0
	b.Multiplier = 2
	b.MaxInterval = 3 * time.Second
	_, _ = backoff.Retry(ctx, func() (struct{}, error) {
		err := f(ctx)
		if err != nil {
			clog.Error(ctx, err)
		}
		return struct{}{}, err
	}, backoff.WithBackOff(b), backoff.WithMaxElapsedTime(0))
	return nil
}

func (s *session) SessionInfo() *manager.SessionInfo {
	return s.sessionInfo
}

// getInfosForWorkloads returns a list of workloads found in the given namespace that fulfils the given filter criteria.
func (s *session) getInfosForWorkloads(
	namespaces []string,
	iMap map[string][]*manager.InterceptInfo,
	gMap map[string][]*rpc.IngestInfo,
	sMap map[string]string,
	filter rpc.ListRequest_Filter,
) []*rpc.WorkloadInfo {
	wiMap := make(map[string]*rpc.WorkloadInfo)
	s.eachWorkload(namespaces, func(wlKind manager.WorkloadInfo_Kind, name, namespace string, info workloadInfo) {
		kind := wlKind.String()
		wlInfo := &rpc.WorkloadInfo{
			Name:                 name,
			Namespace:            namespace,
			WorkloadResourceType: kind,
			Uid:                  string(info.uid),
			DesiredReplicas:      info.desiredReplicas,
			ReadyReplicas:        info.readyReplicas,
			Services:             cloneServiceAssociations(info.services),
		}
		if info.state != workload.StateAvailable {
			wlInfo.NotInterceptableReason = info.state.String()
		}

		var ok bool
		filterMatch := rpc.ListRequest_EVERYTHING

		filterMatch &= ^(rpc.ListRequest_REPLACEMENTS | rpc.ListRequest_INTERCEPTS | rpc.ListRequest_WIRETAPS)
		iis, ok := iMap[name]
		if ok {
			for _, ii := range iis {
				include := false
				switch {
				case ii.Spec.Replace:
					filterMatch |= rpc.ListRequest_REPLACEMENTS
					include = filter&rpc.ListRequest_REPLACEMENTS != 0
				case ii.Spec.Wiretap:
					filterMatch |= rpc.ListRequest_WIRETAPS
					include = filter&rpc.ListRequest_WIRETAPS != 0
				default:
					filterMatch |= rpc.ListRequest_INTERCEPTS
					include = filter&rpc.ListRequest_INTERCEPTS != 0
				}
				if include || filter == 0 {
					wlInfo.InterceptInfo = append(wlInfo.InterceptInfo, ii)
				}
			}
		}
		if wlInfo.IngestInfo, ok = gMap[name]; !ok {
			filterMatch &= ^rpc.ListRequest_INGESTS
		}
		if wlInfo.AgentVersion, ok = sMap[name]; !ok {
			filterMatch &= ^rpc.ListRequest_INSTALLED_AGENTS
		}
		clog.Debugf(s, "filter %d, filterMatch %d", filter, filterMatch)
		if filter != 0 && filter&filterMatch == 0 {
			return
		}
		wiMap[fmt.Sprintf("%s:%s.%s", kind, name, namespace)] = wlInfo
	})
	wiz := make([]*rpc.WorkloadInfo, len(wiMap))
	i := 0
	for _, wi := range wiMap {
		wiz[i] = wi
		i++
	}
	sort.Slice(wiz, func(i, j int) bool { return wiz[i].Name < wiz[j].Name })
	return wiz
}

func cloneServiceAssociations(services []*manager.ServiceAssociation) []*manager.ServiceAssociation {
	if len(services) == 0 {
		return nil
	}

	cloned := make([]*manager.ServiceAssociation, 0, len(services))
	for _, service := range services {
		if service != nil {
			cloned = append(cloned, proto.Clone(service).(*manager.ServiceAssociation))
		}
	}
	return cloned
}

// subscribeWorkloadsChange returns a channel that is signaled every time the
// workloads map is updated, and a function that cancels the subscription. The
// channel is buffered, so a signal arriving when the subscriber isn't actively
// receiving is never lost; consecutive signals are coalesced into one.
func (s *session) subscribeWorkloadsChange() (<-chan struct{}, func()) {
	id := uuid.New()
	ch := make(chan struct{}, 1)
	s.workloadsLock.Lock()
	if s.workloadSubscribers == nil {
		s.workloadSubscribers = make(map[uuid.UUID]chan struct{})
	}
	s.workloadSubscribers[id] = ch
	s.workloadsLock.Unlock()
	return ch, func() {
		s.workloadsLock.Lock()
		delete(s.workloadSubscribers, id)
		s.workloadsLock.Unlock()
	}
}

// waitForWorkloadUpdate waits until the workload info for the named workload in
// the given namespace satisfies the given predicate. It returns false if the
// context is done before that happens.
func (s *session) waitForWorkloadUpdate(ctx context.Context, namespace, name string, predicate func(workloadInfo) bool) bool {
	ch, unsubscribe := s.subscribeWorkloadsChange()
	defer unsubscribe()
	check := func() bool {
		s.workloadsLock.Lock()
		defer s.workloadsLock.Unlock()
		for key, info := range s.workloads[namespace] {
			if key.name == name && predicate(info) {
				return true
			}
		}
		return false
	}
	for !check() {
		select {
		case <-ctx.Done():
			return false
		case <-ch:
		}
	}
	return true
}

func (s *session) WatchWorkloads(wr *rpc.WatchWorkloadsRequest, stream userd.WatchWorkloadsStream) error {
	ctx := stream.Context()
	ch, unsubscribe := s.subscribeWorkloadsChange()
	defer unsubscribe()

	send := func() error {
		ws, err := s.WorkloadInfoSnapshot(ctx, wr.Namespaces, rpc.ListRequest_UNSPECIFIED)
		if err != nil {
			return err
		}
		return stream.Send(ws)
	}

	// Send initial snapshot
	if err := send(); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-s.Done():
			return nil
		case <-ch:
			if err := send(); err != nil {
				return err
			}
		}
	}
}

func (s *session) ensureWatchers(ctx context.Context, namespaces []string) error {
	watches := make([]*workloadWatch, 0, len(namespaces))
	s.workloadsLock.Lock()
	for _, ns := range namespaces {
		if _, ok := s.workloads[ns]; ok {
			continue
		}
		watch := s.workloadWatchers[ns]
		if watch == nil {
			watch = &workloadWatch{ready: make(chan struct{})}
			if s.workloadWatchers == nil {
				s.workloadWatchers = make(map[string]*workloadWatch)
			}
			s.workloadWatchers[ns] = watch
			go s.runWorkloadsWatcher(ns, watch)
			clog.Debugf(s, "watcher for namespace %s started", ns)
		}
		watches = append(watches, watch)
	}
	s.workloadsLock.Unlock()
	ctxDone := ctx.Done()
	for _, watch := range watches {
		select {
		case <-ctxDone:
			return status.FromContextError(ctx.Err()).Err()
		case <-s.Done():
			return status.FromContextError(s.Err()).Err()
		case <-watch.ready:
			if watch.err != nil {
				return watch.err
			}
		}
	}
	return nil
}

func (s *session) runWorkloadsWatcher(namespace string, watch *workloadWatch) {
	initialized := false
	complete := func(err error) {
		if !initialized {
			watch.err = err
			close(watch.ready)
			initialized = true
		}
	}
	err := s.workloadsWatcher(namespace, func() { complete(nil) })
	if err == nil && s.Err() != nil {
		err = status.FromContextError(s.Err()).Err()
	}
	s.workloadsLock.Lock()
	delete(s.workloadWatchers, namespace)
	complete(err)
	s.workloadsLock.Unlock()
	if err != nil && s.Err() == nil {
		clog.Errorf(s, "error ensuring watcher for namespace %s: %v", namespace, err)
	}
}

func (s *session) WorkloadInfoSnapshot(
	ctx context.Context,
	namespaces []string,
	filter rpc.ListRequest_Filter,
) (*rpc.WorkloadInfoSnapshot, error) {
	var nss []string
	var sMap map[string]string
	nss = make([]string, 0, len(namespaces))
	for _, ns := range namespaces {
		ns = s.ActualNamespace(ns)
		if ns != "" {
			nss = append(nss, ns)
		}
	}
	if len(nss) == 0 {
		// none of the namespaces are currently mapped
		clog.Debug(s, "No namespaces are mapped")
		return &rpc.WorkloadInfoSnapshot{}, nil
	}
	if filter == rpc.ListRequest_INTERCEPTS {
		return s.interceptInfoSnapshot(nss), nil
	}

	is := s.getCurrentIntercepts()
	if len(nss) == 1 && nss[0] == s.Namespace {
		cas := s.getCurrentAgentPods()
		sMap = make(map[string]string, len(cas))
		for _, a := range cas {
			if a.namespace == s.Namespace {
				sMap[a.workload] = a.version
			}
		}
	}
	if err := s.ensureWatchers(ctx, nss); err != nil {
		return nil, err
	}
	iMap := make(map[string][]*manager.InterceptInfo, len(is))
nextIs:
	for _, i := range is {
		for _, ns := range nss {
			if i.Spec.Namespace == ns {
				iMap[i.Spec.Agent] = append(iMap[i.Spec.Agent], i.InterceptInfo)
				continue nextIs
			}
		}
	}
	gMap := make(map[string][]*rpc.IngestInfo, s.currentIngests.Size())
	s.currentIngests.Range(func(key ingestKey, ig *ingest) bool {
		gMap[key.workload] = append(gMap[key.workload], ig.response())
		return true
	})

	workloadInfos := s.getInfosForWorkloads(nss, iMap, gMap, sMap, filter)
	return &rpc.WorkloadInfoSnapshot{Workloads: workloadInfos}, nil
}

// interceptInfoSnapshot returns the current normal intercepts without waiting
// for the workload watchers. The watcher snapshot is useful when listing all
// workloads, but an intercept-only list can get the workload identity from the
// intercept spec itself.
func (s *session) interceptInfoSnapshot(namespaces []string) *rpc.WorkloadInfoSnapshot {
	namespaceSet := make(map[string]struct{}, len(namespaces))
	for _, namespace := range namespaces {
		namespaceSet[namespace] = struct{}{}
	}

	type key struct {
		kind      string
		name      string
		namespace string
	}
	type agentKey struct {
		name      string
		namespace string
	}

	cachedWorkloads := make(map[key]workloadInfo)
	s.eachWorkload(namespaces, func(kind manager.WorkloadInfo_Kind, name, namespace string, info workloadInfo) {
		cachedWorkloads[key{kind: kind.String(), name: name, namespace: namespace}] = info
	})
	agentVersions := make(map[agentKey]string)
	for _, agent := range s.getCurrentAgentPods() {
		if _, ok := namespaceSet[agent.namespace]; ok {
			agentVersions[agentKey{name: agent.workload, namespace: agent.namespace}] = agent.version
		}
	}

	workloadInfos := make(map[key]*rpc.WorkloadInfo)
	for _, intercept := range s.getCurrentIntercepts() {
		if intercept == nil || intercept.InterceptInfo == nil {
			continue
		}
		spec := intercept.Spec
		if spec == nil || spec.NoDefaultPort || spec.Wiretap {
			continue
		}
		if _, ok := namespaceSet[spec.Namespace]; !ok {
			continue
		}

		kind := normalizedWorkloadResourceType(spec.WorkloadKind)
		k := key{
			kind:      kind,
			name:      spec.Agent,
			namespace: spec.Namespace,
		}
		workloadInfo, ok := workloadInfos[k]
		if !ok {
			workloadInfo = &rpc.WorkloadInfo{
				Name:                 spec.Agent,
				Namespace:            spec.Namespace,
				WorkloadResourceType: kind,
				AgentVersion:         agentVersions[agentKey{name: spec.Agent, namespace: spec.Namespace}],
			}
			if cached, ok := cachedWorkloads[k]; ok {
				workloadInfo.Uid = string(cached.uid)
				workloadInfo.DesiredReplicas = cached.desiredReplicas
				workloadInfo.ReadyReplicas = cached.readyReplicas
				workloadInfo.Services = cloneServiceAssociations(cached.services)
				if cached.state != workload.StateAvailable {
					workloadInfo.NotInterceptableReason = cached.state.String()
				}
			}
			workloadInfos[k] = workloadInfo
		}
		workloadInfo.InterceptInfo = append(workloadInfo.InterceptInfo, intercept.InterceptInfo)
	}

	snapshot := &rpc.WorkloadInfoSnapshot{
		Workloads: make([]*rpc.WorkloadInfo, 0, len(workloadInfos)),
	}
	for _, workloadInfo := range workloadInfos {
		snapshot.Workloads = append(snapshot.Workloads, workloadInfo)
	}
	sort.Slice(snapshot.Workloads, func(i, j int) bool {
		left, right := snapshot.Workloads[i], snapshot.Workloads[j]
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		if left.Namespace != right.Namespace {
			return left.Namespace < right.Namespace
		}
		return left.WorkloadResourceType < right.WorkloadResourceType
	})
	return snapshot
}

func normalizedWorkloadResourceType(kind string) string {
	if value, ok := manager.WorkloadInfo_Kind_value[strings.ToUpper(kind)]; ok {
		return manager.WorkloadInfo_Kind(value).String()
	}
	return kind
}

func (s *session) remainLoop(_ context.Context) error {
	ticker := time.NewTicker(client.GetConfig(s).Grpc().PingInterval)
	defer func() {
		ticker.Stop()
		c, cancel := context.WithTimeout(context.WithoutCancel(s), 3*time.Second)
		defer cancel()
		if _, err := s.ManagerClient().Depart(c, s.SessionInfo()); err != nil {
			clog.Errorf(c, "failed to depart from manager: %v", err)
		} else {
			// Depart succeeded, so the traffic-manager has dropped the session. We should too
			if err = deleteSessionInfoFromUserCache(c, s.daemonID); err != nil {
				clog.Errorf(c, "failed to delete session from user cache: %v", err)
			}
		}
		// Call Close() in separate go-routine because it might block.
		if managerConn := s.invalidateManagerConnection(); managerConn != nil {
			go managerConn.Close()
		}
	}()

	for {
		select {
		case <-s.Done():
			return nil
		case <-ticker.C:
			if err := s.remain(); err != nil {
				return err
			}
		}
	}
}

// CheckStatus checks that the given ConnectRequest is aligned with the current status of the session.
// If the request is not aligned, it returns a ConnectInfo with the error code set to MUST_RESTART.
// If the request is aligned, it returns nil.
func (s *session) CheckStatus(cr *rpc.ConnectRequest) error {
	config, err := k8s.DaemonKubeconfig(s, cr)
	if err != nil {
		// Treat an incomplete request as OK. It stems from an implicit
		// connect that doesn't define a kubeconfig at all.
		config = s.Kubeconfig
	}
	if len(cr.MappedNamespaces) == 1 && cr.MappedNamespaces[0] == "all" {
		cr.MappedNamespaces = nil
	}
	// If namespaces are specified in the request, then we must ensure that they are the same as the current ones
	// because the request takes precedence over namespaces configured in the client configuration or by the traffic-manager.
	if len(cr.MappedNamespaces) == 0 || slices.Equal(cr.MappedNamespaces, s.MappedNamespaces) {
		envEQ := true
		for k, v := range cr.Environment {
			if k[0] == '-' {
				if _, ok := os.LookupEnv(k[1:]); ok {
					envEQ = false
					break
				}
			} else {
				if ov, ok := os.LookupEnv(k); !ok || ov != v {
					envEQ = false
					break
				}
			}
		}
		if envEQ && s.ContextServiceAndFlagsEqual(config) && s.subnetViaWorkloadsEqual(cr.SubnetViaWorkloads) {
			return nil
		}
	}
	return errcat.User.New("Cluster configuration changed, please quit telepresence and reconnect")
}

func (s *session) subnetViaWorkloadsEqual(workloads []*rootdRpc.SubnetViaWorkload) bool {
	return slices.EqualFunc(s.subnetViaWorkloads, workloads, func(a, b *rootdRpc.SubnetViaWorkload) bool {
		return proto.Equal(a, b)
	})
}

// UpdateStatus checks if the given ConnectRequest matches the current status of the session. If it does, then the status of the session is updated
// to match the current client configuration and the traffic-manager.
// If the request is not aligned with the current status of the session, it returns a ConnectInfo with the error code set to MUST_RESTART.
// If the request is aligned, it returns the current status.
func (s *session) UpdateStatus(ctx context.Context, cr *rpc.ConnectRequest) (*rpc.ConnectInfo, error) {
	err := s.CheckStatus(cr)
	if err != nil {
		return nil, err
	}
	s.updateClientConfig(ctx, cr.MappedNamespaces)
	return s.Status(ctx)
}

func (s *session) Status(ctx context.Context) (*rpc.ConnectInfo, error) {
	return s.status(ctx, false)
}

// managerSupportsWatchNamespaces reports whether the connected traffic-manager implements
// the WatchNamespaces RPC, so the client can consume it instead of watching namespaces
// itself.
func (s *session) managerSupportsWatchNamespaces() bool {
	return s.compareFinalizedManagerVersion(2, 32, 0) >= 0
}

// managerSupportsStreamLogs reports whether the connected traffic-manager implements the
// StreamLogs RPC, so gather-logs can consume it instead of reading pod logs directly through
// the Kubernetes API.
func (s *session) managerSupportsStreamLogs() bool {
	return s.compareFinalizedManagerVersion(2, 32, 0) >= 0
}

func (s *session) updateClientConfig(ctx context.Context, namespaces []string) {
	var tmCfg client.Config
	cliCfg, err := s.ManagerClient().GetClientConfig(ctx, &empty.Empty{})
	if err != nil {
		if status.Code(err) != codes.Unimplemented {
			clog.Warnf(s, "Failed to get remote config from traffic manager: %v", err)
		}
	} else {
		tmCfg, err = client.ParseConfigYAML(ctx, "client configuration from cluster", cliCfg.ConfigYaml)
		if err != nil {
			clog.Warn(s, err.Error())
		}
	}

	// Merge traffic-manager's reported config, but get priority to the local config.
	cfg := client.GetConfig(s)
	if tmCfg != nil {
		tmMappedNamespaces := tmCfg.Cluster().MappedNamespaces
		clientMappedNamespaces := cfg.Cluster().MappedNamespaces
		cfg = tmCfg.Merge(cfg)

		// We do not want to override the local config with the traffic-manager's config even if the local config is empty.
		cfg.Cluster().MappedNamespaces = clientMappedNamespaces
		namespaces = effectiveMappedNamespaces(namespaces, clientMappedNamespaces, tmMappedNamespaces)
		s.SetManagerReviewsAccess(s.managerSupportsWatchNamespaces())
		changed := s.SetMappedNamespaces(namespaces)
		switch {
		case len(namespaces) == 0:
			// A fresh session's mapped set is already empty, so watching
			// everything is not a "change" -- selection can't depend on that.
			s.namespaceWatchOnce.Do(func() {
				external := client.GetConfig(s).Cluster().UsesExternalManager()
				switch {
				case s.managerSupportsWatchNamespaces():
					clog.Infof(s, "Will watch all namespaces using the traffic-manager's WatchNamespaces RPC")
					s.StartNamespacesFromManager(s.ManagerClient, s.sessionInfo)
				case external:
					// No Kubernetes API access, and this manager predates
					// WatchNamespaces: no watcher option remains.
					clog.Warnf(s, "Unable to watch all namespaces: the traffic-manager does not support the WatchNamespaces RPC")
				case k8sapi.CanWatchNamespaces(s):
					clog.Infof(s, "Will watch all namespaces")
					s.StartNamespaceWatcher()
				default:
					clog.Warnf(s, "Unable to watch all namespaces")
				}
			})
		case changed:
			clog.Infof(s, "Will use mapped namespaces %s", namespaces)
		}
		rt := cfg.Routing()
		rt.NeverProxy = subnet.Unique(append(rt.NeverProxy, tmCfg.Routing().NeverProxy...))
		client.ReplaceConfig(s, cfg)
	}
	if clog.Enabled(s, slog.LevelDebug) {
		clog.Debug(s, "Client configuration")
		buf, _ := json.Marshal(cfg)
		buf, _ = yaml.JSONToYAML(buf)
		sc := bufio.NewScanner(bytes.NewReader(buf))
		for sc.Scan() {
			clog.Debug(s, sc.Text())
		}
	}
}

// managerInstallID returns the install ID of the connected traffic-manager. The manager
// reports it in the SessionInfo when the client arrives, so no Kubernetes API call is
// needed. Querying the API here would run on every status request, and with an external
// manager address the API server may not be reachable at all, in which case each call
// blocks until the connect timeout.
func (s *session) managerInstallID() string {
	if id := s.sessionInfo.GetManagerInstallId(); id != "" {
		return id
	}
	if client.GetConfig(s).Cluster().UsesExternalManager() {
		return k8sapi.ZeroNamespaceID
	}
	// Managers that don't report the install ID.
	return s.GetManagerInstallId()
}

func (s *session) status(ctx context.Context, initial bool) (*rpc.ConnectInfo, error) {
	cfg := s.Kubeconfig
	_, managerName, managerVersion, _ := s.managerSnapshot()
	ret := &rpc.ConnectInfo{
		Initial:          initial,
		ClusterContext:   cfg.KubeContext,
		ClusterServer:    cfg.Server,
		ManagerInstallId: s.managerInstallID(),
		SessionInfo:      s.SessionInfo(),
		ConnectionName:   s.daemonID.Name,
		KubeFlags:        s.OriginalFlagMap,
		Namespace:        s.Namespace,
		Ingests:          s.getCurrentIngests(),
		Intercepts:       &manager.InterceptInfoSnapshot{Intercepts: s.getCurrentInterceptInfos()},
		ManagerVersion: &manager.VersionInfo2{
			Name:    managerName,
			Version: "v" + managerVersion.String(),
		},
		ManagerNamespace:   k8s.GetManagerNamespace(s),
		SubnetViaWorkloads: s.subnetViaWorkloads,
		Version:            client.VersionInfo(s),
	}
	if len(s.MappedNamespaces) > 0 || len(client.GetConfig(s).Cluster().MappedNamespaces) > 0 {
		ret.MappedNamespaces = s.GetCurrentNamespaces(true)
	}
	err := s.WithRootClient(ctx, func(ctx context.Context, rd rootdRpc.DaemonClient) (err error) {
		ret.DaemonStatus, err = rd.Status(s, &empty.Empty{})
		return err
	})
	if err != nil {
		return nil, err
	}
	return ret, nil
}

// Uninstall one or all traffic-agents from the cluster if the client has sufficient credentials to do so.
//
// Uninstalling all or specific agents require that the client can get and update the agents ConfigMap.
func (s *session) Uninstall(ctx context.Context, ur *rpc.UninstallRequest) error {
	_, err := s.ManagerClient().UninstallAgents(ctx, &manager.UninstallAgentsRequest{
		SessionInfo: s.sessionInfo,
		Agents:      ur.Agents,
	})
	return err
}

// rootClientConfig returns the client configuration as JSON. When forRootd is true, a cluster.managerServerCA
// setting is replaced by the PEM text it refers to, because the root daemon reads no files.
func (s *session) rootClientConfig(forRootd bool) ([]byte, error) {
	cfg := client.GetConfig(s)
	if forRootd && cfg.Cluster().ManagerServerCA != "" {
		ca, err := k8s.ManagerServerCAPEM(cfg.Cluster().ManagerServerCA)
		if err != nil {
			return nil, err
		}
		// The configuration is shared, so change a copy.
		cfg = cfg.Merge(client.GetDefaultConfig())
		cfg.Cluster().ManagerServerCA = ca
	}
	return json.Marshal(cfg)
}

// getNetworkInfo returns the NetworkConfig for the root daemon. A root daemon that is a separate process (rootd)
// gets only the kubectl flags on its allow-list and a client configuration without file references.
func (s *session) getNetworkInfo(cr *rpc.ConnectRequest, rootd bool) (*rootdRpc.NetworkConfig, error) {
	kubeFlags := cr.KubeFlags
	if rootd {
		kubeFlags = k8s.RootKubeFlags(kubeFlags)
	}
	jsonCfg, err := s.rootClientConfig(rootd)
	if err != nil {
		return nil, err
	}
	return &rootdRpc.NetworkConfig{
		KubeFlags:          kubeFlags,
		KubeconfigData:     cr.KubeconfigData,
		Namespace:          s.Namespace,
		ManagerNamespace:   k8s.GetManagerNamespace(s),
		MappedNamespaces:   s.GetCurrentNamespaces(true),
		Session:            s.sessionInfo,
		SubnetViaWorkloads: s.subnetViaWorkloads,
		ClientConfig:       jsonCfg,
		AgentPodNamespaces: s.agentPodWatchNamespaces(),
	}, nil
}

// errRootDaemonBusy is the user-level error for a root daemon that serves another session.
func errRootDaemonBusy() error {
	return errcat.User.New("the root daemon is serving another Telepresence session on this machine. " +
		"If the session is yours, end it with 'telepresence quit' (add '--use <name>' for a named connection), " +
		"or stop all your daemons with 'telepresence quit -s'")
}

func (s *session) connectRootDaemon(timeoutCtx context.Context, nc *rootdRpc.NetworkConfig, wg *sync.WaitGroup, isPodDaemon bool) (err error) {
	// establish a connection to the root daemon gRPC grpcService
	clog.Info(s, "Connecting to root daemon...")
	svc := s.GetService()
	var rd rootdRpc.DaemonClient
	var conn *grpc.ClientConn
	if svc.RootSessionInProcess() {
		// Just run the root session in-process.
		activity := make(chan time.Time)
		managerConn, _, managerVersion, _ := s.managerSnapshot()
		rootSession, err := rootd.NewInProcSession(s.Cluster, nc, managerConn, managerVersion, activity, isPodDaemon)
		if err != nil {
			close(activity)
			return err
		}
		go func() {
			for {
				select {
				case <-s.Done():
					close(activity)
					return
				case ats, ok := <-activity:
					if !ok {
						return
					}
					clog.Debugf(s, "root session last activity: %v", ats)
					atomic.StoreInt64(&s.lastActivity, ats.UnixNano())
				}
			}
		}()

		g := log.NewGroup(rootSession)
		if err = rootSession.Start(g, svc.TeleroutePort()); err != nil {
			return err
		}
		rd = rootSession

		// Give in-proc root session services a chance to clean up.
		if wg != nil {
			wg.Go(func() {
				err := g.Wait()
				if err != nil && !errors.Is(err, context.Canceled) {
					clog.Errorf(s, "root session exited with error: %v", err)
				}
			})
		}
	} else {
		dialRootDaemon := s.dialRootDaemon
		if dialRootDaemon == nil {
			dialRootDaemon = daemon.DialRootDaemon
		}
		conn, err = dialRootDaemon(timeoutCtx, true)
		if err != nil {
			return err
		}
		defer func() {
			if err != nil {
				conn.Close()
			}
		}()
		rd = rootdRpc.NewDaemonClient(conn)

		var rootStatus *rootdRpc.DaemonStatus
		rootStatus, err = rd.Connect(timeoutCtx, nc)
		if err != nil {
			if daemon.IsRootDaemonInUse(err) {
				return errRootDaemonBusy()
			}
			return fmt.Errorf("failed to connect to root daemon: %w", err)
		}
		oc := rootStatus.OutboundConfig
		if oc == nil || oc.Session == nil {
			// This is an internal error. Something is wrong with the root daemon.
			err = errors.New("root daemon's OutboundConfig has no session")
			return err
		}
		if oc.Session.SessionId != nc.Session.SessionId {
			err = errRootDaemonBusy()
			return err
		}
		if s.rootCreds != nil && len(nc.ExecCredential) > 0 {
			if err = s.startRootCredentials(rd); err != nil {
				return err
			}
		}
	}

	// The root daemon needs time to set up the TUN-device and DNS, which involves interacting
	// with the cluster-side traffic-manager.
	if _, err = rd.WaitForNetwork(timeoutCtx, &empty.Empty{}); err != nil {
		if se, ok := status.FromError(err); ok {
			err = se.Err()
		}
		return fmt.Errorf("failed to connect to root daemon: %v", err)
	}
	generation := s.setRootDaemon(rd, conn, nc, isPodDaemon)
	if !svc.RootSessionInProcess() {
		s.startRootDaemonActivityWatcher(rd, generation)
	}
	clog.Info(s, "Connected to root daemon")
	return nil
}

func (s *session) startRootDaemonActivityWatcher(rd rootdRpc.DaemonClient, generation uint64) {
	go func() {
		aw, err := rd.ActivityWatcher(s, &empty.Empty{})
		if err != nil {
			if s.rootDaemonLost(err) {
				s.reconnectRootDaemon(generation, err)
			}
			return
		}
		for {
			at, err := aw.Recv()
			if err != nil {
				if s.rootDaemonLost(err) {
					s.reconnectRootDaemon(generation, err)
				}
				return
			}
			ats := at.Activity.AsTime()
			clog.Debugf(s, "root session last activity: %v", ats)
			atomic.StoreInt64(&s.lastActivity, ats.UnixNano())
			if at.SessionEnd {
				// Stash the terminal counters; the session's own
				// shutdown path is responsible for emitting the usg
				// report.
				clog.Debugf(s, "root session end metrics: duration=%s outbound=%d/%d incoming=%d/%d",
					at.SessionDuration.AsDuration(),
					at.OutboundTunnels, at.OutboundTunnelErrors,
					at.IncomingDials, at.IncomingDialErrors)
				s.rootEndMetricsMu.Lock()
				s.rootEndMetrics = at
				s.rootEndMetricsMu.Unlock()
			}
		}
	}()
}

// RootSessionEndMetrics returns and clears the latest terminal Activity
// message received from the root daemon. nil if none has been received yet.
func (s *session) RootSessionEndMetrics() *rootdRpc.Activity {
	s.rootEndMetricsMu.Lock()
	defer s.rootEndMetricsMu.Unlock()
	a := s.rootEndMetrics
	s.rootEndMetrics = nil
	return a
}

// rootDaemonLost reports whether an activity watcher error means the root daemon
// connection was lost while the session is still live, which is when a reconnect
// is wanted. An error caused by the session ending is not.
func (s *session) rootDaemonLost(err error) bool {
	if errors.Is(err, context.Canceled) || s.Err() != nil || s.closing.Load() {
		return false
	}
	clog.Errorf(s, "activity watcher failed: %v", err)
	return true
}

// MarkClosing records that the session is being cancelled.
func (s *session) MarkClosing() {
	s.closing.Store(true)
}

// isRootDaemonRunning reports whether daemon.DialRootDaemon can still find a root daemon:
// a loadable managed service info file, or else a live per-user info file. An error
// other than the per-user file not existing counts as running.
func isRootDaemonRunning(ctx context.Context) bool {
	if _, err := daemon.LoadRootServiceInfo(ctx); err == nil {
		return true
	}
	exists, err := daemon.NewRootInfoLoader(ctx, false).InfoExists(daemon.InfoFileName)
	if err != nil {
		return true
	}
	return exists
}

func (s *session) reconnectRootDaemon(failedGeneration uint64, cause error) {
	s.rootDaemonReconnectLock.Lock()
	defer s.rootDaemonReconnectLock.Unlock()

	_, generation := s.getRootDaemon()
	if generation != failedGeneration {
		return
	}
	if !s.clearRootDaemonIfGeneration(failedGeneration) {
		return
	}
	clog.Warnf(s, "root daemon connection lost: %v; reconnecting", cause)

	delay := 200 * time.Millisecond
	for attempt := 1; s.Err() == nil && !s.closing.Load(); attempt++ {
		nc, isPodDaemon := s.rootDaemonReconnectConfig()
		if nc == nil {
			clog.Error(s, "unable to reconnect root daemon: missing network configuration")
			return
		}

		var err error
		if s.rootCreds != nil {
			nc.ExecCredential, err = s.rootCreds.credential(s)
		}
		if err == nil {
			var timeoutCtx context.Context
			var cancel context.CancelFunc
			timeoutCtx, cancel = client.GetConfig(s).Timeouts().TimeoutContext(s, client.TimeoutTrafficManagerConnect)
			err = s.connectRootDaemon(timeoutCtx, nc, nil, isPodDaemon)
			cancel()
		}
		if err == nil {
			clog.Info(s, "Reconnected to root daemon")
			s.resendInterceptTargets()
			s.updateDaemonNamespaces()
			return
		}
		clog.Errorf(s, "failed to reconnect to root daemon (attempt %d): %v", attempt, err)

		if !s.GetService().RootSessionInProcess() {
			running := s.rootDaemonRunning
			if running == nil {
				running = isRootDaemonRunning
			}
			if !running(s) {
				clog.Error(s, "the root daemon has exited; quitting the user daemon. Run 'telepresence connect' to start both again")
				go func() {
					_, _ = s.service.ConnectorServer().Quit(context.WithoutCancel(s), &empty.Empty{})
				}()
				return
			}
		}

		select {
		case <-s.Done():
			return
		case <-time.After(delay):
		}
		if delay < 5*time.Second {
			delay *= 2
			if delay > 5*time.Second {
				delay = 5 * time.Second
			}
		}
	}
}

func (s *session) eachWorkload(namespaces []string, do func(kind manager.WorkloadInfo_Kind, name, namespace string, info workloadInfo)) {
	s.workloadsLock.Lock()
	for _, ns := range namespaces {
		if workloads, ok := s.workloads[ns]; ok {
			for key, info := range workloads {
				do(key.kind, key.name, ns, info)
			}
		}
	}
	s.workloadsLock.Unlock()
}

func (s *session) RerouteLocalPort(ap types.AddrPortProto, srcPort uint16) {
	go func() {
		ctx := clog.WithGroup(s, fmt.Sprintf("%d=>%s", srcPort, ap))
		err := remotefs.ServeLocal(ctx, types.PortAndProto{Port: srcPort, Proto: ap.Proto}, ap.AddrPort)
		if err != nil && ctx.Err() == nil {
			clog.Errorf(ctx, "port-forwarder failed with %v", err)
		}
	}()
}

func (s *session) workloadsWatcher(namespace string, synced func()) error {
	return watcher.WatchWithRetry(s, "WatchWorkloads", client.GetConfig(s).Grpc().WatchRetryInterval,
		func(ctx context.Context) (grpc.ServerStreamingClient[manager.WorkloadEventsDelta], error) {
			return s.ManagerClient().WatchWorkloads(ctx, &manager.WorkloadEventsRequest{SessionInfo: s.sessionInfo, Namespace: namespace})
		},
		func(wls *manager.WorkloadEventsDelta) error {
			s.workloadsLock.Lock()
			workloads, ok := s.workloads[namespace]
			if !ok {
				workloads = make(map[workloadInfoKey]workloadInfo)
				s.workloads[namespace] = workloads
			}

			for _, we := range wls.GetEvents() {
				w := we.Workload
				key := workloadInfoKey{kind: w.Kind, name: w.Name}
				if we.Type == manager.WorkloadEvent_DELETED {
					clog.Debugf(s, "Deleting workload %s/%s.%s", key.kind, key.name, namespace)
					delete(workloads, key)
				} else {
					var clients []string
					if lc := len(w.InterceptClients); lc > 0 {
						clients = make([]string, lc)
						for i, ic := range w.InterceptClients {
							clients[i] = ic.Client
						}
					}
					state := workload.StateFromRPC(w.State)
					clog.Debugf(s, "Adding workload %s/%s.%s %s %s %s", key.kind, key.name, namespace, state, w.AgentState, clients)
					workloads[key] = workloadInfo{
						uid:              k8sTypes.UID(w.Uid),
						state:            state,
						agentState:       w.AgentState,
						interceptClients: clients,
						desiredReplicas:  w.DesiredReplicas,
						readyReplicas:    w.ReadyReplicas,
						services:         cloneServiceAssociations(w.Services),
					}
				}
			}
			for _, subscriber := range s.workloadSubscribers {
				select {
				case subscriber <- struct{}{}:
				default:
				}
			}
			s.workloadsLock.Unlock()
			if synced != nil {
				synced()
				synced = nil
			}
			return nil
			// Unmanaged and unauthorized namespaces cannot be repaired by retrying.
		}, nil, codes.FailedPrecondition, codes.PermissionDenied)
}
