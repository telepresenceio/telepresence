package dns

import (
	"context"
	"testing"

	"github.com/miekg/dns"
	"github.com/stretchr/testify/assert"

	"github.com/telepresenceio/telepresence/v2/pkg/client"
	"github.com/telepresenceio/telepresence/v2/pkg/dnsproxy"
)

// A cluster test cannot show which names were sent with clusterOnly.
func TestClassifyName(t *testing.T) {
	tests := []struct {
		name  string
		query string
		kind  nameKind
	}{
		{"exclude prefix", "wpad.blue.", localName},
		{"excluded name", "hidden.blue.", localName},
		{"exclude suffix", "example.com.", localName},
		{"no rule", "foo.example.", localName},
		{"single label", "foo.", clusterName},
		{"search domain", "foo.default.", clusterName},
		{"mapped namespace", "foo.blue.", clusterName},
		{"mapped namespace svc", "foo.blue.svc.", clusterName},
		{"cluster domain", "foo.blue.svc.cluster.local.", clusterName},
		{"include suffix", "db.private.", outsideName},
		{"include suffix overrides exclude suffix", "api.internal.com.", outsideName},
		{"include suffix wins over single label", "shortdb.", outsideName},
		{"include suffix wins over search domain", "db.corp.default.", outsideName},
		{"include suffix wins over namespace", "db.corp.blue.", outsideName},
		{"include suffix wins over cluster domain", "foo.mesh.cluster.local.", outsideName},
	}
	for _, recursionCheck := range []bool{false, true} {
		var sent, clusterOnly bool
		s := NewServer(&client.DNS{
			Excludes:        []string{"hidden.blue"},
			IncludeSuffixes: []string{".private", ".internal.com", "db", ".corp.default", ".corp.blue", ".mesh.cluster.local"},
			RecursionCheck:  recursionCheck,
		}, "default", func(_ context.Context, _ *dns.Question, co bool) (dnsproxy.RRs, int, error) {
			sent, clusterOnly = true, co
			return nil, dns.RcodeSuccess, nil
		})
		s.ctx = t.Context()
		s.search = []string{client.Tel2SubDomain, "default"}
		s.routes = map[string]struct{}{"blue": {}, "svc": {}}

		for _, tt := range tests {
			assert.Equal(t, tt.kind, s.classifyName(tt.query), tt.name)

			sent, clusterOnly = false, false
			_, _, err := s.resolveInCluster(t.Context(), &dns.Question{Name: tt.query, Qtype: dns.TypeA, Qclass: dns.ClassINET})
			assert.NoError(t, err, tt.name)
			assert.Equal(t, tt.kind != localName, sent, tt.name)
			assert.Equal(t, recursionCheck && tt.kind == clusterName, clusterOnly, "%s, recursionCheck=%t", tt.name, recursionCheck)
		}
	}
}
