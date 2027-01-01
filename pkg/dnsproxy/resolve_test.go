package dnsproxy

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/telepresenceio/clog/testutil"
)

const testSearch = "ns.svc.cluster.local svc.cluster.local cluster.local example.com"

// dnsReply is the answer to one question. A question that is not in the table gets NXDOMAIN.
type dnsReply struct {
	rCode    int
	records  []string
	truncate bool // set the truncated bit and send no records over UDP
}

type testDNS struct {
	t       *testing.T
	replies map[string]dnsReply // keyed by "name type"

	mu        sync.Mutex
	questions []string // "net name type"
}

func (s *testDNS) ServeDNS(w dns.ResponseWriter, q *dns.Msg) {
	question := q.Question[0]
	key := question.Name + " " + dns.TypeToString[question.Qtype]
	network := w.LocalAddr().Network()

	s.mu.Lock()
	s.questions = append(s.questions, network+" "+key)
	s.mu.Unlock()

	rsp := new(dns.Msg)
	rsp.SetReply(q)
	reply, ok := s.replies[key]
	switch {
	case !ok:
		rsp.Rcode = dns.RcodeNameError
	case reply.truncate && network == "udp":
		rsp.Truncated = true
	default:
		rsp.Rcode = reply.rCode
		for _, record := range reply.records {
			rr, err := dns.NewRR(record)
			if err != nil {
				s.t.Error(err)
				continue
			}
			rsp.Answer = append(rsp.Answer, rr)
		}
	}
	if err := w.WriteMsg(rsp); err != nil {
		s.t.Logf("write DNS response: %v", err)
	}
}

func (s *testDNS) asked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.questions)
}

// names returns the distinct names that were asked for, in the order they arrived.
func (s *testDNS) names() (names []string) {
	for _, q := range s.asked() {
		if name := strings.Fields(q)[1]; !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func serveDNS(t *testing.T, server *dns.Server) {
	t.Helper()
	started := make(chan struct{})
	server.NotifyStartedFunc = func() { close(started) }
	serverErr := make(chan error, 1)
	go func() {
		serverErr <- server.ActivateAndServe()
	}()
	select {
	case <-started:
	case err := <-serverErr:
		t.Fatalf("DNS test server: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("DNS test server did not become ready")
	}
	t.Cleanup(func() {
		require.NoError(t, server.Shutdown())
		require.NoError(t, <-serverErr)
	})
}

// startTestDNS serves the replies over UDP and TCP on the same loopback port.
func startTestDNS(t *testing.T, replies map[string]dnsReply) (*testDNS, string) {
	t.Helper()
	var pc net.PacketConn
	var l net.Listener
	var err error
	for range 10 {
		pc, err = net.ListenPacket("udp", "127.0.0.1:0")
		require.NoError(t, err)
		if l, err = net.Listen("tcp", pc.LocalAddr().String()); err == nil {
			break
		}
		_ = pc.Close()
	}
	require.NoError(t, err)
	s := &testDNS{t: t, replies: replies}
	serveDNS(t, &dns.Server{PacketConn: pc, Handler: s})
	serveDNS(t, &dns.Server{Listener: l, Handler: s})
	_, port, err := net.SplitHostPort(pc.LocalAddr().String())
	require.NoError(t, err)
	return s, port
}

func newTestResolver(t *testing.T, port, resolvConf, hosts string) *Resolver {
	t.Helper()
	dir := t.TempDir()
	r := NewResolver("cluster.local")
	r.resolvConf = filepath.Join(dir, "resolv.conf")
	r.hostsFile = filepath.Join(dir, "hosts")
	r.port = port
	require.NoError(t, os.WriteFile(r.resolvConf, []byte(resolvConf), 0o600))
	require.NoError(t, os.WriteFile(r.hostsFile, []byte(hosts), 0o600))
	return r
}

func startResolver(t *testing.T, replies map[string]dnsReply) (*Resolver, *testDNS) {
	t.Helper()
	s, port := startTestDNS(t, replies)
	return newTestResolver(t, port, fmt.Sprintf("nameserver 127.0.0.1\nsearch %s\noptions ndots:5\n", testSearch), ""), s
}

func aReply(name, ip string) dnsReply {
	return dnsReply{records: []string{name + " 30 IN A " + ip}}
}

func addrList(ips ...string) []netip.Addr {
	addrs := make([]netip.Addr, len(ips))
	for i, ip := range ips {
		addrs[i] = netip.MustParseAddr(ip)
	}
	return addrs
}

// A cluster cannot show the order of the queries, or that none were sent after the hit.
func TestResolver_SearchOrder(t *testing.T) {
	r, s := startResolver(t, map[string]dnsReply{
		"foo.ns.svc.cluster.local. A":    aReply("foo.ns.svc.cluster.local.", "10.0.0.1"),
		"foo.ns.svc.cluster.local. AAAA": {records: []string{"foo.ns.svc.cluster.local. 30 IN AAAA fd00::1"}},
	})
	addrs, rCode, err := r.LookupAddrs(testutil.NewContext(t, false), "foo.ns.", false)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeSuccess, rCode)
	require.Equal(t, addrList("10.0.0.1", "fd00::1"), addrs)
	require.Equal(t, []string{"foo.ns.ns.svc.cluster.local.", "foo.ns.svc.cluster.local."}, s.names())
}

// A cluster cannot show that no query was sent.
func TestResolver_Hosts(t *testing.T) {
	s, port := startTestDNS(t, nil)
	r := newTestResolver(t, port, "nameserver 127.0.0.1\n", "# comment\n10.1.1.1 db Alias.Example # trailing\nfd00::2 db\n")
	ctx := testutil.NewContext(t, false)

	addrs, rCode, err := r.LookupAddrs(ctx, "DB.", true)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeSuccess, rCode)
	require.Equal(t, addrList("10.1.1.1", "fd00::2"), addrs)

	rrs, rCode, err := r.Resolve(ctx, dns.TypeA, "alias.example.", false)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeSuccess, rCode)
	require.Len(t, rrs, 1)
	require.Equal(t, "alias.example.", rrs[0].Header().Name)
	require.Equal(t, "10.1.1.1", rrs[0].(*dns.A).A.String())

	rrs, rCode, err = r.Resolve(ctx, dns.TypeAAAA, "alias.example.", false)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeSuccess, rCode)
	require.Empty(t, rrs)
	require.Empty(t, s.asked())
}

// A cluster DNS server cannot be made to truncate a chosen answer.
func TestResolver_Truncated(t *testing.T) {
	reply := aReply("big.cluster.local.", "10.0.0.2")
	reply.truncate = true
	r, s := startResolver(t, map[string]dnsReply{"big.cluster.local. A": reply})
	addrs, _, err := r.LookupAddrs(testutil.NewContext(t, false), "big.cluster.local.", false)
	require.NoError(t, err)
	require.Equal(t, addrList("10.0.0.2"), addrs)
	require.Contains(t, s.asked(), "udp big.cluster.local. A")
	require.Contains(t, s.asked(), "tcp big.cluster.local. A")
}

// A cluster cannot show which queries were never sent.
func TestResolver_ClusterOnly(t *testing.T) {
	inside := []string{"foo.ns.ns.svc.cluster.local.", "foo.ns.svc.cluster.local.", "foo.ns.cluster.local."}
	ctx := testutil.NewContext(t, false)

	r, s := startResolver(t, nil)
	_, rCode, err := r.LookupAddrs(ctx, "foo.ns.", true)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeNameError, rCode)
	require.Equal(t, inside, s.names())

	r, s = startResolver(t, nil)
	_, rCode, err = r.LookupAddrs(ctx, "foo.ns.", false)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeNameError, rCode)
	require.Equal(t, slices.Concat(inside, []string{"foo.ns.example.com.", "foo.ns."}), s.names())
}

// A cluster cannot show which queries were sent.
func TestResolver_Reverse(t *testing.T) {
	const name = "2.0.0.10.in-addr.arpa."
	r, s := startResolver(t, map[string]dnsReply{name + " PTR": {records: []string{name + " 30 IN PTR foo.ns.svc.cluster.local."}}})
	rrs, rCode, err := r.Resolve(testutil.NewContext(t, false), dns.TypePTR, name, true)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeSuccess, rCode)
	require.Len(t, rrs, 1)
	require.Equal(t, []string{name}, s.names())
}

// A cluster cannot show which queries were never sent.
func TestResolver_IPLiteral(t *testing.T) {
	r, s := startResolver(t, nil)
	ctx := testutil.NewContext(t, false)
	for _, tc := range []struct {
		ip           string
		qType, other uint16
	}{
		{ip: "10.1.2.3", qType: dns.TypeA, other: dns.TypeAAAA},
		{ip: "fd00::3", qType: dns.TypeAAAA, other: dns.TypeA},
	} {
		addrs, rCode, err := r.LookupAddrs(ctx, tc.ip+".", true)
		require.NoError(t, err)
		require.Equal(t, dns.RcodeSuccess, rCode)
		require.Equal(t, addrList(tc.ip), addrs)

		rrs, rCode, err := r.Resolve(ctx, tc.qType, tc.ip+".", false)
		require.NoError(t, err)
		require.Equal(t, dns.RcodeSuccess, rCode)
		require.Len(t, rrs, 1)
		require.Equal(t, tc.ip+".", rrs[0].Header().Name)
		require.Equal(t, tc.qType, rrs[0].Header().Rrtype)
		addr, ok := recordAddr(rrs[0])
		require.True(t, ok)
		require.Equal(t, netip.MustParseAddr(tc.ip), addr)

		rrs, rCode, err = r.Resolve(ctx, tc.other, tc.ip+".", false)
		require.NoError(t, err)
		require.Equal(t, dns.RcodeSuccess, rCode)
		require.Empty(t, rrs)
	}
	require.Empty(t, s.asked())
}

// A cluster cannot show which queries were never sent.
func TestResolver_ReverseNameError(t *testing.T) {
	ctx := testutil.NewContext(t, false)
	for _, name := range []string{"4.3.2.1.in-addr.arpa.", "1.0.0.0.IP6.ARPA."} {
		for _, clusterOnly := range []bool{false, true} {
			r, s := startResolver(t, nil)
			_, rCode, err := r.Resolve(ctx, dns.TypePTR, name, clusterOnly)
			require.NoError(t, err)
			require.Equal(t, dns.RcodeNameError, rCode)
			require.Equal(t, []string{"udp " + name + " PTR"}, s.asked())
		}
	}
}

// A cluster cannot show that a name was asked only once and without the search list.
func TestResolver_ClusterDomainName(t *testing.T) {
	s, port := startTestDNS(t, nil)
	r := newTestResolver(t, port, "nameserver 127.0.0.1\nsearch "+testSearch+"\noptions ndots:5\n", "")
	_, rCode, err := r.Resolve(testutil.NewContext(t, false), dns.TypeTXT, "Foo.ns.svc.Cluster.Local.", false)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeNameError, rCode)
	require.Equal(t, []string{"udp Foo.ns.svc.Cluster.Local. TXT"}, s.asked())
}

// A cluster test sees the result of a lookup, not the DNS result code that led to it.
func TestResolver_NoDataAndNameError(t *testing.T) {
	r, _ := startResolver(t, map[string]dnsReply{
		"empty.cluster.local. A":    {},
		"empty.cluster.local. AAAA": {},
		"empty.cluster.local. MX":   {},
	})
	ctx := testutil.NewContext(t, false)
	for _, qType := range []uint16{dns.TypeA, dns.TypeMX} {
		rrs, rCode, err := r.Resolve(ctx, qType, "empty.cluster.local.", false)
		require.NoError(t, err)
		require.Empty(t, rrs)
		require.Equal(t, dns.RcodeSuccess, rCode)

		rrs, rCode, err = r.Resolve(ctx, qType, "missing.cluster.local.", false)
		require.NoError(t, err)
		require.Empty(t, rrs)
		require.Equal(t, dns.RcodeNameError, rCode)
	}
}

// A cluster cannot be made to leave one DNS server silent.
func TestResolver_SecondServer(t *testing.T) {
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silent.Close() })
	port := strconv.Itoa(silent.LocalAddr().(*net.UDPAddr).Port)

	pc, err := net.ListenPacket("udp", net.JoinHostPort("::1", port))
	if err != nil {
		t.Skipf("no IPv6 loopback: %v", err)
	}
	s := &testDNS{t: t, replies: map[string]dnsReply{"foo. A": aReply("foo.", "10.0.0.3")}}
	serveDNS(t, &dns.Server{PacketConn: pc, Handler: s})

	r := newTestResolver(t, port, "nameserver 127.0.0.1\nnameserver ::1\noptions timeout:1 attempts:1\n", "")
	addrs, _, err := r.LookupAddrs(testutil.NewContext(t, false), "foo.", false)
	require.NoError(t, err)
	require.Equal(t, addrList("10.0.0.3"), addrs)
}

// A cluster DNS server cannot be made to fail or to stay silent.
func TestResolver_Failures(t *testing.T) {
	s, port := startTestDNS(t, map[string]dnsReply{
		"broken. A":     {rCode: dns.RcodeServerFailure},
		"broken. AAAA":  {rCode: dns.RcodeServerFailure},
		"refused. A":    {rCode: dns.RcodeRefused},
		"refused. AAAA": {rCode: dns.RcodeRefused},
		"half. A":       aReply("half.", "10.0.0.4"),
		"half. AAAA":    {rCode: dns.RcodeServerFailure},
		"nodata. A":     {},
		"nodata. AAAA":  {rCode: dns.RcodeServerFailure},
	})
	r := newTestResolver(t, port, "nameserver 127.0.0.1\noptions attempts:2\n", "")
	ctx := testutil.NewContext(t, false)

	check := func(t *testing.T, ctx context.Context, qType uint16, name string, wantRCode int, wantCode codes.Code) {
		t.Helper()
		rrs, rCode, err := r.Resolve(ctx, qType, name, false)
		require.Empty(t, rrs)
		require.Equal(t, wantRCode, rCode)
		require.Equal(t, wantCode, status.Code(err))
	}

	check(t, ctx, dns.TypeA, "broken.", dns.RcodeNameError, codes.Unavailable)
	require.Len(t, s.asked(), 4) // A and AAAA, two attempts each
	check(t, ctx, dns.TypeA, "refused.", dns.RcodeServerFailure, codes.Internal)
	check(t, ctx, dns.TypeAAAA, "half.", dns.RcodeNameError, codes.Unavailable)
	check(t, ctx, dns.TypeA, "nodata.", dns.RcodeNameError, codes.Unavailable)
	check(t, ctx, dns.TypeA, ".", dns.RcodeFormatError, codes.InvalidArgument)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	check(t, canceled, dns.TypeA, "half.", dns.RcodeNameError, codes.Canceled)

	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silent.Close() })
	r = newTestResolver(t, strconv.Itoa(silent.LocalAddr().(*net.UDPAddr).Port), "nameserver 127.0.0.1\noptions timeout:1 attempts:1\n", "")
	check(t, ctx, dns.TypeTXT, "foo.", dns.RcodeNameError, codes.DeadlineExceeded)

	short, cancelShort := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancelShort()
	start := time.Now()
	check(t, short, dns.TypeA, "foo.", dns.RcodeNameError, codes.DeadlineExceeded)
	require.Less(t, time.Since(start), 500*time.Millisecond)
}

// A cluster cannot be inspected for the names that records are returned under.
func TestResolver_AskedName(t *testing.T) {
	const target = "foo.ns.svc.cluster.local."
	r, _ := startResolver(t, map[string]dnsReply{
		target + " A":   {records: []string{target + " 30 IN CNAME bar.example.", "bar.example. 20 IN A 10.0.0.5"}},
		target + " SRV": {records: []string{target + " 30 IN SRV 0 100 80 " + target}},
	})
	ctx := testutil.NewContext(t, false)
	for qType, ttl := range map[uint16]uint32{dns.TypeA: 20, dns.TypeSRV: 30} {
		rrs, rCode, err := r.Resolve(ctx, qType, "foo.ns.", false)
		require.NoError(t, err)
		require.Equal(t, dns.RcodeSuccess, rCode)
		require.Len(t, rrs, 1)
		require.Equal(t, "foo.ns.", rrs[0].Header().Name)
		require.Equal(t, qType, rrs[0].Header().Rrtype)
		require.Equal(t, ttl, rrs[0].Header().Ttl)
	}
}

// A cluster cannot be inspected for an empty address list that comes with success.
func TestResolver_OtherFamily(t *testing.T) {
	r, _ := startResolver(t, map[string]dnsReply{
		"six.cluster.local. A":    {},
		"six.cluster.local. AAAA": {records: []string{"six.cluster.local. 30 IN AAAA fd00::6"}},
	})
	rrs, rCode, err := r.Resolve(testutil.NewContext(t, false), dns.TypeA, "six.cluster.local.", false)
	require.NoError(t, err)
	require.Equal(t, dns.RcodeSuccess, rCode)
	require.Empty(t, rrs)
}

// The files of a pod cannot be changed from a cluster test.
func TestResolver_Reload(t *testing.T) {
	r := newTestResolver(t, "", "nameserver 127.0.0.1\n", "10.0.0.1 db\n")
	r.checkInterval = 0
	ctx := testutil.NewContext(t, false)

	addrs, _, err := r.LookupAddrs(ctx, "db", false)
	require.NoError(t, err)
	require.Equal(t, addrList("10.0.0.1"), addrs)

	require.NoError(t, os.WriteFile(r.hostsFile, []byte("10.0.0.2 db\n"), 0o600))
	later := time.Now().Add(time.Minute)
	require.NoError(t, os.Chtimes(r.hostsFile, later, later))
	addrs, _, err = r.LookupAddrs(ctx, "db", false)
	require.NoError(t, err)
	require.Equal(t, addrList("10.0.0.2"), addrs)
}
