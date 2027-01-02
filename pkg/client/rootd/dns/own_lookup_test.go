package dns

import (
	"context"
	"net"
	"testing"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/dnsproxy"
)

// A cluster cannot be made to send a workstation query with the marked spelling.
func TestServeDNS_ownLookup(t *testing.T) {
	var s *Server
	var sent []string
	ask := func(name string) int {
		w := &recordingWriter{}
		s.ServeDNS(w, new(dns.Msg).SetQuestion(name, dns.TypeA))
		require.Len(t, w.msgs, 1)
		return w.msgs[0].Rcode
	}
	s = NewServer(&client.DNS{IncludeSuffixes: []string{".test"}, RecursionCheck: true}, "default",
		func(_ context.Context, q *dns.Question, _ bool) (dnsproxy.RRs, int, error) {
			sent = append(sent, q.Name)
			if len(sent) == 1 {
				// The cluster forwards the name back while the lookup is in flight.
				assert.Equal(t, dns.RcodeNameError, ask(q.Name))
			}
			return dnsproxy.RRs{&dns.A{Hdr: dnsproxy.NewHeader(q.Name, q.Qtype), A: net.IPv4(10, 0, 0, 1)}}, dns.RcodeSuccess, nil
		})
	s.ctx = t.Context()

	marked, ok := s.mark.apply("host.example.test.")
	require.True(t, ok)

	// With no lookup in flight, the marked spelling is an ordinary query.
	assert.Equal(t, dns.RcodeSuccess, ask(marked))
	assert.Equal(t, []string{marked}, sent)
	assert.False(t, s.marked.returned(marked))
}
