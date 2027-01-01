// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/sessionturn"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// TestReadBehindAGroupCommandSeesIt: a controller sends a group command and
// right behind it a Read on its session. The command takes its time; the
// Read is answered after it, with the state it left. Both datagrams enter
// through the socket, whose listener keeps the order, and the command cannot
// give its turn up.
func TestReadBehindAGroupCommandSeesIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const takes = 100 * time.Millisecond // within the listener's bound
		gh := newGroupcastHarness(t, 1)
		lamp := gh.lampIDs()[0]
		gh.lamps[uint16(lamp)].work = func(ctx context.Context) {
			if sessionturn.Leave(ctx) {
				t.Error("the group command could give its turn up")
			}
			time.Sleep(takes)
		}
		key := bytes.Repeat([]byte{0x3C}, 16)
		if st := gh.gcStatus(t, 0x00, joinGroupFields(0x0303, []datatype.EndpointNumber{lamp}, 0x0044, key, bptr(true), nil, nil)); !st.IsSuccess() {
			t.Fatalf("JoinGroup: %v", st)
		}
		on := newGroupSender(t, key).seal(0x0303, im.OpcodeInvokeRequest, groupInvoke(t, 0x0006, 0x01, nil))
		const xid = 0x2222
		read := gh.sealOn(xid, im.OpcodeReadRequest, readPayload(t, im.ReadRequest{AttributeRequests: []im.ConcreteAttributePath{{
			Endpoint: lamp, HasEndpoint: true, Cluster: 0x0006, HasCluster: true, HasAttribute: true,
		}}}))

		sent := time.Now()
		gh.send(t, on)
		gh.send(t, read)
		op, payload, ok := gh.replyOn(xid)
		if !ok || op != im.OpcodeReportData {
			t.Fatalf("Read answered opcode 0x%02X (ok=%v)", op, ok)
		}
		value := decodeTLVTree(t, payload).mustChild(t, 1).Children[0].mustChild(t, 1).mustChild(t, 2)
		if !value.El.Bool {
			t.Errorf("the Read behind the group On was answered OnOff=false after %v, want the state after the command", time.Since(sent))
		}
		if waited := time.Since(sent); waited != takes {
			t.Errorf("the Read was answered after %v, want %v, when the command ended", waited, takes)
		}
	})
}

// TestAGroupCommandThatDoesNotReturn: the next group message waits for a bounded
// time behind one whose handler does not come back, and runs then.
func TestAGroupCommandThatDoesNotReturn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		gh := newGroupcastHarness(t, 1)
		lamp := gh.lampIDs()[0]
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		start := time.Now()
		ran := make(chan time.Duration, 2)
		var calls atomic.Int32
		gh.lamps[uint16(lamp)].work = func(context.Context) {
			ran <- time.Since(start)
			if calls.Add(1) == 1 {
				<-release
			}
		}
		key := bytes.Repeat([]byte{0x3C}, 16)
		if st := gh.gcStatus(t, 0x00, joinGroupFields(0x0303, []datatype.EndpointNumber{lamp}, 0x0044, key, bptr(true), nil, nil)); !st.IsSuccess() {
			t.Fatalf("JoinGroup: %v", st)
		}
		sender := newGroupSender(t, key)
		start = time.Now()
		for range 2 {
			gh.send(t, sender.seal(0x0303, im.OpcodeInvokeRequest, groupInvoke(t, 0x0006, 0x01, nil)))
		}
		if at := <-ran; at != 0 {
			t.Errorf("the first group command ran after %v", at)
		}
		select {
		case at := <-ran:
			if at == 0 || at > 10*time.Second {
				t.Errorf("the second group command ran after %v, want behind the first one's bound", at)
			}
		case <-time.After(time.Minute):
			t.Error("the group stream stands still behind a command that does not return")
		}
	})
}

// BenchmarkGroupDatagramUnopened is the whole handling of a forged group
// datagram of the largest size: a captured one whose tag no key opens, with
// the group session id of a key the node holds, so that every candidate is
// tried. It is what one such datagram delays the unicast messages behind it
// by, and with it the reason of transport/udp's maxBarrierBacklog. The key
// populations are those of groups' BenchmarkDecodeUnopenedDatagram.
func BenchmarkGroupDatagramUnopened(b *testing.B) {
	for _, c := range []struct{ fabrics, keySets int }{{5, 3}, {254, 19}} {
		b.Run(fmt.Sprintf("%dx%d", c.fabrics, c.keySets), func(b *testing.B) {
			ctx := context.Background()
			st := openHarnessStore(b)
			key := func(fabric, set, epoch int) []byte {
				return append(bytes.Repeat([]byte{0x5A}, 13), byte(fabric), byte(set), byte(epoch))
			}
			for f := range c.fabrics {
				compressed := harnessCompressedID
				compressed[7] += byte(f)
				idx := addHarnessFabric(b, st, datatype.FabricID(f+1), compressed) //nolint:gosec // G115: f < 254
				for s := range c.keySets {
					id := uint16(s + 1) //nolint:gosec // G115: s < 19
					if err := st.UpsertGroupKeySet(ctx, store.GroupKeySet{
						FabricIndex: idx, GroupKeySetID: id,
						EpochKey0: key(f, s, 0), EpochStart0: 1, EpochKey1: key(f, s, 1), EpochStart1: 2, EpochKey2: key(f, s, 2), EpochStart2: 3,
					}); err != nil {
						b.Fatal(err)
					}
					if err := st.SetGroupKeyMapping(ctx, store.GroupKeyMapping{FabricIndex: idx, GroupID: datatype.GroupID(0x0100 + id), GroupKeySetID: id}); err != nil {
						b.Fatal(err)
					}
				}
			}
			mgr, err := groups.NewManager(st, nil)
			if err != nil {
				b.Fatal(err)
			}
			br := &Bridge{cfg: Config{Version: versiontest.Profile()}, logger: slog.New(slog.DiscardHandler), groupMessaging: mgr}
			forged := tamper(newGroupSender(b, key(0, 0, 0)).seal(0x0101, im.OpcodeInvokeRequest, make([]byte, 1200)))
			src := routeOf(&net.UDPAddr{IP: net.ParseIP("fd00::1"), Port: 5540})
			for range 2 { // the first loads the fabrics
				if err := br.dispatch(ctx, forged, src); err == nil {
					b.Fatal("the forged datagram passed")
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				_ = br.dispatch(ctx, forged, src)
			}
		})
	}
}
