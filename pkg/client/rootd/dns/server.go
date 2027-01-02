package dns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	"github.com/puzpuzpuz/xsync/v4"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/telepresenceio/clog"
	rpc "github.com/telepresenceio/telepresence/rpc/v2/daemon"
	"github.com/telepresenceio/telepresence/rpc/v2/manager"
	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/dnsproxy"
	"github.com/telepresenceio/telepresence/v2/pkg/iputil"
	"github.com/telepresenceio/telepresence/v2/pkg/log"
	"github.com/telepresenceio/telepresence/v2/pkg/slice"
	"github.com/telepresenceio/telepresence/v2/pkg/vif"
)

// Resolver resolves a question in the cluster. With clusterOnly, the cluster's resolver must not
// forward the name to its upstream server.
type Resolver func(ctx context.Context, q *dns.Question, clusterOnly bool) (dnsproxy.RRs, int, error)

const (
	// defaultClusterDomain used unless traffic-manager reports otherwise.
	defaultClusterDomain = "cluster.local."

	// sanityCheck is the query used when verifying that a DNS query reaches our DNS server. It should result
	// in an increase of the requestCount but always yield an NXDOMAIN reply.
	santiyCheck    = "jhfweoitnkgyeta." + client.Tel2SubDomain
	santiyCheckDot = santiyCheck + "."

	// dnsTTL is the number of seconds that a found DNS record should be allowed to live in the callers cache. We
	// keep this low to avoid such caching.
	dnsTTL = 4
)

type FallbackPool interface {
	Exchange(context.Context, *dns.Client, *dns.Msg) (*dns.Msg, time.Duration, error)
	RemoteAddr() netip.AddrPort
	LocalAddrs() []netip.AddrPort
	Close()
}

var DefaultExcludeSuffixes = client.DefaultExcludeSuffixes //nolint:gochecknoglobals // constant

type nsAndDomains struct {
	domains   []string
	namespace string
}

// Server is a DNS server which implements the github.com/miekg/dns Handler interface.
type Server struct {
	sync.RWMutex
	client.DNS
	ctx          context.Context // necessary to make logging work in ServeDNS function
	fallbackPool FallbackPool
	requestCount int64
	cache        *xsync.Map[cacheKey, *cacheEntry]

	// Suffixes to immediately drop from the query before processing. This list will always contain the tel2Search domain.
	// The overriding resolver will also add the search path found in /etc/resolv.conf, because that search path is not
	// intended for this resolver and will get reapplied when passing things on to the fallback resolver.
	dropSuffixes []string

	// routes are typically namespaces, accessible using <service-name>.<namespace-name>.
	routes map[string]struct{}

	// search are appended to a query to form new names that are then dispatched to the
	// DNS resolver. The act of appending is not performed by this server, but rather
	// by the system's DNS resolver before calling on this server.
	search []string

	// domains contains the sum of the include-suffixes and routes. It is currently only
	// used by the darwin resolver to keep track of files to add or remove.
	domains map[string]struct{}

	// nsAndDomainsCh receives requests to change the top level domains and the search path.
	nsAndDomainsCh chan nsAndDomains

	// clusterDomain reported by the traffic-manager
	clusterDomain string

	// Function that sends a lookup request to the traffic-manager
	clusterLookup Resolver

	// mark recognizes a lookup by this server that comes back to it.
	mark caseMark

	// marked holds the marked names that are being looked up in the cluster.
	marked nameSet

	// mappingsMap is contains the same mappings as DNS.Mappings but as a map (for performance).
	mappingsMap map[string]string

	// namespaceDomain is the current connected kubernetes namespace suffixed by a dot.
	namespaceDomain string

	readyClose sync.Once

	// ready is closed when the DNS server is fully configured
	ready chan struct{}
}

type cacheEntry struct {
	created time.Time
	answer  dnsproxy.RRs
	rCode   int
	wait    chan struct{}
}

// cacheTTL is the time to live for a found answer in the local DNS cache.
const cacheTTL = 60 * time.Second

// negativeCacheTTL is the time to live for a "no such name" answer in the local DNS cache.
const negativeCacheTTL = 5 * time.Second

// returnGracePeriod is the age at which a lookup whose name has come back is ended with "not found".
const returnGracePeriod = 250 * time.Millisecond

// probeDelay is how long a marked lookup waits before it sends a probe.
const probeDelay = 300 * time.Millisecond

func (dv *cacheEntry) expired() bool {
	ttl := cacheTTL
	select {
	case <-dv.wait:
		if dv.rCode == dns.RcodeNameError {
			ttl = negativeCacheTTL
		}
	default:
		// Still resolving, so rCode must not be read.
	}
	return time.Since(dv.created) > ttl
}

func sliceToLower(ss []string) []string {
	for i, s := range ss {
		ss[i] = strings.ToLower(s)
	}
	return ss
}

// NewServer returns a new dns.Server.
func NewServer(config *client.DNS, namespace string, clusterLookup Resolver) *Server {
	if config == nil {
		config = &client.DNS{}
	}
	if len(config.ExcludeSuffixes) == 0 {
		config.ExcludeSuffixes = DefaultExcludeSuffixes
	}
	if config.LookupTimeout <= 0 {
		config.LookupTimeout = 4 * time.Second
	}
	return &Server{
		DNS:             *config,
		mappingsMap:     mappingsMap(config.Mappings),
		cache:           xsync.NewMap[cacheKey, *cacheEntry](),
		routes:          make(map[string]struct{}),
		domains:         make(map[string]struct{}),
		dropSuffixes:    []string{tel2SubDomainDot},
		search:          []string{client.Tel2SubDomain},
		nsAndDomainsCh:  make(chan nsAndDomains, 5),
		clusterDomain:   defaultClusterDomain,
		namespaceDomain: namespace + ".",
		clusterLookup:   clusterLookup,
		mark:            newCaseMark(),
		ready:           make(chan struct{}),
	}
}

// tel2SubDomain helps differentiate between single label and qualified DNS queries.
//
// Dealing with single label names is tricky because what we really want is to receive the
// name and then forward it verbatim to the DNS resolver in the cluster so that it can
// add whatever search paths to it that it sees fit, but in order to receive single name
// queries in the first place, our DNS resolver must have a search path that adds a domain
// that the DNS system knows that we will handle.
//
// Example flow:
// The user queries for the name "alpha". The DNS system on the host tries the search path
// of our DNS resolver which contains "tel2-search" and creates the name "alpha.tel2-search".
// The DNS system now discovers that our DNS resolver handles that domain, so we receive
// the query. We then strip the "tel2-search" and send the original single label name to the
// cluster, and we add it back before we forward the reply.
const (
	tel2SubDomainDot = client.Tel2SubDomain + "."
)

// excludePrefixes are prefixes for name queries that we just want to respond NXNAME to
// without dispatching them to the cluster.
//
//nolint:gochecknoglobals // constant
var excludePrefixes = []string{
	"wpad.",
	"_grpc_config.",
	"lb._dns-sd.",
	"db._dns-sd.",
	"b._dns-sd.",
	"win11-vb.",
	"dc.msdcs.",
	"_ldap._tcp.dc._msdcs.",
}

var (
	localhostIPv4 = net.IP{127, 0, 0, 1}                                   //nolint:gochecknoglobals // constant
	localhostIPv6 = net.IP{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1} //nolint:gochecknoglobals // constant
)

// nameKind tells whether, and why, a name is sent to the cluster.
type nameKind int

const (
	localName   nameKind = iota // never sent to the cluster
	clusterName                 // belongs to the cluster
	outsideName                 // sent to the cluster, and may be resolved by the cluster's upstream DNS
)

// includedKind is the kind of a name that a cluster rule includes. An include-suffix wins.
func (s *Server) includedKind(name string) nameKind {
	for _, sfx := range s.IncludeSuffixes {
		if strings.HasSuffix(name, sfx) {
			return outsideName
		}
	}
	return clusterName
}

func (s *Server) classifyName(query string) nameKind {
	for _, pf := range excludePrefixes {
		if strings.HasPrefix(query, pf) {
			clog.Debugf(s.ctx, `Cluster DNS excluded by exclude-prefix %q for name %q`, pf, query)
			return localName
		}
	}
	name := query[:len(query)-1] // skip last dot

	if s.isExcluded(name) {
		// Reject any host explicitly added to the exclude list.
		clog.Debugf(s.ctx, "Cluster DNS explicitly excluded for name %q", name)
		return localName
	}

	if !strings.ContainsRune(name, '.') {
		// Single label names are always included.
		clog.Debugf(s.ctx, "Cluster DNS included for single label name %q", name)
		return s.includedKind(name)
	}

	// Skip configured exclude-suffixes unless also matched by an include-suffix
	// that is longer (i.e. more specific).
	suffixExcluded := func(n string) (included, excluded bool) {
		for _, es := range s.ExcludeSuffixes {
			if strings.HasSuffix(n, es) {
				// Exclude unless more specific include.
				for _, is := range s.IncludeSuffixes {
					if len(is) >= len(es) && strings.HasSuffix(n, is) {
						clog.Debugf(s.ctx,
							"Cluster DNS included by include-suffix %q (overriding exclude-suffix %q) for name %q", is, es, n)
						return true, false
					}
				}
				clog.Debugf(s.ctx, "Cluster DNS excluded by exclude-suffix %q for name %q", es, n)
				return false, true
			}
		}
		return false, false
	}

	if include, exclude := suffixExcluded(name); include {
		return outsideName
	} else if exclude {
		return localName
	}

	// Always include configured search paths
	ln := len(name)
	for _, sfx := range s.search {
		li := ln - len(sfx) - 1
		if li > 0 && name[li] == '.' && strings.HasSuffix(name, sfx) {
			if include, exclude := suffixExcluded(name[:li]); include {
				return outsideName
			} else if exclude {
				return localName
			}
			clog.Debugf(s.ctx, "Cluster DNS included by search %q of name %q", sfx, name)
			return s.includedKind(name)
		}
	}

	// Always include configured routes
	for sfx := range s.routes {
		li := ln - len(sfx) - 1
		if li > 0 && name[li] == '.' && strings.HasSuffix(name, sfx) {
			if include, exclude := suffixExcluded(name[:li]); include {
				return outsideName
			} else if exclude {
				return localName
			}
			clog.Debugf(s.ctx, "Cluster DNS included by namespace %q of name %q", sfx, name)
			return s.includedKind(name)
		}
	}

	// Always include queries for the cluster domain.
	if strings.HasSuffix(query, "."+s.clusterDomain) {
		clog.Debugf(s.ctx, "Cluster DNS included by cluster domain %q of name %q", s.clusterDomain, name)
		return s.includedKind(name)
	}

	// Always include configured includeSuffixes
	for _, sfx := range s.IncludeSuffixes {
		if strings.HasSuffix(name, sfx) {
			if sfx[0] == '.' {
				if include, exclude := suffixExcluded(strings.TrimSuffix(name, sfx)); include {
					return outsideName
				} else if exclude {
					return localName
				}
			}
			clog.Debugf(s.ctx,
				"Cluster DNS included by include-suffix %q for name %q", sfx, name)
			return outsideName
		}
	}

	clog.Debugf(s.ctx, "Cluster DNS excluded for name %q. No inclusion rule was matched", name)
	return localName
}

func (s *Server) isExcluded(name string) bool {
	if slice.Contains(s.Excludes, name) {
		return true
	}

	// When intercepting, this function will potentially receive the hostname of any search param, so their
	// unqualified hostname should be evaluated too.
	qLen := len(name)
	for _, sp := range s.search {
		if strings.HasSuffix(name, "."+sp) && slice.Contains(s.Excludes, name[:qLen-len(sp)-1]) {
			return true
		}
	}
	return false
}

func (s *Server) isDomainExcluded(name string) bool {
	return slices.Contains(s.ExcludeSuffixes, "."+name)
}

func (s *Server) resolveInCluster(c context.Context, q *dns.Question) (result dnsproxy.RRs, rCode int, err error) {
	query := q.Name
	if query == "localhost." {
		// BUG(lukeshu): I have no idea why a lookup
		// for localhost even makes it to here on my
		// home WiFi when connecting to a k3sctl
		// cluster (but not a kubernaut.io cluster).
		// But it does, so I need this in order to be
		// productive at home.  We should really
		// root-cause this, because it's weird.
		hdr := dns.RR_Header{
			Name:   q.Name,
			Rrtype: q.Qtype,
			Class:  q.Qclass,
		}
		switch q.Qtype {
		case dns.TypeA:
			return dnsproxy.RRs{&dns.A{
				Hdr: hdr,
				A:   localhostIPv4,
			}}, dns.RcodeSuccess, nil
		case dns.TypeAAAA:
			return dnsproxy.RRs{&dns.AAAA{
				Hdr:  hdr,
				AAAA: localhostIPv6,
			}}, dns.RcodeSuccess, nil
		default:
			return nil, dns.RcodeNameError, nil
		}
	}

	kind := s.classifyName(query)
	if kind == localName {
		return nil, dns.RcodeNameError, nil
	}

	// Give the cluster lookup a reasonable timeout.
	c, cancel := context.WithTimeout(c, s.LookupTimeout)
	defer cancel()

	// The cluster may forward an outside name back to this server.
	sent := q
	var returned <-chan struct{}
	if s.RecursionCheck && kind == outsideName && !strings.HasSuffix(query, ".arpa.") {
		if marked, ok := s.mark.apply(query); ok {
			sent = &dns.Question{Name: marked, Qtype: q.Qtype, Qclass: q.Qclass}
			start := time.Now()
			returned = s.marked.add(marked)
			defer s.marked.remove(marked)
			var endLookup context.CancelFunc
			c, endLookup = context.WithCancel(c)
			defer endLookup()
			go s.watchReturn(c, endLookup, sent, returned, start)
		}
	}

	result, rCode, err = s.clusterLookup(c, sent, kind == clusterName && s.RecursionCheck)
	if err != nil {
		canceled := errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled
		switch {
		case canceled && isClosed(returned):
			return nil, dns.RcodeNameError, nil
		case errors.Is(err, context.DeadlineExceeded), status.Code(err) == codes.DeadlineExceeded:
			// A lookup shared with another query can time out before c expires.
			return nil, dns.RcodeNameError, context.DeadlineExceeded
		case canceled:
			rCode = dns.RcodeNameError
		default:
			clog.Errorf(s.ctx, "Error resolving %q in cluster: %T %v", query, err, err)
		}
		return nil, rCode, client.CheckTimeout(c, err)
	}
	if sent != q {
		result = renamed(result, query)
	}

	// Keep the TTLs of requests resolved in the cluster low. We
	// cache them locally anyway, but our cache is flushed when things are
	// intercepted or the namespaces change.
	for _, rr := range result {
		if h := rr.Header(); h != nil {
			h.Ttl = dnsTTL
		}
	}
	return result, rCode, nil
}

// watchReturn ends the marked lookup of q when its name has come back, and probes for that
// return when the lookup is slow. It returns when ctx is done.
func (s *Server) watchReturn(ctx context.Context, endLookup context.CancelFunc, q *dns.Question, returned <-chan struct{}, start time.Time) {
	probe := time.NewTimer(probeDelay)
	defer probe.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-probe.C:
			if ctx.Err() == nil && s.marked.claimProbe(q.Name) {
				// A record type that no program is likely to be waiting for. Only the return of the
				// probe matters, not its result.
				qType := dns.TypeSRV
				if q.Qtype == dns.TypeSRV {
					qType = dns.TypeTXT
				}
				go func() {
					_, _, _ = s.clusterLookup(ctx, &dns.Question{Name: q.Name, Qtype: qType, Qclass: q.Qclass}, false)
				}()
			}
		case <-returned:
			select {
			case <-ctx.Done():
			case <-time.After(time.Until(start.Add(returnGracePeriod))):
				endLookup()
			}
			return
		}
	}
}

// renamed returns copies of rrs where an owner name that only differs from name in letter case is
// replaced by name. The records of a lookup are shared between its callers.
func renamed(rrs dnsproxy.RRs, name string) dnsproxy.RRs {
	cp := make(dnsproxy.RRs, len(rrs))
	for i, rr := range rrs {
		rr = dns.Copy(rr)
		if h := rr.Header(); strings.EqualFold(h.Name, name) {
			h.Name = name
		}
		cp[i] = rr
	}
	return cp
}

func (s *Server) GetConfig() *client.DNS {
	var d client.DNS
	s.RLock()
	d = s.DNS
	s.RUnlock()
	return &d
}

func (s *Server) Ready() <-chan struct{} {
	return s.ready
}

func (s *Server) Stop() {
	// Close s.ready unless it's already closed
	s.readyClose.Do(func() { close(s.ready) })
}

func (s *Server) SetClusterDNS(c context.Context, dns *manager.DNS, vifDNS netip.AddrPort) error {
	if dns != nil && !ValidName(dns.ClusterDomain, false) {
		return fmt.Errorf("invalid cluster domain %q", dns.ClusterDomain)
	}
	s.Lock()
	defer s.Unlock()
	if !s.VIFAddress.IsValid() {
		s.VIFAddress = vifDNS
	}
	if dns != nil {
		if slices.Equal(s.ExcludeSuffixes, DefaultExcludeSuffixes) && len(dns.ExcludeSuffixes) > 0 {
			s.ExcludeSuffixes = sliceToLower(ValidNames(c, "exclude suffix", dns.ExcludeSuffixes, true))
		}
		if len(s.IncludeSuffixes) == 0 {
			s.IncludeSuffixes = sliceToLower(ValidNames(c, "include suffix", dns.IncludeSuffixes, true))
		}
		s.clusterDomain = strings.ToLower(dns.ClusterDomain)
	}
	return nil
}

// SetTopLevelDomainsAndSearchPath updates the DNS top level domains and the search path used by the resolver.
func (s *Server) SetTopLevelDomainsAndSearchPath(ctx context.Context, domains []string, namespace string) {
	domains = ValidNames(ctx, "top level domain", domains, false)
	if namespace != "" && !ValidName(namespace, false) {
		clog.Warnf(ctx, "Ignoring invalid namespace %q", namespace)
		namespace = ""
	}
	das := nsAndDomains{
		domains:   domains,
		namespace: namespace,
	}
	select {
	case <-ctx.Done():
	case s.nsAndDomainsCh <- das:
	}
}

func (s *Server) purgeRecordsFromCache(keyName string) {
	keyName = strings.TrimSuffix(keyName, ".") + "."
	for _, qType := range []uint16{dns.TypeA, dns.TypeAAAA} {
		s.cache.Delete(cacheKey{name: keyName, qType: qType})
	}
}

// SetExcludes sets the excludes list in the config.
func (s *Server) SetExcludes(excludes []string) {
	for i, e := range excludes {
		excludes[i] = strings.ToLower(e)
	}
	s.Lock()
	oldExcludes := s.Excludes
	s.Excludes = excludes
	s.Unlock()

	for _, e := range slice.AppendUnique(oldExcludes, excludes...) {
		s.purgeRecordsFromCache(e)
	}
}

func mappingsMap(mappings []*client.DNSMapping) map[string]string {
	if l := len(mappings); l > 0 {
		mm := make(map[string]string, l)
		for _, m := range mappings {
			al := m.AliasFor
			if _, err := netip.ParseAddr(al); err != nil {
				al += "."
			}
			mm[strings.ToLower(m.Name+".")] = strings.ToLower(al)
		}
		return mm
	}
	return nil
}

// SetMappings sets the Mappings list in the config.
func (s *Server) SetMappings(mappings []*rpc.DNSMapping) {
	ml := client.MappingsFromRPC(mappings)
	mm := mappingsMap(ml)
	s.Lock()
	s.Mappings = ml
	s.mappingsMap = mm
	s.Unlock()

	// Flush the mappings.
	for n := range mm {
		s.purgeRecordsFromCache(n)
	}
}

func newLocalUDPListener(c context.Context) (net.PacketConn, error) {
	lc := &net.ListenConfig{}
	return lc.ListenPacket(c, "udp", "127.0.0.1:0")
}

func (s *Server) processSearchPaths(g log.Group, processor func(context.Context, vif.Device) error, dev vif.Device) {
	g.Go("SearchPaths", func(c context.Context) error {
		prevDas := nsAndDomains{
			domains:   []string{},
			namespace: "",
		}
		unchanged := func(das nsAndDomains) bool {
			return das.namespace == prevDas.namespace && slices.Equal(das.domains, prevDas.domains)
		}

		first := true
		for {
			select {
			case <-c.Done():
				return nil
			case das := <-s.nsAndDomainsCh:
				// Only interested in the last one, and only if it differs
				if len(s.nsAndDomainsCh) > 0 || unchanged(das) {
					continue
				}
				prevDas = das

				routes := make(map[string]struct{}, len(das.domains))
				for _, domain := range das.domains {
					if domain != "" && !s.isDomainExcluded(domain) {
						routes[domain] = struct{}{}
					}
				}
				if !s.isDomainExcluded("svc") {
					routes["svc"] = struct{}{}
				}
				s.Lock()
				s.routes = routes

				// The connected namespace must be included as a search path for the cases
				// where it's up to the traffic-manager to resolve. It cannot resolve a single
				// label name intended for other namespaces.
				s.search = []string{client.Tel2SubDomain}
				if das.namespace != "" {
					s.search = append(s.search, das.namespace)
				}
				s.Unlock()

				if err := processor(c, dev); err != nil {
					return err
				}
				if first {
					first = false
					time.AfterFunc(2*time.Second, func() {
						s.readyClose.Do(func() { close(s.ready) })
					})
				}
			}
		}
	})
}

func (s *Server) flushDNS() {
	s.cache.Clear()
}

// Flush discards all cached DNS resolutions, forcing subsequent queries to be resolved anew. It is
// called when the agent set changes, because a workload - and therefore its Service's ClusterIP -
// may have been recreated, which would otherwise leave a stale name-to-address mapping in the cache
// for up to cacheTTL.
func (s *Server) Flush() {
	s.flushDNS()
}

// splitToUDPAddr splits the given address into an address and port. It's
// an error if the address is based on a hostname rather than an IP.
func splitToUDPAddr(netAddr net.Addr) (netip.AddrPort, error) {
	return iputil.SplitToIPPort(netAddr)
}

// RequestCount returns the number of requests that this server has received.
func (s *Server) RequestCount() int {
	return int(atomic.LoadInt64(&s.requestCount))
}

func copyRRs(rrs dnsproxy.RRs, qTypes []uint16) (cp, others dnsproxy.RRs) {
	if len(rrs) == 0 {
		return rrs, nil
	}
	cp = make(dnsproxy.RRs, 0, len(rrs))
	others = make(dnsproxy.RRs, 0, len(rrs))
	for _, rr := range rrs {
		if slice.Contains(qTypes, rr.Header().Rrtype) {
			cp = append(cp, dns.Copy(rr))
		} else {
			others = append(others, dns.Copy(rr))
		}
	}
	return cp, others
}

type cacheKey struct {
	name  string
	qType uint16
}

func (c *cacheKey) String() string {
	return fmt.Sprintf("%s %s", dns.TypeToString[c.qType], c.name)
}

func (s *Server) isNameCachedWithSuccess(q *dns.Question) bool {
	cKey := cacheKey{qType: dns.TypeNone}
	switch q.Qtype {
	case dns.TypeAAAA:
		cKey.qType = dns.TypeA
	case dns.TypeA:
		cKey.qType = dns.TypeAAAA
	default:
		return false
	}

	names := []string{q.Name}
	if strings.HasSuffix(q.Name, s.namespaceDomain) {
		names = append(names, strings.TrimSuffix(q.Name, s.namespaceDomain))
	}
	for _, name := range names {
		cKey.name = name
		clog.Debugf(s.ctx, "checking if name %q is cached with success", name)
		if aRec, ok := s.cache.Load(cKey); ok {
			// The name is OK, but there were no records
			select {
			case <-aRec.wait:
				clog.Debugf(s.ctx, "found %q cached with %s", name, dns.RcodeToString[aRec.rCode])
				if aRec.rCode == dns.RcodeSuccess {
					return true
				}
			default:
			}
		}
	}
	return false
}

// resolveThruCache resolves the given query by first performing a cache lookup. If a cached
// entry is found that hasn't expired, it's returned. If not, this function will call
// resolveQuery() to resolve and store in the case.
func (s *Server) resolveThruCache(q *dns.Question) (answer dnsproxy.RRs, rCode int, err error) {
	key := cacheKey{name: q.Name, qType: q.Qtype}
	found := false
	dv, _ := s.cache.Compute(key, func(dv *cacheEntry, loaded bool) (newValue *cacheEntry, op xsync.ComputeOp) {
		if loaded && !dv.expired() {
			found = true
			return dv, xsync.CancelOp
		}
		return &cacheEntry{wait: make(chan struct{}), created: time.Now(), rCode: -1}, xsync.UpdateOp
	})
	if found {
		<-dv.wait
		return dv.answer, dv.rCode, nil
	}
	defer close(dv.wait)
	defer func() {
		if p := recover(); p != nil {
			// Waiting callers must not see the initial result.
			dv.answer, dv.rCode = nil, dns.RcodeServerFailure
			s.cache.Compute(key, func(old *cacheEntry, loaded bool) (*cacheEntry, xsync.ComputeOp) {
				if loaded && old == dv {
					return nil, xsync.DeleteOp
				}
				return old, xsync.CancelOp
			})
			panic(p)
		}
	}()

	answer, rCode, err = s.resolveInCluster(s.ctx, q)
	timedOut := errors.Is(err, context.DeadlineExceeded)
	if err != nil {
		clog.Debugf(s.ctx, "cache lookup failed for %s %s: %v", dns.TypeToString[q.Qtype], q.Name, err)
		if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.Canceled {
			rCode = dns.RcodeNameError
		}
	}

	defer func() {
		switch {
		case timedOut && rCode == dns.RcodeNameError:
			s.cacheTimeout(key, dv)
		case err != nil || rCode != dns.RcodeSuccess && rCode != dns.RcodeNameError:
			// We don't cache other types of errors because they might be caused by recoverable network glitches.
			s.cache.Delete(key)
		}
	}()

	if rCode != dns.RcodeSuccess && s.isNameCachedWithSuccess(q) {
		err = nil
		rCode = dns.RcodeSuccess
	}

	qTypes := []uint16{q.Qtype}
	if q.Qtype != dns.TypeCNAME {
		// Allow additional CNAME records if they are present.
		for _, rr := range dv.answer {
			if rr.Header().Rrtype == dns.TypeCNAME {
				qTypes = append(qTypes, dns.TypeCNAME)
				break
			}
		}
	}

	answer, others := copyRRs(answer, qTypes)
	answer = answer.PruneEmptyNames()
	dv.answer = answer
	dv.rCode = rCode
	if rCode == dns.RcodeSuccess {
		for _, rr := range others {
			// Those should be cached as well.
			qType := rr.Header().Rrtype
			key := cacheKey{name: rr.Header().Name, qType: qType}
			rrs := dnsproxy.RRs{}
			if !dnsproxy.IsEmptyName(rr) {
				rrs = append(rrs, rr)
			}
			s.cache.Compute(key, func(oldValue *cacheEntry, loaded bool) (newValue *cacheEntry, op xsync.ComputeOp) {
				if loaded {
					oldValue.answer = rrs
					oldValue.rCode = rCode
					return oldValue, xsync.CancelOp
				}
				ce := &cacheEntry{wait: make(chan struct{}), created: time.Now(), answer: rrs, rCode: rCode}
				close(ce.wait)
				return ce, xsync.UpdateOp
			})
		}
	}
	return answer, rCode, err
}

// cacheTimeout replaces the entry of a timed out lookup with a "no such name" answer that lives
// from now, so that repeats of the name don't start new lookups. A cluster that forwards the name
// back to this server without its letter case would otherwise loop.
func (s *Server) cacheTimeout(key cacheKey, dv *cacheEntry) {
	ce := &cacheEntry{wait: make(chan struct{}), created: time.Now(), rCode: dns.RcodeNameError}
	close(ce.wait)
	s.cache.Compute(key, func(old *cacheEntry, loaded bool) (*cacheEntry, xsync.ComputeOp) {
		if loaded && old == dv {
			return ce, xsync.UpdateOp
		}
		return old, xsync.CancelOp
	})
}

// dfs is a func that implements the fmt.Stringer interface. Used in log statements to ensure
// that the function isn't evaluated until the log output is formatted (which will happen only
// if the given loglevel is enabled).
type dfs func() string

func (d dfs) String() string {
	return d()
}

func localHostReply(q *dns.Question) dnsproxy.RRs {
	switch q.Qtype {
	case dns.TypeA:
		return dnsproxy.RRs{&dns.A{
			Hdr: dns.RR_Header{
				Name:   q.Name,
				Rrtype: q.Qtype,
				Class:  q.Qclass,
			},
			A: localhostIPv4,
		}}
	case dns.TypeAAAA:
		return dnsproxy.RRs{&dns.AAAA{
			Hdr: dns.RR_Header{
				Name:   q.Name,
				Rrtype: q.Qtype,
				Class:  q.Qclass,
			},
			AAAA: localhostIPv6,
		}}
	default:
		return nil
	}
}

// ServeDNS is an implementation of github.com/miekg/dns Handler.ServeDNS.
func (s *Server) ServeDNS(w dns.ResponseWriter, r *dns.Msg) {
	c := s.ctx
	atomic.AddInt64(&s.requestCount, 1)

	if len(r.Question) == 0 {
		clog.Debugf(c, "ServeDNS %5d dropping message without a question", r.Id)
		reply := new(dns.Msg)
		reply.SetRcode(r, dns.RcodeFormatError)
		_ = w.WriteMsg(reply)
		return
	}
	q := &r.Question[0]
	qts := dns.TypeToString[q.Qtype]
	clog.Debugf(c, "ServeDNS %5d %-6s %s", r.Id, qts, q.Name)

	msg := new(dns.Msg)
	var pfx dfs = func() string { return "" }
	var txt dfs = func() string { return "" }
	var rct dfs = func() string { return dns.RcodeToString[msg.Rcode] }

	defer func() {
		clog.Debugf(c, "%s%5d %-6s %s -> %s %s", pfx, r.Id, qts, q.Name, rct, txt)
		_ = w.WriteMsg(msg)

		// Closing the response tells the DNS service to terminate
		if c.Err() != nil {
			_ = w.Close()
		}
	}()

	defer func() {
		if p := recover(); p != nil {
			clog.Errorf(c, "panic in ServeDNS for %s %s: %v\n%s", qts, q.Name, p, debug.Stack())
			msg.SetRcode(r, dns.RcodeServerFailure)
		}
	}()

	// The sanity-check query is sent during the configuration phase of the DNS server and then
	// never again. It must reply with localhost.
	//
	// NOTE! The sanity-check will always use the tel2-search subdomain, so the check made here
	//       must be made before the tel2-search is removed.
	if q.Name == santiyCheckDot {
		answer := localHostReply(q)
		if answer == nil {
			msg.SetRcode(r, dns.RcodeNotImplemented)
			return
		}
		msg.SetReply(r)
		msg.Answer = answer
		msg.Authoritative = true
		txt = func() string { return answer.String() }
		clog.Debug(c, "sanity-check OK")
		return
	}

	// A marked name that is being looked up is that lookup, forwarded back by the cluster. "Not found" ends it.
	if s.RecursionCheck && s.marked.returned(q.Name) {
		msg.SetRcode(r, dns.RcodeNameError)
		txt = func() string { return "own lookup returned" }
		return
	}

	if !dnsproxy.SupportedType(q.Qtype) {
		msg.SetRcode(r, dns.RcodeNotImplemented)
		return
	}

	// We make changes to the query name, so we better restore it prior to writing an
	// answer back, or the caller will get confused.
	origName := q.Name
	defer func() {
		qs := msg.Question
		if len(qs) > 0 {
			mq := &qs[0] // Important to use a pointer here. We don't want to change a by-value copied struct.
			if mq.Name == q.Name {
				mq.Name = origName
			}
		}
		for _, rr := range msg.Answer {
			h := rr.Header()
			if h.Name == q.Name {
				h.Name = origName
			}
		}
		q.Name = origName
	}()

	// We're all about lowercase in here
	q.Name = strings.ToLower(origName)

	// The tel2SubDomain serves one purpose and one purpose alone. It's there to coerce the
	// system DNS resolver to direct requests to this resolver. The system configuration to
	// make this happen varies depending on OS, but the purpose is always the same. Given that,
	// the first step in the resolution is to remove this domain-suffix if it exists.
	ln := len(q.Name)
	for _, dropSuffix := range s.dropSuffixes {
		if strings.HasSuffix(q.Name, dropSuffix) {
			// Remove the suffix and ensure that the name still ends
			// with a dot after the removal. If it doesn't, then this
			// was not really a domain suffix but rather a partial
			// domain name.
			n := q.Name[:ln-len(dropSuffix)]
			if last := len(n) - 1; last > 0 && n[last] == '.' {
				q.Name = n
				break
			}
		}
	}

	var answer dnsproxy.RRs
	var rCode int
	var err error

	switch q.Qtype {
	case dns.TypeA, dns.TypeAAAA, dns.TypeCNAME:
		if strings.Contains(q.Name, tel2SubDomainDot) {
			// This is a bogus name because it has some domain after
			// the tel2-search domain. Should normally never happen, but
			// will happen if someone queries for the tel2-search domain
			// as a single label name.
			msg.SetRcode(r, dns.RcodeNameError)
			return
		}

		// try and resolve any mappings before consulting the cache, so that mapping hits don't
		// end up in the cache.
		answer, rCode, err = s.resolveMapping(q)
		if err == errNoMapping {
			answer, rCode, err = s.resolveThruCache(q)
		}
	case dns.TypePTR:
		// Respond with cluster domain if the queried IP is the IP of this DNS server.
		if ip, err := dnsproxy.PtrAddress(q.Name); err == nil && ip == s.VIFAddress.Addr() {
			answer = dnsproxy.RRs{
				&dns.PTR{
					Hdr: dnsproxy.NewHeader(q.Name, q.Qtype),
					Ptr: s.clusterDomain,
				},
			}
			rCode = dns.RcodeSuccess
			break
		}
		fallthrough
	default:
		answer, rCode, err = s.resolveThruCache(q)
	}

	if err == nil && rCode == dns.RcodeSuccess {
		msg.SetReply(r)
		msg.Answer = answer
		msg.Authoritative = true
		msg.RecursionAvailable = s.fallbackPool != nil
		txt = func() string { return answer.String() }
		return
	}

	// Queries for names in the cluster domain or the tel2-search domain are not dispatched to the
	// fallback DNS-server.
	s.RLock()
	cd := s.clusterDomain
	s.RUnlock()
	if s.fallbackPool == nil ||
		strings.HasSuffix(q.Name, cd) ||
		strings.HasSuffix(origName, tel2SubDomainDot) {
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				txt = func() string { return "timeout" }
			} else {
				txt = err.Error
			}
		}
		msg.SetRcode(r, rCode)
	} else {
		// Use the original query name when sending things to the fallback resolver.
		q.Name = origName
		pfx = func() string { return fmt.Sprintf("(%s) ", s.fallbackPool.RemoteAddr()) }
		msg, txt = s.fallbackExchange(c, msg, r)
	}
}

func (s *Server) fallbackExchange(c context.Context, msg, r *dns.Msg) (*dns.Msg, func() string) {
	dc := &dns.Client{Net: "udp", Timeout: s.LookupTimeout}
	poolMsg, _, err := s.fallbackPool.Exchange(c, dc, r)
	var txt func() string
	if err != nil {
		rCode := dns.RcodeServerFailure
		txt = err.Error
		if netErr, ok := err.(net.Error); ok {
			switch {
			case netErr.Timeout():
				txt = func() string { return "timeout" }
			case netErr.Temporary(): //nolint:staticcheck // err.Temporary is deprecated
				rCode = dns.RcodeRefused
			default:
			}
		}
		msg.SetRcode(r, rCode)
	} else {
		msg = poolMsg
		msg.RecursionAvailable = true
		txt = func() string { return dnsproxy.RRs(msg.Answer).String() }
	}
	return msg, txt
}

var errNoMapping = errors.New("no mapping") //nolint:gochecknoglobals // constant

func (s *Server) resolveMapping(q *dns.Question) (dnsproxy.RRs, int, error) {
	switch q.Qtype {
	case dns.TypeA, dns.TypeAAAA, dns.TypeCNAME:
	default:
		return nil, dns.RcodeNameError, errNoMapping
	}

	s.RLock()
	mappingAlias, ok := s.mappingsMap[q.Name]
	s.RUnlock()

	if !ok {
		return nil, dns.RcodeNameError, errNoMapping
	}
	if ip, err := netip.ParseAddr(mappingAlias); err == nil {
		// The name resolves to an A or AAAA record known by this DNS server.
		var rrs dnsproxy.RRs
		if q.Qtype == dns.TypeA && ip.Is4() {
			rrs = dnsproxy.RRs{&dns.A{
				Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: dnsTTL},
				A:   ip.AsSlice(),
			}}
		} else if q.Qtype == dns.TypeAAAA && ip.Is6() {
			rrs = dnsproxy.RRs{&dns.AAAA{
				Hdr:  dns.RR_Header{Name: q.Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: dnsTTL},
				AAAA: ip.AsSlice(),
			}}
		}
		return rrs, dns.RcodeSuccess, nil
	}

	cnameRRs := dnsproxy.RRs{&dns.CNAME{
		Hdr:    dns.RR_Header{Name: q.Name, Rrtype: dns.TypeCNAME, Class: dns.ClassINET, Ttl: dnsTTL},
		Target: mappingAlias,
	}}

	if q.Qtype == dns.TypeCNAME {
		// A query for the CNAME must only return the CNAME.
		return cnameRRs, dns.RcodeSuccess, nil
	}

	// A query for an A or AAAA must resolve the CNAME and then return both the result and the
	// CNAME that resolved to it.
	answer, rCode, err := s.resolveThruCache(&dns.Question{
		Name:   mappingAlias,
		Qtype:  q.Qtype,
		Qclass: q.Qclass,
	})
	if err == nil {
		answer = append(cnameRRs, answer...)
	}
	return answer, rCode, err
}

// Run starts the DNS server(s) and waits for them to end.
func (s *Server) Run(c context.Context, initDone chan<- struct{}, listeners []net.PacketConn, fallbackPool FallbackPool) error {
	s.ctx = c
	s.fallbackPool = fallbackPool
	g := log.NewGroup(c)
	for _, listener := range listeners {
		srv := &dns.Server{PacketConn: listener, Handler: s, ReadTimeout: time.Second}
		g.Go(listener.LocalAddr().String(), func(c context.Context) error {
			go func() {
				<-c.Done()
				clog.Debugf(c, "Shutting down DNS server")
				_ = srv.ShutdownContext(c)
			}()
			return srv.ActivateAndServe()
		})
	}
	close(initDone)
	return g.Wait()
}
