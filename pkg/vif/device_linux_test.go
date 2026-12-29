package vif

import (
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/fdbased"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

// newSocketpairDevice returns a device whose fdbased endpoint is attached to a NIC of a new stack.
// The device owns one end of a socketpair and the other end is closed on cleanup.
func newSocketpairDevice(t *testing.T) (*device, *stack.Stack) {
	t.Helper()
	d, s, peer := newSocketpairStack(t)
	t.Cleanup(func() { _ = unix.Close(peer) })
	// Let the dispatcher goroutine reach its blocking poll.
	time.Sleep(100 * time.Millisecond)
	return d, s
}

// newSocketpairStack is newSocketpairDevice without the wait for the dispatcher. It also
// returns the other end of the socketpair, which the caller must close.
func newSocketpairStack(t *testing.T) (*device, *stack.Stack, int) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	ep, err := fdbased.New(&fdbased.Options{
		FDs:                []int{fds[0]},
		MTU:                1500,
		PacketDispatchMode: fdbased.RecvMMsg,
	})
	if err != nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
		t.Fatal(err)
	}
	d := &device{fd: fds[0], endPoint: ep}

	s := stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{udp.NewProtocol},
	})
	if tcpipErr := s.CreateNIC(1, newStackEndpoint(ep)); tcpipErr != nil {
		d.Close()
		_ = unix.Close(fds[1])
		t.Fatalf("CreateNIC: %v", tcpipErr)
	}
	return d, s, fds[1]
}

func waitReturns(t *testing.T, s *stack.Stack) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		s.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stack.Wait did not return")
	}
}

// The device is closed before Wait has removed the NIC.
func TestDeviceCloseBeforeStackWait(t *testing.T) {
	d, s := newSocketpairDevice(t)
	s.Close()
	d.Close()
	waitReturns(t, s)
}

// The stack has removed the NIC before the device is closed.
func TestDeviceCloseAfterStackWait(t *testing.T) {
	d, s := newSocketpairDevice(t)
	s.Close()
	waitReturns(t, s)
	d.Close()
}

// udpDatagram returns an IPv4/UDP datagram with an empty payload.
func udpDatagram() []byte {
	const length = header.IPv4MinimumSize + header.UDPMinimumSize
	b := make([]byte, length)
	ip := header.IPv4(b)
	ip.Encode(&header.IPv4Fields{
		TotalLength: length,
		TTL:         64,
		Protocol:    uint8(header.UDPProtocolNumber),
		SrcAddr:     netip.AddrFrom4([4]byte{198, 18, 0, 1}),
		DstAddr:     netip.AddrFrom4([4]byte{198, 18, 0, 2}),
	})
	ip.SetChecksum(^ip.CalculateChecksum())
	header.UDP(b[header.IPv4MinimumSize:]).Encode(&header.UDPFields{
		SrcPort: 1000,
		DstPort: 2000,
		Length:  header.UDPMinimumSize,
	})
	return b
}

// The stack removes the NIC while the device is closed and packets are arriving. This is a unit
// test because no cluster test can force that interleaving in the teardown of the local device.
func TestDeviceCloseDuringStackWait(t *testing.T) {
	procs := runtime.GOMAXPROCS(0)
	t.Cleanup(func() { runtime.GOMAXPROCS(procs) })

	packet := udpDatagram()
	for i := range 100 {
		// An endpoint created with one processor delivers packets in its reader, so the reader can be
		// busy when stopped. The teardown itself runs with all processors.
		runtime.GOMAXPROCS(1)
		d, s, peer := newSocketpairStack(t)
		runtime.GOMAXPROCS(procs)

		var stop atomic.Bool
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			for !stop.Load() {
				// A full socket buffer or a closed peer is expected here.
				_, _ = unix.Write(peer, packet)
				runtime.Gosched()
			}
		}()
		// Let packets flow before the teardown starts.
		time.Sleep(time.Millisecond)

		s.Close()
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			s.Wait()
		})
		wg.Go(func() {
			<-start
			d.Close()
		})
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		close(start)
		// The reader looks for the stop signal only when the socket is empty, so the packets must end.
		time.Sleep(time.Millisecond)
		stop.Store(true)
		<-writerDone

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("teardown did not return in iteration %d", i)
		}
		_ = unix.Close(peer)
	}
}
