package agentpf

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/telepresenceio/telepresence/rpc/v2/manager"
)

// A unit test because a cluster cannot time a pod removal to land during a dial.
func TestRemovalAbortsDialInProgress(t *testing.T) {
	old := dialTimeout
	dialTimeout = 30 * time.Second
	t.Cleanup(func() { dialTimeout = old })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cs := newTestClients(ctx, "alpha")
	dialing := make(chan struct{})
	var once sync.Once
	var calls atomic.Int32
	cs.pfDialerFactory = fakePFDialerFactory(func(dialCtx context.Context, _ string) (net.Conn, error) {
		once.Do(func() { close(dialing) })
		<-dialCtx.Done()
		return nil, dialCtx.Err()
	}, &calls)

	ai := podInfo("echo-1", "alpha", "10.244.0.7")
	// Without a port and a pod ID, the resolver looks up the pod in the cluster.
	ai.ApiPort = 10000
	ai.PodId = "11111111-1111-1111-1111-111111111111"
	require.NoError(t, cs.ApplyPodsDelta(true, map[string]*manager.AgentPodInfo{"echo-1.alpha": ai}, nil))
	ac, ok := cs.clients.Load("echo-1.alpha")
	require.True(t, ok)

	dialErr := make(chan error, 1)
	go func() {
		_, err := ac.ensureConnect(ctx)
		dialErr <- err
	}()
	select {
	case <-dialing:
	case <-time.After(5 * time.Second):
		t.Fatal("the dial did not start")
	}

	updated := make(chan error, 1)
	go func() {
		updated <- cs.ApplyPodsDelta(false, nil, []string{"echo-1.alpha"})
	}()
	select {
	case err := <-updated:
		require.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("the removal waited for the dial")
	}
	select {
	case err := <-dialErr:
		require.ErrorIs(t, err, errDialAborted)
	case <-time.After(time.Second):
		t.Fatal("the dial was not aborted")
	}
	_, ok = cs.clients.Load("echo-1.alpha")
	assert.False(t, ok)

	dials := calls.Load()
	go func() {
		_, err := ac.ensureConnect(ctx)
		dialErr <- err
	}()
	select {
	case err := <-dialErr:
		require.ErrorIs(t, err, errClientRemoved)
	case <-time.After(time.Second):
		t.Fatal("the removed client did not fail at once")
	}
	assert.Equal(t, dials, calls.Load())
}

// Pure map logic that no cluster test reaches.
func TestStaleClientRemoveKeepsSuccessor(t *testing.T) {
	cs := newTestClients(context.Background(), "alpha")
	ai := podInfo("echo-1", "alpha", "10.244.0.7")
	require.NoError(t, cs.ApplyPodsDelta(true, map[string]*manager.AgentPodInfo{"echo-1.alpha": ai}, nil))
	stale, ok := cs.clients.Load("echo-1.alpha")
	require.True(t, ok)

	successor := cs.newClient("echo-1.alpha", ai)
	cs.clients.Store("echo-1.alpha", successor)

	stale.remove()
	cur, ok := cs.clients.Load("echo-1.alpha")
	require.True(t, ok)
	assert.Same(t, successor, cur)

	successor.remove()
	_, ok = cs.clients.Load("echo-1.alpha")
	assert.False(t, ok)
}
