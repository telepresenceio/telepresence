package golden

import (
	"slices"
	"testing"

	core "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

const configMapTpl = "telepresence-oss/templates/trafficManager-configmap.yaml"

// TestClientRecursionCheck asserts that client.dns.recursionCheck in the
// client config follows the route controller's enablement, and that a value
// set in the chart values wins.
func TestClientRecursionCheck(t *testing.T) {
	const (
		local    = "local"
		loopback = "localhost:5000"
		remote   = "ghcr.io/telepresenceio"
	)
	cases := []struct {
		name            string
		registry        string
		routeController any
		recursionCheck  any
		want            *bool
	}{
		{name: "local registry", registry: local, want: new(true)},
		{name: "localhost registry", registry: loopback, want: new(true)},
		{name: "remote registry", registry: remote},
		{name: "route controller forced on", registry: remote, routeController: true, want: new(true)},
		{name: "route controller forced off", registry: local, routeController: false},
		{name: "set to false", registry: local, recursionCheck: false, want: new(false)},
		{name: "set to true", registry: remote, recursionCheck: true, want: new(true)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			vals := map[string]any{"image": map[string]any{"registry": c.registry}}
			if c.routeController != nil {
				vals["routeController"] = map[string]any{"enabled": c.routeController}
			}
			if c.recursionCheck != nil {
				vals["client"] = map[string]any{"dns": map[string]any{"recursionCheck": c.recursionCheck}}
			}
			out := renderChart(t, vals)

			var cm core.ConfigMap
			if err := yaml.Unmarshal([]byte(out[configMapTpl]), &cm); err != nil {
				t.Fatalf("parse ConfigMap: %v", err)
			}
			var client struct {
				DNS struct {
					ExcludeSuffixes []string `json:"excludeSuffixes"`
					RecursionCheck  *bool    `json:"recursionCheck"`
				} `json:"dns"`
			}
			if err := yaml.Unmarshal([]byte(cm.Data["client.yaml"]), &client); err != nil {
				t.Fatalf("parse client.yaml: %v", err)
			}

			switch got := client.DNS.RecursionCheck; {
			case c.want == nil:
				if got != nil {
					t.Errorf("dns.recursionCheck = %t, want no key", *got)
				}
			case got == nil:
				t.Errorf("dns.recursionCheck is absent, want %t", *c.want)
			case *got != *c.want:
				t.Errorf("dns.recursionCheck = %t, want %t", *got, *c.want)
			}
			if !slices.Contains(client.DNS.ExcludeSuffixes, ".com") {
				t.Errorf("dns.excludeSuffixes = %v, want the chart default", client.DNS.ExcludeSuffixes)
			}
		})
	}
}
