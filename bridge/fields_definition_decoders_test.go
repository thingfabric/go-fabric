// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// The cases below are the ones cluster/wire's raw decoders were held to
// (DecodeMoveToLevel, DecodeMove, DecodeStep, DecodeStop,
// DecodeOnWithTimedOff, DecodeOffWithEffect, DecodeDoorLockRequest),
// moved onto the path that replaced them: the bridge's command-fields
// reader, which decodes through the generated definition with the
// LevelControl fallbacks ([requestFallbacks]).

// structPayload is a TLV structure holding whatever build writes.
func structPayload(t *testing.T, build func(*tlv.Encoder)) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	if build != nil {
		build(enc)
	}
	if err := enc.EndContainer(); err != nil {
		t.Fatal(err)
	}
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// uintFields writes a uint 1 under each of tags.
func uintFields(tags []uint8) func(*tlv.Encoder) {
	return func(enc *tlv.Encoder) {
		for _, tag := range tags {
			enc.PutUint(tlv.ContextTag(tag), 1)
		}
	}
}

// readRequest runs payload through the bridge's command-fields reader
// for cmd of cluster.
func readRequest(t *testing.T, cluster datatype.ClusterID, cmd datatype.CommandID, payload []byte) (any, error) {
	t.Helper()
	dec := tlv.NewDecoder(payload)
	el, err := dec.Next()
	if err != nil {
		return nil, err
	}
	return commandFieldsReader(im.WildcardCommandPath{Cluster: cluster, Command: cmd}, dec, el)
}

// statusOfErr is err's Matter status, 0 without one.
func statusOfErr(err error) contract.Status {
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		return sce.MatterStatusCode()
	}
	return 0
}

// definitionDecoded are the commands the raw decoders served, with their
// context tags.
var definitionDecoded = []struct {
	name    string
	def     *spec.Cluster
	command datatype.CommandID
	tags    []uint8
}{
	{"MoveToLevel", lvldef.Definition, lvldef.CmdMoveToLevel, []uint8{0, 1, 2, 3}},
	{"Move", lvldef.Definition, lvldef.CmdMove, []uint8{0, 1, 2, 3}},
	{"Step", lvldef.Definition, lvldef.CmdStep, []uint8{0, 1, 2, 3, 4}},
	{"Stop", lvldef.Definition, lvldef.CmdStop, []uint8{0, 1}},
	{"MoveToLevelWithOnOff", lvldef.Definition, lvldef.CmdMoveToLevelWithOnOff, []uint8{0, 1, 2, 3}},
	{"MoveWithOnOff", lvldef.Definition, lvldef.CmdMoveWithOnOff, []uint8{0, 1, 2, 3}},
	{"StepWithOnOff", lvldef.Definition, lvldef.CmdStepWithOnOff, []uint8{0, 1, 2, 3, 4}},
	{"StopWithOnOff", lvldef.Definition, lvldef.CmdStopWithOnOff, []uint8{0, 1}},
	{"OffWithEffect", onoffdef.Definition, onoffdef.CmdOffWithEffect, []uint8{0, 1}},
	{"OnWithTimedOff", onoffdef.Definition, onoffdef.CmdOnWithTimedOff, []uint8{0, 1, 2}},
}

// TestCommandFieldsReaderRefusesWhatTheDefinitionRefuses replaces
// TestRawDecodersRefuseWhatTheGeneratedOnesRefuse: the bridge's reader
// refuses a payload that lacks a field exactly when the generated decoder
// of its command does — a mandatory field — with the generated decoder's
// INVALID_COMMAND, except a field [requestFallbacks] fills
// (BD-Matter-LevelControl-LenientDecoders).
func TestCommandFieldsReaderRefusesWhatTheDefinitionRefuses(t *testing.T) {
	t.Parallel()
	for _, d := range definitionDecoded {
		cmd := d.def.Command(d.command, spec.Request)
		var lenient []uint8
		for _, fb := range requestFallbacks[commandKey{d.def.ID, d.command}] {
			lenient = append(lenient, fb.field)
		}
		check := func(label string, tags []uint8) {
			b := structPayload(t, uintFields(tags))
			_, genErr := cmd.Decode(spectest.Decode(t, b))
			_, err := readRequest(t, d.def.ID, d.command, b)
			missing := slices.ContainsFunc(d.tags, func(tag uint8) bool { return !slices.Contains(tags, tag) && !slices.Contains(lenient, tag) })
			if missing && genErr == nil {
				t.Fatalf("%s %s: the generated decoder accepts a payload without a mandatory field", d.name, label)
			}
			if (err != nil) != (genErr != nil && missing) {
				t.Errorf("%s %s: reader %v, generated %v", d.name, label, err, genErr)
				return
			}
			if err != nil && statusOfErr(err) != contract.StatusInvalidCommand {
				t.Errorf("%s %s: reader %v, want INVALID_COMMAND", d.name, label, err)
			}
		}
		check("whole", d.tags)
		check("empty", nil)
		for i, tag := range d.tags {
			rest := append(append([]uint8{}, d.tags[:i]...), d.tags[i+1:]...)
			check("without "+string(rune('0'+tag)), rest)
		}
	}
}

// TestCommandFieldsReaderFieldCases replaces the raw decoders' own cases
// (cluster/wire levelcontrol_test.go, onoff_test.go, doorlock_test.go,
// field_bounds_parity_matterjs_test.go, raw_decoders_test.go
// TestWalkContextDrainsAnIgnoredContainer): each payload through the
// reader, with the request or the status the definition answers.
//
// A field above its width is CONSTRAINT_ERROR, as before: matter.js
// packages/types/src/tlv/TlvNumber.ts:151-156 (validateBoundaries throws
// ValidationOutOfBoundsError) and
// packages/types/src/common/ValidationError.ts:16-29 at effbe2151 (a
// ValidationError is ConstraintError unless its subclass says otherwise), the
// provenance field_bounds_parity_matterjs_test.go
// (TestParityMatterJS_DecoderFieldBounds) carried for these cases.
// A field of the wrong TLV type is the definition's INVALID_COMMAND; the
// raw decoders answered INVALID_ACTION. A payload that is not a whole
// structure is refused.
func TestCommandFieldsReaderFieldCases(t *testing.T) {
	t.Parallel()
	pin := func(b []byte) *[]byte { return &b }
	null := spec.NullOf[uint16]()
	for _, c := range []struct {
		name    string
		cluster datatype.ClusterID
		command datatype.CommandID
		payload []byte
		want    any             // the decoded request, when accepted
		status  contract.Status // the refusal's status; 0 for a refusal without one
		refused bool
	}{
		{
			name: "MoveToLevel all fields", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 128)
				e.PutUint(tlv.ContextTag(1), 10)
				e.PutUint(tlv.ContextTag(2), 1)
				e.PutUint(tlv.ContextTag(3), 1)
			}),
			want: lvldef.MoveToLevelRequest{Level: 128, TransitionTime: spec.ValueOf[uint16](10), OptionsMask: 1, OptionsOverride: 1},
		},
		{
			name: "MoveToLevel null TransitionTime", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 10)
				e.PutNull(tlv.ContextTag(1))
				e.PutUint(tlv.ContextTag(2), 0)
				e.PutUint(tlv.ContextTag(3), 0)
			}),
			want: lvldef.MoveToLevelRequest{Level: 10, TransitionTime: null},
		},
		{
			name: "MoveToLevel omitted TransitionTime reads as null", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 10)
				e.PutUint(tlv.ContextTag(2), 0)
				e.PutUint(tlv.ContextTag(3), 0)
			}),
			want: lvldef.MoveToLevelRequest{Level: 10, TransitionTime: null},
		},
		{
			name: "MoveToLevel widest values", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 254)
				e.PutUint(tlv.ContextTag(1), 65535)
				e.PutUint(tlv.ContextTag(2), 0)
				e.PutUint(tlv.ContextTag(3), 0)
			}),
			want: lvldef.MoveToLevelRequest{Level: 254, TransitionTime: spec.ValueOf[uint16](65535)},
		},
		{
			// A container under a tag the command does not read is skipped
			// whole: its children are not the command's fields, and the fields
			// after it are read.
			name: "MoveToLevel skips an unknown container", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 10)
				e.PutNull(tlv.ContextTag(1))
				e.StartStruct(tlv.ContextTag(9))
				e.PutUint(tlv.ContextTag(0), 200)
				_ = e.EndContainer()
				e.PutUint(tlv.ContextTag(7), 7)
				e.PutUint(tlv.ContextTag(2), 7)
				e.PutUint(tlv.ContextTag(3), 0)
			}),
			want: lvldef.MoveToLevelRequest{Level: 10, TransitionTime: null, OptionsMask: 7},
		},
		{
			name: "MoveToLevel Level 300", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(0), 300) }),
			refused: true, status: contract.StatusConstraintError,
		},
		{
			name: "MoveToLevel TransitionTime 70000", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 1)
				e.PutUint(tlv.ContextTag(1), 70000)
			}),
			refused: true, status: contract.StatusConstraintError,
		},
		{
			name: "MoveToLevel Level as a string", cluster: lvldef.ClusterID, command: lvldef.CmdMoveToLevel,
			payload: structPayload(t, func(e *tlv.Encoder) { e.PutUTF8(tlv.ContextTag(0), "x") }),
			refused: true, status: contract.StatusInvalidCommand,
		},
		{
			name: "Move null Rate", cluster: lvldef.ClusterID, command: lvldef.CmdMove,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), uint64(lvldef.MoveModeUp))
				e.PutNull(tlv.ContextTag(1))
				e.PutUint(tlv.ContextTag(2), 0)
				e.PutUint(tlv.ContextTag(3), 0)
			}),
			want: lvldef.MoveRequest{MoveMode: lvldef.MoveModeUp, Rate: spec.NullOf[uint8]()},
		},
		{
			name: "Step all fields", cluster: lvldef.ClusterID, command: lvldef.CmdStep,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), uint64(lvldef.StepModeDown))
				e.PutUint(tlv.ContextTag(1), 20)
				e.PutUint(tlv.ContextTag(2), 5)
				e.PutUint(tlv.ContextTag(3), 0)
				e.PutUint(tlv.ContextTag(4), 0)
			}),
			want: lvldef.StepRequest{StepMode: lvldef.StepModeDown, StepSize: 20, TransitionTime: spec.ValueOf[uint16](5)},
		},
		{
			name: "Step omitted TransitionTime reads as null", cluster: lvldef.ClusterID, command: lvldef.CmdStep,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), uint64(lvldef.StepModeUp))
				e.PutUint(tlv.ContextTag(1), 20)
				e.PutUint(tlv.ContextTag(3), 0)
				e.PutUint(tlv.ContextTag(4), 0)
			}),
			want: lvldef.StepRequest{StepMode: lvldef.StepModeUp, StepSize: 20, TransitionTime: null},
		},
		{
			name: "Step StepSize 256", cluster: lvldef.ClusterID, command: lvldef.CmdStep,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 0)
				e.PutUint(tlv.ContextTag(1), 256)
			}),
			refused: true, status: contract.StatusConstraintError,
		},
		{
			name: "Stop all fields", cluster: lvldef.ClusterID, command: lvldef.CmdStop,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 1)
				e.PutUint(tlv.ContextTag(1), 1)
			}),
			want: lvldef.StopRequest{OptionsMask: 1, OptionsOverride: 1},
		},
		{
			name: "OnWithTimedOff all fields", cluster: onoffdef.ClusterID, command: onoffdef.CmdOnWithTimedOff,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 1)
				e.PutUint(tlv.ContextTag(1), 50)
				e.PutUint(tlv.ContextTag(2), 75)
			}),
			want: onoffdef.OnWithTimedOffRequest{OnOffControl: 1, OnTime: 50, OffWaitTime: 75},
		},
		{
			name: "OnWithTimedOff skips a non-context tag", cluster: onoffdef.ClusterID, command: onoffdef.CmdOnWithTimedOff,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.CommonTag(99), 0xFF)
				e.PutUint(tlv.ContextTag(0), 0)
				e.PutUint(tlv.ContextTag(1), 50)
				e.PutUint(tlv.ContextTag(2), 75)
			}),
			want: onoffdef.OnWithTimedOffRequest{OnTime: 50, OffWaitTime: 75},
		},
		{
			name: "OnWithTimedOff without OnTime and OffWaitTime", cluster: onoffdef.ClusterID, command: onoffdef.CmdOnWithTimedOff,
			payload: structPayload(t, func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(0), 1) }),
			refused: true, status: contract.StatusInvalidCommand,
		},
		{
			name: "OnWithTimedOff OnTime 65536", cluster: onoffdef.ClusterID, command: onoffdef.CmdOnWithTimedOff,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 0)
				e.PutUint(tlv.ContextTag(1), 65536)
				e.PutUint(tlv.ContextTag(2), 0)
			}),
			refused: true, status: contract.StatusConstraintError,
		},
		{
			name: "OnWithTimedOff truncated", cluster: onoffdef.ClusterID, command: onoffdef.CmdOnWithTimedOff,
			payload: []byte{0x15}, refused: true,
		},
		{
			name: "OnWithTimedOff not a structure", cluster: onoffdef.ClusterID, command: onoffdef.CmdOnWithTimedOff,
			payload: []byte{byte(tlv.TypeUnsignedInt1), 42}, refused: true,
		},
		{
			name: "OffWithEffect all fields", cluster: onoffdef.ClusterID, command: onoffdef.CmdOffWithEffect,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 1)
				e.PutUint(tlv.ContextTag(1), 0)
			}),
			want: onoffdef.OffWithEffectRequest{EffectIdentifier: 1},
		},
		{
			name: "OffWithEffect EffectVariant 256", cluster: onoffdef.ClusterID, command: onoffdef.CmdOffWithEffect,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.PutUint(tlv.ContextTag(0), 0)
				e.PutUint(tlv.ContextTag(1), 256)
			}),
			refused: true, status: contract.StatusConstraintError,
		},
		{
			name: "LockDoor with a PIN", cluster: lockdef.ClusterID, command: lockdef.CmdLockDoor,
			payload: structPayload(t, func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(0), []byte("1234")) }),
			want:    lockdef.LockDoorRequest{PinCode: pin([]byte("1234"))},
		},
		{
			name: "LockDoor without a PIN", cluster: lockdef.ClusterID, command: lockdef.CmdLockDoor,
			payload: structPayload(t, nil), want: lockdef.LockDoorRequest{},
		},
		{
			// An empty PIN stays apart from an absent one: present, with no
			// bytes.
			name: "LockDoor with an empty PIN", cluster: lockdef.ClusterID, command: lockdef.CmdLockDoor,
			payload: structPayload(t, func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(0), []byte{}) }),
			want:    lockdef.LockDoorRequest{PinCode: pin(nil)},
		},
		{
			name: "LockDoor PIN inside an unknown container", cluster: lockdef.ClusterID, command: lockdef.CmdLockDoor,
			payload: structPayload(t, func(e *tlv.Encoder) {
				e.StartStruct(tlv.ContextTag(5))
				e.PutOctets(tlv.ContextTag(0), []byte("1234"))
				_ = e.EndContainer()
			}),
			want: lockdef.LockDoorRequest{},
		},
		{
			name: "LockDoor PIN as an integer", cluster: lockdef.ClusterID, command: lockdef.CmdLockDoor,
			payload: structPayload(t, func(e *tlv.Encoder) { e.PutUint(tlv.ContextTag(0), 1234) }),
			refused: true, status: contract.StatusInvalidCommand,
		},
		{
			name: "LockDoor truncated", cluster: lockdef.ClusterID, command: lockdef.CmdLockDoor,
			payload: []byte{0x15}, refused: true,
		},
	} {
		got, err := readRequest(t, c.cluster, c.command, c.payload)
		if c.refused {
			if err == nil || statusOfErr(err) != c.status {
				t.Errorf("%s: %#v, %v (status 0x%02X); want a refusal with status 0x%02X", c.name, got, err, uint8(statusOfErr(err)), uint8(c.status))
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %#v, %v; want %#v", c.name, got, err, c.want)
		}
	}
}

// TestCommandFieldsReaderCopiesThePIN: the decoded PIN does not alias the
// payload, so a later reuse of the buffer cannot change it.
func TestCommandFieldsReaderCopiesThePIN(t *testing.T) {
	t.Parallel()
	payload := structPayload(t, func(e *tlv.Encoder) { e.PutOctets(tlv.ContextTag(0), []byte{0xAA, 0xBB, 0xCC, 0xDD}) })
	got, err := readRequest(t, lockdef.ClusterID, lockdef.CmdLockDoor, payload)
	if err != nil {
		t.Fatal(err)
	}
	req := got.(lockdef.LockDoorRequest)
	want := bytes.Clone(*req.PinCode)
	payload[len(payload)-2] ^= 0xFF
	if !bytes.Equal(*req.PinCode, want) {
		t.Errorf("PinCode changed after payload mutation: %x, want %x", *req.PinCode, want)
	}
}
