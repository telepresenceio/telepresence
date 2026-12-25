package connect

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"k8s.io/client-go/tools/clientcmd/api"

	rootdRpc "github.com/telepresenceio/telepresence/rpc/v2/daemon"
	manager "github.com/telepresenceio/telepresence/rpc/v2/manager"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

// callerKubeconfig is a kubeconfig with an inline token and an API server that
// nothing listens on.
const callerKubeconfig = `apiVersion: v1
kind: Config
current-context: caller
clusters:
- name: c
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: caller
  context:
    cluster: c
    user: u
users:
- name: u
  user:
    token: caller-supplied-token
`

// Test_ConnectRequestWithoutSessionIsRefused sends the root daemon a Connect
// request that names no session, while the daemon has none of its own. The
// call must fail with InvalidArgument, and the same root daemon must
// then serve a normal connect.
func (s *SessionOwner) Test_ConnectRequestWithoutSessionIsRefused() {
	t := s.T()
	ctx := s.Ctx()
	wl := s.Workload(workloads.Echo("owner-no-session"))
	s.claimConnection()
	rd, rootPort := s.idleRootDaemon()

	// The root daemon takes only a kubeconfig that has its certificates and keys inline.
	var flattenErr error
	path, err := rt.KubeConfigCopy(rt.Env{Ctx: ctx, T: t, R: s.R()}, func(cfg *api.Config) {
		if flattenErr = api.MinifyConfig(cfg); flattenErr == nil {
			flattenErr = api.FlattenConfig(cfg)
		}
	})
	s.Require().NoError(err, "copy the kubeconfig")
	s.Require().NoError(flattenErr, "flatten the kubeconfig")
	kubeconfig, err := os.ReadFile(path)
	s.Require().NoError(err, "read the kubeconfig copy")

	cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err = rd.Connect(cctx, &rootdRpc.NetworkConfig{
		KubeconfigData:   kubeconfig,
		Namespace:        s.AppNamespace(),
		ManagerNamespace: managers.ManagerNamespace,
		MappedNamespaces: []string{s.AppNamespace()},
	})
	s.Require().Equal(codes.InvalidArgument, status.Code(err), "a connect request without a session should be refused: %v", err)
	s.Require().Contains(status.Convert(err).Message(), "names no session")

	s.Require().True(portOpen(rootPort), "the root daemon must still listen on port %d", rootPort)

	// A root daemon that was started anew listens on another port.
	s.connectHost()
	rt.RoutedToCluster(t, wl.ServiceURL())
	s.Require().Equal(rootPort, s.daemonPort("rootd"), "the connect must be served by the same root daemon")
}

// Test_FailedConnectClosesManagerConnection sends the idle root daemon a
// Connect request that it rejects after it has dialed the traffic-manager,
// here a stand-in that the request names. The call must fail, and the daemon
// must close its connection to the manager and keep running.
func (s *SessionOwner) Test_FailedConnectClosesManagerConnection() {
	t := s.T()
	ctx := s.Ctx()
	s.claimConnection()
	rd, rootPort := s.idleRootDaemon()
	fm := startFakeManager(t)

	// The root daemon rejects a loopback never-proxy subnet.
	clientCfg := fmt.Sprintf(
		`{"cluster":{"managerAddress":"tls://%s","managerServerCA":%q,"defaultManagerNamespace":%q},`+
			`"timeouts":{"trafficManagerConnect":"20s"},"routing":{"neverProxySubnets":["127.0.0.0/8"]}}`,
		fm.addr, string(fm.caPEM), managers.ManagerNamespace)

	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	_, err := rd.Connect(cctx, &rootdRpc.NetworkConfig{
		Session:          &manager.SessionInfo{SessionId: "rejected-session"},
		Namespace:        s.AppNamespace(),
		ManagerNamespace: managers.ManagerNamespace,
		MappedNamespaces: []string{s.AppNamespace()},
		KubeconfigData:   []byte(callerKubeconfig),
		ClientConfig:     []byte(clientCfg),
	})
	s.Require().Error(err, "a connect with a loopback never-proxy subnet should fail")
	s.Require().NotZero(fm.acceptedConns(), "the root daemon never dialed the stand-in manager")
	waitFor(t, func() bool { return fm.openConns() == 0 },
		"the root daemon kept its connection to the manager after the failed connect")

	s.Require().True(portOpen(rootPort), "the root daemon must still listen on port %d", rootPort)
	ds, err := rd.Status(ctx, &emptypb.Empty{})
	s.Require().NoError(err, "the root daemon no longer answers")
	s.Require().False(ds.InUse, "the failed connect left the root daemon with a session")
}

// idleRootDaemon connects on the host, ends the session with the daemons
// left running, and returns a client for the root daemon and its port. It
// skips the test when the root daemon is a managed service.
func (s *SessionOwner) idleRootDaemon() (rootdRpc.DaemonClient, int) {
	t := s.T()
	ctx := s.Ctx()
	s.connectHost()

	stdout, stderr, err := s.CLI().Run(ctx, "status", "--format", "json")
	s.Require().NoError(err, "status: %s", stderr)
	var st struct {
		RootDaemon struct {
			Running bool `json:"running"`
			Managed bool `json:"managed"`
		} `json:"root_daemon"`
	}
	s.Require().NoError(json.Unmarshal([]byte(stdout), &st))
	s.Require().True(st.RootDaemon.Running, "root daemon must be running after connect")
	if st.RootDaemon.Managed {
		t.Skip("the root daemon is a managed service; it is not the daemon under test")
	}

	// End the session and keep the daemons running.
	_, stderr, err = s.CLI().Run(ctx, "quit")
	s.Require().NoError(err, "quit: %s", stderr)

	rootPort := s.daemonPort("rootd")
	s.Require().NotZero(rootPort, "the info file must name the root daemon's port")
	conn, err := grpc.NewClient(fmt.Sprintf("127.0.0.1:%d", rootPort),
		grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithNoProxy())
	s.Require().NoError(err, "dial root daemon on port %d", rootPort)
	t.Cleanup(func() { _ = conn.Close() })
	rd := rootdRpc.NewDaemonClient(conn)

	// The root daemon's session can outlive the quit command for a moment.
	waitFor(t, func() bool {
		ds, err := rd.Status(ctx, &emptypb.Empty{})
		return err == nil && !ds.InUse
	}, "the root daemon still has a session after quit")
	return rd, rootPort
}
