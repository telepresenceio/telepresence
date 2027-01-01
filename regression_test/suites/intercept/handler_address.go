package intercept

import (
	"fmt"
	"strconv"
	"time"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/check"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

// handlerTimeout bounds the wait for the handler pod to answer the
// intercepted Service.
const handlerTimeout = 30 * time.Second

// HandlerAddress proves that an intercept can deliver traffic to a handler
// whose --address is in the cluster's pod subnet.
type HandlerAddress struct {
	rt.Suite
}

func init() {
	rt.Register(&HandlerAddress{}, rt.InArea("intercept"), rt.NeedsManager(managers.Default))
}

// Test_UDPHandlerInPodSubnet intercepts a UDP Service with another workload's
// pod as the handler. The intercepted workload declares a UDP port that its
// HTTP echo container does not listen on, so only the handler pod can answer.
func (s *HandlerAddress) Test_UDPHandlerInPodSubnet() {
	t := s.T()
	conn := s.Connect()

	tpl := workloads.Echo("handler-udp")
	tpl.UDP = true
	wl := s.Workload(tpl)
	handler := s.Workload(workloads.UDPEcho("handler-udp-target"))
	_, podIP := rt.RunningPod(t, s.Ctx(), handler)

	a := conn.Intercept(t, wl, cli.Address(podIP.String()),
		cli.Port(handler.Port, strconv.Itoa(wl.Port)), cli.MountFalse())
	defer a.Detach(t)

	addr := fmt.Sprintf("%s.%s:%d", wl.SvcName, wl.Namespace, wl.Port)
	first := "first handler datagram"
	udpConn, err := dialUDPExpecting(addr, first, udpEchoReplyPrefix+first)
	s.Require().NoError(err)
	defer udpConn.Close()

	second := "a slightly longer second handler datagram"
	reply, err := udpExchange(udpConn, second)
	s.Require().NoError(err, "UDP exchange with %s", addr)
	s.Equal(udpEchoReplyPrefix+second, reply)
	s.True(conn.Status(t).RootDaemon.Running, "the root daemon must be running")
}

// Test_TCPHandlerInPodSubnet intercepts an HTTP Service with another
// workload's pod as the handler. The echo server names the pod that serves a
// request, which tells the handler pod apart from the intercepted one.
func (s *HandlerAddress) Test_TCPHandlerInPodSubnet() {
	t := s.T()
	conn := s.Connect()

	wl := s.Workload(workloads.Echo("handler-tcp"))
	handler := s.Workload(workloads.Echo("handler-tcp-target"))
	podName, podIP := rt.RunningPod(t, s.Ctx(), handler)

	a := conn.Intercept(t, wl, cli.Address(podIP.String()),
		cli.Port(handler.Port, strconv.Itoa(wl.Port)), cli.MountFalse())
	defer a.Detach(t)

	check.EventuallyHTTP(t, wl.ServiceURL(), check.BodyContains("Request served by "+podName), handlerTimeout)
	s.True(conn.Status(t).RootDaemon.Running, "the root daemon must be running")
}
