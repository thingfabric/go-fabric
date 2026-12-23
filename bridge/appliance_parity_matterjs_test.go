// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package bridge

// Wire parity of the appliance clusters — OperationalState,
// RvcOperationalState and the ModeBase derivations — against the bytes
// matter.js's TlvOfModel(element) produces for them, from the same master
// as the other application clusters (testdata/application-wire-fixtures.json,
// notes/parity/matter/generate-application-fixtures.ts). Requests run the
// matter.js bytes through commandFieldsReader; responses, events and
// attribute values run through the production writers and must come out
// byte for byte.

import (
	"encoding/hex"
	"encoding/json"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/dishwashermode"
	"thingfabric.dev/go-fabric/cluster/spec/laundrywashermode"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	"thingfabric.dev/go-fabric/cluster/spec/rvccleanmode"
	rvcopdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/cluster/spec/rvcrunmode"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// applianceClusters are the clusters this file checks; the generic
// application test skips them.
var applianceClusters = []datatype.ClusterID{
	opdef.ClusterID, rvcopdef.ClusterID,
	laundrywashermode.ClusterID, rvcrunmode.ClusterID,
	rvccleanmode.ClusterID, dishwashermode.ClusterID,
}

type applianceFixture struct {
	Label    string             `json:"label"`
	Kind     string             `json:"kind"`
	Cluster  datatype.ClusterID `json:"cluster"`
	Element  string             `json:"element"`
	Fixture  json.RawMessage    `json:"fixture"`
	BytesHex string             `json:"bytesHex"`
}

func loadApplianceFixtures(t *testing.T, clusters ...datatype.ClusterID) []applianceFixture {
	t.Helper()
	all := loadApplianceFixturesForFuzz(t)
	out := slices.DeleteFunc(all, func(f applianceFixture) bool { return !slices.Contains(clusters, f.Cluster) })
	if len(out) == 0 {
		t.Fatalf("no fixtures for clusters %v", clusters)
	}
	return out
}

// loadApplianceFixturesForFuzz reads every application fixture with its
// fixture value raw.
func loadApplianceFixturesForFuzz(tb testing.TB) []applianceFixture {
	tb.Helper()
	var all []applianceFixture
	if err := json.Unmarshal(applicationWireFixturesJSON, &all); err != nil {
		tb.Fatal(err)
	}
	return all
}

// encodeCommandResponse runs v through the production command-fields
// writer.
func encodeCommandResponse(t *testing.T, v any) string {
	t.Helper()
	enc := tlv.NewEncoder()
	defaultCommandFieldsWriter(enc, tlv.AnonymousTag(), v)
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// errorStateFixture is matter.js's ErrorStateStruct; an absent optional
// field stays nil.
type errorStateFixture struct {
	ErrorStateID      uint8   `json:"errorStateId"`
	ErrorStateLabel   *string `json:"errorStateLabel"`
	ErrorStateDetails *string `json:"errorStateDetails"`
}

func (f errorStateFixture) generated() opdef.ErrorStateStruct {
	return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateEnum(f.ErrorStateID), ErrorStateLabel: f.ErrorStateLabel, ErrorStateDetails: f.ErrorStateDetails}
}

// elapsedFixture reads an optional, nullable elapsed-s field.
func elapsedFixture(t *testing.T, fields map[string]json.RawMessage, name string) *spec.Nullable[uint32] {
	t.Helper()
	raw, ok := fields[name]
	if !ok {
		return nil
	}
	if string(raw) == "null" {
		return &spec.Nullable[uint32]{Null: true}
	}
	var v uint32
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return &spec.Nullable[uint32]{Value: v}
}

func TestOperationalStatePayloadsMatchMatterJS(t *testing.T) {
	t.Parallel()
	for _, f := range loadApplianceFixtures(t, opdef.ClusterID, rvcopdef.ClusterID) {
		t.Run(f.Label, func(t *testing.T) {
			t.Parallel()
			var got any
			switch f.Kind + "/" + f.Element {
			case "commands/Pause", "commands/GoHome":
				// Fieldless requests decode without complaint.
				decodeCommandFields(t, f.Cluster, map[string]datatype.CommandID{"Pause": 0x00, "GoHome": 0x80}[f.Element], f.BytesHex)
				return
			case "commands/OperationalCommandResponse":
				var fx struct {
					CommandResponseState errorStateFixture `json:"commandResponseState"`
				}
				mustUnmarshal(t, f.Fixture, &fx)
				if enc := encodeCommandResponse(t, opdef.OperationalCommandResponse{CommandResponseState: fx.CommandResponseState.generated()}); enc != f.BytesHex {
					t.Fatalf("encoded %s\n  matter.js %s", enc, f.BytesHex)
				}
				return
			case "events/OperationalError":
				var fx struct {
					ErrorState errorStateFixture `json:"errorState"`
				}
				mustUnmarshal(t, f.Fixture, &fx)
				got = opdef.OperationalErrorEvent{ErrorState: fx.ErrorState.generated()}
			case "events/OperationCompletion":
				var fields map[string]json.RawMessage
				mustUnmarshal(t, f.Fixture, &fields)
				var code uint8
				mustUnmarshal(t, fields["completionErrorCode"], &code)
				got = opdef.OperationCompletionEvent{
					CompletionErrorCode:  code,
					TotalOperationalTime: elapsedFixture(t, fields, "totalOperationalTime"),
					PausedTime:           elapsedFixture(t, fields, "pausedTime"),
				}
			case "attributes/OperationalStateList":
				var fx []struct {
					OperationalStateID    uint8   `json:"operationalStateId"`
					OperationalStateLabel *string `json:"operationalStateLabel"`
				}
				mustUnmarshal(t, f.Fixture, &fx)
				list := []opdef.OperationalStateStruct{}
				for _, e := range fx {
					list = append(list, opdef.OperationalStateStruct{OperationalStateId: opdef.OperationalStateEnum(e.OperationalStateID), OperationalStateLabel: e.OperationalStateLabel})
				}
				got = list
			case "attributes/OperationalError":
				var fx errorStateFixture
				mustUnmarshal(t, f.Fixture, &fx)
				got = fx.generated()
			case "attributes/PhaseList":
				var fx []string
				mustUnmarshal(t, f.Fixture, &fx)
				got = fx
			default:
				t.Fatalf("unhandled fixture %s %s", f.Kind, f.Element)
			}
			if enc := encodeValue(t, got); enc != f.BytesHex {
				t.Fatalf("encoded %s\n  matter.js %s", enc, f.BytesHex)
			}
		})
	}
}

func mustUnmarshal(t *testing.T, raw json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("fixture: %v", err)
	}
}

func TestModeBasePayloadsMatchMatterJS(t *testing.T) {
	t.Parallel()
	for _, f := range loadApplianceFixtures(t, laundrywashermode.ClusterID, rvcrunmode.ClusterID,
		rvccleanmode.ClusterID, dishwashermode.ClusterID) {
		t.Run(f.Label, func(t *testing.T) {
			t.Parallel()
			switch f.Kind + "/" + f.Element {
			case "commands/ChangeToMode":
				var fx struct {
					NewMode uint8 `json:"newMode"`
				}
				mustUnmarshal(t, f.Fixture, &fx)
				got := decodeCommandFields(t, f.Cluster, laundrywashermode.CmdChangeToMode, f.BytesHex)
				if mode, ok := newModeOf(got); !ok || mode != fx.NewMode {
					t.Fatalf("decoded %+v, want NewMode %d", got, fx.NewMode)
				}
			case "commands/ChangeToModeResponse":
				var fx struct {
					Status     uint8  `json:"status"`
					StatusText string `json:"statusText"`
				}
				mustUnmarshal(t, f.Fixture, &fx)
				if enc := encodeCommandResponse(t, laundrywashermode.ChangeToModeResponse{Status: laundrywashermode.ModeChangeStatus(fx.Status), StatusText: fx.StatusText}); enc != f.BytesHex {
					t.Fatalf("encoded %s\n  matter.js %s", enc, f.BytesHex)
				}
			case "attributes/SupportedModes":
				var fx []struct {
					Label    string `json:"label"`
					Mode     uint8  `json:"mode"`
					ModeTags []struct {
						MfgCode *datatype.VendorID `json:"mfgCode"`
						Value   uint16             `json:"value"`
					} `json:"modeTags"`
				}
				mustUnmarshal(t, f.Fixture, &fx)
				// The four derivations generate the same ModeOptionStruct
				// codec; LaundryWasherMode's stands for them.
				modes := make([]laundrywashermode.ModeOptionStruct, 0, len(fx))
				for _, m := range fx {
					opt := laundrywashermode.ModeOptionStruct{Label: m.Label, Mode: m.Mode}
					for _, tg := range m.ModeTags {
						opt.ModeTags = append(opt.ModeTags, laundrywashermode.ModeTagStruct{MfgCode: tg.MfgCode, Value: laundrywashermode.ModeTag(tg.Value)})
					}
					modes = append(modes, opt)
				}
				if enc := encodeValue(t, modes); enc != f.BytesHex {
					t.Fatalf("encoded %s\n  matter.js %s", enc, f.BytesHex)
				}
			default:
				t.Fatalf("unhandled fixture %s %s", f.Kind, f.Element)
			}
		})
	}
}

// newModeOf is NewMode of one of the four mode clusters' generated
// ChangeToMode requests.
func newModeOf(fields any) (uint8, bool) {
	switch r := fields.(type) {
	case laundrywashermode.ChangeToModeRequest:
		return r.NewMode, true
	case rvcrunmode.ChangeToModeRequest:
		return r.NewMode, true
	case rvccleanmode.ChangeToModeRequest:
		return r.NewMode, true
	case dishwashermode.ChangeToModeRequest:
		return r.NewMode, true
	default:
		return 0, false
	}
}
