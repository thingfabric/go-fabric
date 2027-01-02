// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mdns

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/net/ipv4"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/internal/clockvar"
)

// step is one read of a scripted socket: an error, or a message.
type step struct {
	err     error
	msg     string
	ifIndex int
	src     *net.UDPAddr
}

// scripted is a read function that returns steps in order and then runs into
// its deadline until ctx ends.
func scripted(ctx context.Context, steps []step) func([]byte) (int, int, net.Addr, error) {
	return func(buf []byte) (int, int, net.Addr, error) {
		if len(steps) == 0 {
			<-ctx.Done()
			return 0, 0, nil, timeoutErr{}
		}
		s := steps[0]
		steps = steps[1:]
		return copy(buf, s.msg), s.ifIndex, s.src, s.err
	}
}

// atHome sets the interfaces the sockets' host has.
func atHome(s *sockets, table ...ifaceNets) {
	s.clk.Store(clocktest.New(testEpoch))
	s.table = ifaceTable{table: table, taken: testEpoch, read: true}
}

func failedRead(err error) error {
	return &net.OpError{Op: "read", Net: "udp", Err: os.NewSyscallError("recvfrom", err)}
}

// TestReceiveLoopsOutliveADatagramTooLong: any number of datagrams longer than
// the buffer, reported as read errors, costs neither a responder nor a querier
// its loop, nor any time.
func TestReceiveLoopsOutliveADatagramTooLong(t *testing.T) {
	t.Parallel()
	for _, querier := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			var got []string
			s := &sockets{log: discardLog, clk: new(clockvar.Var), handle: func(b []byte, _ int, _ *net.UDPAddr) { got = append(got, string(b)) }}
			if querier {
				s.querier = discardLog
			}
			atHome(s, ifaceNets{index: 7, name: "eth0", nets: []*net.IPNet{mustCIDR(t, "192.0.2.20/24")}})
			steps := slices.Repeat([]step{{err: failedRead(syscall.EMSGSIZE)}}, 3*maxConsecutiveReadErrors)
			steps = append(steps, step{msg: "next", ifIndex: 7, src: &net.UDPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 5353}})
			ctx, cancel := context.WithCancel(t.Context())
			go s.serve(ctx, "v4", scripted(ctx, steps))
			synctest.Wait()
			cancel()
			synctest.Wait()
			if !slices.Equal(got, []string{"next"}) || s.err() != nil {
				t.Errorf("querier %v: handled %q, error %v, want the message after them", querier, got, s.err())
			}
		})
	}
}

// TestQuerierOutlivesAReadError: a querier reads on after a read that failed.
// One that fails for good is given up, says so in the log, and its next query
// fails instead of waiting for answers nobody reads.
func TestQuerierOutlivesAReadError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		q := newMulticastQueryConn(nil, slog.New(slog.NewTextHandler(&log, nil)))
		q.wire.table = ifaceTable{table: []ifaceNets{{index: 7, nets: []*net.IPNet{mustCIDR(t, "192.0.2.20/24")}}}, taken: time.Now(), read: true}
		q.wire.loops = 1
		broken := failedRead(syscall.ENOBUFS)
		steps := slices.Repeat([]step{{err: broken}}, 3+maxConsecutiveReadErrors)
		steps[2] = step{msg: "answer", ifIndex: 7, src: &net.UDPAddr{IP: net.IPv4(192, 0, 2, 9), Port: 5353}}
		done := make(chan struct{})
		go func() {
			defer close(done)
			q.wire.serve(t.Context(), "v4", scripted(t.Context(), steps))
		}()
		if r := <-q.Responses(); string(r.Msg) != "answer" {
			t.Fatalf("took %q, want the answer after two failed reads", r.Msg)
		}
		if err := q.Send([]byte("query")); errors.Is(err, ErrReceiveStopped) {
			t.Fatalf("Send = %v while the loop reads", err)
		}
		<-done
		if err := q.Send([]byte("query")); !errors.Is(err, ErrReceiveStopped) || !errors.Is(err, syscall.ENOBUFS) {
			t.Fatalf("Send = %v after the loop gave up, want ErrReceiveStopped with the read error", err)
		}
		if n := strings.Count(log.String(), "mdns.querier.receive_stopped"); n != 1 || strings.Contains(log.String(), "mdns.responder") {
			t.Fatalf("log:\n%s\nwant one mdns.querier.receive_stopped and no line of a responder", log.String())
		}
	})
}

// TestReceiveLoopOnADatagramTooLong sends a datagram longer than the receive
// buffer and one after it to a real socket: whether the system cuts the first or
// fails the read, the second arrives.
func TestReceiveLoopOnADatagramTooLong(t *testing.T) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	q := newMulticastQueryConn(nil, discardLog)
	q.wire.pc4 = ipv4.NewPacketConn(conn)
	q.wire.start()
	defer func() { _ = q.Close() }()
	from, err := net.DialUDP("udp4", nil, conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = from.Close() }()
	if _, err := from.Write(make([]byte, 9001)); err != nil {
		t.Fatal(err)
	}
	if _, err := from.Write([]byte("next")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		select {
		case r := <-q.Responses():
			if string(r.Msg) == "next" {
				return
			}
		case <-ctx.Done():
			t.Fatal("the message after the long datagram did not arrive")
		}
	}
}
