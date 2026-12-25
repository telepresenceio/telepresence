package connect

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/protobuf/types/known/emptypb"

	manager "github.com/telepresenceio/telepresence/rpc/v2/manager"
)

// fakeManager is a stand-in traffic-manager on a loopback TLS listener. It
// answers Version and streams one ClusterInfo that names a small unused pod
// subnet, which is enough to bring the root daemon's virtual interface up. It
// stands for a manager that a local caller supplies through
// cluster.managerAddress, so the caller controls what the root daemon
// receives. It counts the connections it accepts and those still open.
type fakeManager struct {
	manager.UnimplementedManagerServer
	addr     string
	caPEM    []byte
	accepted atomic.Int32
	open     atomic.Int32
}

func (f *fakeManager) acceptedConns() int { return int(f.accepted.Load()) }

func (f *fakeManager) openConns() int { return int(f.open.Load()) }

// countingListener counts the connections of a fakeManager.
type countingListener struct {
	net.Listener
	fm *fakeManager
}

func (l countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.fm.accepted.Add(1)
	l.fm.open.Add(1)
	return &countedConn{Conn: c, fm: l.fm}, nil
}

type countedConn struct {
	net.Conn
	fm   *fakeManager
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() { c.fm.open.Add(-1) })
	return c.Conn.Close()
}

// fakePodSubnet is a small subnet that is not routed on the test host. The
// root daemon proxies it, so a packet sent to an address in it reaches the
// virtual interface.
const (
	fakePodSubnet  = "10.234.234.0"
	fakePodMask    = 30
	fakeManagerPod = "10.234.234.2"
	fakeProbeAddr  = "10.234.234.1"
)

// startFakeManager starts the stand-in manager and returns it. It stops when
// the test ends.
func startFakeManager(t testing.TB) *fakeManager {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("fake manager key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "fake-manager"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("fake manager cert: %v", err)
	}
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("fake manager key marshal: %v", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	cert, err := tls.X509KeyPair(caPEM, keyPEM)
	if err != nil {
		t.Fatalf("fake manager keypair: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("fake manager listen: %v", err)
	}
	gs := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})))
	fm := &fakeManager{addr: ln.Addr().String(), caPEM: caPEM}
	manager.RegisterManagerServer(gs, fm)
	go func() { _ = gs.Serve(countingListener{Listener: ln, fm: fm}) }()
	t.Cleanup(gs.Stop)
	return fm
}

func (f *fakeManager) Version(context.Context, *emptypb.Empty) (*manager.VersionInfo2, error) {
	return &manager.VersionInfo2{Name: "fake", Version: "2.35.2"}, nil
}

// WatchClusterInfo sends one ClusterInfo that brings the virtual interface up,
// then holds the stream open until the caller goes away.
func (f *fakeManager) WatchClusterInfo(_ *manager.SessionInfo, stream grpc.ServerStreamingServer[manager.ClusterInfo]) error {
	info := &manager.ClusterInfo{
		PodSubnets:   []*manager.IPNet{{Ip: net.ParseIP(fakePodSubnet).To4(), Mask: fakePodMask}},
		ManagerPodIp: net.ParseIP(fakeManagerPod).To4(),
		Dns:          &manager.DNS{ClusterDomain: "cluster.local."},
	}
	if err := stream.Send(info); err != nil {
		return err
	}
	<-stream.Context().Done()
	return stream.Context().Err()
}

// WatchAgentPodsInNamespacesDelta holds its stream open so the root daemon's
// session stays up. Returning Unimplemented here would fail the session and
// tear the interface down before a packet could reach it.
func (f *fakeManager) WatchAgentPodsInNamespacesDelta(_ *manager.AgentsRequest, stream grpc.ServerStreamingServer[manager.AgentPodInfoDelta]) error {
	<-stream.Context().Done()
	return stream.Context().Err()
}
