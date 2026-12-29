package helm

import (
	"context"
	"encoding/json/v2"
	"testing"

	"github.com/blang/semver/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/chart/common"
	chartutil "helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/engine"
)

// renderCoreChart renders the embedded telepresence-oss chart with vals coalesced
// over the chart's own defaults and returns the render error (nil when every template
// renders). withSchema selects whether the chart's values schema validates vals
// first, as it does for every packaged install; rendering the bare chart directory
// (helm template charts/telepresence-oss) has no values.schema.json and skips it,
// which is the path that reaches the templates' own guards.
func renderCoreChart(t *testing.T, vals map[string]any, withSchema bool) error {
	t.Helper()
	chrt, err := LoadCoreChart(semver.MustParse("2.31.0"))
	require.NoError(t, err)
	if !withSchema {
		chrt.Schema = nil
	}
	caps, err := DefaultCapabilities()
	require.NoError(t, err)
	rv, err := chartutil.ToRenderValues(chrt, vals,
		common.ReleaseOptions{Name: "traffic-manager", Namespace: "ambassador", IsInstall: true},
		caps)
	if err != nil {
		return err
	}
	_, err = engine.Engine{}.RenderWithContext(t.Context(), chrt, rv)
	return err
}

// TestQuicTunnelRequiresSingleManagerReplica pins two defenses against a
// multi-replica traffic-manager: the values schema pins replicaCount to 1,
// and the StatefulSet template also refuses replicaCount > 1 without the schema.
func TestQuicTunnelRequiresSingleManagerReplica(t *testing.T) {
	require.NoError(t, renderCoreChart(t, map[string]any{
		"quicTunnel": map[string]any{"enabled": true},
	}, true), "quicTunnel.enabled with the default single replica must render")

	err := renderCoreChart(t, map[string]any{"replicaCount": 2}, true)
	require.Error(t, err, "the values schema must reject scaling the traffic-manager")
	require.ErrorContains(t, err, "replicaCount")

	err = renderCoreChart(t, map[string]any{"replicaCount": 2}, false)
	require.Error(t, err, "scaling must refuse to render even without the schema")
	require.ErrorContains(t, err, "replicaCount must be 1")
}

func TestQuicForwarderPodLabelsSchema(t *testing.T) {
	t.Run("accepts string-valued pod labels", func(t *testing.T) {
		err := renderCoreChart(t, map[string]any{
			"quicTunnel": map[string]any{
				"enabled": true,
				"forwarder": map[string]any{
					"podLabels": map[string]any{"example.com/mesh-injection": "enabled"},
				},
			},
		}, true)
		require.NoError(t, err)
	})

	t.Run("rejects non-object pod labels", func(t *testing.T) {
		err := renderCoreChart(t, map[string]any{
			"quicTunnel": map[string]any{
				"enabled":   true,
				"forwarder": map[string]any{"podLabels": "enabled"},
			},
		}, true)
		require.Error(t, err)
		require.ErrorContains(t, err, "podLabels")
	})

	t.Run("rejects non-string pod label values", func(t *testing.T) {
		err := renderCoreChart(t, map[string]any{
			"quicTunnel": map[string]any{
				"enabled": true,
				"forwarder": map[string]any{
					"podLabels": map[string]any{"example.com/mesh-injection": true},
				},
			},
		}, true)
		require.Error(t, err)
		require.ErrorContains(t, err, "podLabels")
	})

	t.Run("rejects unknown forwarder properties", func(t *testing.T) {
		err := renderCoreChart(t, map[string]any{
			"quicTunnel": map[string]any{
				"enabled":   true,
				"forwarder": map[string]any{"unknownProperty": "value"},
			},
		}, true)
		require.Error(t, err)
		require.ErrorContains(t, err, "unknownProperty")
	})
}

// withGetValuesFunc replaces GetValuesFunc with f for the duration of the test.
func withGetValuesFunc(t *testing.T, f func(context.Context, *Request) *Values) {
	t.Helper()
	old := GetValuesFunc
	GetValuesFunc = f
	t.Cleanup(func() { GetValuesFunc = old })
}

func TestCoalesceValues(t *testing.T) {
	logLevel := "debug"
	base := &Values{LogLevel: new(logLevel)}
	withGetValuesFunc(t, func(context.Context, *Request) *Values { return base })

	t.Run("no ValuesJson uses the base values as-is", func(t *testing.T) {
		req := &Request{}
		got, err := coalesceValues(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, base, got)
	})

	t.Run("empty document behaves as if nothing were provided", func(t *testing.T) {
		req := &Request{ValuesJson: []byte(`{}`)}
		got, err := coalesceValues(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, base, got)
	})

	t.Run("the helm mode that an upgrade with no values gets", func(t *testing.T) {
		tests := []struct {
			name                           string
			in                             Request
			wantReuse, wantReset, wantThen bool
		}{
			{"no flags", Request{Type: Upgrade}, false, false, true},
			{"reset-values", Request{Type: Upgrade, ResetValues: true}, false, true, false},
			{"reuse-values", Request{Type: Upgrade, ReuseValues: true}, true, false, false},
			{"install", Request{Type: Install}, false, false, false},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				req := tt.in
				_, err := coalesceValues(t.Context(), &req)
				require.NoError(t, err)
				assert.Equal(t, tt.wantReuse, req.ReuseValues)
				assert.Equal(t, tt.wantReset, req.ResetValues)
				assert.Equal(t, tt.wantThen, req.ResetThenReuseValues)
			})
		}
	})

	t.Run("provided values win over the base and reuse-values is not requested", func(t *testing.T) {
		providedTag := "override"
		provided := &Values{Image: Image{Tag: new(providedTag)}}
		providedJSON, err := json.Marshal(provided)
		require.NoError(t, err)

		req := &Request{Type: Upgrade, ValuesJson: providedJSON}
		got, err := coalesceValues(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "override", *got.Image.Tag)
		assert.Equal(t, "debug", *got.LogLevel)
		assert.False(t, req.ReuseValues)
		assert.False(t, req.ResetThenReuseValues)
	})

	t.Run("invalid JSON is an error", func(t *testing.T) {
		req := &Request{ValuesJson: []byte(`not json`)}
		_, err := coalesceValues(t.Context(), req)
		require.Error(t, err)
	})
}
