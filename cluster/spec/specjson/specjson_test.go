// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specjson_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/specjson"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/valuejson"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/tlv"

	// Every generated cluster package, registered for the sweep below.
	_ "thingfabric.dev/go-fabric/device"
)

func commandField(t *testing.T, def *spec.Cluster, id uint32, dir spec.Direction) *spec.Field {
	t.Helper()
	c := def.Command(datatype.CommandID(id), dir)
	if c == nil {
		t.Fatalf("no command %#x in %s", id, def.Name)
	}
	return spec.CommandField(c)
}

func tlvOf(t *testing.T, v spec.Encodable) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	v.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func object(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	return m
}

// TestNullableRendersNull (go-fabric#664): a mandatory nullable member
// that is null is JSON null, not {"Null":true,"Value":0}, under its
// camelCase name, and decodes back to null.
func TestNullableRendersNull(t *testing.T) {
	t.Parallel()
	f := commandField(t, levelcontrol.Definition(versiontest.Profile()), uint32(levelcontrol.CmdMoveToLevel), spec.Request)
	in := levelcontrol.MoveToLevelRequest{Level: 100, TransitionTime: spec.NullOf[uint16]()}
	raw, err := specjson.Marshal(f, in)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(raw), `{"level":100,"optionsMask":0,"optionsOverride":0,"transitionTime":null}`; got != want {
		t.Fatalf("Marshal = %s, want %s", got, want)
	}
	var out levelcontrol.MoveToLevelRequest
	if err := specjson.Unmarshal(f, raw, &out); err != nil {
		t.Fatal(err)
	}
	if out != in {
		t.Fatalf("round trip %+v, want %+v", out, in)
	}
}

// TestNullResponseMemberDecodesNull (go-fabric#664): a null member of a
// response — doorlock GetUserResponse.UserName — decodes as null, not as
// a non-null zero, and a mandatory member left out is refused.
func TestNullResponseMemberDecodesNull(t *testing.T) {
	t.Parallel()
	f := commandField(t, doorlock.Definition(versiontest.Profile()), uint32(doorlock.CmdGetUserResponse), spec.Response)
	raw := []byte(`{"userIndex":1,"userName":null,"userUniqueId":null,"userStatus":null,"userType":null,
		"credentialRule":null,"credentials":null,"creatorFabricIndex":null,"lastModifiedFabricIndex":null,"nextUserIndex":null}`)
	var out doorlock.GetUserResponse
	if err := specjson.Unmarshal(f, raw, &out); err != nil {
		t.Fatal(err)
	}
	if !out.UserName.Null || !out.Credentials.Null || out.UserIndex != 1 {
		t.Fatalf("decoded %+v, want UserName and Credentials null", out)
	}
	if err := specjson.Unmarshal(f, []byte(`{"userIndex":1}`), &out); !errors.Is(err, specjson.ErrValue) {
		t.Fatalf("mandatory members left out: %v, want ErrValue", err)
	}
}

// TestOptionalNullableKeepsThreeStates (go-fabric#664): an optional
// nullable member renders as absent (left out), null, or its value, and
// each decodes back to the same state — absent ≠ null, which encoding/json
// on *spec.Nullable cannot tell apart.
func TestOptionalNullableKeepsThreeStates(t *testing.T) {
	t.Parallel()
	af := spec.AttributeField(closurecontrol.Definition(versiontest.Profile()).Attribute(closurecontrol.AttrOverallCurrentState))
	f := &spec.Field{Type: af.Type}
	null := spec.NullOf[closurecontrol.CurrentPositionEnum]()
	value := spec.ValueOf(closurecontrol.CurrentPositionEnum(1))
	for _, tc := range []struct {
		name     string
		position *spec.Nullable[closurecontrol.CurrentPositionEnum]
		want     string
	}{
		{"absent", nil, `{"secureState":true}`},
		{"null", &null, `{"position":null,"secureState":true}`},
		{"value", &value, `{"position":1,"secureState":true}`},
	} {
		in := closurecontrol.OverallCurrentStateStruct{Position: tc.position, SecureState: spec.ValueOf(true)}
		raw, err := specjson.Marshal(f, in)
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != tc.want {
			t.Fatalf("%s: Marshal = %s, want %s", tc.name, raw, tc.want)
		}
		var out closurecontrol.OverallCurrentStateStruct
		if err := specjson.Unmarshal(f, raw, &out); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !reflect.DeepEqual(out, in) {
			t.Fatalf("%s: round trip %+v, want %+v", tc.name, out, in)
		}
	}
}

// TestNodeForm: a value with no generated type of its own — a nullable
// scalar attribute — goes through MarshalNode and UnmarshalNode.
func TestNodeForm(t *testing.T) {
	t.Parallel()
	f := spec.AttributeField(levelcontrol.Definition(versiontest.Profile()).Attribute(levelcontrol.AttrCurrentLevel))
	n, err := specjson.UnmarshalNode(f, []byte("null"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := specjson.MarshalNode(f, n)
	if err != nil || string(raw) != "null" {
		t.Fatalf("MarshalNode = %s, %v; want null", raw, err)
	}
	if _, err := specjson.UnmarshalNode(f, []byte(`"x"`)); !errors.Is(err, specjson.ErrValue) {
		t.Fatalf("a string for a number: %v, want ErrValue", err)
	}
	if _, err := specjson.Marshal(nil, levelcontrol.MoveToLevelRequest{}); !errors.Is(err, specjson.ErrValue) {
		t.Fatalf("Marshal without a field: %v", err)
	}
	if err := specjson.Unmarshal(f, []byte("1"), nil); !errors.Is(err, specjson.ErrValue) {
		t.Fatalf("Unmarshal into nil: %v", err)
	}
	if _, err := specjson.MarshalNode(nil, n); !errors.Is(err, specjson.ErrValue) {
		t.Fatalf("MarshalNode without a field: %v", err)
	}
	if _, err := specjson.UnmarshalNode(nil, []byte("1")); !errors.Is(err, specjson.ErrValue) {
		t.Fatalf("UnmarshalNode without a field: %v", err)
	}
}

// TestEveryGeneratedCommand (go-fabric#664): for every command payload of
// every registered generated definition, a value with each mandatory
// member at its fallback and each optional nullable member null renders
// mandatory nullable members and the optional nullable ones as null, leaves
// every other optional member out, and decodes back to the same TLV.
func TestEveryGeneratedCommand(t *testing.T) {
	t.Parallel()
	var clusters, checked, skipped int
	for id := range uint32(0x8000) {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(datatype.ClusterID(id))
		if def == nil {
			continue
		}
		clusters++
		for i := range def.Commands {
			c := &def.Commands[i]
			if c.Decode == nil || len(c.Fields) == 0 {
				continue
			}
			if checkCommand(t, def, c) {
				checked++
			} else {
				skipped++
				t.Logf("no seed for %s.%s", def.Name, c.Name)
			}
		}
	}
	// 361 checked and 31 without a seed when written (constraints the
	// seeds miss: a mode's response with its status text, a fixed-size
	// list, a range above 1).
	if clusters < 100 || checked < 350 || skipped > 40 {
		t.Fatalf("swept %d clusters: %d commands checked, %d without a seed", clusters, checked, skipped)
	}
}

// checkCommand runs the sweep's checks on c; false when neither seed
// builds a value c's decoder takes (a constraint the seeds miss).
func checkCommand(t *testing.T, def *spec.Cluster, c *spec.Command) bool {
	t.Helper()
	f := spec.CommandField(c)
	var decoded any
	for _, ones := range []bool{false, true} {
		b, err := json.Marshal(seed(c.Fields, ones))
		if err != nil {
			t.Fatal(err)
		}
		n, err := valuejson.Encode(f, b, true)
		if err != nil {
			continue
		}
		if decoded, err = c.Decode(n); err == nil {
			break
		}
		decoded = nil
	}
	if decoded == nil {
		return false
	}
	v, ok := decoded.(spec.Encodable)
	if !ok {
		t.Fatalf("%s.%s: decoded %T is no spec.Encodable", def.Name, c.Name, decoded)
	}
	raw, err := specjson.Marshal(f, v)
	if err != nil {
		t.Fatalf("%s.%s: %v", def.Name, c.Name, err)
	}
	got := object(t, raw)
	for i := range c.Fields {
		m := &c.Fields[i]
		member, present := got[spec.PropertyName(m.Name)]
		switch {
		case m.Quality.Nullable:
			if !present || string(member) != "null" {
				t.Errorf("%s.%s.%s: %s, want null", def.Name, c.Name, m.Name, raw)
			}
		case m.Conformance.Op != schema.ConfMandatory:
			if present {
				t.Errorf("%s.%s.%s: %s, want the absent optional member left out", def.Name, c.Name, m.Name, raw)
			}
		}
	}
	back := reflect.New(reflect.Indirect(reflect.ValueOf(decoded)).Type())
	dec, ok := back.Interface().(specjson.Decodable)
	if !ok {
		t.Fatalf("%s.%s: *%T is no Decodable", def.Name, c.Name, decoded)
	}
	if err := specjson.Unmarshal(f, raw, dec); err != nil {
		t.Fatalf("%s.%s: Unmarshal %s: %v", def.Name, c.Name, raw, err)
	}
	if !bytes.Equal(tlvOf(t, back.Elem().Interface().(spec.Encodable)), tlvOf(t, v)) {
		t.Errorf("%s.%s: the round trip of %s changed the TLV", def.Name, c.Name, raw)
	}
	return true
}

// seed is a JSON object of fields: every nullable member null, optional
// ones that are not nullable left out, and the other mandatory members
// left to the fallback (ones false) or set to a sample (ones true).
func seed(fields []spec.Field, ones bool) map[string]any {
	out := map[string]any{}
	for i := range fields {
		m := &fields[i]
		switch {
		case m.Quality.Nullable:
			out[spec.PropertyName(m.Name)] = nil
		case m.Conformance.Op == schema.ConfMandatory && ones:
			if v, ok := sample(m.Type, m.Constraint); ok {
				out[spec.PropertyName(m.Name)] = v
			}
		}
	}
	return out
}

// sample is a value of t that most constraints admit: 1 for a number, an
// enum's first value, a string "a", bytes of the constraint's stated
// length, an empty list, a struct of samples.
func sample(t spec.Type, c spec.Constraint) (any, bool) {
	switch t.Kind {
	case spec.KindUint, spec.KindInt, spec.KindFloat32, spec.KindFloat64:
		return 1, true
	case spec.KindEnum:
		if t.Enum != nil && len(t.Enum.Values) > 0 {
			return t.Enum.Values[0].Value, true
		}
	case spec.KindBitmap:
		return 0, true
	case spec.KindBool:
		return false, true
	case spec.KindString:
		return "a", true
	case spec.KindBytes:
		l := 1
		if n, err := strconv.Atoi(c.Text); err == nil && n > 0 {
			l = n
		}
		return base64.StdEncoding.EncodeToString(make([]byte, l)), true
	case spec.KindList:
		return []any{}, true
	case spec.KindStruct:
		if t.Struct != nil {
			return seed(t.Struct.Fields, true), true
		}
	case spec.KindAny:
	}
	return nil, false
}
