package connect

import (
	"context"
	"fmt"
	"net"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"

	rootdRpc "github.com/telepresenceio/telepresence/rpc/v2/daemon"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

// Test_SessionlessConnectViaFakeManagerLeavesRootDaemonUp performs the attack
// that a sessionless connect request opens up. A local caller sends the idle
// root daemon a Connect that names no session and points cluster.managerAddress
// at a stand-in manager the caller runs. If the daemon accepts it, the
// stand-in brings the virtual interface up with no session set, and a single
// packet into the proxied subnet makes the daemon dereference the missing
// session and exit. The test requires the root daemon to still be running
// afterward, so it fails on a build that accepts the sessionless request.
func (s *SessionOwner) Test_SessionlessConnectViaFakeManagerLeavesRootDaemonUp() {
	t := s.T()
	ctx := s.Ctx()
	wl := s.Workload(workloads.Echo("fake-mgr-crash"))
	var before routingBaseline
	t.Cleanup(func() {
		// Registered before claimConnection, so it runs after its `quit -s`.
		if before.rules == nil {
			return
		}
		cctx := context.WithoutCancel(ctx)
		_, tables := before.newRules(cctx)
		if left := before.leftoverRouting(cctx, tables...); left != "" {
			t.Logf("removing leftover routing state:\n%s", left)
			before.removeLeftoverRouting(cctx, tables...)
		}
	})
	s.claimConnection()
	before = snapshotRouting(ctx)
	rd, rootPort := s.idleRootDaemon()

	fm := startFakeManager(t)

	clientCfg := fmt.Sprintf(
		`{"cluster":{"managerAddress":"tls://%s","managerServerCA":%q,"defaultManagerNamespace":%q},"timeouts":{"trafficManagerConnect":"20s"}}`,
		fm.addr, string(fm.caPEM), managers.ManagerNamespace)

	cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	// No Session is set. On a build that accepts it, the stand-in manager
	// brings the interface up and the packets below reach it.
	_, connectErr := rd.Connect(cctx, &rootdRpc.NetworkConfig{
		Namespace:        s.AppNamespace(),
		ManagerNamespace: managers.ManagerNamespace,
		MappedNamespaces: []string{s.AppNamespace()},
		KubeconfigData:   []byte(callerKubeconfig),
		ClientConfig:     []byte(clientCfg),
	})

	// A packet into the proxied subnet creates a tunnel, which is where a
	// session that was never set is dereferenced.
	for range 5 {
		if pc, derr := net.Dial("udp", net.JoinHostPort(fakeProbeAddr, "9")); derr == nil {
			_, _ = pc.Write([]byte("x"))
			_ = pc.Close()
		}
		time.Sleep(200 * time.Millisecond)
	}
	time.Sleep(time.Second)

	s.Require().True(portOpen(rootPort), "the root daemon stopped running; a sessionless connect brought it down")
	_, err := rd.Status(ctx, &emptypb.Empty{})
	s.Require().NoError(err, "the root daemon no longer answers; a sessionless connect brought it down")
	s.Require().Equal(codes.InvalidArgument, status.Code(connectErr),
		"a sessionless connect should be refused: %v", connectErr)

	// Leave the suite with a healthy connection on the same root daemon.
	s.connectHost()
	rt.RoutedToCluster(t, wl.ServiceURL())
	s.Require().Equal(rootPort, s.daemonPort("rootd"), "the connect must be served by the same root daemon")
}
