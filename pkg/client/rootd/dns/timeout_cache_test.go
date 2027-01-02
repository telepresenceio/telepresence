package dns

import (
	"context"
	"testing"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/dnsproxy"
)

// A cluster test would need a DNS server on the way back that changes the letter case. The shared
// lookup depends on two queries whose deadlines differ by a fraction of a millisecond.
func TestResolveThruCache_failedLookup(t *testing.T) {
	tests := []struct {
		name    string
		timeout time.Duration
		lookup  func(context.Context) error
		lookups int
	}{
		{"timeout is cached", 20 * time.Millisecond, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, 1},
		{"timeout of a shared lookup is cached", time.Minute, func(context.Context) error {
			return status.Error(codes.DeadlineExceeded, "deadline exceeded")
		}, 1},
		{"cancel is not cached", 20 * time.Millisecond, func(context.Context) error {
			return status.Error(codes.Canceled, "canceled")
		}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookups := 0
			var s *Server
			s = NewServer(&client.DNS{LookupTimeout: tt.timeout}, "default",
				func(ctx context.Context, q *dns.Question, _ bool) (dnsproxy.RRs, int, error) {
					lookups++
					// The lookup outlasts a "not found" answer that lives from its start.
					if dv, ok := s.cache.Load(cacheKey{name: q.Name, qType: q.Qtype}); ok {
						dv.created = dv.created.Add(-negativeCacheTTL)
					}
					return nil, dns.RcodeServerFailure, tt.lookup(ctx)
				})
			s.ctx = t.Context()

			q := &dns.Question{Name: "slow.", Qtype: dns.TypeA, Qclass: dns.ClassINET}
			for range 2 {
				_, rCode, _ := s.resolveThruCache(q)
				assert.Equal(t, dns.RcodeNameError, rCode)
			}
			assert.Equal(t, tt.lookups, lookups)
		})
	}
}
