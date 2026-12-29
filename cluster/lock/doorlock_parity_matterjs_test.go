// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package lock_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	doorlockcluster "thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	matterparity "thingfabric.dev/go-fabric/parity"
)

// stubSource is a minimal StateSource for tests.
type stubSource struct {
	jammed   bool
	locked   bool
	observed bool
	invoked  []uint32
}

func (s *stubSource) IsJammed(_ context.Context) bool                    { return s.jammed }
func (s *stubSource) IsLocked(_ context.Context) (locked, observed bool) { return s.locked, s.observed }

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
		t.Fatalf("unmarshal parity/schema.json: %v", err)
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
	js, ok := clusterByID(schema, uint32(lockdef.ClusterID))
	if !ok {
		t.Fatalf("matter.js schema has no cluster 0x%04X (DoorLock)", lockdef.ClusterID)
	}

	srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{
		Version:  versiontest.Profile(),
		Features: lockdef.FeatureUnbolting,
		Source:   &stubSource{observed: true},
	}))

	_, revOK := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD) // ClusterRevision
	if !revOK {
		t.Fatal("DoorLockServer.MatterRead(ClusterRevision) returned ok=false")
	}

	revAny, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xFFFD)
	rev, _ := revAny.(uint16)
	if rev != js.Revision {
		t.Errorf("DoorLockServer cluster revision %d != matter.js %d for DoorLock (0x%04X)",
			rev, js.Revision, lockdef.ClusterID)
	}
}

// TestParityMatterJS_DoorLockMandatoryAttributes verifies that
// DoorLockServer.MatterDescribe().Attributes covers all five mandatory attributes and
// that MatterRead answers each.
func TestParityMatterJS_DoorLockMandatoryAttributes(t *testing.T) {
	t.Parallel()

	srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{
		Version:  versiontest.Profile(),
		Features: lockdef.FeatureUnbolting,
		Source:   &stubSource{locked: true, observed: true},
	}))

	attrs := make(map[uint32]bool)
	for _, id := range srv.MatterDescribe().Attributes {
		attrs[uint32(id)] = true
	}

	mandatory := []struct {
		id   uint32
		name string
	}{
		{uint32(lockdef.AttrLockState), "LockState (0x0000)"},
		{uint32(lockdef.AttrLockType), "LockType (0x0001)"},
		{uint32(lockdef.AttrActuatorEnabled), "ActuatorEnabled (0x0002)"},
		{uint32(lockdef.AttrOperatingMode), "OperatingMode (0x0025)"},
		{uint32(lockdef.AttrSupportedOperatingModes), "SupportedOperatingModes (0x0026)"},
	}

	for _, m := range mandatory {
		if !attrs[m.id] {
			t.Errorf("DoorLockServer.MatterDescribe().Attributes missing %s", m.name)
		}
		_, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(m.id))
		if !ok {
			t.Errorf("DoorLockServer.MatterRead(0x%04X) returned ok=false for %s", m.id, m.name)
		}
	}
}

// TestParityMatterJS_DoorLockLockStateMapping verifies the four LockState
// mappings: jammed → NotFullyLocked (0), locked → Locked (1),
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
			srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: &src}))
			val, ok := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lockdef.AttrLockState)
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
		uint32(lockdef.CmdLockDoor),
		uint32(lockdef.CmdUnlockDoor),
		uint32(lockdef.CmdUnboltDoor),
	}

	for _, cmdID := range cmds {
		t.Run(t.Name(), func(t *testing.T) {
			t.Parallel()
			src := &stubSource{observed: true}
			srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: src}))
			dvBefore := srv.MatterDataVersion()

			_, err := srv.MatterInvoke(contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1}), datatype.CommandID(cmdID), nil)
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
// The description's AcceptedCommands advertises LockDoor / UnlockDoor / UnboltDoor.
func TestParityMatterJS_DoorLockAcceptedCommands(t *testing.T) {
	t.Parallel()

	srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{
		Version:  versiontest.Profile(),
		Features: lockdef.FeatureUnbolting,
		Source:   &stubSource{},
	}))
	accepted := make(map[uint32]bool)
	for _, id := range srv.MatterDescribe().AcceptedCommands {
		accepted[uint32(id)] = true
	}

	required := []struct {
		id   uint32
		name string
	}{
		{uint32(lockdef.CmdLockDoor), "LockDoor (0x00)"},
		{uint32(lockdef.CmdUnlockDoor), "UnlockDoor (0x01)"},
		{uint32(lockdef.CmdUnboltDoor), "UnboltDoor (0x27)"},
	}
	for _, r := range required {
		if !accepted[r.id] {
			t.Errorf("description AcceptedCommands missing %s", r.name)
		}
	}
}

// TestParityMatterJS_DoorLock_OperatingModeWritable: OperatingMode has the
// access "R[W] VM" (OperatingMode, door-lock-cluster.element.ts:84-87) and
// matter.js keeps it as writable state. A
// supported mode (Normal, NoRemoteLockUnlock: their SupportedOperatingModes
// bits are clear) is stored and read back, as connectedhomeip's
// TC-DRLK-2.1 steps 24b-24d do; an unsupported one is a ConstraintError
// (#assertOperatingModeSupported, DoorLockServer.ts:1197-1201), and so is
// one outside OperatingModeEnum.
func TestParityMatterJS_DoorLock_OperatingModeWritable(t *testing.T) {
	t.Parallel()
	srv := mustServer(doorlockcluster.New(context.Background(), doorlockcluster.Config{Version: versiontest.Profile(), Features: lockdef.FeatureUnbolting, Source: &stubSource{observed: true}}))
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, mode := range []uint8{0, 3} {
		if _, err := srv.MatterWrite(ctx, lockdef.AttrOperatingMode, mode); err != nil {
			t.Fatalf("write OperatingMode=%d: %v", mode, err)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lockdef.AttrOperatingMode); v != mode {
			t.Fatalf("OperatingMode after writing %d = %v", mode, v)
		}
	}
	for _, mode := range []uint8{1, 2, 4, 5} {
		_, err := srv.MatterWrite(ctx, lockdef.AttrOperatingMode, mode)
		var st interface{ MatterStatusCode() contract.Status }
		if !errors.As(err, &st) || st.MatterStatusCode() != contract.StatusConstraintError {
			t.Errorf("write OperatingMode=%d: %v, want ConstraintError", mode, err)
		}
	}
	if _, err := srv.MatterWrite(ctx, lockdef.AttrLockState, uint8(1)); specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Errorf("LockState write: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
	if _, err := srv.MatterWrite(ctx, lockdef.AttrOperatingMode, "normal"); err == nil {
		t.Error("a non-numeric OperatingMode was accepted")
	}
}

// The StateSource operations, recorded as the command each one is.
func (s *stubSource) LockDoor(ctx context.Context) error {
	return s.LockInvoke(ctx, lockdef.CmdLockDoor)
}

func (s *stubSource) UnlockDoor(ctx context.Context) error {
	return s.LockInvoke(ctx, lockdef.CmdUnlockDoor)
}

func (s *stubSource) UnboltDoor(ctx context.Context) error {
	return s.LockInvoke(ctx, lockdef.CmdUnboltDoor)
}
