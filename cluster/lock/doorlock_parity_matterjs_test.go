// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package lock_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	doorlockcluster "thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// stubSource is a minimal StateSource for tests.
type stubSource struct {
	jammed   bool
	locked   bool
	observed bool
	invoked  []uint32
}

func (s *stubSource) IsJammed() bool                    { return s.jammed }
func (s *stubSource) IsLocked() (locked, observed bool) { return s.locked, s.observed }
func (s *stubSource) LockInvoke(_ context.Context, cmdID datatype.CommandID) error {
	s.invoked = append(s.invoked, uint32(cmdID))
	return nil
}

type matterClusterEntry struct {
	ID       uint32 `json:"id"`
	Name     string `json:"name"`
	Revision uint16 `json:"revision"`
}

type matterSchema struct {
	Clusters []matterClusterEntry `json:"clusters"`
}

func loadSchema(t *testing.T) *matterSchema {
	t.Helper()
	var s matterSchema
	if err := json.Unmarshal(matterparity.SchemaJSON(), &s); err != nil {
		t.Fatalf("unmarshal matter-schema-snapshot.json: %v", err)
	}
	return &s
}

func clusterByID(s *matterSchema, id uint32) (matterClusterEntry, bool) {
	for _, c := range s.Clusters {
		if c.ID == id {
			return c, true
		}
	}
	return matterClusterEntry{}, false
}

// TestParityMatterJS_DoorLockClusterRevision pins DoorLockServer's cluster
// revision against matter.js HEAD so a stale revision is caught before review.
func TestParityMatterJS_DoorLockClusterRevision(t *testing.T) {
	t.Parallel()

	schema := loadSchema(t)
	js, ok := clusterByID(schema, uint32(wire.DoorLockClusterID))
	if !ok {
		t.Fatalf("matter.js schema has no cluster 0x%04X (DoorLock)", wire.DoorLockClusterID)
	}

	srv := doorlockcluster.NewDoorLockServer(doorlockcluster.DoorLockConfig{
		Features: doorlockcluster.FeatureUBOLT,
		Source:   &stubSource{observed: true},
	})

	_, revOK := srv.MatterRead(0xFFFD) // ClusterRevision
	if !revOK {
		t.Fatal("DoorLockServer.MatterRead(ClusterRevision) returned ok=false")
	}

	revAny, _ := srv.MatterRead(0xFFFD)
	rev, _ := revAny.(uint16)
	if rev != js.Revision {
		t.Errorf("DoorLockServer cluster revision %d != matter.js %d for DoorLock (0x%04X)",
			rev, js.Revision, wire.DoorLockClusterID)
	}
}

// TestParityMatterJS_DoorLockMandatoryAttributes verifies that
// DoorLockServer.MatterAttributes() covers all five mandatory attributes and
// that MatterRead returns a valid value for each.
func TestParityMatterJS_DoorLockMandatoryAttributes(t *testing.T) {
	t.Parallel()

	srv := doorlockcluster.NewDoorLockServer(doorlockcluster.DoorLockConfig{
		Features: doorlockcluster.FeatureUBOLT,
		Source:   &stubSource{locked: true, observed: true},
	})

	attrs := make(map[uint32]bool)
	for _, id := range srv.MatterAttributes() {
		attrs[uint32(id)] = true
	}

	mandatory := []struct {
		id   uint32
		name string
	}{
		{uint32(wire.DoorLockAttrLockState), "LockState (0x0000)"},
		{uint32(wire.DoorLockAttrLockType), "LockType (0x0001)"},
		{uint32(wire.DoorLockAttrActuatorEnabled), "ActuatorEnabled (0x0002)"},
		{uint32(wire.DoorLockAttrOperatingMode), "OperatingMode (0x0025)"},
		{uint32(wire.DoorLockAttrSupportedOperatingModes), "SupportedOperatingModes (0x0026)"},
	}

	for _, m := range mandatory {
		if !attrs[m.id] {
			t.Errorf("DoorLockServer.MatterAttributes() missing %s", m.name)
		}
		_, ok := srv.MatterRead(datatype.AttributeID(m.id))
		if !ok {
			t.Errorf("DoorLockServer.MatterRead(0x%04X) returned ok=false for %s", m.id, m.name)
		}
	}
}

// TestParityMatterJS_DoorLockLockStateMapping verifies the three lock state
// transitions: jammed → NotFullyLocked (0), locked → Locked (1),
// unlocked → Unlocked (2), unobserved → nil.
func TestParityMatterJS_DoorLockLockStateMapping(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		src     stubSource
		wantNil bool
		wantVal uint8
	}{
		{
			name:    "jammed → NotFullyLocked",
			src:     stubSource{jammed: true, locked: true, observed: true},
			wantVal: 0,
		},
		{
			name:    "locked → Locked",
			src:     stubSource{locked: true, observed: true},
			wantVal: 1,
		},
		{
			name:    "unlocked → Unlocked",
			src:     stubSource{locked: false, observed: true},
			wantVal: 2,
		},
		{
			name:    "unobserved → nil",
			src:     stubSource{observed: false},
			wantNil: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := tc.src
			srv := doorlockcluster.NewDoorLockServer(doorlockcluster.DoorLockConfig{Features: doorlockcluster.FeatureUBOLT, Source: &src})
			val, ok := srv.MatterRead(wire.DoorLockAttrLockState)
			if !ok {
				t.Fatal("MatterRead returned ok=false")
			}
			if tc.wantNil {
				if val != nil {
					t.Errorf("want nil, got %v", val)
				}
				return
			}
			got, _ := val.(uint8)
			if got != tc.wantVal {
				t.Errorf("LockState = %d, want %d", got, tc.wantVal)
			}
		})
	}
}

// TestParityMatterJS_DoorLockCommandDispatch verifies that MatterInvoke
// routes LockDoor / UnlockDoor / UnboltDoor of a requester with a fabric
// to the source and bumps DataVersion.
func TestParityMatterJS_DoorLockCommandDispatch(t *testing.T) {
	t.Parallel()

	cmds := []uint32{
		uint32(wire.DoorLockCmdLockDoor),
		uint32(wire.DoorLockCmdUnlockDoor),
		uint32(wire.DoorLockCmdUnboltDoor),
	}

	for _, cmdID := range cmds {
		t.Run(t.Name(), func(t *testing.T) {
			t.Parallel()
			src := &stubSource{observed: true}
			srv := doorlockcluster.NewDoorLockServer(doorlockcluster.DoorLockConfig{Features: doorlockcluster.FeatureUBOLT, Source: src})
			dvBefore := srv.MatterDataVersion()

			_, err := srv.MatterInvoke(im.WithFabricFilter(context.Background(), false, 1), datatype.CommandID(cmdID), nil)
			if err != nil {
				t.Fatalf("MatterInvoke(0x%02X) error: %v", cmdID, err)
			}
			if len(src.invoked) == 0 || src.invoked[0] != cmdID {
				t.Errorf("LockInvoke not called with cmdID 0x%02X; got %v", cmdID, src.invoked)
			}
			if srv.MatterDataVersion() == dvBefore {
				t.Error("DataVersion not bumped after successful MatterInvoke")
			}
		})
	}
}

// TestParityMatterJS_DoorLockAcceptedCommands verifies that
// MatterAcceptedCommands advertises LockDoor / UnlockDoor / UnboltDoor.
func TestParityMatterJS_DoorLockAcceptedCommands(t *testing.T) {
	t.Parallel()

	srv := doorlockcluster.NewDoorLockServer(doorlockcluster.DoorLockConfig{
		Features: doorlockcluster.FeatureUBOLT,
		Source:   &stubSource{},
	})
	accepted := make(map[uint32]bool)
	for _, id := range srv.MatterAcceptedCommands() {
		accepted[uint32(id)] = true
	}

	required := []struct {
		id   uint32
		name string
	}{
		{uint32(wire.DoorLockCmdLockDoor), "LockDoor (0x00)"},
		{uint32(wire.DoorLockCmdUnlockDoor), "UnlockDoor (0x01)"},
		{uint32(wire.DoorLockCmdUnboltDoor), "UnboltDoor (0x27)"},
	}
	for _, r := range required {
		if !accepted[r.id] {
			t.Errorf("MatterAcceptedCommands missing %s", r.name)
		}
	}
}

// TestParityMatterJS_DoorLock_OperatingModeWritable: OperatingMode is "RW
// VM" (door-lock.element.ts) and matter.js keeps it as writable state. A
// supported mode (Normal, NoRemoteLockUnlock: their SupportedOperatingModes
// bits are clear) is stored and read back; an unsupported or out-of-enum
// one is a ConstraintError (TC-DRLK-2.1 steps 24b-24d).
func TestParityMatterJS_DoorLock_OperatingModeWritable(t *testing.T) {
	t.Parallel()
	srv := doorlockcluster.NewDoorLockServer(doorlockcluster.DoorLockConfig{Features: doorlockcluster.FeatureUBOLT, Source: &stubSource{observed: true}})
	ctx := context.Background()
	for _, mode := range []uint8{0, 3} {
		if err := srv.MatterWrite(ctx, wire.DoorLockAttrOperatingMode, mode); err != nil {
			t.Fatalf("write OperatingMode=%d: %v", mode, err)
		}
		if v, _ := srv.MatterRead(wire.DoorLockAttrOperatingMode); v != mode {
			t.Fatalf("OperatingMode after writing %d = %v", mode, v)
		}
	}
	for _, mode := range []uint8{1, 2, 4, 5} {
		err := srv.MatterWrite(ctx, wire.DoorLockAttrOperatingMode, mode)
		var st interface{ MatterStatusCode() im.StatusCode }
		if !errors.As(err, &st) || st.MatterStatusCode() != im.StatusConstraintError {
			t.Errorf("write OperatingMode=%d: %v, want ConstraintError", mode, err)
		}
	}
	if err := srv.MatterWrite(ctx, wire.DoorLockAttrLockState, uint8(1)); specserver.StatusOf(err) != im.StatusUnsupportedWrite {
		t.Errorf("LockState write: status %v (%v), want %v", specserver.StatusOf(err), err, im.StatusUnsupportedWrite)
	}
	if err := srv.MatterWrite(ctx, wire.DoorLockAttrOperatingMode, "normal"); err == nil {
		t.Error("a non-numeric OperatingMode was accepted")
	}
}
