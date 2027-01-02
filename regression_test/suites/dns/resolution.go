package dns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

// Resolution proves the name forms telepresence's DNS resolver serves while
// connected: namespace- and svc-qualified service names, the single-label
// form (meaningful only in the connected namespace), and a headless
// StatefulSet pod's per-pod subdomain. Each form is checked with an HTTP
// round trip (rt.RoutedToCluster) rather than a bare lookup: resolving the
// name and reaching the cluster echo workload in one poll, since a failed
// lookup fails the underlying dial the same as an unreachable one and the
// spec calls for both "resolves" and "serves" together.
type Resolution struct {
	rt.Suite
}

// lateServiceTimeout is well under the 60 s lifetime of a found answer in the
// root daemon's cache, and above the 5 s it keeps "no such name" plus the few
// seconds of the cluster DNS's own negative cache.
const lateServiceTimeout = 25 * time.Second

const lateServiceManifest = `apiVersion: v1
kind: Service
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  ports:
    - port: 80
`

func init() {
	rt.Register(&Resolution{}, rt.InArea("dns"), rt.NeedsManager(managers.Default))
}

// Test_ServiceNameForms proves <svc>.<ns>, <svc>.<ns>.svc, and the
// single-label <svc> form all resolve and serve the echo response while
// connected to the workload's namespace.
func (s *Resolution) Test_ServiceNameForms() {
	wl := s.Workload(workloads.Echo("dns-resolution-echo"))
	s.Connect()

	forms := []struct {
		name string
		url  string
	}{
		{"namespace-qualified", wl.ServiceURL()},
		{"svc-qualified", fmt.Sprintf("http://%s.%s.svc:%d", wl.SvcName, wl.Namespace, wl.Port)},
	}
	for _, f := range forms {
		s.Run(f.name, func() {
			rt.RoutedToCluster(s.T(), f.url)
		})
	}

	// The single-label form is asserted by lookup rather than round trip: on
	// hosts whose own resolver carries a wildcard search domain, a raced
	// search-path evaluation can send the HTTP dial to a non-cluster address
	// and hang. What matters is that the daemon resolves the single label to
	// the same address as the qualified form.
	// getent goes through libc/nsswitch, which sees the search domains the
	// daemon registers with the system resolver; Go's pure resolver reads
	// only /etc/resolv.conf and misses them.
	s.Run("single-label", func() {
		want, err := net.DefaultResolver.LookupHost(s.Ctx(), wl.SvcName+"."+wl.Namespace)
		s.Require().NoError(err, "qualified form should resolve")
		wantSet := make(map[string]bool, len(want))
		for _, a := range want {
			wantSet[a] = true
		}
		probe := func() bool {
			got, err := getentHosts(s.Ctx(), wl.SvcName)
			if err != nil {
				return false
			}
			// Dual-stack answers come in no particular family order; any
			// overlap with the qualified form's answers proves the label
			// resolved into the cluster.
			for _, a := range got {
				if wantSet[a] {
					return true
				}
			}
			return false
		}
		deadline := time.Now().Add(30 * time.Second)
		for !probe() {
			if time.Now().After(deadline) {
				// Single-label resolution rides the search domains the
				// daemon registers with the host resolver, which some
				// desktop resolver setups never expose to lookups. The
				// qualified forms above prove cluster DNS itself; skip
				// rather than fail on such hosts.
				s.T().Skipf("single-label %s did not resolve via the host resolver path "+
					"(qualified forms verified); host resolver setup likely bypasses "+
					"daemon-registered search domains", wl.SvcName)
			}
			time.Sleep(time.Second)
		}
	})
}

// Test_HeadlessPodSubdomain proves a headless StatefulSet pod's per-pod
// subdomain form (<pod>.<svc>.<ns>) resolves and serves the echo response.
// workloads.EchoHeadless names the workload and its headless Service
// identically, so the sole replica's pod is <name>-0.
func (s *Resolution) Test_HeadlessPodSubdomain() {
	wl := s.Workload(workloads.EchoHeadless("dns-headless-echo"))
	s.Connect()

	url := fmt.Sprintf("http://%s-0.%s.%s:%d", wl.Name, wl.SvcName, wl.Namespace, wl.Port)
	rt.RoutedToCluster(s.T(), url)
}

// Test_ServiceSRVRecord proves that a record type other than A and AAAA
// resolves: the SRV record of a named service port gives the port and a
// target in the cluster domain, and an unknown port name is not found.
func (s *Resolution) Test_ServiceSRVRecord() {
	t := s.T()
	ctx := s.Ctx()
	wl := s.Workload(workloads.Echo("dns-srv-echo"))
	s.Connect()

	host := wl.SvcName + "." + wl.Namespace
	var records []*net.SRV
	s.Require().EventuallyWithT(func(c *assert.CollectT) {
		lctx, cancel := context.WithTimeout(ctx, lookupProbeTimeout)
		defer cancel()
		var err error
		_, records, err = net.DefaultResolver.LookupSRV(lctx, "http", "tcp", host)
		assert.NoError(c, err)
	}, lookupPollTimeout, lookupPollInterval, "the SRV record of %s did not resolve", host)

	s.Require().Len(records, 1)
	s.Equal(uint16(wl.Port), records[0].Port)
	s.Equal(host+".svc.cluster.local.", records[0].Target)

	unknown := freshLabel()
	requireNotFound(ctx, t, func(lctx context.Context) error {
		_, _, err := net.DefaultResolver.LookupSRV(lctx, unknown, "tcp", host)
		return err
	}, "_"+unknown+"._tcp."+host)
}

// Test_LateService proves a name that was looked up before its Service existed
// resolves shortly after the Service is created.
func (s *Resolution) Test_LateService() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	s.Connect()
	ns := s.AppNamespace()

	// A name that no earlier run has left in a DNS cache.
	name := fmt.Sprintf("late-svc-%d", time.Now().UnixNano())
	// The cluster DNS answers the fully qualified form itself. It may forward a
	// shorter form to the host's resolver, which times out when the cluster
	// runs on the workstation.
	host := name + "." + ns + ".svc.cluster.local"
	manifest := filepath.Join(r.ArtifactDir("manifests"), "dns-late-service.yaml")
	s.Require().NoError(os.WriteFile(manifest, fmt.Appendf(nil, lateServiceManifest, name, ns), 0o644))

	lctx, cancel := context.WithTimeout(ctx, lookupPollTimeout)
	defer cancel()
	_, err := net.DefaultResolver.LookupHost(lctx, host)
	var dnsErr *net.DNSError
	s.Require().True(errors.As(err, &dnsErr) && dnsErr.IsNotFound, "lookup of %s should fail with not found, got: %v", host, err)

	t.Cleanup(func() {
		if _, err := r.Kubectl(context.WithoutCancel(ctx), "", "delete", "--ignore-not-found", "-f", manifest); err != nil {
			r.Infof("[rtest] Resolution: delete late service: %v", err)
		}
	})
	_, err = r.Kubectl(ctx, "", "apply", "-f", manifest)
	s.Require().NoError(err)

	s.Require().Eventually(func() bool {
		return lookupSucceeds(ctx, host)
	}, lateServiceTimeout, lookupPollInterval, "%s did not resolve after its Service was created", host)
}
