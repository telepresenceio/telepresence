package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"time"

	"github.com/cenkalti/backoff/v7"
	"github.com/docker/go-plugins-helpers/network"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/rpc/v2/teleroute"
)

type networkState struct {
	options

	ctx context.Context

	cancel context.CancelFunc

	pid int

	// clientConn is connected to the Telepresence daemon telemount gRPC.
	clientConn *grpc.ClientConn
}

func newNetwork(ctx context.Context, pid int, r *network.CreateNetworkRequest) (n *networkState, err error) {
	ctx, cancel := context.WithCancel(ctx)
	ctx = clog.WithGroup(ctx, r.NetworkID[:12])
	clog.Debugf(ctx, "CreateNetwork, %v", r.Options)
	n = &networkState{
		ctx:    ctx,
		cancel: cancel,
		pid:    pid,
	}
	err = n.initialize(r)
	if err != nil {
		clog.Error(ctx, err)
		return nil, err
	}
	return n, nil
}

func (n *networkState) initialize(r *network.CreateNetworkRequest) (err error) {
	var gws []netip.Prefix
	for _, ia := range r.IPv4Data {
		if ia.Gateway != "" {
			gw, err := netip.ParsePrefix(ia.Gateway)
			if err != nil {
				return fmt.Errorf("invalid IPv4 gateway address: %s", ia.Gateway)
			}
			gws = append(gws, gw)
		}
	}
	for _, ia := range r.IPv6Data {
		if ia.Gateway != "" {
			gw, err := netip.ParsePrefix(ia.Gateway)
			if err != nil {
				return fmt.Errorf("invalid IPv6 gateway address: %s", ia.Gateway)
			}
			gws = append(gws, gw)
		}
	}
	driverOpts, ok := r.Options["com.docker.network.generic"].(map[string]any)
	if !ok {
		return fmt.Errorf("network options are missing com.docker.network.generic")
	}
	err = n.options.parse(driverOpts)
	if err != nil {
		return err
	}
	time.Sleep(time.Second)
	return n.connectToDaemon(gws)
}

// callDaemon adds a short timeout when calling the daemon's gRPC so that we don't run into long waits in case something goes wrong.
func callDaemon[R proto.Message](ns *networkState, f func(ctx context.Context, client teleroute.TelerouteClient) (R, error)) (rsp R, err error) {
	ctx, cancel := context.WithTimeout(ns.ctx, 3*time.Second)
	rsp, err = f(ctx, teleroute.NewTelerouteClient(ns.clientConn))
	cancel()
	return rsp, err
}

func (n *networkState) connectToDaemon(gateways []netip.Prefix) (err error) {
	ap := netip.AddrPortFrom(n.host, n.port)
	if n.clientConn != nil {
		n.clientConn.Close()
	}

	n.clientConn, err = grpc.NewClient(ap.String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		err = fmt.Errorf("unable to create gRPC connection to daemon: %w", err)
		clog.Error(n.ctx, err)
		return err
	}
	defer func() {
		if err != nil {
			n.clientConn.Close()
		}
	}()

	gws := make([][]byte, len(gateways))
	for i, gw := range gateways {
		gws[i], err = gw.MarshalBinary()
		if err != nil {
			return err
		}
	}

	client := teleroute.NewTelerouteClient(n.clientConn)
	rq := &teleroute.ConnectRequest{Pid: int64(n.pid), Gateways: gws}

	infoStream, err := backoff.Retry(n.ctx, func() (grpc.ServerStreamingClient[teleroute.Info], error) {
		stream, err := client.Connect(n.ctx, rq)
		if status.Code(err) != codes.Unavailable {
			err = backoff.Permanent(err)
		}
		return stream, err
	}, backoff.WithBackOff(backoff.NewConstantBackOff(50*time.Millisecond)), backoff.WithMaxTries(21), backoff.WithMaxElapsedTime(0))
	if err != nil {
		return backoff.LastError(err)
	}

	go func() {
		defer n.cancel()
		for {
			info, err := infoStream.Recv()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					clog.Errorf(n.ctx, "error receiving info: %v", err)
				}
				break
			}
			im := info.GetInfo()
			clog.Infof(n.ctx, "Connected to %s version %s", im["name"], im["version"])
		}
	}()
	return nil
}

func rawAddrFromPrefixString(s string) (rawAddr []byte, err error) {
	if len(s) == 0 {
		return nil, nil
	}
	var pfx netip.Prefix
	pfx, err = netip.ParsePrefix(s)
	if err == nil {
		rawAddr, err = pfx.Addr().MarshalBinary()
	}
	if err != nil {
		err = fmt.Errorf("invalid CIDR %q: %w", s, err)
	}
	return rawAddr, err
}

func (n *networkState) createEndpoint(r *network.CreateEndpointRequest) (_ *network.CreateEndpointResponse, err error) {
	clog.Debugf(n.ctx, "Create endpoint %.8s %v %v", r.EndpointID, r.Interface, r.Options)
	defer func() {
		if err != nil {
			clog.Error(n.ctx, err)
		}
	}()

	request := &teleroute.CreateEndpointRequest{
		Id: r.EndpointID,
	}
	request.AddrIpv4, err = rawAddrFromPrefixString(r.Interface.Address)
	if err != nil {
		return nil, err
	}
	request.AddrIpv6, err = rawAddrFromPrefixString(r.Interface.AddressIPv6)
	if err != nil {
		return nil, err
	}
	if daemonOpt, ok := r.Options["daemon"].(string); ok {
		request.Daemon, _ = strconv.ParseBool(daemonOpt)
	}
	_, err = callDaemon(n, func(ctx context.Context, client teleroute.TelerouteClient) (*emptypb.Empty, error) {
		return client.CreateEndpoint(ctx, request)
	})
	return &network.CreateEndpointResponse{}, err
}

func (n *networkState) join(r *network.JoinRequest) (response *network.JoinResponse, err error) {
	endpointID := r.EndpointID
	clog.Debugf(n.ctx, "Join endpoint %.8s, sandbox %.8s %v", endpointID, r.SandboxKey, r.Options)

	rsp, err := callDaemon(n, func(ctx context.Context, client teleroute.TelerouteClient) (*teleroute.JoinResponse, error) {
		return client.Join(ctx, &teleroute.EndpointIdentifier{
			Id: endpointID,
		})
	})
	if err != nil {
		return nil, err
	}

	srs, err := staticRoutesFromResponse(rsp)
	if err != nil {
		return nil, err
	}
	response = &network.JoinResponse{
		InterfaceName: network.InterfaceName{
			SrcName:   rsp.InterfaceSrcName,
			DstPrefix: rsp.InterfaceDstPrefix,
		},
		StaticRoutes:          srs,
		DisableGatewayService: rsp.DisableGw,
	}
	if len(rsp.GwIpV4) > 0 {
		var gwIPv4 netip.Prefix
		err = gwIPv4.UnmarshalBinary(rsp.GwIpV4)
		if err != nil {
			return nil, fmt.Errorf("unable to unmarshal GwIpV4 with length %d: %w", len(rsp.GwIpV4), err)
		}
		response.Gateway = gwIPv4.Addr().String()
	}
	if len(rsp.GwIpV6) > 0 {
		var gwIPv6 netip.Prefix
		err = gwIPv6.UnmarshalBinary(rsp.GwIpV6)
		if err != nil {
			return nil, fmt.Errorf("unable to unmarshal GwIpV6 with length %d: %w", len(rsp.GwIpV6), err)
		}
		response.GatewayIPv6 = gwIPv6.Addr().String()
	}
	clog.Debugf(n.ctx, "Join response %v", response)
	return response, nil
}

// staticRoutesFromResponse turns the daemon's routes into libnetwork static routes,
// giving each route a next-hop of its own address family. A mixed-family route set (a
// dual-stack cluster) therefore gets the daemon's IPv4 address as the next-hop for IPv4
// routes and its IPv6 address for IPv6 routes; a single shared next-hop would leave the
// wrong-family routes unusable. A route whose family has no next-hop is emitted as a
// connected route (RouteType 1) rather than via a next-hop (RouteType 0).
func staticRoutesFromResponse(rsp *teleroute.JoinResponse) ([]*network.StaticRoute, error) {
	var viaV4, viaV6, viaLegacy netip.Addr
	if len(rsp.ViaIpV4) > 0 {
		if err := viaV4.UnmarshalBinary(rsp.ViaIpV4); err != nil {
			return nil, fmt.Errorf("unable to unmarshal via_ip_v4 with length %d: %w", len(rsp.ViaIpV4), err)
		}
	}
	if len(rsp.ViaIpV6) > 0 {
		if err := viaV6.UnmarshalBinary(rsp.ViaIpV6); err != nil {
			return nil, fmt.Errorf("unable to unmarshal via_ip_v6 with length %d: %w", len(rsp.ViaIpV6), err)
		}
	}
	// viaLegacy is the deprecated single next-hop. A daemon that predates the
	// per-family fields sends only this, so it is used when the family-specific
	// next-hop is absent.
	if len(rsp.Via) > 0 {
		if err := viaLegacy.UnmarshalBinary(rsp.Via); err != nil {
			return nil, fmt.Errorf("unable to unmarshal via with length %d: %w", len(rsp.Via), err)
		}
	}
	srs := make([]*network.StaticRoute, len(rsp.Routes))
	for i, r := range rsp.Routes {
		var pfx netip.Prefix
		if err := pfx.UnmarshalBinary(r); err != nil {
			return nil, fmt.Errorf("unable to unmarshal route with length %d: %w", len(r), err)
		}
		via := viaV4
		if pfx.Addr().Is6() {
			via = viaV6
		}
		if !via.IsValid() {
			via = viaLegacy
		}
		routeType := 1
		var viaStr string
		if via.IsValid() {
			viaStr = via.String()
			routeType = 0
		}
		srs[i] = &network.StaticRoute{
			Destination: pfx.String(),
			RouteType:   routeType,
			NextHop:     viaStr,
		}
	}
	return srs, nil
}

func (n *networkState) leaveEndpoint(endpointID string) error {
	clog.Debugf(n.ctx, "Leave endpoint %.8s", endpointID)
	_, err := callDaemon(n, func(ctx context.Context, client teleroute.TelerouteClient) (*emptypb.Empty, error) {
		return client.Leave(ctx, &teleroute.EndpointIdentifier{
			Id: endpointID,
		})
	})
	if err != nil {
		code := status.Code(err)
		if code == codes.Canceled || code == codes.Unavailable {
			err = nil
		} else {
			clog.Errorf(n.ctx, "failed to leave endpoint %s: %v", endpointID, err)
		}
	}
	return err
}

func (n *networkState) deleteEndpoint(endpointID string) error {
	clog.Debugf(n.ctx, "Delete endpoint %.8s", endpointID)
	_, err := callDaemon(n, func(ctx context.Context, client teleroute.TelerouteClient) (*emptypb.Empty, error) {
		return client.RemoveEndpoint(ctx, &teleroute.EndpointIdentifier{Id: endpointID})
	})
	if err != nil {
		code := status.Code(err)
		if code == codes.Canceled || code == codes.Unavailable {
			err = nil
		} else {
			clog.Errorf(n.ctx, "failed to leave endpoint %s: %v", endpointID, err)
		}
	}
	return err
}
