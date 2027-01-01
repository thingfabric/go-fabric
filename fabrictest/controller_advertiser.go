// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// controllerAdvertiser records what a controller built on
// [Site.ControllerConfig] publishes — the operational record of its root node
// and its commissioner record when it has one — so that the site
// answers for it: a device resolves the controller's operational address
// ([siteResolver]) the way it resolves a device's, and a DNS-SD query of a
// controller's browser sees the records. The real network's responder is
// what [mdns.NewResponder] gives a program.
type controllerAdvertiser struct {
	// addr is the controller's socket on the in-memory network; nil on a
	// loopback site, where New binds its own and the address is the one
	// its records publish (address).
	addr  *net.UDPAddr
	index int

	mu       sync.Mutex
	services []mdns.Service
}

var _ mdns.Advertiser = (*controllerAdvertiser)(nil)

// Enabled implements [mdns.Advertiser]: the site answers for the records,
// as the network would for a responder's (the behaviour of an advertiser
// that publishes).
func (a *controllerAdvertiser) Enabled() bool { return true }

// TriggerReannounce implements [mdns.Advertiser]: the site answers from
// the records as they stand; there is nothing to announce.
func (a *controllerAdvertiser) TriggerReannounce(context.Context) {}

// ServiceConnected implements [mdns.Advertiser]: no broadcast schedule.
func (a *controllerAdvertiser) ServiceConnected(string, string) {}

// ServiceDisconnected implements [mdns.Advertiser]: no broadcast schedule.
func (a *controllerAdvertiser) ServiceDisconnected(string, string) {}

// ServiceRetransmission implements [mdns.Advertiser]: no broadcast
// schedule.
func (a *controllerAdvertiser) ServiceRetransmission(string, string) {}

// Err implements [mdns.Advertiser]: the in-memory records cannot fail.
func (a *controllerAdvertiser) Err() error { return nil }

func (a *controllerAdvertiser) Publish(_ context.Context, svc mdns.Service, event mdns.BroadcastEvent) error {
	// Active reports the addresses the records are answered with, as a
	// responder's does.
	svc.Addresses = []net.IP{a.ip()}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.services {
		if a.services[i].InstanceName == svc.InstanceName && a.services[i].ServiceType == svc.ServiceType {
			a.services[i] = svc
			return nil
		}
	}
	a.services = append(a.services, svc)
	return nil
}

func (a *controllerAdvertiser) Withdraw(_ context.Context, instanceName, serviceType string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.services {
		if a.services[i].InstanceName == instanceName && a.services[i].ServiceType == serviceType {
			a.services = append(a.services[:i], a.services[i+1:]...)
			return nil
		}
	}
	return nil
}

func (a *controllerAdvertiser) Active() []mdns.Service {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]mdns.Service(nil), a.services...)
}

func (a *controllerAdvertiser) Close() error {
	a.mu.Lock()
	a.services = nil
	a.mu.Unlock()
	return nil
}

// ip is the controller's address in the records the site answers: its
// socket's on the in-memory network, [::1] on loopback.
func (a *controllerAdvertiser) ip() net.IP {
	if a.addr != nil {
		return a.addr.IP
	}
	return net.IPv6loopback
}

// address is where the controller of svc is reached: its socket on the
// in-memory network, or on loopback [::1] at the port svc publishes —
// the controller's own socket's (controller/serve.go, advertise.go).
func (a *controllerAdvertiser) address(svc *mdns.Service) *net.UDPAddr {
	if a.addr != nil {
		return a.addr
	}
	return &net.UDPAddr{IP: net.IPv6loopback, Port: int(svc.Port)}
}

// answersOperational returns the address of the controller when it
// published the operational record of nodeID on compressedFabricID, nil
// when it did not.
func (a *controllerAdvertiser) answersOperational(compressedFabricID [8]byte, nodeID datatype.NodeID) *net.UDPAddr {
	want := fmt.Sprintf("%016X-%016X", compressedFabricID, nodeID)
	services := a.Active()
	for i := range services {
		if services[i].ServiceType == mdns.ServiceTypeOperational && strings.EqualFold(services[i].InstanceName, want) {
			return a.address(&services[i])
		}
	}
	return nil
}

// controllerAdvertiser returns the advertiser a controller of index on
// addr publishes through, kept by the site.
func (s *Site) controllerAdvertiser(index int, addr *net.UDPAddr) *controllerAdvertiser {
	a := &controllerAdvertiser{addr: addr, index: index}
	s.advMu.Lock()
	s.advertisers = append(s.advertisers, a)
	s.advMu.Unlock()
	return a
}

func (s *Site) controllerAdvertisers() []*controllerAdvertiser {
	s.advMu.Lock()
	defer s.advMu.Unlock()
	return append([]*controllerAdvertiser(nil), s.advertisers...)
}
