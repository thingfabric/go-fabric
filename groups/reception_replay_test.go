// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Copyright 2022-2023 Project CHIP Authors, Apache-2.0.

package groups

// The reception state of group messages is one replay window per
// operational key and source node id, as matter.js keeps it
// (packages/protocol/src/groups/MessagingState.ts:19, :80-90 at effbe2151:
// a Map per operational key, one entry set per source node id, removed by
// forgetReceptionState :97-99 alone), bounded per key without eviction
// (maxGroupSendersPerKey). These cases pin what that buys, which a bounded
// table with eviction cannot give: a recorded datagram stays a duplicate
// for as long as its key is held, however many other senders were seen
// since, and only a message that authenticates under a mapped key adds an
// entry. matter.js has no test of either to port.

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// receptionEntries is how many source node ids the Manager holds a
// reception window for under key.
func receptionEntries(m *Manager, key []byte) int {
	m.receptionMu.Lock()
	defer m.receptionMu.Unlock()
	r, ok := m.reception[opKey(key)]
	if !ok {
		return 0
	}
	return len(r.windows)
}

// TestRecordedGroupMessageStaysADuplicate: a party without the group key
// holds one recorded datagram of each of n senders and presents them
// again, round-robin and oldest first. With the table bounded at 15
// senders and the least recently accepted one evicted, every such replay
// of 16 or more senders came back as a new message. With the bound that
// evicts nobody, a sender beyond it is refused from its first message on,
// and no replay is ever taken for a new one.
func TestRecordedGroupMessageStaysADuplicate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	op, sid := opKeyOf(t, 0xA1)

	for _, senders := range []int{16, 100, 1000} {
		t.Run(fmt.Sprintf("%d senders", senders), func(t *testing.T) {
			t.Parallel()
			m, _ := newTestManager(t)
			held := min(senders, maxGroupSendersPerKey)
			recorded := make([][]byte, senders)
			for s := range recorded {
				recorded[s] = sealGroup(t, op, datatype.GroupID(sid), 0x0101, uint64(s+1), 7, true, imPayload([]byte("toggle")))
				msg, err := m.Decode(ctx, recorded[s])
				if s >= held {
					if !errors.Is(err, errReceptionFull) {
						t.Fatalf("the message of sender %d beyond the bound: err %v, want errReceptionFull", s+1, err)
					}
					continue
				}
				if err != nil {
					t.Fatalf("the message of sender %d: %v", s+1, err)
				}
				if msg.Duplicate {
					t.Fatalf("the first message of sender %d was taken for a replay", s+1)
				}
			}
			if got := receptionEntries(m, op); got != held {
				t.Errorf("%d reception windows after %d senders, want %d", got, senders, held)
			}

			accepted := 0
			for range 3 {
				for s := range recorded {
					msg, err := m.Decode(ctx, recorded[s])
					if s >= held {
						if !errors.Is(err, errReceptionFull) {
							t.Fatalf("the replay of sender %d beyond the bound: err %v, want errReceptionFull", s+1, err)
						}
						continue
					}
					if err != nil {
						t.Fatalf("the replay of sender %d: %v", s+1, err)
					}
					if !msg.Duplicate {
						accepted++
					}
				}
			}
			if accepted != 0 {
				t.Fatalf("%d of %d byte-identical replays were accepted as new messages", accepted, 3*senders)
			}

			// A real sender is not lost among them: its next counter is new,
			// and the one before stays refused.
			for _, source := range []uint64{1, uint64(held)} {
				next, err := m.Decode(ctx, sealGroup(t, op, datatype.GroupID(sid), 0x0101, source, 8, true, imPayload([]byte("toggle"))))
				if err != nil || next.Duplicate {
					t.Fatalf("the next message of sender %d: err %v, duplicate %v", source, err, next != nil && next.Duplicate)
				}
				old, err := m.Decode(ctx, recorded[source-1])
				if err != nil || !old.Duplicate {
					t.Fatalf("the recorded message of sender %d after its next one: err %v, want a duplicate", source, err)
				}
			}
		})
	}
}

// TestReceptionStateOfOneKeyIsNotAnothers: the windows are per operational
// key, so the senders seen under one key take nothing from the replay
// protection under another.
func TestReceptionStateOfOneKeyIsNotAnothers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	op, sid := opKeyOf(t, 0xA1)
	m, _ := newTestManager(t)
	other := bytes.Repeat([]byte{9}, keySize)
	if !window(m, other, 1).Accept(1000) {
		t.Fatal("precondition: the first counter under the other key was refused")
	}
	for source := uint64(1); source <= maxGroupSendersPerKey; source++ {
		if _, err := m.Decode(ctx, sealGroup(t, op, datatype.GroupID(sid), 0x0101, source, 1, true, imPayload([]byte("x")))); err != nil {
			t.Fatal(err)
		}
	}
	if window(m, other, 1).Accept(1000) {
		t.Fatal("a replay under one key was accepted after a full table of senders under another")
	}
	if got := receptionEntries(m, other); got != 1 {
		t.Fatalf("%d reception windows under the other key, want 1", got)
	}
}

// TestOnlyAnAuthenticatedGroupMessageCreatesReceptionState: the table grows
// with the source node ids a holder of the group key states, and with
// nothing else. A datagram that does not authenticate under a mapped key
// — a forged source node id, a changed counter, a wrong key under the
// right session id — is refused before the reception state is touched, so
// a party without the key cannot add an entry, whatever it sends.
func TestOnlyAnAuthenticatedGroupMessageCreatesReceptionState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	op, sid := opKeyOf(t, 0xA1)
	total := func(m *Manager) int {
		m.receptionMu.Lock()
		defer m.receptionMu.Unlock()
		n := 0
		for _, perKey := range m.reception {
			n += len(perKey.windows)
		}
		return n
	}

	t.Run("a recorded message under 1000 forged source node ids", func(t *testing.T) {
		t.Parallel()
		m, _ := newTestManager(t)
		// Without privacy the header is in the clear: flags, session id,
		// security flags, counter (4), source node id (8) at offset 8.
		genuine := sealGroup(t, op, datatype.GroupID(sid), 0x0101, 1, 7, false, imPayload([]byte("toggle")))
		for source := uint64(2); source <= 1001; source++ {
			forged := append([]byte(nil), genuine...)
			binary.LittleEndian.PutUint64(forged[8:16], source)
			if _, err := m.Decode(ctx, forged); !errors.Is(err, ErrDecrypt) {
				t.Fatalf("a forged source node id %d: err = %v, want ErrDecrypt", source, err)
			}
		}
		if got := total(m); got != 0 {
			t.Fatalf("%d reception windows after 1000 datagrams that do not authenticate, want none", got)
		}
		// The genuine one creates the first and only entry.
		if msg, err := m.Decode(ctx, genuine); err != nil || msg.Duplicate {
			t.Fatalf("the genuine message: err %v, duplicate %v", err, msg != nil && msg.Duplicate)
		}
		if got := total(m); got != 1 {
			t.Fatalf("%d reception windows after one authenticated message, want 1", got)
		}
	})

	t.Run("a changed counter, a changed payload, a changed tag", func(t *testing.T) {
		t.Parallel()
		m, _ := newTestManager(t)
		genuine := sealGroup(t, op, datatype.GroupID(sid), 0x0101, 1, 7, false, imPayload([]byte("toggle")))
		for name, at := range map[string]int{"counter": 4, "payload": len(genuine) - 17, "tag": len(genuine) - 1} {
			forged := append([]byte(nil), genuine...)
			forged[at] ^= 0x01
			if _, err := m.Decode(ctx, forged); !errors.Is(err, ErrDecrypt) {
				t.Fatalf("a changed %s: err = %v, want ErrDecrypt", name, err)
			}
		}
		if got := total(m); got != 0 {
			t.Fatalf("%d reception windows after datagrams that do not authenticate, want none", got)
		}
	})

	t.Run("a key the node does not hold, under a session id it does", func(t *testing.T) {
		t.Parallel()
		m, _ := newTestManager(t)
		foreign, _ := opKeyOf(t, 0xEE)
		for _, privacy := range []bool{false, true} {
			for source := uint64(1); source <= 100; source++ {
				if _, err := m.Decode(ctx, sealGroup(t, foreign, datatype.GroupID(sid), 0x0101, source, 7, privacy, imPayload([]byte("toggle")))); !errors.Is(err, ErrDecrypt) {
					t.Fatalf("privacy %v, source %d: err = %v, want ErrDecrypt", privacy, source, err)
				}
			}
		}
		if got := total(m); got != 0 {
			t.Fatalf("%d reception windows after datagrams under a foreign key, want none", got)
		}
	})

	t.Run("a key set no group is mapped to", func(t *testing.T) {
		t.Parallel()
		m, st := newTestManager(t)
		st.putKeySet(1, store.GroupKeySet{GroupKeySetID: 0x20, EpochKey0: epochKeyOf(0xB2), EpochStart0: 1})
		if err := m.Reload(ctx, 1); err != nil {
			t.Fatal(err)
		}
		unmapped, unmappedSID := opKeyOf(t, 0xB2)
		_, err := m.Decode(ctx, sealGroup(t, unmapped, datatype.GroupID(unmappedSID), 0x0101, 1, 7, true, imPayload([]byte("toggle"))))
		if !errors.Is(err, ErrNoKey) {
			t.Fatalf("err = %v, want no key candidate", err)
		}
		if got := total(m); got != 0 {
			t.Fatalf("%d reception windows after a message under an unmapped key set, want none", got)
		}
	})

	// A mapped key that opens a message for a group GroupKeyMap does not
	// map to it fails as a candidate (matter.js GroupSession.ts:432-434 at
	// effbe2151) before the reception state is touched.
	t.Run("a mapped key for a group it is not mapped to", func(t *testing.T) {
		t.Parallel()
		m, _ := newTestManager(t)
		_, err := m.Decode(ctx, sealGroup(t, op, datatype.GroupID(sid), 0x0202, 1, 7, true, imPayload([]byte("toggle"))))
		var rejected *DecodeError
		if !errors.As(err, &rejected) || rejected.GroupFabricIndex != 1 || rejected.GroupID != 0x0202 {
			t.Fatalf("err = %v (%+v), want a DecodeError naming group 0x0202 of fabric 1", err, rejected)
		}
		if got := total(m); got != 0 {
			t.Fatalf("%d reception windows after a message its key is not mapped for, want none", got)
		}
	})
}
