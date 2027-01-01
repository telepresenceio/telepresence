package dnsproxy

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	resolvConfPath = "/etc/resolv.conf"
	hostsPath      = "/etc/hosts"

	udpPayloadSize    = 1232
	fileCheckInterval = 5 * time.Second
)

// Resolver resolves names by asking the DNS servers in a resolv.conf directly.
type Resolver struct {
	clusterDomain string // canonical and fully qualified, or empty

	resolvConf    string
	hostsFile     string
	port          string // overrides the port of the configuration when not empty
	checkInterval time.Duration

	config cachedFile[*dns.ClientConfig]
	hosts  cachedFile[map[string][]netip.Addr]
}

// NewResolver returns a Resolver that reads /etc/resolv.conf and /etc/hosts.
// clusterDomain is the cluster's domain, for example "cluster.local". It may be
// given with or without a trailing dot, and may be empty.
func NewResolver(clusterDomain string) *Resolver {
	if clusterDomain = strings.Trim(clusterDomain, "."); clusterDomain != "" {
		clusterDomain = dns.CanonicalName(clusterDomain)
	}
	return &Resolver{
		clusterDomain: clusterDomain,
		resolvConf:    resolvConfPath,
		hostsFile:     hostsPath,
		checkInterval: fileCheckInterval,
	}
}

// IsReverseName tells if name, with or without a trailing dot, is in one of the
// domains used for reverse lookups.
func IsReverseName(name string) bool {
	name = strings.ToLower(dns.Fqdn(name))
	return strings.HasSuffix(name, arpaV4) || strings.HasSuffix(name, arpaV6)
}

// Resolve returns the records of type qType for qName. The name is subject to
// the search list, also when it ends with a dot, and the records are returned
// under the name that was asked. When clusterOnly is true, no name outside the
// cluster domain is asked for. A reverse name is always asked for, and only as
// it is. The addresses of an IP address given as the name are answered without
// a query.
//
// The returned int is a DNS result code. A name that does not exist gives
// dns.RcodeNameError and no error.
func (r *Resolver) Resolve(ctx context.Context, qType uint16, qName string, clusterOnly bool) (RRs, int, error) {
	name := strings.TrimSuffix(qName, ".")
	if name == "" {
		return nil, dns.RcodeFormatError, status.Error(codes.InvalidArgument, "empty DNS name")
	}
	asked := dns.Fqdn(qName)
	if qType != dns.TypeA && qType != dns.TypeAAAA {
		return r.resolveRecords(ctx, qType, name, asked, clusterOnly)
	}

	found, rCode, err := r.findAddresses(ctx, name, clusterOnly)
	if found == nil {
		return nil, rCode, err
	}
	family := found.a
	if qType == dns.TypeAAAA {
		family = found.aaaa
	}
	if len(family.records) == 0 && family.err != nil {
		return makeError(family.err)
	}
	for _, rr := range family.records {
		rr.Header().Name = asked
	}
	return family.records, dns.RcodeSuccess, nil
}

// LookupAddrs returns the IPv4 and IPv6 addresses of name. The name and
// clusterOnly are treated as in Resolve.
func (r *Resolver) LookupAddrs(ctx context.Context, name string, clusterOnly bool) ([]netip.Addr, int, error) {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return nil, dns.RcodeFormatError, status.Error(codes.InvalidArgument, "empty DNS name")
	}
	found, rCode, err := r.findAddresses(ctx, name, clusterOnly)
	if found == nil {
		return nil, rCode, err
	}
	var addrs []netip.Addr
	for _, rr := range slices.Concat(found.a.records, found.aaaa.records) {
		if addr, ok := recordAddr(rr); ok {
			addrs = append(addrs, addr.Unmap())
		}
	}
	return addrs, dns.RcodeSuccess, nil
}

type familyAnswer struct {
	records RRs
	rCode   int
	err     error
}

type addressAnswer struct {
	a    familyAnswer
	aaaa familyAnswer
}

// outcome collects what the candidates that gave no records said.
type outcome struct {
	noData    bool
	nxDomain  bool
	uncertain error // a name exists, but a query for its addresses failed
	failed    error
}

func (o *outcome) fail(err error) {
	if o.failed == nil {
		o.failed = err
	}
}

func (o *outcome) result(ctx context.Context) (int, error) {
	err := contextError(ctx)
	switch {
	case err != nil:
	case o.uncertain != nil:
		err = o.uncertain
	case o.noData:
		return dns.RcodeSuccess, nil
	case o.failed != nil && !o.nxDomain:
		err = o.failed
	default:
		return dns.RcodeNameError, nil
	}
	return MakeDNSError(err)
}

// findAddresses returns a nil answer when no address was found, and then the
// result code and error tell why.
func (r *Resolver) findAddresses(ctx context.Context, name string, clusterOnly bool) (*addressAnswer, int, error) {
	if addr, err := netip.ParseAddr(name); err == nil && addr.Zone() == "" {
		return hostAnswer([]netip.Addr{addr.Unmap()}), dns.RcodeSuccess, nil
	}
	if addrs, ok := r.hostAddrs(name); ok {
		return hostAnswer(addrs), dns.RcodeSuccess, nil
	}
	conf := r.clientConfig()
	var o outcome
	for _, candidate := range r.candidates(conf, name, clusterOnly) {
		if contextError(ctx) != nil {
			break
		}
		answer := r.askAddresses(ctx, conf, candidate)
		a, aaaa := answer.a, answer.aaaa
		if len(a.records) > 0 || len(aaaa.records) > 0 {
			return answer, dns.RcodeSuccess, nil
		}
		failure := a.err
		if failure == nil {
			failure = aaaa.err
		}
		switch {
		case a.err == nil && a.rCode == dns.RcodeSuccess, aaaa.err == nil && aaaa.rCode == dns.RcodeSuccess:
			if failure == nil {
				o.noData = true
			} else if o.uncertain == nil {
				o.uncertain = failure
			}
		case a.err == nil || aaaa.err == nil:
			o.nxDomain = true
		default:
			o.fail(failure)
		}
	}
	rCode, err := o.result(ctx)
	return nil, rCode, err
}

func (r *Resolver) askAddresses(ctx context.Context, conf *dns.ClientConfig, name string) *addressAnswer {
	ask := func(qType uint16) (fa familyAnswer) {
		rsp, err := r.exchange(ctx, conf, name, qType)
		if err != nil {
			fa.err = err
			return fa
		}
		fa.rCode = rsp.Rcode
		for _, rr := range rsp.Answer {
			if _, ok := recordAddr(rr); ok && rr.Header().Rrtype == qType {
				fa.records = append(fa.records, rr)
			}
		}
		return fa
	}
	var answer addressAnswer
	done := make(chan struct{})
	go func() {
		defer close(done)
		answer.aaaa = ask(dns.TypeAAAA)
	}()
	answer.a = ask(dns.TypeA)
	<-done
	return &answer
}

func (r *Resolver) resolveRecords(ctx context.Context, qType uint16, name, asked string, clusterOnly bool) (RRs, int, error) {
	conf := r.clientConfig()
	var o outcome
	for _, candidate := range r.candidates(conf, name, clusterOnly) {
		if contextError(ctx) != nil {
			break
		}
		rsp, err := r.exchange(ctx, conf, candidate, qType)
		switch {
		case err != nil:
			o.fail(err)
		case len(rsp.Answer) > 0:
			for _, rr := range rsp.Answer {
				if h := rr.Header(); strings.EqualFold(h.Name, candidate) {
					h.Name = asked
				}
			}
			return rsp.Answer, dns.RcodeSuccess, nil
		case rsp.Rcode == dns.RcodeNameError:
			o.nxDomain = true
		default:
			o.noData = true
		}
	}
	rCode, err := o.result(ctx)
	return nil, rCode, err
}

// candidates returns the fully qualified names to ask for, in order. The name
// has no trailing dot.
func (r *Resolver) candidates(conf *dns.ClientConfig, name string, clusterOnly bool) []string {
	var names []string
	fqdn := dns.Fqdn(name)
	reverse := IsReverseName(fqdn)
	if reverse || r.inClusterDomain(fqdn) {
		names = []string{fqdn}
	} else {
		names = conf.NameList(name)
	}
	return slices.DeleteFunc(names, func(candidate string) bool {
		if _, ok := dns.IsDomainName(candidate); !ok {
			return true
		}
		return clusterOnly && !reverse && r.clusterDomain != "" && !r.inClusterDomain(candidate)
	})
}

func (r *Resolver) inClusterDomain(fqdn string) bool {
	return r.clusterDomain != "" && dns.IsSubDomain(r.clusterDomain, fqdn)
}

// exchange returns a reply with result code NOERROR or NXDOMAIN, or an error
// that MakeDNSError understands.
func (r *Resolver) exchange(ctx context.Context, conf *dns.ClientConfig, name string, qType uint16) (*dns.Msg, error) {
	port := r.port
	if port == "" {
		port = conf.Port
	}
	query := new(dns.Msg)
	query.SetQuestion(name, qType)
	query.SetEdns0(udpPayloadSize, false)
	timeout := time.Duration(conf.Timeout) * time.Second

	var lastErr *net.DNSError
	for range conf.Attempts {
		for _, server := range conf.Servers {
			if err := contextError(ctx); err != nil {
				return nil, err
			}
			addr := net.JoinHostPort(server, port)
			rsp, err := send(ctx, query, "udp", addr, timeout)
			if rsp != nil && rsp.Truncated {
				rsp, err = send(ctx, query, "tcp", addr, timeout)
			}

			lastErr = &net.DNSError{Name: name, Server: addr}
			var netErr net.Error
			var opErr *net.OpError
			switch {
			case err != nil:
				lastErr.Err = err.Error()
				if errors.As(err, &netErr) && netErr.Timeout() {
					lastErr.IsTimeout = true
				} else {
					lastErr.IsTemporary = errors.As(err, &opErr)
				}
			case rsp.Rcode == dns.RcodeSuccess, rsp.Rcode == dns.RcodeNameError:
				return rsp, nil
			default:
				lastErr.Err = "server answered " + dns.RcodeToString[rsp.Rcode]
				lastErr.IsTemporary = rsp.Rcode == dns.RcodeServerFailure
			}
		}
	}
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	return nil, lastErr
}

func send(ctx context.Context, query *dns.Msg, network, addr string, timeout time.Duration) (*dns.Msg, error) {
	client := dns.Client{Net: network, Timeout: timeout}
	conn, err := client.DialContext(ctx, addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	rsp, _, err := client.ExchangeWithConnContext(ctx, query, conn)
	return rsp, err
}

// contextError also reports a deadline that has passed before the context's timer fired.
func contextError(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func recordAddr(rr dns.RR) (netip.Addr, bool) {
	switch rr := rr.(type) {
	case *dns.A:
		return netip.AddrFromSlice(rr.A.To4())
	case *dns.AAAA:
		return netip.AddrFromSlice(rr.AAAA.To16())
	}
	return netip.Addr{}, false
}

func hostAnswer(addrs []netip.Addr) *addressAnswer {
	answer := &addressAnswer{}
	for _, addr := range addrs {
		if addr.Is4() {
			answer.a.records = append(answer.a.records, &dns.A{Hdr: NewHeader("", dns.TypeA), A: addr.AsSlice()})
		} else {
			answer.aaaa.records = append(answer.aaaa.records, &dns.AAAA{Hdr: NewHeader("", dns.TypeAAAA), AAAA: addr.AsSlice()})
		}
	}
	return answer
}

func (r *Resolver) hostAddrs(name string) ([]netip.Addr, bool) {
	addrs, ok := r.hosts.get(r.hostsFile, r.checkInterval, readHosts)[strings.ToLower(name)]
	return addrs, ok
}

func readHosts(path string) (map[string][]netip.Addr, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	hosts := make(map[string][]netip.Addr)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		addr, err := netip.ParseAddr(fields[0])
		if err != nil {
			continue
		}
		addr = addr.WithZone("").Unmap()
		for _, name := range fields[1:] {
			name = strings.ToLower(strings.TrimSuffix(name, "."))
			hosts[name] = append(hosts[name], addr)
		}
	}
	return hosts, scanner.Err()
}

// clientConfig returns the resolv.conf, with the defaults of a system resolver
// for what is missing. The result is shared and must not be modified.
func (r *Resolver) clientConfig() *dns.ClientConfig {
	if conf := r.config.get(r.resolvConf, r.checkInterval, readClientConfig); conf != nil {
		return conf
	}
	return &dns.ClientConfig{Servers: defaultServers(), Port: "53", Ndots: 1, Timeout: 5, Attempts: 2}
}

func defaultServers() []string {
	return []string{"127.0.0.1", "::1"}
}

func readClientConfig(path string) (*dns.ClientConfig, error) {
	conf, err := dns.ClientConfigFromFile(path)
	if err == nil && len(conf.Servers) == 0 {
		conf.Servers = defaultServers()
	}
	return conf, err
}

// cachedFile holds the parsed content of a file, and reads it again when its
// modification time changes. A file that cannot be read leaves the value as is.
type cachedFile[T any] struct {
	mu      sync.Mutex
	checked time.Time
	modTime time.Time
	value   T
}

func (c *cachedFile[T]) get(path string, interval time.Duration, read func(string) (T, error)) T {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.checked.IsZero() && time.Since(c.checked) < interval {
		return c.value
	}
	c.checked = time.Now()
	st, err := os.Stat(path)
	if err != nil || st.ModTime().Equal(c.modTime) {
		return c.value
	}
	if value, err := read(path); err == nil {
		c.value = value
		c.modTime = st.ModTime()
	}
	return c.value
}
