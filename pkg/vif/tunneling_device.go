package vif

import (
	"context"

	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/telepresenceio/clog"
	"github.com/telepresenceio/telepresence/v2/pkg/routing"
	"github.com/telepresenceio/telepresence/v2/pkg/tunnel"
)

type TunnelingDevice struct {
	stack  *stack.Stack
	Device Device
	Router *Router
	table  routing.Table
}

func NewTunnelingDevice(ctx context.Context, tunnelStreamCreator tunnel.StreamCreator) (vif *TunnelingDevice, err error) {
	var (
		routingTable routing.Table
		dev          Device
		ep           stack.LinkEndpoint
		netStack     *stack.Stack
	)
	defer func() {
		if err != nil {
			if netStack != nil {
				netStack.Close()
			}
			if ep != nil {
				ep.Close()
			}
			if dev != nil {
				dev.Close()
			}
			if routingTable != nil {
				routingTable.Close(ctx)
			}
		}
	}()
	routingTable, err = routing.OpenTable(ctx)
	if err != nil {
		return nil, err
	}
	dev, err = OpenTun(ctx)
	if err != nil {
		return nil, err
	}
	ep, err = dev.NewLinkEndpoint()
	if err != nil {
		return nil, err
	}
	netStack, _, err = NewStack(ctx, ep, tunnelStreamCreator)
	if err != nil {
		return nil, err
	}
	router := NewRouter(dev, routingTable)
	return &TunnelingDevice{
		stack:  netStack,
		Device: dev,
		Router: router,
		table:  routingTable,
	}, nil
}

func (vif *TunnelingDevice) Close(ctx context.Context) error {
	vif.stack.Close()
	vif.Router.Close(ctx)
	vif.Device.Close()
	return vif.table.Close(ctx)
}

func (vif *TunnelingDevice) Run(ctx context.Context) (err error) {
	vif.stack.Wait()
	clog.Debug(ctx, "VIF ended")
	return nil
}
