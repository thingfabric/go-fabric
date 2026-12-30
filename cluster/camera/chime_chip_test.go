// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2025 Project CHIP Authors, Apache-2.0.

// Chime: a port of connectedhomeip
// src/app/clusters/chime-server/tests/TestChimeCluster.cpp at 043d5633, by
// meaning. chip's ClusterTester reads, writes and invokes the cluster
// directly; here the server's MatterRead, MatterWrite and MatterInvoke do,
// the MockChimeDelegate (TestChimeCluster.cpp:40-81) is mockChime, and chip's dirty list is the
// server's change notification.
package camera_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/camera"
	"thingfabric.dev/go-fabric/cluster/spec"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// mockChime is MockChimeDelegate (TestChimeCluster.cpp:40-81): two sounds, a
// recorded play and a configurable answer.
type mockChime struct {
	mu        sync.Mutex
	sounds    []chimedef.ChimeSoundStruct
	played    []uint8
	playErr   error
	soundsErr error
}

func newMockChime() *mockChime {
	return &mockChime{sounds: []chimedef.ChimeSoundStruct{{ChimeId: 1, Name: "Ding Dong"}, {ChimeId: 2, Name: "Ring Ring"}}}
}

func (m *mockChime) InstalledChimeSounds(_ context.Context) ([]chimedef.ChimeSoundStruct, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.soundsErr != nil {
		return nil, m.soundsErr
	}
	return slices.Clone(m.sounds), nil
}

func (m *mockChime) PlayChimeSound(_ context.Context, id uint8) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.played = append(m.played, id)
	return m.playErr
}

func newChime(t *testing.T, port chimedef.ChimePort, edit ...func(*camera.ChimeConfig)) *camera.Chime {
	t.Helper()
	cfg := camera.ChimeConfig{Version: versiontest.Profile(), Port: port}
	for _, e := range edit {
		e(&cfg)
	}
	c, err := camera.NewChime(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// statusOf is the IM status an error answers, SUCCESS for none.
func statusOf(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	var sc im.StatusCodeError
	if errors.As(err, &sc) {
		return sc.MatterStatusCode()
	}
	return contract.StatusFailure
}

func readChime[T any](t *testing.T, c *camera.Chime, attrID datatype.AttributeID) T {
	t.Helper()
	v, ok := c.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
	if !ok {
		t.Fatalf("attribute 0x%04X not readable", attrID)
	}
	got, ok := v.(T)
	if !ok {
		t.Fatalf("attribute 0x%04X is %T", attrID, v)
	}
	return got
}

func playChime(c *camera.Chime, id *uint8) error {
	_, err := c.MatterInvoke(contract.WithSubject(context.Background(), contract.InternalSubject()), chimedef.CmdPlayChimeSound, chimedef.PlayChimeSoundRequest{ChimeId: id})
	return err
}

// countChanges counts the attribute changes c reports.
func countChanges(c *camera.Chime) *int {
	n := new(int)
	c.OnAttributeChange(func(context.Context, contract.Change) { *n++ })
	return n
}

func TestChipChime(t *testing.T) { //nolint:gocognit,funlen // one subtest per chip TEST_F
	t.Run("TestAttributesList", func(t *testing.T) {
		c := newChime(t, newMockChime())
		for _, id := range []datatype.AttributeID{chimedef.AttrInstalledChimeSounds, chimedef.AttrSelectedChime, chimedef.AttrEnabled} {
			if !slices.Contains(c.MatterDescribe().Attributes, id) {
				t.Errorf("attribute 0x%04X not listed", id)
			}
		}
	})
	t.Run("TestAcceptedCommands", func(t *testing.T) {
		c := newChime(t, newMockChime())
		if got := c.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{chimedef.CmdPlayChimeSound}) {
			t.Fatalf("accepted %v", got)
		}
	})
	t.Run("TestDelegateErrors", func(t *testing.T) {
		m := newMockChime()
		m.playErr = spec.Errorf(contract.StatusBusy, "busy")
		c := newChime(t, m)
		if got := statusOf(playChime(c, nil)); got != contract.StatusBusy || len(m.played) != 1 {
			t.Fatalf("PlayChimeSound %s, played %v", got, m.played)
		}
		m.soundsErr = errors.New("internal")
		if _, ok := c.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), chimedef.AttrInstalledChimeSounds); ok {
			t.Fatal("InstalledChimeSounds read with a failing port")
		}
	})
	t.Run("TestNoOpWrites", func(t *testing.T) {
		c := newChime(t, newMockChime())
		n := countChanges(c)
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		steps := []struct {
			attr  datatype.AttributeID
			value any
			want  int
		}{
			{chimedef.AttrSelectedChime, uint64(1), 1},
			{chimedef.AttrSelectedChime, uint64(1), 1},
			{chimedef.AttrEnabled, false, 2},
			{chimedef.AttrEnabled, false, 2},
		}
		for i, s := range steps {
			if _, err := c.MatterWrite(ctx, s.attr, s.value); err != nil {
				t.Fatalf("step %d: %v", i, err)
			}
			if *n != s.want {
				t.Fatalf("step %d: %d changes, want %d", i, *n, s.want)
			}
		}
	})
	t.Run("TestReadClusterRevision", func(t *testing.T) { // chip kRevision 2
		if got := readChime[uint16](t, newChime(t, newMockChime()), 0xFFFD); got != 2 { // chimedef.Definition(versiontest.Profile()).Revision, chip kRevision (Chime/Metadata.h:20)
			t.Fatalf("ClusterRevision %d", got)
		}
	})
	t.Run("TestReadFeatureMap", func(t *testing.T) {
		if got := readChime[uint32](t, newChime(t, newMockChime()), 0xFFFC); got != 0 {
			t.Fatalf("FeatureMap %d", got)
		}
	})
	t.Run("TestReadSelectedChime", func(t *testing.T) {
		if got := readChime[uint8](t, newChime(t, newMockChime()), chimedef.AttrSelectedChime); got != 0 {
			t.Fatalf("SelectedChime %d", got)
		}
	})
	t.Run("TestReadEnabled", func(t *testing.T) {
		if got := readChime[bool](t, newChime(t, newMockChime()), chimedef.AttrEnabled); !got {
			t.Fatal("Enabled false")
		}
	})
	t.Run("TestInstalledChimeSoundsLifecycle", func(t *testing.T) {
		m := newMockChime()
		c := newChime(t, m)
		got := readChime[spec.List[chimedef.ChimeSoundStruct]](t, c, chimedef.AttrInstalledChimeSounds)
		if want := m.sounds; !slices.Equal([]chimedef.ChimeSoundStruct(got), want) {
			t.Fatalf("InstalledChimeSounds %+v", got)
		}
		m.mu.Lock()
		m.sounds = append(m.sounds, chimedef.ChimeSoundStruct{ChimeId: 3, Name: "New Sound"})
		m.mu.Unlock()
		got = readChime[spec.List[chimedef.ChimeSoundStruct]](t, c, chimedef.AttrInstalledChimeSounds)
		if len(got) != 3 || got[2] != (chimedef.ChimeSoundStruct{ChimeId: 3, Name: "New Sound"}) {
			t.Fatalf("InstalledChimeSounds %+v", got)
		}
	})
	t.Run("TestWriteAttributes", func(t *testing.T) {
		c := newChime(t, newMockChime())
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		for _, id := range []uint8{1, 2} {
			if _, err := c.MatterWrite(ctx, chimedef.AttrSelectedChime, uint64(id)); err != nil {
				t.Fatal(err)
			}
			if got := readChime[uint8](t, c, chimedef.AttrSelectedChime); got != id {
				t.Fatalf("SelectedChime %d, want %d", got, id)
			}
		}
		if got := statusOf(func() error { _, err := c.MatterWrite(ctx, chimedef.AttrSelectedChime, uint64(3)); return err }()); got != contract.StatusNotFound {
			t.Fatalf("write of an unknown chime: %s", got)
		}
		if got := readChime[uint8](t, c, chimedef.AttrSelectedChime); got != 2 {
			t.Fatalf("SelectedChime %d after the refused write", got)
		}
		for _, on := range []bool{false, true} {
			if _, err := c.MatterWrite(ctx, chimedef.AttrEnabled, on); err != nil {
				t.Fatal(err)
			}
			if got := readChime[bool](t, c, chimedef.AttrEnabled); got != on {
				t.Fatalf("Enabled %v, want %v", got, on)
			}
		}
	})
	t.Run("TestPersistence", func(t *testing.T) {
		m := newMockChime()
		c := newChime(t, m)
		if got := readChime[uint8](t, c, chimedef.AttrSelectedChime); got != 0 {
			t.Fatalf("SelectedChime %d", got)
		}
		if !readChime[bool](t, c, chimedef.AttrEnabled) {
			t.Fatal("Enabled false")
		}
		ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
		if _, err := c.MatterWrite(ctx, chimedef.AttrSelectedChime, uint64(2)); err != nil {
			t.Fatal(err)
		}
		if _, err := c.MatterWrite(ctx, chimedef.AttrEnabled, false); err != nil {
			t.Fatal(err)
		}
		// The restart: the host persisted what the server reported and
		// hands it back (cluster/camera doc, Persistence).
		selected, enabled := c.SelectedChime(), c.Enabled()
		again := newChime(t, m, func(cfg *camera.ChimeConfig) { cfg.SelectedChime, cfg.Enabled = selected, &enabled })
		if got := readChime[uint8](t, again, chimedef.AttrSelectedChime); got != 2 {
			t.Fatalf("SelectedChime %d after the restart", got)
		}
		if readChime[bool](t, again, chimedef.AttrEnabled) {
			t.Fatal("Enabled after the restart")
		}
	})
	t.Run("TestPlayChimeSound", func(t *testing.T) {
		m := newMockChime()
		c := newChime(t, m)
		if err := playChime(c, nil); err != nil || len(m.played) != 1 {
			t.Fatalf("PlayChimeSound %v, played %v", err, m.played)
		}
		if _, err := c.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), chimedef.AttrEnabled, false); err != nil {
			t.Fatal(err)
		}
		if err := playChime(c, nil); err != nil || len(m.played) != 1 {
			t.Fatalf("PlayChimeSound disabled %v, played %v", err, m.played)
		}
	})
}

// TestChimePlayRules holds the PlayChimeSound rules no chip test checks:
// an unknown ChimeID is NOT_FOUND (ChimeCluster.cpp:271-277), a given one
// plays instead of SelectedChime (ChimeCluster.cpp:279), and a sound that started emits
// ChimeStartedPlaying with its id (ChimeCluster.cpp:283-303).
func TestChimePlayRules(t *testing.T) {
	m := newMockChime()
	c := newChime(t, m, func(cfg *camera.ChimeConfig) { cfg.SelectedChime = 1 })
	em := &chimeEvents{}
	c.SetMatterEventEmitter(em)
	c.SetEndpoint(3)
	unknown, two := uint8(9), uint8(2)
	if got := statusOf(playChime(c, &unknown)); got != contract.StatusNotFound || len(m.played) != 0 {
		t.Fatalf("unknown ChimeID: %s, played %v", got, m.played)
	}
	if err := playChime(c, &two); err != nil {
		t.Fatal(err)
	}
	if err := playChime(c, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.played, []uint8{2, 1}) {
		t.Fatalf("played %v", m.played)
	}
	want := []chimeEvent{{3, chimedef.ChimeStartedPlayingEvent{ChimeId: 2}}, {3, chimedef.ChimeStartedPlayingEvent{ChimeId: 1}}}
	if !slices.Equal(em.events, want) {
		t.Fatalf("events %+v", em.events)
	}
	m.playErr = errors.New("speaker gone")
	if got := statusOf(playChime(c, nil)); got != contract.StatusFailure || len(em.events) != 2 {
		t.Fatalf("a refused play: %s, %d events", got, len(em.events))
	}
}

// TestChimeRefusesTheHeldSoundOnceItIsGone writes the SelectedChime the
// server holds after its sound was removed: the check comes before the
// comparison with the held value (ChimeCluster.cpp:218-219), so the write is
// NOT_FOUND and the value stays.
func TestChimeRefusesTheHeldSoundOnceItIsGone(t *testing.T) {
	m := newMockChime()
	c := newChime(t, m, func(cfg *camera.ChimeConfig) { cfg.SelectedChime = 2 })
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := c.MatterWrite(ctx, chimedef.AttrSelectedChime, uint64(2)); err != nil {
		t.Fatalf("the held sound while installed: %v", err)
	}
	m.mu.Lock()
	m.sounds = m.sounds[:1]
	m.mu.Unlock()
	_, err := c.MatterWrite(ctx, chimedef.AttrSelectedChime, uint64(2))
	if got := statusOf(err); got != contract.StatusNotFound {
		t.Fatalf("the held sound once removed: %s, want NOT_FOUND", got)
	}
	if got := c.SelectedChime(); got != 2 {
		t.Fatalf("SelectedChime %d after the refused write", got)
	}
}

// TestChimeAccessorsAreTheAttributes holds SelectedChime and Enabled to
// the served attributes, after a write, a set and a refused set.
func TestChimeAccessorsAreTheAttributes(t *testing.T) {
	c := newChime(t, newMockChime())
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	if _, err := c.MatterWrite(ctx, chimedef.AttrSelectedChime, uint64(1)); err != nil {
		t.Fatal(err)
	}
	if err := c.SetAttributes(ctx, specbase.Values{chimedef.AttrSelectedChime: uint8(2), chimedef.AttrEnabled: false}); err != nil {
		t.Fatal(err)
	}
	if s, on := readChime[uint8](t, c, chimedef.AttrSelectedChime), readChime[bool](t, c, chimedef.AttrEnabled); s != c.SelectedChime() || on != c.Enabled() || s != 2 || on {
		t.Fatalf("attributes %d/%v, accessors %d/%v", s, on, c.SelectedChime(), c.Enabled())
	}
	if err := c.SetAttributes(ctx, specbase.Values{chimedef.AttrEnabled: true, chimedef.AttrSelectedChime: uint8(9)}); err == nil {
		t.Fatal("a sound that is not installed was set")
	}
	if c.SelectedChime() != 2 || c.Enabled() {
		t.Fatalf("a refused set moved the state: %d, %v", c.SelectedChime(), c.Enabled())
	}
}

type chimeEvent struct {
	endpoint datatype.EndpointNumber
	data     any
}

type chimeEvents struct{ events []chimeEvent }

func (e *chimeEvents) MatterEmitEvent(_ context.Context, endpoint datatype.EndpointNumber, _ datatype.ClusterID, id datatype.EventID, data any, _ contract.EventPriority) {
	if id == chimedef.EventChimeStartedPlaying {
		e.events = append(e.events, chimeEvent{endpoint, data})
	}
}
