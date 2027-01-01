package routing

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	core "k8s.io/api/core/v1"

	"github.com/telepresenceio/telepresence/v2/pkg/annotation"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/check"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/managers"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/rt"
	"github.com/telepresenceio/telepresence/v2/regression_test/framework/workloads"
)

const (
	// agentDialClientTimeout bounds the request to the frozen agent's pod. It
	// exceeds the 15s default of timeouts.trafficAgentConnect.
	agentDialClientTimeout = 25 * time.Second
	agentDialMinPending    = 8 * time.Second
	agentDialPeerTimeout   = 10 * time.Second
	agentDialPeerLimit     = 5 * time.Second
	agentDialReadyTimeout  = 90 * time.Second
)

// freezeAgentScript stops the traffic-agent process and fails unless the
// kernel reports it as stopped.
const freezeAgentScript = `
for d in /proc/[0-9]*; do
  case "$(tr '\0' ' ' 2>/dev/null <$d/cmdline)" in
    "traffic agent "|*"/traffic agent ") pid=${d#/proc/} ;;
  esac
done
[ -n "$pid" ] || { echo "no traffic-agent process found" >&2; exit 1; }
kill -STOP $pid || exit 1
i=0
while [ $i -lt 100 ]; do
  state=$(grep '^State:' /proc/$pid/status)
  case "$state" in *"T (stopped)"*) exit 0 ;; esac
  i=$((i+1))
done
echo "traffic-agent process $pid is not stopped: $state" >&2
exit 1
`

// AgentDial proves that a pending dial to one traffic-agent does not delay
// connections that do not need that agent.
type AgentDial struct {
	rt.Suite
}

func init() {
	rt.Register(&AgentDial{}, rt.InArea("routing"), rt.NeedsManager(managers.Default))
}

type agentDialResult struct {
	elapsed time.Duration
	err     error
}

// Test_UnresponsiveAgentDoesNotStallOthers stops one traffic-agent process,
// so that a dial to it lasts the whole 15s timeouts.trafficAgentConnect.
// Requests to a workload without an agent must each finish within 5s while
// that dial is pending. The request to the agent's pod must stay pending for
// at least 8s, or the dial did not hang and the measurement shows nothing.
func (s *AgentDial) Test_UnresponsiveAgentDoesNotStallOthers() {
	t := s.T()
	ctx := s.Ctx()
	r := s.R()
	ns := s.AppNamespace()
	s.Manager()

	tpl := workloads.Echo("agent-dial-frozen")
	tpl.Annotations = map[string]string{annotation.InjectTrafficAgent: "enabled"}
	tpl.ShellSidecar = true
	peer := s.Workload(workloads.Echo("agent-dial-peer"))

	conn := rt.Mutate(t, rt.ConnectionFixture(ns))
	wl := rt.Mutate(t, rt.WorkloadFixture(ns, tpl))

	var podName string
	var podIP netip.Addr
	s.Require().Eventually(func() bool {
		var ok bool
		podName, podIP, ok = agentPod(ctx, r, ns, wl.Name)
		if !ok {
			return false
		}
		for _, e := range conn.List(t) {
			if e.Name == wl.Name && e.Namespace == ns && e.AgentVersion != "" {
				return true
			}
		}
		return false
	}, agentDialReadyTimeout, time.Second, "%s should run one pod with a ready traffic-agent that the client lists", wl.Name)
	podAddr := net.JoinHostPort(podIP.String(), strconv.Itoa(wl.Port))

	// The root daemon logs this line when it learns of the agent. It dials the
	// agent only when a connection needs it.
	added := "Adding agent pod " + podName + "." + ns + " "
	conn.Disconnect(t)
	addedBefore := daemonLogCount(r, added)

	defer func() {
		_, err := r.Kubectl(context.WithoutCancel(ctx), ns, "delete", "pod", podName,
			"--ignore-not-found", "--grace-period=1", "--wait=false")
		if err != nil {
			t.Errorf("deleting the pod with the stopped traffic-agent: %v", err)
		}
	}()
	_, err := r.Kubectl(ctx, ns, "exec", podName, "-c", "shell", "--", "sh", "-c", freezeAgentScript)
	s.Require().NoError(err, "the traffic-agent in %s should be stopped", podName)

	rt.Reconnect(t, ctx, ns)
	// A pod address that is not routed through the client would never reach
	// the agent dial.
	s.Require().Eventually(func() bool {
		var st daemonStatus
		if err := s.CLI().JSON(ctx, &st, "status", "--format", "json"); err != nil {
			return false
		}
		return daemonLogCount(r, added) > addedBefore && slices.ContainsFunc(st.RootDaemon.Subnets, func(sn string) bool {
			p, err := netip.ParsePrefix(sn)
			return err == nil && p.Contains(podIP)
		})
	}, subnetPollTimeout, 500*time.Millisecond,
		"the root daemon should know the agent of %s and route its address %s", podName, podIP)
	check.EventuallyHTTP(t, peer.ServiceURL(), check.BodyContains(peer.Name), subnetPollTimeout)

	pending := make(chan agentDialResult, 1)
	go func() {
		start := time.Now()
		err := getOnce(ctx, "http://"+podAddr, agentDialClientTimeout)
		pending <- agentDialResult{elapsed: time.Since(start), err: err}
	}()

	time.Sleep(2 * time.Second)
	for i := range 3 {
		if i > 0 {
			time.Sleep(time.Second)
		}
		start := time.Now()
		err := getOnce(ctx, peer.ServiceURL(), agentDialPeerTimeout)
		elapsed := time.Since(start)
		s.Require().NoError(err, "request %d to %s failed after %s with a dial to %s pending", i+1, peer.Name, elapsed, podAddr)
		s.Require().Less(elapsed, agentDialPeerLimit, "request %d to %s waited for the dial to %s", i+1, peer.Name, podAddr)
	}

	select {
	case res := <-pending:
		s.Require().Fail("precondition did not hold: the dial to the stopped agent did not hang",
			"the request to %s ended after %s, error: %v", podAddr, res.elapsed, res.err)
	default:
	}
	res := <-pending
	t.Logf("request to %s ended after %s, error: %v", podAddr, res.elapsed, res.err)
	s.Require().GreaterOrEqual(res.elapsed, agentDialMinPending,
		"precondition did not hold: the dial to the stopped agent did not hang, error: %v", res.err)
}

// agentPod returns the name and address of the only pod of the app, provided
// that its traffic-agent container is ready.
func agentPod(ctx context.Context, r *rt.Runtime, ns, app string) (string, netip.Addr, bool) {
	var pods core.PodList
	if err := r.KubectlJSON(ctx, ns, &pods, "get", "pods", "-l", "app="+app); err != nil {
		return "", netip.Addr{}, false
	}
	if len(pods.Items) != 1 || pods.Items[0].DeletionTimestamp != nil {
		return "", netip.Addr{}, false
	}
	pod := &pods.Items[0]
	ready := slices.ContainsFunc(pod.Status.ContainerStatuses, func(cs core.ContainerStatus) bool {
		return cs.Name == "traffic-agent" && cs.Ready
	})
	ip, err := netip.ParseAddr(pod.Status.PodIP)
	return pod.Name, ip, ready && err == nil
}

// daemonLogCount returns the number of times needle occurs in the root
// daemon's logs, rotated ones included.
func daemonLogCount(r *rt.Runtime, needle string) int {
	paths, _ := filepath.Glob(filepath.Join(r.LogDir(), "daemon*.log"))
	n := 0
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			n += strings.Count(string(data), needle)
		}
	}
	return n
}

// getOnce performs one GET on a new connection.
func getOnce(ctx context.Context, url string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	tr := &http.Transport{DisableKeepAlives: true}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	return err
}
