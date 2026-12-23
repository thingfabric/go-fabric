// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/idvalue"
	"thingfabric.dev/go-fabric/internal/valueenc"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	epmdef "thingfabric.dev/go-fabric/cluster/spec/electricalpowermeasurement"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	groupcastdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	opcreddef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/reportchunk"
	"thingfabric.dev/go-fabric/tlv"
)

// writerCase is one type of a case clause of the attribute value writer's
// type switches, as reply.go spells it and canonically (see canonOf).
type writerCase struct{ fn, expr, canon string }

// writerSwitchFuncs are the functions of reply.go whose type switches are
// the writer's own cases.
var writerSwitchFuncs = map[string]bool{"defaultAttributeValueWriter": true, "residualValue": true}

// readWriterCases parses reply.go and returns every type of every case
// clause of the type switches in writerSwitchFuncs — read from the source,
// so a case added or removed there moves this test without an edit.
func readWriterCases(t *testing.T) []writerCase {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "reply.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	imports := map[string]string{}
	for _, s := range file.Imports {
		p, _ := strconv.Unquote(s.Path.Value)
		name := filepath.Base(p)
		if s.Name != nil {
			name = s.Name.Name
		}
		imports[name] = p
	}
	aliases := map[string]ast.Expr{}
	for _, d := range file.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.TYPE {
			for _, sp := range g.Specs {
				if ts := sp.(*ast.TypeSpec); ts.Assign.IsValid() {
					aliases[ts.Name.Name] = ts.Type
				}
			}
		}
	}
	var spell, canon func(ast.Expr) string
	spell = func(e ast.Expr) string {
		switch x := e.(type) {
		case *ast.Ident:
			return x.Name
		case *ast.SelectorExpr:
			return spell(x.X) + "." + x.Sel.Name
		case *ast.ArrayType:
			return "[]" + spell(x.Elt)
		case *ast.InterfaceType:
			return "any"
		}
		t.Fatalf("case type %T: not handled", e)
		return ""
	}
	canon = func(e ast.Expr) string {
		switch x := e.(type) {
		case *ast.Ident:
			if x.Name == "byte" {
				return "uint8"
			}
			if a, ok := aliases[x.Name]; ok {
				return canon(a)
			}
			if x.Name == "any" || token.IsKeyword(x.Name) || isPredeclared(x.Name) {
				return x.Name
			}
			return "thingfabric.dev/go-fabric/bridge." + x.Name
		case *ast.SelectorExpr:
			return imports[x.X.(*ast.Ident).Name] + "." + x.Sel.Name
		case *ast.ArrayType:
			return "[]" + canon(x.Elt)
		case *ast.InterfaceType:
			return "any"
		}
		t.Fatalf("case type %T: not handled", e)
		return ""
	}
	var out []writerCase
	for _, d := range file.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || !writerSwitchFuncs[fn.Name.Name] {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if ts, ok := n.(*ast.TypeSwitchStmt); ok {
				for _, st := range ts.Body.List {
					for _, e := range st.(*ast.CaseClause).List {
						out = append(out, writerCase{fn: fn.Name.Name, expr: spell(e), canon: canon(e)})
					}
				}
			}
			return true
		})
	}
	if len(out) == 0 {
		t.Fatal("reply.go: no case of the attribute value writer found")
	}
	return out
}

func isPredeclared(name string) bool {
	switch name {
	case "bool", "string", "uint8", "uint16", "uint32", "uint64", "uint",
		"int8", "int16", "int32", "int64", "int", "float32", "float64":
		return true
	}
	return false
}

// canonOf is the canonical name of a dynamic type, in readWriterCases's
// form: "[]" per slice level, then the import path and name of a defined
// type, or a predeclared name.
func canonOf(rt reflect.Type) string {
	switch {
	case rt.Kind() == reflect.Slice && rt.Name() == "":
		return "[]" + canonOf(rt.Elem())
	case rt.Kind() == reflect.Interface && rt.Name() == "" && rt.NumMethod() == 0:
		return "any"
	case rt.PkgPath() != "":
		return rt.PkgPath() + "." + rt.Name()
	}
	return rt.Name()
}

func ptr[T any](v T) *T { return &v }

// writerCaseSamples holds one filled value per case of the writer, each
// with small integers, so that a fixed-width encoding and the smallest
// width give different bytes.
func writerCaseSamples() []any {
	entry, ext := aclSamples()
	return []any{
		reportchunk.List{{0x04, 0x05}},
		reportchunk.Member{0x04, 0x05},
		reportchunk.Encoded{0x04, 0x05},
		mattercore.AccessControlEntryChangedEvent{AdminNodeID: ptr[datatype.NodeID](1), AdminPasscodeID: ptr[uint16](1), ChangeType: acldef.ChangeTypeAdded, LatestValue: &entry, FabricIndex: 1},
		mattercore.AuxiliaryAccessUpdatedEvent{AdminNodeID: ptr[datatype.NodeID](1), FabricIndex: 1},
		mattercore.AccessControlExtensionChangedEvent{AdminNodeID: ptr[datatype.NodeID](1), AdminPasscodeID: ptr[uint16](1), ChangeType: acldef.ChangeTypeAdded, LatestValue: &ext, FabricIndex: 1},
	}
}

// aclSamples are a filled AccessControl entry — its [5] AuxiliaryType set,
// a null target field among them — and a filled extension.
func aclSamples() (acldef.AccessControlEntryStruct, acldef.AccessControlExtensionStruct) {
	aux := acldef.AccessControlAuxiliaryTypeGroupcast
	return acldef.AccessControlEntryStruct{
			Privilege: acldef.AccessControlEntryPrivilegeAdminister, AuthMode: acldef.AccessControlEntryAuthModeEnum(2),
			Subjects: spec.Nullable[[]uint64]{Value: []uint64{0x11, 0x1122334455}},
			Targets: spec.Nullable[[]acldef.AccessControlTargetStruct]{Value: []acldef.AccessControlTargetStruct{
				{Cluster: spec.Nullable[datatype.ClusterID]{Value: 6}, Endpoint: spec.Nullable[datatype.EndpointNumber]{Null: true}, DeviceType: spec.Nullable[datatype.DeviceTypeID]{Value: 0x100}},
			}},
			AuxiliaryType: &aux, FabricIndex: 1,
		},
		acldef.AccessControlExtensionStruct{Data: []byte{0x15, 0x18}, FabricIndex: 1}
}

// passThroughSamples are values no case of the writer takes, which go to
// cluster/wire: the former cases the writer handed over (#26) — the
// scalars, the AccessControl and GroupKeyMap lists, the Accuracy list, the
// list of octet strings, the empty []any, the Binding list, the lists of
// IDs and endpoint numbers and the DeviceTypeList — and a sample of generated
// values: structs, a spec.List, an event, an enum, a bitmap and lists of
// them.
func passThroughSamples() []any {
	entry, ext := aclSamples()
	return []any{
		true, uint8(1), uint16(1), uint32(1), uint64(1), int8(-1), int16(-1), int32(-1), int64(-1),
		float32(1.5), float64(1.5), "a",
		tlv.BoundedString{Value: "abc", MaxBytes: 2},
		[]byte{1, 2},
		datatype.VendorID(0xF1), datatype.NodeID(1),
		[]acldef.AccessControlEntryStruct{entry, {Privilege: 1, AuthMode: 2, Subjects: spec.Nullable[[]uint64]{Null: true}, Targets: spec.Nullable[[]acldef.AccessControlTargetStruct]{Null: true}, FabricIndex: 2}},
		[]acldef.AccessControlExtensionStruct{ext},
		[]gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 2, FabricIndex: 1}},
		[]epmdef.MeasurementAccuracyStruct{{MeasurementType: 5, Measured: true, MinMeasuredValue: -1, MaxMeasuredValue: 1, AccuracyRanges: []epmdef.MeasurementAccuracyRangeStruct{{RangeMin: -1, RangeMax: 1, FixedMax: new(uint64(1))}}}},
		[][]byte{{1, 2}, {3}},
		[]any{},
		[]string{"a", "b"},
		descdef.Semtag{MfgCode: spec.Nullable[datatype.VendorID]{Null: true}, NamespaceId: 7, Tag: 1},
		[]descdef.Semtag{{MfgCode: spec.Nullable[datatype.VendorID]{Value: 0xF1}, NamespaceId: 7, Tag: 2}},
		spec.List[gkmdef.GroupKeyMapStruct]{{GroupId: 1, GroupKeySetId: 1, FabricIndex: 1}},
		spec.List[bindingdef.TargetStruct]{{Group: ptr[datatype.GroupID](1), FabricIndex: 1}},
		[]bindingdef.TargetStruct{{Node: ptr[datatype.NodeID](1), Endpoint: ptr[datatype.EndpointNumber](1), Cluster: ptr[datatype.ClusterID](6), FabricIndex: 1}, {Group: ptr[datatype.GroupID](1), FabricIndex: 1}},
		opcreddef.FabricDescriptorStruct{RootPublicKey: []byte{4}, VendorId: 0xF1, FabricId: 1, NodeId: 1, Label: "x", FabricIndex: 1},
		gendiagdef.NetworkInterface{Name: "en0", IsOperational: true, OffPremiseServicesReachableIPv4: spec.Nullable[bool]{Null: true}, OffPremiseServicesReachableIPv6: spec.Nullable[bool]{Null: true}, HardwareAddress: make([]byte, 6), Type: gendiagdef.InterfaceTypeWiFi},
		doorlockdef.LockOperationEvent{LockOperationType: 1, OperationSource: 2, UserIndex: spec.Nullable[uint16]{Value: 1}, FabricIndex: spec.Nullable[datatype.FabricIndex]{Null: true}, SourceNode: spec.Nullable[datatype.NodeID]{Value: 1}},
		acldef.AccessControlEntryChangedEvent{ChangeType: acldef.ChangeTypeAdded, FabricIndex: 1},
		onoffdef.StartUpOnOffEnum(2), onoffdef.Feature(1),
		[]onoffdef.StartUpOnOffEnum{0, 2},
		[]uint32{0x28, 0xFFFC},
		[]uint16{1, 2},
		[]descdef.DeviceTypeStruct{{DeviceType: 0x0E, Revision: 1}},
	}
}

// wireVerdict encodes v with the bridge's writer and with cluster/wire's
// AttributeValueWriter and names the outcome.
func wireVerdict(t *testing.T, v any) (verdict string, bridgeOut, wireOut []byte) {
	t.Helper()
	bridgeOut, err := AttributeValueTLV(v)
	if err != nil {
		t.Fatalf("%T: the bridge's writer: %v", v, err)
	}
	wireOut, werr := valueenc.Encode(func(enc *tlv.Encoder, tag tlv.Tag) error {
		return wire.AttributeValueWriter(enc, tag, im.AttributeValue{Value: v})
	})
	switch {
	case werr != nil:
		return "unencodable", bridgeOut, nil
	case !bytes.Equal(bridgeOut, wireOut):
		return "differs", bridgeOut, wireOut
	}
	return "equal", bridgeOut, wireOut
}

// TestValueWriterCaseSamples is review finding #26's guard on the
// writer's hand-written cases, with filled values: one sample per case of
// the bridge's attribute value writer — the case list parsed from
// reply.go, so a case without a sample or a sample without a case fails.
// A case of residualValue must encode its sample otherwise than
// cluster/wire.AttributeValueWriter, or be refused there: a case that
// writes cluster/wire's bytes is redundant and goes, so the list only
// shrinks. Every pass-through sample, which no case takes, encodes with
// the same bytes in both writers. The report chunker's own cases are the
// bridge's and compared with nothing. TestValueWriterCasesOfTheFleet
// (examples/reference-bridge) measures which case the reference daemon's
// attributes take.
func TestValueWriterCaseSamples(t *testing.T) {
	cases := readWriterCases(t)
	samples := map[string]any{}
	for _, v := range writerCaseSamples() {
		samples[canonOf(reflect.TypeOf(idvalue.Plain(v)))] = v
	}
	seen := map[string]bool{}
	var got []string
	for _, c := range cases {
		seen[c.canon] = true
		v, ok := samples[c.canon]
		if !ok {
			t.Errorf("case %s (%s): no sample in writerCaseSamples", c.expr, c.fn)
			continue
		}
		if c.fn != "residualValue" {
			continue
		}
		verdict, b, w := wireVerdict(t, v)
		if verdict == "equal" {
			t.Errorf("case %s: cluster/wire writes the same bytes (% X); the case is redundant, delete it", c.expr, b)
		}
		got = append(got, fmt.Sprintf("%s=%s (bridge % X, wire % X)", c.expr, verdict, b, w))
	}
	for k := range samples {
		if !seen[k] {
			t.Errorf("sample %s: no case of that type in reply.go", k)
		}
	}
	for _, v := range passThroughSamples() {
		if seen[canonOf(reflect.TypeOf(idvalue.Plain(v)))] {
			t.Errorf("pass-through sample %T: a case of reply.go takes it", v)
			continue
		}
		if verdict, b, w := wireVerdict(t, v); verdict != "equal" {
			t.Errorf("pass-through sample %T: cluster/wire %s\n bridge % X\n   wire % X", v, verdict, b, w)
		}
	}
	sort.Strings(got)
	t.Logf("residual cases:\n%s", strings.Join(got, "\n"))
}

// TestGeneratedTypesKeepTheHandEncodersBytes: the values that had an encoder of
// the bridge until their servers served the generated types go out with the bytes
// that encoder wrote, recorded at c978b9ca7.
func TestGeneratedTypesKeepTheHandEncodersBytes(t *testing.T) {
	null := spec.NullOf[bool]()
	for _, tc := range []struct {
		value any
		want  string
	}{
		{gencommdef.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 200}, "1524003c2401c818"},
		{spec.List[groupcastdef.MembershipStruct]{{GroupId: 1, Endpoints: &[]datatype.EndpointNumber{1, 2}, KeySetId: 3, HasAuxiliaryAcl: ptr(true), McastAddrPolicy: 1, FabricIndex: 1}}, "161524000136010401040218240203290324040124fe011818"},
		{spec.List[groupcastdef.MembershipStruct]{{GroupId: 0x1234, Endpoints: ptr([]datatype.EndpointNumber(nil)), KeySetId: 0x102, HasAuxiliaryAcl: ptr(false), FabricIndex: 2}}, "16152500341236011825020201280324040024fe021818"},
		{spec.List[groupcastdef.MembershipStruct]{}, "1618"},
		{spec.List[gendiagdef.NetworkInterface]{{Name: "en0", IsOperational: true, OffPremiseServicesReachableIPv4: null, OffPremiseServicesReachableIPv6: null, HardwareAddress: []byte{1, 2, 3, 4, 5, 6}, IPv4Addresses: [][]byte{{10, 0, 0, 1}}, IPv6Addresses: [][]byte{make([]byte, 16)}, Type: gendiagdef.InterfaceTypeWiFi}}, "16152c0003656e30290134023403300406010203040506360510040a000001183606101000000000000000000000000000000000182407011818"},
		{spec.List[gendiagdef.NetworkInterface]{{Name: "x", OffPremiseServicesReachableIPv4: null, OffPremiseServicesReachableIPv6: null}}, "16152c0001782801340234033004003605183606182407001818"},
		{doorlockdef.LockOperationEvent{LockOperationType: 1, OperationSource: 2, UserIndex: spec.ValueOf[uint16](1), FabricIndex: spec.ValueOf[datatype.FabricIndex](1), SourceNode: spec.ValueOf[datatype.NodeID](1)}, "1524000124010224020124030124040118"},
		{doorlockdef.LockOperationEvent{UserIndex: spec.NullOf[uint16](), FabricIndex: spec.NullOf[datatype.FabricIndex](), SourceNode: spec.NullOf[datatype.NodeID]()}, "1524000024010034023403340418"},
		{groupcastdef.GroupcastTestingEvent{SourceIpAddress: ptr(make([]byte, 16)), GroupId: ptr[datatype.GroupID](1), AccessAllowed: ptr(true), GroupcastTestResult: 1, FabricIndex: 1}, "1530001000000000000000000000000000000000240201290624070124fe0118"},
		{groupcastdef.GroupcastTestingEvent{DestinationIpAddress: ptr(make([]byte, 16)), EndpointId: ptr[datatype.EndpointNumber](300), ClusterId: ptr[datatype.ClusterID](0x65), ElementId: ptr[uint32](70000), FabricIndex: 1}, "153001100000000000000000000000000000000025032c0124046526057011010024070024fe0118"},
	} {
		got, err := AttributeValueTLV(tc.value)
		if err != nil || hex.EncodeToString(got) != tc.want {
			t.Errorf("%T: %x (%v), want %s", tc.value, got, err, tc.want)
		}
	}
}

// TestResidualIntegersAtTheSmallestWidth: the hand-written encoders that
// wrote a fixed width without a recorded controller finding write the
// smallest width that holds the value, as cluster/wire's generated codecs
// do (review finding #26, plan decision WC-E3-K2): Fabrics' VendorID,
// LockOperation's UserIndex and the AdminPasscodeID of the two
// AccessControl change events, each [2] and 1 here; and the cases with a
// recorded controller finding that went to the smallest width after them
// (the lists of IDs and of endpoint numbers, Descriptor DeviceTypeList and
// GeneralCommissioning BasicCommissioningInfo), every integer of each
// below 256 here.
func TestResidualIntegersAtTheSmallestWidth(t *testing.T) {
	entry, ext := aclSamples()
	entry.Targets = spec.Nullable[[]acldef.AccessControlTargetStruct]{Null: true} // its [2] DeviceType 0x100 takes two bytes
	for _, v := range []any{
		[]opcreddef.FabricDescriptorStruct{{RootPublicKey: []byte{4}, VendorId: 1, FabricId: 1, NodeId: 1, Label: "x", FabricIndex: 1}},
		doorlockdef.LockOperationEvent{LockOperationType: 1, OperationSource: 2, UserIndex: spec.ValueOf[uint16](1)},
		mattercore.AccessControlEntryChangedEvent{AdminPasscodeID: ptr[uint16](1), ChangeType: acldef.ChangeTypeAdded, LatestValue: &entry, FabricIndex: 1},
		mattercore.AccessControlExtensionChangedEvent{AdminPasscodeID: ptr[uint16](1), ChangeType: acldef.ChangeTypeAdded, LatestValue: &ext, FabricIndex: 1},
	} {
		b, err := AttributeValueTLV(v)
		if err != nil {
			t.Fatalf("%T: %v", v, err)
		}
		dec := tlv.NewDecoder(b)
		found := false
		for {
			el, err := dec.Next()
			if err != nil {
				break
			}
			if el.Tag.Kind != tlv.TagKindContext || el.Tag.Number != 2 || el.Type < tlv.TypeUnsignedInt1 || el.Type > tlv.TypeUnsignedInt8 {
				continue
			}
			found = true
			if el.Type != tlv.TypeUnsignedInt1 {
				t.Errorf("%T: [2] = %d as %v, want a 1-byte unsigned integer", v, el.Uint, el.Type)
			}
		}
		if !found {
			t.Errorf("%T: no unsigned [2] in % X", v, b)
		}
	}
	for _, v := range []any{
		[]uint32{0x28, 0x1D},
		[]uint16{1, 2},
		[]descdef.DeviceTypeStruct{{DeviceType: 0x0E, Revision: 1}},
		gencommdef.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 200},
	} {
		b, err := AttributeValueTLV(v)
		if err != nil {
			t.Fatalf("%T: %v", v, err)
		}
		dec := tlv.NewDecoder(b)
		n := 0
		for {
			el, err := dec.Next()
			if err != nil {
				break
			}
			if el.Type < tlv.TypeUnsignedInt1 || el.Type > tlv.TypeUnsignedInt8 {
				continue
			}
			n++
			if el.Type != tlv.TypeUnsignedInt1 {
				t.Errorf("%T: %d as %v, want a 1-byte unsigned integer", v, el.Uint, el.Type)
			}
		}
		if n != 2 {
			t.Errorf("%T: %d unsigned integers in % X, want 2", v, n, b)
		}
	}
}
