// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package servicearea

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/spec"
	sa "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

// definitionWith is the ServiceArea definition with edit applied to a
// copy of its attributes: the shipped definition has no writable
// attribute and a stored form that is always the declared one, so the
// two defensive branches behind those facts are reached on a definition
// that breaks them.
func definitionWith(tb testing.TB, edit func(attrs []spec.Attribute)) *Server {
	tb.Helper()
	def := *sa.Definition(versiontest.Profile())
	def.Attributes = append([]spec.Attribute(nil), sa.Definition(versiontest.Profile()).Attributes...)
	edit(def.Attributes)
	s := &Server{profile: versiontest.Profile(), op: make(chan struct{}, 1)}
	srv, err := newHeld(&def, specserver.Selection{}, s.localRead, s.invoke)
	if err != nil {
		tb.Fatal(err)
	}
	s.Elements, s.held = srv.Elements, specserver.NewSelfHeld(srv)
	return s
}

func attrIn(attrs []spec.Attribute, id uint32) *spec.Attribute {
	for i := range attrs {
		if attrs[i].ID == datatype.AttributeID(id) {
			return &attrs[i]
		}
	}
	return nil
}

// TestMatterWriteRunsTheVetoOnAWritableAttribute: a write that passed the
// definition's checks reaches the host's veto. The shipped definition has
// no writable attribute, so SelectedAreas is made one for the test.
// MatterWrite answers the veto's refusal unchanged, and a write the
// veto lets through unchanged too: the server stores no written value.
func TestMatterWriteRunsTheVetoOnAWritableAttribute(t *testing.T) {
	t.Parallel()

	s := definitionWith(t, func(attrs []spec.Attribute) {
		a := attrIn(attrs, uint32(sa.AttrSelectedAreas))
		a.Access = spec.Access{RW: spec.RWReadWrite, Read: datatype.PrivilegeView, Write: datatype.PrivilegeOperate}
	})
	veto := errors.New("vetoed")
	var seen uint32
	s.SetBeforeWrite(func(_ context.Context, attrID datatype.AttributeID, _ any) error {
		seen = uint32(attrID)
		return veto
	})
	if _, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrSelectedAreas, []uint32{7}); !errors.Is(err, veto) {
		t.Fatalf("MatterWrite = %v, want the veto", err)
	}
	if datatype.AttributeID(seen) != sa.AttrSelectedAreas {
		t.Errorf("the veto saw attribute 0x%04X", seen)
	}
	if changedIDs, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrSelectedAreas, []uint32{7}); (len(changedIDs) > 0) || !errors.Is(err, veto) {
		t.Errorf("MatterWrite = %v, %v; want unchanged and the veto", (len(changedIDs) > 0), err)
	}
	s.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { return nil })
	if changedIDs, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), sa.AttrSelectedAreas, []uint32{7}); (len(changedIDs) > 0) || err != nil {
		t.Errorf("MatterWrite past the veto = %v, %v; want unchanged without an error", (len(changedIDs) > 0), err)
	}
}

// TestSetAttributesRefusesAListOfAnotherType: a stored form that is not
// the list the attribute is held in is refused, naming the attribute.
func TestSetAttributesRefusesAListOfAnotherType(t *testing.T) {
	t.Parallel()

	s := definitionWith(t, func(attrs []spec.Attribute) {
		a := attrIn(attrs, uint32(sa.AttrSelectedAreas))
		a.Type = spec.Type{Name: "uint8", Kind: spec.KindUint, Bits: 8}
	})
	err := s.SetAttributes(context.Background(), specbase.Values{sa.AttrSelectedAreas: uint8(3)})
	if !errors.Is(err, specserver.ErrInvalidValue) {
		t.Errorf("SetAttributes = %v, want ErrInvalidValue", err)
	}
}

// idList is a list type of uint32, as a spec.List is of its entries.
type idList []uint32

// TestListValue: a nil is an empty list, the plain and the converted
// slice are the list, anything else is not.
func TestListValue(t *testing.T) {
	t.Parallel()

	if got, ok := listValue[uint32](nil); !ok || got != nil {
		t.Errorf("listValue(nil) = %v, %v", got, ok)
	}
	if got, ok := listValue[uint32]([]uint32{1}); !ok || len(got) != 1 {
		t.Errorf("listValue([]uint32) = %v, %v", got, ok)
	}
	if got, ok := listValue[uint32](idList{1, 2}); !ok || len(got) != 2 {
		t.Errorf("listValue(named slice) = %v, %v", got, ok)
	}
	if _, ok := listValue[uint32]("x"); ok {
		t.Error("listValue(string) was accepted")
	}
	if _, ok := listValue[uint32]([]string{"x"}); ok {
		t.Error("listValue([]string) was accepted")
	}
}
