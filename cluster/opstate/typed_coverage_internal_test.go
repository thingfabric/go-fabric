// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package opstate

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/specbase"
)

// afterEmit is an event emitter that runs fn when an event reaches it.
type afterEmit func()

func (f afterEmit) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	f()
}

// opServer is a washer-like server with a phase and a countdown served.
func opServer(tb testing.TB) *Server {
	tb.Helper()
	zero := uint8(0)
	srv, err := NewOperationalState(Config{
		States: []StateEntry{{ID: StateStopped}, {ID: StateRunning}, {ID: StateError}},
		Phases: []string{"wash"}, CurrentPhase: &zero, Attributes: []datatype.AttributeID{opdef.AttrCountdownTime},
	})
	if err != nil {
		tb.Fatal(err)
	}
	return srv
}

// TestSetAttributesStopsAtASetterThatRefuses: the values are checked
// before any is applied, so a setter refuses only when the server moved
// under the Set — here from a listener or the emitter the Set itself
// calls — and the Set reports the refusal, leaving what it applied before.
func TestSetAttributesStopsAtASetterThatRefuses(t *testing.T) {
	t.Parallel()

	label := "lid open"
	failure := opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateUnableToStartOrResume, ErrorStateDetails: &label}

	t.Run("the error state", func(t *testing.T) {
		t.Parallel()
		srv := opServer(t)
		// One set, one commit (F-db91886c-10): a listener is told once the
		// whole set is applied, so one that removes the cluster's error
		// states on the phase list's report no longer runs between the
		// phase list and the error, and the set is applied whole.
		var told [][]datatype.AttributeID
		srv.OnAttributeChange(func(_ context.Context, c contract.Change) {
			told = append(told, c.Attributes)
			srv.v.errors = &spec.Enum{}
		})
		err := srv.SetAttributes(context.Background(), specbase.Values{
			opdef.AttrPhaseList: []string{"rinse"}, opdef.AttrCurrentPhase: uint8(0), opdef.AttrOperationalError: failure,
		})
		if err != nil {
			t.Errorf("SetAttributes = %v, want the whole set applied", err)
		}
		if len(told) != 1 || !slices.Contains(told[0], opdef.AttrOperationalError) {
			t.Errorf("listener told %v, want one change naming OperationalError", told)
		}
	})

	// The server moved between the check and the commit: each setter
	// refuses, and the Set reports it.
	moved := []struct {
		name string
		move func(*Server)
		set  map[datatype.AttributeID]any
		want error
	}{
		{"the phase list", func(s *Server) { s.currentPhase = ptrTo(uint8(5)) }, map[datatype.AttributeID]any{opdef.AttrPhaseList: []string{"a", "b"}}, ErrCurrentPhase},
		{"the current phase", func(s *Server) { s.phases = nil }, map[datatype.AttributeID]any{opdef.AttrCurrentPhase: uint8(0)}, ErrCurrentPhase},
		{"the error state", func(s *Server) { s.v.errors = &spec.Enum{} }, map[datatype.AttributeID]any{opdef.AttrOperationalError: failure, opdef.AttrOperationalState: uint8(StateError)}, ErrUnknownError},
	}
	for _, c := range moved {
		t.Run("moved under "+c.name, func(t *testing.T) {
			t.Parallel()
			srv := opServer(t)
			srv.checkedForTests = func() { srv.mu.Lock(); c.move(srv); srv.mu.Unlock() }
			if err := srv.SetAttributes(context.Background(), specbase.Values(c.set)); !errors.Is(err, c.want) {
				t.Errorf("SetAttributes = %v, want %v", err, c.want)
			}
		})
	}

	t.Run("the operational state", func(t *testing.T) {
		t.Parallel()
		srv := opServer(t)
		// The error is applied before the state; its event is where the
		// state list shrinks.
		// (An error beside a state other than Error is refused up front,
		// R2-P6-fsm-1568, so the state given is Error.)
		srv.SetMatterEventEmitter(afterEmit(func() { srv.states = []StateEntry{{ID: StateRunning}} }))
		srv.SetEndpoint(1) // events go out on the endpoint the server is mounted on
		err := srv.SetAttributes(context.Background(), specbase.Values{
			opdef.AttrOperationalError: failure, opdef.AttrOperationalState: uint8(StateError),
		})
		if !errors.Is(err, ErrStateNotListed) {
			t.Errorf("SetAttributes = %v, want ErrStateNotListed", err)
		}
	})
}

// TestUintOf: an unsigned value of any width, or what a pointer to one
// points to; null and any other kind are not.
func TestUintOf(t *testing.T) {
	t.Parallel()

	n := uint16(7)
	var nilPtr *uint8
	for _, c := range []struct {
		name string
		in   any
		want uint64
		ok   bool
	}{
		{"nil", nil, 0, false},
		{"uint8", uint8(3), 3, true},
		{"uint64", uint64(1) << 40, 1 << 40, true},
		{"pointer", &n, 7, true},
		{"nil pointer", nilPtr, 0, false},
		{"string", "7", 0, false},
		{"signed", int8(3), 0, false},
	} {
		got, ok := uintOf(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: uintOf = %d, %v; want %d, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}

// TestFieldOf: a field of a struct or of a struct a pointer points to,
// found without regard to case; nil for anything else.
func TestFieldOf(t *testing.T) {
	t.Parallel()

	type s struct{ ErrorStateId uint8 } //nolint:revive // the generated types spell an id "Id"
	if got := fieldOf(s{4}, "ErrorStateID"); got != uint8(4) {
		t.Errorf("fieldOf(struct) = %v", got)
	}
	if got := fieldOf(&s{5}, "errorstateid"); got != uint8(5) {
		t.Errorf("fieldOf(pointer) = %v", got)
	}
	if got := fieldOf(s{}, "Missing"); got != nil {
		t.Errorf("fieldOf(missing) = %v", got)
	}
	if got := fieldOf(3, "X"); got != nil {
		t.Errorf("fieldOf(int) = %v", got)
	}
	if got := fieldOf(nil, "X"); got != nil {
		t.Errorf("fieldOf(nil) = %v", got)
	}
}

// TestStringOf: a string, what a *string points to, "" for anything else.
func TestStringOf(t *testing.T) {
	t.Parallel()

	s := "p"
	var nilPtr *string
	for in, want := range map[string]any{"a": "a", "p": &s, "": nilPtr} {
		if got := stringOf(want); got != in {
			t.Errorf("stringOf(%v) = %q, want %q", want, got, in)
		}
	}
	if got := stringOf(3); got != "" {
		t.Errorf("stringOf(int) = %q", got)
	}
}

// TestErrorStateOf: an ErrorStateStruct of any shape that carries an ID.
func TestErrorStateOf(t *testing.T) {
	t.Parallel()

	label := "lid"
	got, ok := errorStateOf(struct {
		ErrorStateID      uint8
		ErrorStateLabel   *string
		ErrorStateDetails string
	}{0x80, &label, "open"})
	if !ok || got != (ErrorState{ID: 0x80, Label: "lid", Details: "open"}) {
		t.Errorf("errorStateOf = %+v, %v", got, ok)
	}
	if _, ok := errorStateOf(struct{ Other uint8 }{}); ok {
		t.Error("a struct without an ID was accepted")
	}
	if _, ok := errorStateOf(nil); ok {
		t.Error("nil was accepted")
	}
}

// TestStringsOf: null is a nil list, a slice of strings (or of interfaces
// holding strings) is the list, anything else is not.
func TestStringsOf(t *testing.T) {
	t.Parallel()

	if got, ok := stringsOf(nil); !ok || got != nil {
		t.Errorf("stringsOf(nil) = %v, %v", got, ok)
	}
	if got, ok := stringsOf([]string{"a", "b"}); !ok || !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("stringsOf([]string) = %v, %v", got, ok)
	}
	if got, ok := stringsOf([]any{"a"}); !ok || !slices.Equal(got, []string{"a"}) {
		t.Errorf("stringsOf([]any) = %v, %v", got, ok)
	}
	if _, ok := stringsOf([]any{"a", 2}); ok {
		t.Error("a list with a non-string was accepted")
	}
	if _, ok := stringsOf([]int{1}); ok {
		t.Error("a list of ints was accepted")
	}
	if _, ok := stringsOf("a"); ok {
		t.Error("a string was accepted")
	}
	if _, ok := stringsOf([1]string{"a"}); ok {
		t.Error("an array was accepted")
	}
}

func ptrTo[T any](v T) *T { return &v }

// TestLabelOfFollowsTheConformance pins the manufacturer-specific range
// the OperationalStateLabel / ErrorStateLabel conformance names,
// "OperationalStateID >= 128 & OperationalStateID <= 191"
// (operational-state.element.ts:93-95, :110-113): the label is sent there
// and nowhere else (moved from cluster/wire's TestHasOperationalStateLabel).
func TestLabelOfFollowsTheConformance(t *testing.T) {
	t.Parallel()
	for id, want := range map[uint8]bool{0x00: false, 0x03: false, 0x46: false, 0x7F: false, 0x80: true, 0xBF: true, 0xC0: false, 0xFF: false} {
		if got := labelOf(id, "x") != nil; got != want {
			t.Errorf("labelOf(0x%02X) present = %v, want %v", id, got, want)
		}
	}
	if detailsOf("") != nil || detailsOf("d") == nil {
		t.Error("detailsOf: want absent for an empty string, present otherwise")
	}
}
