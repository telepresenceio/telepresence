package agent

import (
	"context"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cenkalti/backoff/v7"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/v2/cmd/traffic/cmd/agent/quicserver"
	"github.com/telepresenceio/telepresence/v2/pkg/agentconfig"
	"github.com/telepresenceio/telepresence/v2/pkg/dos"
	"github.com/telepresenceio/telepresence/v2/pkg/sessiontoken"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// quicAgentState guards the agent's QUIC listener across manager reconnects. It is
// created once, in NewState, and lives for the lifetime of the agent process; the
// *quicserver.Listener it holds is created lazily, the first time
// RefreshQuicAgentListener sees a manager with QUIC enabled.
type quicAgentState struct {
	mu       sync.Mutex
	listener *quicserver.Listener

	// unimplementedLogged is set once the missing-call error has been logged.
	unimplementedLogged atomic.Bool
}

// RefreshQuicAgentListener implements the State method of the same name and serves two
// purposes on every (re-)established manager session, regardless of whether this pod
// runs a QUIC listener: it keeps s.fileShareAuth's session-credential material current
// for the FTP and SFTP listeners (see "Traffic-agent ports" in
// docs/reference/authentication.md), and, only when AGENT_QUIC_PORT is set, it also
// starts or refreshes the QUIC listener itself. See "Agent connections over QUIC" in
// docs/reference/quic-transport-architecture.md.
func (s *state) RefreshQuicAgentListener(processCtx, fetchCtx context.Context) error {
	resp, err := s.manager.GetQuicAgentCert(fetchCtx, s.sessionInfo)
	if err != nil {
		if status.Code(err) == codes.Unimplemented {
			// This agent requires a traffic-manager that implements GetQuicAgentCert.
			// The credential state stays unset, so file-sharing connections and tunnel
			// calls are refused until a newer traffic-manager supplies credentials.
			if s.quicAgent.unimplementedLogged.CompareAndSwap(false, true) {
				clog.Errorf(fetchCtx, "the traffic-manager doesn't implement GetQuicAgentCert; "+
					"this traffic-agent requires traffic-manager 2.34.0 or later, and refuses file-sharing and tunnel access until then")
			}
			return nil
		}
		clog.Errorf(fetchCtx, "quicserver: failed to fetch QUIC agent certificate: %v", err)
		return err
	}
	if !resp.GetEnabled() {
		// The manager has no QUIC CA, so it issues no session credentials and there is
		// nothing to verify against; file-sharing and tunnel calls are accepted
		// unauthenticated. A listener from an earlier manager keeps its old material.
		clog.Debugf(fetchCtx, "quicserver: traffic-manager has no QUIC CA configured; not starting a QUIC listener")
		s.fileShareAuth.setNoCredentials()
		return nil
	}

	material, err := quicserver.ParseMaterial(resp.GetCertPem(), resp.GetKeyPem(), resp.GetCaPem())
	if err != nil {
		clog.Errorf(fetchCtx, "quicserver: failed to parse QUIC agent certificate: %v", err)
		return nil
	}
	pub, err := sessiontoken.PublicKeyFromCertPEM(resp.GetCaPem())
	if err != nil {
		clog.Errorf(fetchCtx, "quicserver: failed to parse session-token public key: %v", err)
		return nil
	}
	s.fileShareAuth.set(pub, resp.GetAuthenticationMode())

	quicPort, ok := quicPortFromEnv(fetchCtx)
	if !ok {
		return nil
	}

	qa := s.quicAgent
	qa.mu.Lock()
	defer qa.mu.Unlock()
	if qa.listener != nil {
		qa.listener.SetMaterial(material)
		clog.Debugf(fetchCtx, "quicserver: refreshed QUIC listener TLS material for %s", resp.GetSni())
		return nil
	}

	ln, err := quicserver.New(s.PodIP(), quicPort, s.grpcServer, material)
	if err != nil {
		clog.Errorf(fetchCtx, "quicserver: failed to start QUIC listener on port %d: %v", quicPort, err)
		return nil
	}
	qa.listener = ln
	clog.Infof(fetchCtx, "quicserver: QUIC listener started on %s for %s", ln.Addr(), resp.GetSni())
	go func() {
		if err := ln.Serve(processCtx); err != nil {
			clog.Errorf(processCtx, "quicserver: QUIC listener ended with error: %v", err)
		}
	}()
	return nil
}

// refreshQuicAgentListenerWithRetry fetches the certificate until a fetch succeeds
// or retryCtx ends.
func refreshQuicAgentListenerWithRetry(
	processCtx, retryCtx context.Context,
	s interface {
		RefreshQuicAgentListener(context.Context, context.Context) error
	},
	attemptTimeout, retryInterval time.Duration,
) {
	_, _ = backoff.Retry(retryCtx, func() (struct{}, error) {
		fetchCtx, cancel := context.WithTimeout(retryCtx, attemptTimeout)
		defer cancel()
		return struct{}{}, s.RefreshQuicAgentListener(processCtx, fetchCtx)
	}, backoff.WithBackOff(quicAgentCertBackOff(retryInterval)), backoff.WithMaxElapsedTime(0))
}

// quicAgentCertRefresher starts a retried fetch for every value received on
// trigger, cancelling the one in progress, until sessionCtx ends.
func quicAgentCertRefresher(
	processCtx, sessionCtx context.Context,
	s interface {
		RefreshQuicAgentListener(context.Context, context.Context) error
	},
	trigger <-chan struct{},
	attemptTimeout, retryInterval time.Duration,
) {
	cancel := context.CancelFunc(func() {})
	done := make(chan struct{})
	close(done)
	for {
		select {
		case <-sessionCtx.Done():
			cancel()
			<-done
			return
		case <-trigger:
		}
		cancel()
		<-done
		retryCtx, retryCancel := context.WithCancel(sessionCtx)
		cancel = retryCancel
		done = make(chan struct{})
		go func() {
			defer close(done)
			refreshQuicAgentListenerWithRetry(processCtx, retryCtx, s, attemptTimeout, retryInterval)
		}()
	}
}

func quicAgentCertBackOff(initialInterval time.Duration) backoff.BackOff {
	b := backoff.NewExponentialBackOff()
	b.InitialInterval = initialInterval
	b.MaxInterval = 30 * time.Second
	return b
}

// quicPortFromEnv reads AGENT_QUIC_PORT, returning ok == false when it is unset,
// empty, zero, or invalid -- all of which mean "this pod has no QUIC listener to
// run," never an error worth logging (an older or QUIC-less traffic-manager simply
// never sets the variable).
func quicPortFromEnv(ctx context.Context) (uint16, bool) {
	v, ok := dos.LookupEnv(ctx, agentconfig.EnvAgentQuicPort)
	if !ok || v == "" {
		return 0, false
	}
	port, err := strconv.ParseUint(v, 10, 16)
	if err != nil || port == 0 {
		return 0, false
	}
	return uint16(port), true
}
