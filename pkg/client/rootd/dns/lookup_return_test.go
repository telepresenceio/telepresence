package dns

import (
	"context"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/status"

	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/dnsproxy"
)

// A cluster cannot be made to hit these timings on purpose, which is why these are unit tests.
func TestResolveInCluster_returnedLookup(t *testing.T) {
	const name = "host.example.test."
	answer := func(q *dns.Question) (dnsproxy.RRs, int, error) {
		return dnsproxy.RRs{&dns.A{Hdr: dnsproxy.NewHeader(q.Name, q.Qtype), A: net.IPv4(10, 0, 0, 1)}}, dns.RcodeSuccess, nil
	}
	canceled := func(ctx context.Context) (dnsproxy.RRs, int, error) {
		<-ctx.Done()
		return nil, dns.RcodeServerFailure, status.FromContextError(ctx.Err()).Err()
	}

	// newServer returns a server, the marked spelling of name, and the questions sent to the cluster.
	newServer := func(t *testing.T, lookup func(context.Context, *Server, *dns.Question) (dnsproxy.RRs, int, error)) (*Server, string, func() []dns.Question) {
		var mu sync.Mutex
		var sent []dns.Question
		var s *Server
		s = NewServer(&client.DNS{IncludeSuffixes: []string{".test"}, RecursionCheck: true}, "default",
			func(ctx context.Context, q *dns.Question, _ bool) (dnsproxy.RRs, int, error) {
				mu.Lock()
				sent = append(sent, *q)
				mu.Unlock()
				return lookup(ctx, s, q)
			})
		s.ctx = t.Context()
		marked, ok := s.mark.apply(name)
		require.True(t, ok)
		return s, marked, func() []dns.Question {
			mu.Lock()
			defer mu.Unlock()
			return sent
		}
	}
	question := func(qType uint16) *dns.Question {
		return &dns.Question{Name: name, Qtype: qType, Qclass: dns.ClassINET}
	}

	t.Run("early return ends the lookup after the grace period", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, marked, sent := newServer(t, func(ctx context.Context, s *Server, q *dns.Question) (dnsproxy.RRs, int, error) {
				time.Sleep(10 * time.Millisecond)
				assert.True(t, s.marked.returned(q.Name))
				return canceled(ctx)
			})
			start := time.Now()
			_, rCode, err := s.resolveInCluster(t.Context(), question(dns.TypeA))
			assert.NoError(t, err)
			assert.Equal(t, dns.RcodeNameError, rCode)
			assert.Equal(t, returnGracePeriod, time.Since(start))
			time.Sleep(probeDelay)
			synctest.Wait()
			assert.Equal(t, []dns.Question{{Name: marked, Qtype: dns.TypeA, Qclass: dns.ClassINET}}, sent())
		})
	})

	t.Run("answer within the grace period stands", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, _, _ := newServer(t, func(_ context.Context, s *Server, q *dns.Question) (dnsproxy.RRs, int, error) {
				assert.True(t, s.marked.returned(q.Name))
				time.Sleep(returnGracePeriod / 2)
				return answer(q)
			})
			rrs, rCode, err := s.resolveInCluster(t.Context(), question(dns.TypeA))
			assert.NoError(t, err)
			assert.Equal(t, dns.RcodeSuccess, rCode)
			assert.Len(t, rrs, 1)
		})
	})

	t.Run("slow lookups send one probe", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, marked, sent := newServer(t, func(ctx context.Context, _ *Server, _ *dns.Question) (dnsproxy.RRs, int, error) {
				return canceled(ctx)
			})
			var wg sync.WaitGroup
			for _, qType := range []uint16{dns.TypeA, dns.TypeAAAA} {
				wg.Go(func() {
					_, rCode, err := s.resolveInCluster(t.Context(), question(qType))
					assert.NoError(t, err)
					assert.Equal(t, dns.RcodeNameError, rCode)
				})
			}
			time.Sleep(probeDelay + time.Millisecond)
			synctest.Wait()
			questions := sent()
			require.Len(t, questions, 3)
			assert.Equal(t, dns.Question{Name: marked, Qtype: dns.TypeSRV, Qclass: dns.ClassINET}, questions[2])

			start := time.Now()
			assert.True(t, s.marked.returned(marked))
			wg.Wait()
			assert.Zero(t, time.Since(start))
		})
	})

	t.Run("quick answer sends no probe", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s, _, sent := newServer(t, func(_ context.Context, _ *Server, q *dns.Question) (dnsproxy.RRs, int, error) {
				time.Sleep(probeDelay / 2)
				return answer(q)
			})
			_, rCode, err := s.resolveInCluster(t.Context(), question(dns.TypeA))
			assert.NoError(t, err)
			assert.Equal(t, dns.RcodeSuccess, rCode)
			time.Sleep(probeDelay)
			synctest.Wait()
			assert.Len(t, sent(), 1)
		})
	})
}
