package attach

import (
	"fmt"
	"strconv"
	"time"

	"github.com/telepresenceio/telepresence/v2/regression_test/framework/cli"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	// backendContainer names both the second container and its Service port.
	backendContainer = "backend"

	// restoreTimeout bounds the wait for the pod that follows an ended replace.
	restoreTimeout = 2 * time.Minute
)

// ReplacePorts proves that replacing one container of a pod keeps every
// Service port usable when all of them have numeric targetPorts.
type ReplacePorts struct {
	rt.Suite
}

func init() {
	rt.Register(&ReplacePorts{},
		rt.InArea("attach"),
		rt.NeedsManager(managers.Default),
	)
}

// Test_PortsWhileReplaced replaces the second of two containers. Its Service
// port must be answered by the local handler, and the other container's
// Service port must still be answered by the cluster.
func (s *ReplacePorts) Test_PortsWhileReplaced() {
	t := s.T()
	conn := s.Connect()
	wl := s.Workload(numericPortsWorkload("replace-ports-active"))
	ls := s.LocalEcho()

	s.replaceBackend(conn, wl, ls)
	rt.RoutedToLocal(t, backendURL(wl), ls)
	rt.RoutedToCluster(t, wl.ServiceURL())
	s.detachBackend(wl)
}

// Test_PortsAfterReplace replaces the second of two containers and detaches.
// The restored pod must become Ready, and the second container's Service port
// must be answered by the cluster.
func (s *ReplacePorts) Test_PortsAfterReplace() {
	t := s.T()
	conn := s.Connect()
	wl := s.Workload(numericPortsWorkload("replace-ports-ended"))
	ls := s.LocalEcho()

	s.replaceBackend(conn, wl, ls)
	s.detachBackend(wl)
	s.requireRestoredPodReady(wl)
	rt.RoutedToCluster(t, backendURL(wl))
}

// numericPortsWorkload has two containers, each with its own Service port
// that has a numeric targetPort.
func numericPortsWorkload(name string) workloads.Template {
	tpl := workloads.Echo(name)
	tpl.NumericTargetPort = true
	tpl.ExtraContainers = []workloads.ExtraContainer{{
		Name:           backendContainer,
		Port:           secondaryContainerPort,
		ServicePort:    backendContainer,
		ReadinessProbe: true,
	}}
	return tpl
}

func backendURL(wl *rt.Workload) string {
	return fmt.Sprintf("http://%s.%s:%d", wl.SvcName, wl.Namespace, secondaryContainerPort)
}

// replaceBackend replaces wl's backend container and detaches it when the
// test ends, if it is still attached.
func (s *ReplacePorts) replaceBackend(conn *rt.Conn, wl *rt.Workload, ls *rt.LocalService) {
	t := s.T()
	t.Cleanup(func() {
		_, _, _ = s.CLI().Run(s.Ctx(), "detach", wl.Name, "--container", backendContainer, "-n", wl.Namespace)
	})
	conn.Replace(t, wl, rt.ToLocal(ls, strconv.Itoa(secondaryContainerPort)), cli.MountFalse(), cli.Container(backendContainer))
	waitRollout(&s.Suite, wl)
}

func (s *ReplacePorts) detachBackend(wl *rt.Workload) {
	_, stderr, err := s.CLI().Run(s.Ctx(), "detach", wl.Name, "--container", backendContainer, "-n", wl.Namespace)
	s.Require().NoError(err, "detach: %s", stderr)
}

// requireRestoredPodReady waits until wl has a single pod that includes the
// backend container and is Ready.
func (s *ReplacePorts) requireRestoredPodReady(wl *rt.Workload) {
	t := s.T()
	var lastSeen []string
	s.Require().Eventually(func() bool {
		var pods struct {
			Items []struct {
				Spec struct {
					Containers []struct {
						Name string `json:"name"`
					} `json:"containers"`
				} `json:"spec"`
				Status struct {
					Conditions []struct {
						Type   string `json:"type"`
						Status string `json:"status"`
					} `json:"conditions"`
				} `json:"status"`
			} `json:"items"`
		}
		if err := s.R().KubectlJSON(s.Ctx(), wl.Namespace, &pods, "get", "pod", "-l", "app="+wl.Name); err != nil {
			t.Fatalf("get pod -l app=%s: %v", wl.Name, err)
		}
		lastSeen = []string{fmt.Sprintf("%+v", pods.Items)}
		if len(pods.Items) != 1 {
			return false
		}
		restored := false
		for _, c := range pods.Items[0].Spec.Containers {
			restored = restored || c.Name == backendContainer
		}
		for _, c := range pods.Items[0].Status.Conditions {
			if c.Type == "Ready" {
				return restored && c.Status == "True"
			}
		}
		return false
	}, restoreTimeout, podConvergePollInterval,
		"after the replace ended, %s never got a single Ready pod with container %q (last: %v)",
		wl.Name, backendContainer, &lastSeen)
}
