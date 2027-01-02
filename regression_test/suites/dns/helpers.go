package dns

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
)

// lookupPollTimeout/lookupPollInterval bound how long a DNS resolution check
// (success or failure) is given to converge: right after a connect, or after
// a kubeconfig extension's excludes/mappings takes effect, the daemon's
// resolver may briefly still reflect the prior state. lookupProbeTimeout
// bounds each individual lookup attempt within that poll.
const (
	lookupPollTimeout  = 10 * time.Second
	lookupPollInterval = time.Second
	lookupProbeTimeout = 2 * time.Second
)

// lookupSucceeds reports whether host currently resolves from the test
// process, via net.DefaultResolver.LookupHost: the same path any program on
// the connected host takes, so it proves the daemon's DNS is reachable
// rather than just that the cluster knows the name.
func lookupSucceeds(ctx context.Context, host string) bool {
	lctx, cancel := context.WithTimeout(ctx, lookupProbeTimeout)
	defer cancel()
	_, err := net.DefaultResolver.LookupHost(lctx, host)
	return err == nil
}

// unknownNameLimit is how long the lookup of a name that does not exist may
// take, and unknownNameDeadline is when such a lookup is given up.
const (
	unknownNameLimit    = 2 * time.Second
	unknownNameDeadline = 3 * time.Second
)

// includedNameLimit and includedNameDeadline are the same pair for a name under
// a DNS include suffix, where the workstation's resolver can hold back the query
// that the cluster forwards, so that the lookup ends with the root daemon's
// lookup timeout.
const (
	includedNameLimit    = 8 * time.Second
	includedNameDeadline = 9 * time.Second
)

// The resolvers the root daemon can send a cluster lookup to, as named in its
// log.
const (
	viaManager = "traffic-manager"
	viaAgent   = "traffic-agent"
)

// freshLabel returns a DNS label that no cache holds an answer for.
func freshLabel() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "nx-" + hex.EncodeToString(b)
}

// daemonAsked reports whether the root daemon's log, rotated files included,
// shows that it sent the lookup of name to via, in any letter case.
func daemonAsked(r *rt.Runtime, via, name string) bool {
	needle := bytes.ToLower([]byte(fmt.Sprintf("Using %s for lookup %q", via, name+".")))
	paths, _ := filepath.Glob(filepath.Join(r.LogDir(), "daemon*.log"))
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil && bytes.Contains(bytes.ToLower(data), needle) {
			return true
		}
	}
	return false
}

// logTimeLayout is the layout of the timestamp that starts a line in the root
// daemon's log.
const logTimeLayout = "2006-01-02 15:04:05.0000"

// dnsQuery is an A or AAAA query in the root daemon's log. answered is zero
// when the log shows no answer.
type dnsQuery struct {
	id       string
	qtype    string
	asked    time.Time
	answered time.Time
	result   string
}

// logQueries returns the queries for names that start with label found in the
// root daemon's log, rotated files included.
func logQueries(r *rt.Runtime, label string) []dnsQuery {
	// A query is logged as "ServeDNS <id> <type> <name>" and its answer as
	// "<id> <type> <name> -> <result>".
	re := regexp.MustCompile(`^(\S+ \S+) .*?(ServeDNS)?\s+(\d+) (A|AAAA)\s+` +
		regexp.QuoteMeta(label) + `\.\S*(?: -> (\S+).*)?\s*$`)
	type event struct {
		at                time.Time
		asked             bool
		id, qtype, result string
	}
	var events []event
	paths, _ := filepath.Glob(filepath.Join(r.LogDir(), "daemon*.log"))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for line := range strings.Lines(string(data)) {
			m := re.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
			if m == nil || (m[2] == "") == (m[5] == "") {
				continue
			}
			at, err := time.Parse(logTimeLayout, m[1])
			if err != nil {
				continue
			}
			events = append(events, event{at: at, asked: m[2] != "", id: m[3], qtype: m[4], result: m[5]})
		}
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.at.Compare(b.at) })

	var queries []dnsQuery
	for _, e := range events {
		if e.asked {
			queries = append(queries, dnsQuery{id: e.id, qtype: e.qtype, asked: e.at})
			continue
		}
		i := slices.IndexFunc(queries, func(q dnsQuery) bool {
			return q.id == e.id && q.qtype == e.qtype && q.answered.IsZero()
		})
		if i >= 0 {
			queries[i].answered, queries[i].result = e.at, e.result
		}
	}
	return queries
}

// allAnswered reports whether every query has an answer.
func allAnswered(queries []dnsQuery) bool {
	return !slices.ContainsFunc(queries, func(q dnsQuery) bool { return q.answered.IsZero() })
}

// pollQueries reads the queries for label until done accepts them or timeout
// has passed. The daemon writes its log asynchronously.
func pollQueries(r *rt.Runtime, label string, timeout time.Duration, done func([]dnsQuery) bool) []dnsQuery {
	deadline := time.Now().Add(timeout)
	for {
		queries := logQueries(r, label)
		if done(queries) || time.Now().After(deadline) {
			return queries
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// requireNotFound looks name up once and requires a "not found" answer within
// unknownNameLimit.
func requireNotFound(ctx context.Context, t require.TestingT, lookup func(context.Context) error, name string) {
	requireNotFoundWithin(ctx, t, lookup, name, unknownNameLimit, unknownNameDeadline)
}

// requireNotFoundWithin looks name up once, gives up at deadline, and requires
// a "not found" answer within limit.
func requireNotFoundWithin(
	ctx context.Context,
	t require.TestingT,
	lookup func(context.Context) error,
	name string,
	limit, deadline time.Duration,
) {
	lctx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	start := time.Now()
	err := lookup(lctx)
	elapsed := time.Since(start)
	var dnsErr *net.DNSError
	require.Truef(t, errors.As(err, &dnsErr) && dnsErr.IsNotFound,
		"lookup of %s should fail with not found, got after %s: %v", name, elapsed, err)
	require.Lessf(t, elapsed, limit, "lookup of %s took too long", name)
}

// lookupHost returns a lookup of name's addresses for requireNotFound.
func lookupHost(name string) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := net.DefaultResolver.LookupHost(ctx, name)
		return err
	}
}

// freeDefaultConnection claims the shared default connection fixture (so the
// engine re-provisions it fresh afterwards) and quits whatever daemon is
// running under that identity. A test about to connect under a derived
// kubeconfig (dns.excludes/dns.mappings) must call this first: the host
// (non-docker) connector daemon is a singleton, so switching KUBECONFIG out
// from under an already-memoized default connection would otherwise leave
// that fixture's *Conn pointed at a dead daemon. Mirrors
// suites/connect/lifecycle.go's and suites/namespaces/helpers.go's
// identically named helper (private to those packages, so duplicated here).
func freeDefaultConnection(t *testing.T, ns string) {
	t.Helper()
	conn := rt.Mutate(t, rt.ConnectionFixture(ns))
	conn.Disconnect(t)
}

// getentHosts resolves name via the libc/nsswitch path (`getent hosts`),
// returning the addresses on the first matching line.
func getentHosts(ctx context.Context, name string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "getent", "hosts", name).Output()
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(strings.SplitN(string(out), "\n", 2)[0])
	if len(fields) == 0 {
		return nil, fmt.Errorf("getent hosts %s: empty answer", name)
	}
	return fields[:1], nil
}
