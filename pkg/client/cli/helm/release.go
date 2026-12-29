package helm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"helm.sh/helm/v4/pkg/action"
	ri "helm.sh/helm/v4/pkg/release"
	rcommon "helm.sh/helm/v4/pkg/release/common"
	release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/cli-runtime/pkg/genericclioptions"
)

// GetTrafficManagerRelease returns the traffic-manager Helm release in the given
// namespace, or nil when no release exists.
func GetTrafficManagerRelease(ctx context.Context, clientGetter genericclioptions.RESTClientGetter, namespace string) (*release.Release, error) {
	helmConfig, err := getHelmConfig(ctx, clientGetter, namespace)
	if err != nil {
		return nil, err
	}
	return getHelmRelease(ctx, trafficManagerReleaseName, helmConfig)
}

// AsRelease returns the concrete release that Helm's actions return as a Releaser.
func AsRelease(r ri.Releaser) (*release.Release, error) {
	rel, ok := r.(*release.Release)
	if !ok {
		return nil, fmt.Errorf("unsupported release type %T", r)
	}
	return rel, nil
}

// getHelmRelease returns the last revision of the named release. It returns nil
// when there is none, and when the status of the last revision is superseded or
// unknown, because such a revision doesn't describe an installation.
func getHelmRelease(ctx context.Context, releaseName string, helmConfig *action.Configuration) (*release.Release, error) {
	releaser, err := timedRun(ctx, func(context.Context, time.Duration) (ri.Releaser, error) {
		return action.NewGet(helmConfig).Run(releaseName)
	})
	if err != nil {
		if errors.Is(err, driver.ErrReleaseNotFound) {
			err = nil
		}
		return nil, err
	}
	rel, err := AsRelease(releaser)
	if err != nil {
		return nil, err
	}
	switch st := rel.Info.Status; {
	case st.IsPending(),
		st == rcommon.StatusDeployed,
		st == rcommon.StatusFailed,
		st == rcommon.StatusUninstalled,
		st == rcommon.StatusUninstalling:
		return rel, nil
	default:
		return nil, nil
	}
}

func releaseVer(rel *release.Release) string {
	return strings.TrimPrefix(rel.Chart.Metadata.Version, "v")
}
