package intercept

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	// udpEchoReplyPrefix is what the UDP-echo image prepends to a datagram.
	udpEchoReplyPrefix = "Reply from UDP-echo: "

	// udpReadyTimeout bounds the wait for the first expected reply, and
	// udpExchangeTimeout bounds each write and read.
	udpReadyTimeout    = 30 * time.Second
	udpRetryDelay      = time.Second
	udpExchangeTimeout = 5 * time.Second

	udpSenders = 5
)

// InterceptUDP proves that a UDP intercept delivers datagrams sent to a
// cluster Service to a handler on the workstation, and returns its replies.
type InterceptUDP struct {
	rt.Suite
}

func init() {
	rt.Register(&InterceptUDP{}, rt.InArea("intercept"), rt.NeedsManager(managers.Default))
}

// Test_UDPAndTCPOnSamePortNumber uses one pod with a TCP and a UDP container
// on the same unnamed container port number, exposed by one Service per
// protocol. Each Service is intercepted in turn; the UDP intercept serves
// several concurrent senders.
func (s *InterceptUDP) Test_UDPAndTCPOnSamePortNumber() {
	conn := s.Connect()
	tpl := workloads.Echo("same-port-tcp")
	udpSvc := "same-port-udp"
	tpl.UnnamedPorts = true
	tpl.ExtraContainers = []workloads.ExtraContainer{{Name: "udp-echo", Port: tpl.Port, UDPEcho: true}}
	tpl.ExtraServices = []workloads.ExtraService{{Name: udpSvc, Port: tpl.Port, UDP: true}}
	wl := s.Workload(tpl)
	svcPort := fmt.Sprintf("%d", wl.Port)

	s.Run("TCP", func() {
		t := s.T()
		ls := s.LocalEcho()
		a := conn.Intercept(t, wl, cli.Service(wl.SvcName), rt.ToLocal(ls, svcPort), cli.MountFalse())
		defer a.Detach(t)
		rt.RoutedToLocal(t, wl.ServiceURL(), ls)
	})

	s.Run("UDP", func() {
		t := s.T()
		localPort := startUDPResponder(t)
		a := conn.Intercept(t, wl, cli.Service(udpSvc), cli.Port(localPort, svcPort), cli.MountFalse())
		defer a.Detach(t)

		addr := fmt.Sprintf("%s.%s:%s", udpSvc, wl.Namespace, svcPort)
		errs := make([]error, udpSenders)
		wg := sync.WaitGroup{}
		wg.Add(udpSenders)
		for i := range udpSenders {
			go func() {
				defer wg.Done()
				errs[i] = udpSend(addr, i)
			}()
		}
		wg.Wait()
		s.Require().NoError(errors.Join(errs...))
	})
}

// udpResponse is the reply of the local responder to msg.
func udpResponse(msg string) string {
	return fmt.Sprintf("received message %q", msg)
}

// startUDPResponder starts a UDP listener on 127.0.0.1 that answers every
// datagram with udpResponse, and returns its port.
func startUDPResponder(t testing.TB) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 0x10000)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if _, err = pc.WriteTo([]byte(udpResponse(string(buf[:n]))), addr); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = pc.Close()
		<-done
	})
	return pc.LocalAddr().(*net.UDPAddr).Port //nolint:forcetypeassert // always udp, see net.ListenPacket above
}

// freeUDPPort returns a UDP port that was free on 127.0.0.1.
func freeUDPPort(t testing.TB) int {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	defer pc.Close()
	return pc.LocalAddr().(*net.UDPAddr).Port //nolint:forcetypeassert // always udp, see net.ListenPacket above
}

// udpSend makes two exchanges with the local responder through addr, using
// one UDP socket.
func udpSend(addr string, sender int) error {
	first := fmt.Sprintf("%d: 12345678", sender)
	conn, err := dialUDPExpecting(addr, first, udpResponse(first))
	if err != nil {
		return err
	}
	defer conn.Close()

	second := fmt.Sprintf("%d: a slightly longer message", sender)
	reply, err := udpExchange(conn, second)
	if err != nil {
		return fmt.Errorf("UDP exchange with %s: %w", addr, err)
	}
	if reply != udpResponse(second) {
		return fmt.Errorf("UDP exchange with %s: got %q, want %q", addr, reply, udpResponse(second))
	}
	return nil
}

// dialUDPExpecting sends msg to addr until the reply is want, and returns the
// socket that received it. Each attempt uses a new socket, because a UDP flow
// stays bound to the backend that it first reached.
func dialUDPExpecting(addr, msg, want string) (net.Conn, error) {
	deadline := time.Now().Add(udpReadyTimeout)
	for {
		conn, err := net.Dial("udp", addr)
		if err == nil {
			var reply string
			if reply, err = udpExchange(conn, msg); err == nil {
				if reply == want {
					return conn, nil
				}
				err = fmt.Errorf("got %q, want %q", reply, want)
			}
			_ = conn.Close()
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no expected reply from %s within %s: %w", addr, udpReadyTimeout, err)
		}
		time.Sleep(udpRetryDelay)
	}
}

// udpExchange writes msg on conn and returns the reply.
func udpExchange(conn net.Conn, msg string) (string, error) {
	if err := conn.SetDeadline(time.Now().Add(udpExchangeTimeout)); err != nil {
		return "", err
	}
	if _, err := conn.Write([]byte(msg)); err != nil {
		return "", err
	}
	buf := make([]byte, 0x10000)
	n, err := conn.Read(buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}
