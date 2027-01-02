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

// A cluster test would need a DNS server on the way back that changes the letter case.
func TestResolveThruCache_failedLookup(t *testing.T) {
	tests := []struct {
		name    string
		lookup  func(context.Context) error
		lookups int
	}{
		{"timeout is cached", func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, 1},
		{"cancel is not cached", func(context.Context) error {
			return status.Error(codes.Canceled, "canceled")
		}, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lookups := 0
			s := NewServer(&client.DNS{LookupTimeout: 20 * time.Millisecond}, "default",
				func(ctx context.Context, _ *dns.Question, _ bool) (dnsproxy.RRs, int, error) {
					lookups++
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
