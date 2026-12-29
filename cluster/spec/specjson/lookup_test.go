// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specjson_test

import (
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/specjson"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// unregistered is a cluster id no definition registers (a manufacturer
// specific one).
const unregistered = 0xFFF1FC00

// wantUnknown fails unless err is an [*specjson.UnknownError] of kind
// for cluster and id that errors.Is matches to ErrUnknown.
func wantUnknown(t *testing.T, err error, kind specjson.Kind, cluster datatype.ClusterID, id uint32) {
	t.Helper()
	if !errors.Is(err, specjson.ErrUnknown) {
		t.Fatalf("err %v, want ErrUnknown", err)
	}
	var u *specjson.UnknownError
	if !errors.As(err, &u) {
		t.Fatalf("err %T, want *UnknownError", err)
	}
	if u.Kind != kind || u.Cluster != cluster || u.ID != id {
		t.Fatalf("got %s 0x%X/0x%X, want %s 0x%X/0x%X", u.Kind, u.Cluster, u.ID, kind, cluster, id)
	}
	if u.Error() == "" || kind.String() == "" {
		t.Fatal("empty error text")
	}
}

func TestAttributeFieldLookup(t *testing.T) {
	t.Parallel()
	got, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState)
	if err != nil {
		t.Fatal(err)
	}
	if want := spec.AttributeField(doorlock.Definition(versiontest.Profile()).Attribute(doorlock.AttrLockState)); !reflect.DeepEqual(got, want) {
		t.Fatalf("LockState %+v, want %+v", got, want)
	}
	// A global attribute resolves for a registered cluster and an
	// unregistered one alike, to its cluster-independent type.
	globals := 0
	for id := uint32(0xFFF0); id <= 0xFFFF; id++ {
		typ, ok := spec.GlobalAttributeType(datatype.AttributeID(id))
		if !ok {
			continue
		}
		globals++
		for _, cluster := range []uint32{uint32(doorlock.ClusterID), unregistered} {
			f, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), datatype.ClusterID(cluster), datatype.AttributeID(id))
			if err != nil || f == nil || f.ID != id || !reflect.DeepEqual(f.Type, typ) {
				t.Fatalf("global 0x%04X of 0x%X: %+v, %v", id, cluster, f, err)
			}
		}
	}
	if globals < 5 {
		t.Fatalf("%d global attributes", globals)
	}
	_, err = specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), unregistered, doorlock.AttrLockState)
	wantUnknown(t, err, specjson.KindCluster, unregistered, unregistered)
	_, err = specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, 0x7FFF)
	wantUnknown(t, err, specjson.KindAttribute, doorlock.ClusterID, 0x7FFF)
}

func TestCommandFieldsLookup(t *testing.T) {
	t.Parallel()
	req, resp, err := specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.CmdGetUser)
	if err != nil {
		t.Fatal(err)
	}
	if want := commandField(t, doorlock.Definition(versiontest.Profile()), uint32(doorlock.CmdGetUser), spec.Request); !reflect.DeepEqual(req, want) {
		t.Fatalf("GetUser %+v", req)
	}
	// The response is the request's, by name.
	if want := commandField(t, doorlock.Definition(versiontest.Profile()), uint32(doorlock.CmdGetUserResponse), spec.Response); !reflect.DeepEqual(resp, want) {
		t.Fatalf("GetUser's response %+v, want GetUserResponse", resp)
	}
	// A command answered with a status only has no response field.
	req, resp, err = specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.CmdLockDoor)
	if err != nil || req == nil || resp != nil {
		t.Fatalf("LockDoor: %+v, %+v, %v", req, resp, err)
	}
	// A response command's id is no request.
	_, _, err = specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.CmdGetUserResponse)
	wantUnknown(t, err, specjson.KindCommand, doorlock.ClusterID, uint32(doorlock.CmdGetUserResponse))
	_, _, err = specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), unregistered, 0)
	wantUnknown(t, err, specjson.KindCluster, unregistered, unregistered)
}

func TestResponseFieldLookup(t *testing.T) {
	t.Parallel()
	got, err := specjson.ResponseField(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.CmdGetUserResponse)
	if err != nil {
		t.Fatal(err)
	}
	if want := commandField(t, doorlock.Definition(versiontest.Profile()), uint32(doorlock.CmdGetUserResponse), spec.Response); !reflect.DeepEqual(got, want) {
		t.Fatalf("GetUserResponse %+v", got)
	}
	// A request command's id is no response.
	_, err = specjson.ResponseField(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.CmdGetUser)
	wantUnknown(t, err, specjson.KindResponse, doorlock.ClusterID, uint32(doorlock.CmdGetUser))
	_, err = specjson.ResponseField(spec.DefinitionsOf(versiontest.Profile()), unregistered, 0)
	wantUnknown(t, err, specjson.KindCluster, unregistered, unregistered)
}

func TestEventFieldLookup(t *testing.T) {
	t.Parallel()
	got, err := specjson.EventField(spec.DefinitionsOf(versiontest.Profile()), basicinfo.ClusterID, basicinfo.EventStartUp)
	if err != nil {
		t.Fatal(err)
	}
	if want := spec.EventField(basicinfo.Definition(versiontest.Profile()).Event(basicinfo.EventStartUp)); !reflect.DeepEqual(got, want) {
		t.Fatalf("StartUp %+v", got)
	}
	_, err = specjson.EventField(spec.DefinitionsOf(versiontest.Profile()), basicinfo.ClusterID, 0x7F)
	wantUnknown(t, err, specjson.KindEvent, basicinfo.ClusterID, 0x7F)
	_, err = specjson.EventField(spec.DefinitionsOf(versiontest.Profile()), unregistered, 0)
	wantUnknown(t, err, specjson.KindCluster, unregistered, unregistered)
}

// TestEveryElementResolves sweeps every registered definition: each
// attribute, command and event resolves by its ids to the definition's
// own field, and every request's response to the command it names.
func TestEveryElementResolves(t *testing.T) {
	t.Parallel()
	var clusters, elements int
	for id := range uint32(0x8000) {
		def := spec.DefinitionsOf(versiontest.Profile()).Cluster(datatype.ClusterID(id))
		if def == nil {
			continue
		}
		clusters++
		for i := range def.Attributes {
			a := &def.Attributes[i]
			if _, global := spec.GlobalAttributeType(a.ID); global {
				continue
			}
			if f, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), datatype.ClusterID(id), a.ID); err != nil || !reflect.DeepEqual(f, spec.AttributeField(a)) {
				t.Fatalf("%s.%s: %v", def.Name, a.Name, err)
			}
			elements++
		}
		for i := range def.Commands {
			c := &def.Commands[i]
			if c.Direction == spec.Response {
				if f, err := specjson.ResponseField(spec.DefinitionsOf(versiontest.Profile()), datatype.ClusterID(id), c.ID); err != nil || !reflect.DeepEqual(f, spec.CommandField(c)) {
					t.Fatalf("%s.%s: %v", def.Name, c.Name, err)
				}
				elements++
				continue
			}
			req, resp, err := specjson.CommandFields(spec.DefinitionsOf(versiontest.Profile()), datatype.ClusterID(id), c.ID)
			if err != nil || !reflect.DeepEqual(req, spec.CommandField(c)) {
				t.Fatalf("%s.%s: %v", def.Name, c.Name, err)
			}
			if r := def.ResponseOf(c); (r == nil) != (resp == nil) || r != nil && !reflect.DeepEqual(resp, spec.CommandField(r)) {
				t.Fatalf("%s.%s: response %+v", def.Name, c.Name, resp)
			}
			elements++
		}
		for i := range def.Events {
			e := &def.Events[i]
			if f, err := specjson.EventField(spec.DefinitionsOf(versiontest.Profile()), datatype.ClusterID(id), e.ID); err != nil || !reflect.DeepEqual(f, spec.EventField(e)) {
				t.Fatalf("%s.%s: %v", def.Name, e.Name, err)
			}
			elements++
		}
	}
	if clusters < 100 || elements < 1000 {
		t.Fatalf("swept %d clusters, %d elements", clusters, elements)
	}
}

func TestUnmarshalAttribute(t *testing.T) {
	t.Parallel()
	// An enum, nullable: a value and null.
	var lock *doorlock.LockStateEnum
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState, []byte(`1`), &lock); err != nil {
		t.Fatal(err)
	}
	if lock == nil || *lock != doorlock.LockStateLocked {
		t.Fatalf("LockState %v, want Locked", lock)
	}
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState, []byte(`null`), &lock); err != nil || lock != nil {
		t.Fatalf("LockState null: %v, %v", lock, err)
	}
	// A nullable scalar.
	level := new(uint8)
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), levelcontrol.ClusterID, levelcontrol.AttrCurrentLevel, []byte(`254`), &level); err != nil || level == nil || *level != 254 {
		t.Fatalf("CurrentLevel: %v, %v", level, err)
	}
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), levelcontrol.ClusterID, levelcontrol.AttrCurrentLevel, []byte(`null`), &level); err != nil || level != nil {
		t.Fatalf("CurrentLevel null: %v, %v", level, err)
	}
	// A list of structs, through the attribute's generated decoder.
	var tags []descdef.Semtag
	data := []byte(`[{"label":"<L&R>","mfgCode":null,"namespaceId":7,"tag":1}]`)
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), descdef.ClusterID, descdef.AttrTagList, data, &tags); err != nil {
		t.Fatal(err)
	}
	if len(tags) != 1 || !tags[0].MfgCode.Null || tags[0].NamespaceId != 7 || tags[0].Tag != 1 || tags[0].Label == nil || tags[0].Label.Value != "<L&R>" {
		t.Fatalf("TagList %+v", tags)
	}
	// A global attribute of a cluster no definition registers.
	var rev uint16
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), unregistered, spec.AttrClusterRevision, []byte(`5`), &rev); err != nil || rev != 5 {
		t.Fatalf("ClusterRevision: %d, %v", rev, err)
	}
	// Misses and values that do not fit.
	err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, 0x7FFF, []byte(`1`), &lock)
	wantUnknown(t, err, specjson.KindAttribute, doorlock.ClusterID, 0x7FFF)
	var s string
	for name, err := range map[string]error{
		"wrong dst type": specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState, []byte(`1`), &s),
		"no pointer":     specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState, []byte(`1`), lock),
		"nil dst":        specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState, []byte(`1`), nil),
		"wrong JSON":     specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), doorlock.ClusterID, doorlock.AttrLockState, []byte(`"x"`), &lock),
		"unknown member": specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), descdef.ClusterID, descdef.AttrTagList, []byte(`[{"x":1}]`), &tags),
	} {
		if !errors.Is(err, specjson.ErrValue) {
			t.Errorf("%s: err %v, want ErrValue", name, err)
		}
	}
}

// TestAttributeRoundTrip: a JSON value decoded by UnmarshalAttribute
// renders back to the same JSON by the same field — through Marshal for
// a generated list, through MarshalNode for an enum and a nullable scalar.
func TestAttributeRoundTrip(t *testing.T) {
	t.Parallel()
	tagsJSON := `[{"label":"<L&R>","mfgCode":null,"namespaceId":7,"tag":1}]`
	var tags []descdef.Semtag
	if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), descdef.ClusterID, descdef.AttrTagList, []byte(tagsJSON), &tags); err != nil {
		t.Fatal(err)
	}
	f, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), descdef.ClusterID, descdef.AttrTagList)
	if err != nil {
		t.Fatal(err)
	}
	var v spec.Encodable = spec.List[descdef.Semtag](tags)
	if got, err := specjson.Marshal(f, v); err != nil || string(got) != tagsJSON {
		t.Fatalf("TagList round trip %s, %v", got, err)
	}
	for _, c := range []struct {
		cluster   datatype.ClusterID
		attribute datatype.AttributeID
		data      string
		dst       any
	}{
		{doorlock.ClusterID, doorlock.AttrLockState, `2`, new(*doorlock.LockStateEnum)},
		{doorlock.ClusterID, doorlock.AttrLockState, `null`, new(*doorlock.LockStateEnum)},
		{levelcontrol.ClusterID, levelcontrol.AttrOnLevel, `null`, new(*uint8)},
		{levelcontrol.ClusterID, levelcontrol.AttrOnLevel, `17`, new(*uint8)},
	} {
		if err := specjson.UnmarshalAttribute(spec.DefinitionsOf(versiontest.Profile()), c.cluster, c.attribute, []byte(c.data), c.dst); err != nil {
			t.Fatalf("0x%X/0x%X %s: %v", c.cluster, c.attribute, c.data, err)
		}
		f, err := specjson.AttributeField(spec.DefinitionsOf(versiontest.Profile()), c.cluster, c.attribute)
		if err != nil {
			t.Fatal(err)
		}
		n, err := specjson.UnmarshalNode(f, []byte(c.data))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := specjson.MarshalNode(f, n); err != nil || string(got) != c.data {
			t.Fatalf("0x%X/0x%X round trip %s, want %s (%v)", c.cluster, c.attribute, got, c.data, err)
		}
	}
}
