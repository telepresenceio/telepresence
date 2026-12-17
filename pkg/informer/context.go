package informer

import (
	"context"

	"github.com/puzpuzpuz/xsync/v4"
	"k8s.io/client-go/informers"

	argorolloutsinformer "github.com/datawire/argo-rollouts-go-client/pkg/client/informers/externalversions"
	"github.com/telepresenceio/telepresence/v2/pkg/k8sapi"
)

type factoryKey struct{}

func getOpts(ns string) (k8sOpts []informers.SharedInformerOption, argoOpts []argorolloutsinformer.SharedInformerOption) {
	if ns != "" {
		k8sOpts = append(k8sOpts, informers.WithNamespace(ns))
		argoOpts = append(argoOpts, argorolloutsinformer.WithNamespace(ns))
	}

	return k8sOpts, argoOpts
}

// factories holds the cluster-wide factory, keyed by the empty string, and the namespace factories.
type factories struct {
	*xsync.Map[string, GlobalFactory]
	// global reports whether the cluster-wide factory serves all namespaces.
	global func() bool
}

// WithFactories returns a context that holds shared informer factories. GetFactory returns the
// cluster-wide factory for all namespaces as long as global returns true.
func WithFactories(ctx context.Context, global func() bool) context.Context {
	return context.WithValue(ctx, factoryKey{}, &factories{Map: xsync.NewMap[string, GlobalFactory](), global: global})
}

// WithFactory returns a context that holds shared informer factories, unless ctx already does. The
// cluster-wide factory serves all namespaces if ns is empty.
func WithFactory(ctx context.Context, ns string) context.Context {
	if _, ok := ctx.Value(factoryKey{}).(*factories); ok {
		return ctx
	}
	return WithFactories(ctx, func() bool { return ns == "" })
}

// GetFactory returns the factory for the given namespace. An empty ns denotes the cluster-wide factory.
func GetFactory(ctx context.Context, ns string) GlobalFactory {
	fm, ok := ctx.Value(factoryKey{}).(*factories)
	if !ok {
		return nil
	}
	if ns != "" && fm.global() {
		ns = ""
	}
	gf, _ := fm.LoadOrCompute(ns, func() (GlobalFactory, bool) {
		k8sOpts, argoOpts := getOpts(ns)
		i := k8sapi.GetJoinedClientSetInterface(ctx)
		k8sFactory := informers.NewSharedInformerFactoryWithOptions(i, 0, k8sOpts...)
		argoRolloutFactory := argorolloutsinformer.NewSharedInformerFactoryWithOptions(i.ArgoRollouts(), 0, argoOpts...)
		return NewDefaultGlobalFactory(k8sFactory, argoRolloutFactory), false
	})
	return gf
}

func DropFactory(ctx context.Context, ns string) {
	if ns == "" {
		return
	}
	if fm, ok := ctx.Value(factoryKey{}).(*factories); ok {
		fm.Delete(ns)
	}
}

func GetK8sFactory(ctx context.Context, ns string) informers.SharedInformerFactory {
	f := GetFactory(ctx, ns)
	if f != nil {
		return f.GetK8sInformerFactory()
	}
	return nil
}

func GetArgoRolloutsFactory(ctx context.Context, ns string) argorolloutsinformer.SharedInformerFactory {
	f := GetFactory(ctx, ns)
	if f != nil {
		return f.GetArgoRolloutsInformerFactory()
	}
	return nil
}
