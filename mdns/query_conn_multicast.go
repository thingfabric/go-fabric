// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns

import (
	"errors"
	"fmt"
	"net"
	"sync"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"

	"thingfabric.dev/go-fabric/clock"
)

// multicastQueryConn is the production [QueryConn]: the mDNS groups on
// every multicast interface, UDP/5353, shared with the advertiser.
type multicastQueryConn struct {
	pc4 *ipv4.PacketConn
	pc6 *ipv6.PacketConn
	// iface judges the receiving interface where no control message
	// reports it (Windows, socket_iface_windows.go, #744).
	iface ifaceIO
	out   chan QueryResponse
	once  sync.Once
	wg    sync.WaitGroup
}

func openMulticastQueryConn() (QueryConn, error) {
	c := &multicastQueryConn{out: make(chan QueryResponse, 16)}
	pc4, err4 := joinMcast4()
	if err4 == nil {
		c.pc4 = pc4
		c.wg.Go(func() { c.read4() })
	}
	pc6, err6 := joinMcast6()
	if err6 == nil {
		c.pc6 = pc6
		c.wg.Go(func() { c.read6() })
	}
	if c.pc4 == nil && c.pc6 == nil {
		return nil, fmt.Errorf("join mDNS groups: %w / %w", err4, err6)
	}
	return c, nil
}

func (c *multicastQueryConn) Send(msg []byte) error {
	var errs []error
	sent := false
	if c.pc4 != nil {
		if _, err := c.pc4.WriteTo(msg, nil, &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}); err != nil {
			errs = append(errs, err)
		} else {
			sent = true
		}
	}
	if c.pc6 != nil {
		if _, err := c.pc6.WriteTo(msg, nil, &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}); err != nil {
			errs = append(errs, err)
		} else {
			sent = true
		}
	}
	if sent {
		return nil
	}
	return errors.Join(errs...)
}

func (c *multicastQueryConn) deliver(buf []byte, ifIndex int) {
	msg := append([]byte(nil), buf...)
	select {
	case c.out <- QueryResponse{Msg: msg, IfIndex: ifIndex}:
	default: // a full queue drops; the next retry asks again
	}
}

func (c *multicastQueryConn) read4() {
	buf := make([]byte, 9000)
	for {
		n, cm, src, err := c.pc4.ReadFrom(buf)
		if err != nil {
			return
		}
		ifIndex := 0
		if cm != nil {
			ifIndex = cm.IfIndex
		}
		ifIndex = c.iface.receivedOn(ifIndex, src, clock.System{})
		c.deliver(buf[:n], ifIndex)
	}
}

func (c *multicastQueryConn) read6() {
	buf := make([]byte, 9000)
	for {
		n, cm, src, err := c.pc6.ReadFrom(buf)
		if err != nil {
			return
		}
		ifIndex := 0
		if cm != nil {
			ifIndex = cm.IfIndex
		}
		ifIndex = c.iface.receivedOn(ifIndex, src, clock.System{})
		c.deliver(buf[:n], ifIndex)
	}
}

func (c *multicastQueryConn) Responses() <-chan QueryResponse { return c.out }

func (c *multicastQueryConn) Close() error {
	c.once.Do(func() {
		if c.pc4 != nil {
			_ = c.pc4.Close()
		}
		if c.pc6 != nil {
			_ = c.pc6.Close()
		}
		c.wg.Wait()
	})
	return nil
}
