package helm

import (
	"context"
	"log/slog"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/kube"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	kubeversion "k8s.io/component-base/version"

	"github.com/telepresenceio/clog"
)

const helmDriver = "secrets"

// Helm names the field manager after the executable unless this is set.
func init() {
	kube.ManagedFieldsManager = "telepresence"
}

// ctxHandler gives its handler the context that holds our log level. Helm logs
// without that context.
type ctxHandler struct {
	slog.Handler
	ctx context.Context
}

func (h ctxHandler) Enabled(_ context.Context, level slog.Level) bool {
	return h.Handler.Enabled(h.ctx, level)
}

func (h ctxHandler) Handle(_ context.Context, record slog.Record) error {
	return h.Handler.Handle(h.ctx, record)
}

func (h ctxHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return ctxHandler{Handler: h.Handler.WithAttrs(attrs), ctx: h.ctx}
}

func (h ctxHandler) WithGroup(name string) slog.Handler {
	return ctxHandler{Handler: h.Handler.WithGroup(name), ctx: h.ctx}
}

func getHelmConfig(ctx context.Context, clientGetter genericclioptions.RESTClientGetter, namespace string) (*action.Configuration, error) {
	logHandler := ctxHandler{Handler: clog.Logger(ctx).With("source", "helm").Handler(), ctx: ctx}
	helmConfig := action.NewConfiguration(action.ConfigurationSetLogger(logHandler))
	if err := helmConfig.Init(clientGetter, namespace, helmDriver); err != nil {
		return nil, err
	}
	return helmConfig, nil
}

// DefaultCapabilities returns the capabilities for a render without a
// cluster: Helm's defaults with the Kubernetes version of the linked client
// libraries. Helm's own default is that version in a binary but 1.20 under go
// test, so tests must use this function to render what the binary renders.
func DefaultCapabilities() (*common.Capabilities, error) {
	kv, err := common.ParseKubeVersion("v" + kubeversion.DefaultKubeBinaryVersion + ".0")
	if err != nil {
		return nil, err
	}
	caps := common.DefaultCapabilities.Copy()
	caps.KubeVersion = *kv
	return caps, nil
}
