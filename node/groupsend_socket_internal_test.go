// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"errors"
	"net"
	"testing"

	"thingfabric.dev/go-fabric/transport/udp"
)

// multicastConn is a socket that counts what it sends, or fails to with err.
type multicastConn struct {
	udp.PacketConn
	err  error
	sent int
}

func (*multicastConn) JoinGroup(net.IP) error  { return nil }
func (*multicastConn) LeaveGroup(net.IP) error { return nil }
func (*multicastConn) Close() error            { return nil }
func (c *multicastConn) SendMulticast(net.IP, int, []byte) error {
	if c.err == nil {
		c.sent++
	}
	return c.err
}

// TestAGroupMessageLeavesOnANewSocket: a send on a socket that is gone opens a new
// one and goes out on it; a send that fails for the network's sake opens none.
func TestAGroupMessageLeavesOnANewSocket(t *testing.T) {
	t.Parallel()
	group := net.ParseIP("ff35:40:fd00::100:1")
	first, second := &multicastConn{err: errors.New("no route")}, &multicastConn{}
	opens := 0
	s := &groupSocket{current: udp.NewFromConn(first), open: func() (*udp.Listener, error) {
		opens++
		return udp.NewFromConn(second), nil
	}}
	if err := s.SendMulticast(group, 5540, []byte{1}); err == nil || opens != 0 {
		t.Fatalf("a send without a route = %v after %d opens, want its error and no open", err, opens)
	}
	first.err = net.ErrClosed
	for range 2 {
		if err := s.SendMulticast(group, 5540, []byte{1}); err != nil {
			t.Fatalf("a send on a socket that is gone: %v", err)
		}
	}
	if opens != 1 || second.sent != 2 {
		t.Errorf("%d opens, %d messages on the new socket, want 1 and 2", opens, second.sent)
	}
	_ = s.Close()
	second.err = net.ErrClosed
	if err := s.SendMulticast(group, 5540, []byte{1}); err == nil || opens != 1 {
		t.Errorf("a send after Close = %v after %d opens, want an error and no new socket", err, opens)
	}
}
