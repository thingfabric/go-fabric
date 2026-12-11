// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package bridge

import (
	"bytes"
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
	matterlock "thingfabric.dev/go-fabric/cluster/lock"
	mattermeasure "thingfabric.dev/go-fabric/cluster/measurement"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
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
	aux := acldef.AccessControlAuxiliaryTypeGroupcast
	entry := acldef.AccessControlEntryStruct{
		Privilege: acldef.AccessControlEntryPrivilegeAdminister, AuthMode: acldef.AccessControlEntryAuthModeEnum(2),
		Subjects: spec.Nullable[[]uint64]{Value: []uint64{0x11, 0x1122334455}},
		Targets: spec.Nullable[[]acldef.AccessControlTargetStruct]{Value: []acldef.AccessControlTargetStruct{
			{Cluster: spec.Nullable[datatype.ClusterID]{Value: 6}, Endpoint: spec.Nullable[datatype.EndpointNumber]{Null: true}, DeviceType: spec.Nullable[datatype.DeviceTypeID]{Value: 0x100}},
		}},
		AuxiliaryType: &aux, FabricIndex: 1,
	}
	ext := acldef.AccessControlExtensionStruct{Data: []byte{0x15, 0x18}, FabricIndex: 1}
	return []any{
		reportchunk.List{{0x04, 0x05}},
		reportchunk.Member{0x04, 0x05},
		reportchunk.Encoded{0x04, 0x05},
		true, uint8(1), uint16(1), uint32(1), uint64(1), int8(-1), int16(-1), int32(-1), int64(-1),
		float32(1.5), float64(1.5), "a",
		tlv.BoundedString{Value: "abc", MaxBytes: 2},
		[]byte{1, 2},
		mattercore.BasicCommissioningInfoStruct{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 200},
		[]acldef.AccessControlEntryStruct{entry, {Privilege: 1, AuthMode: 2, Subjects: spec.Nullable[[]uint64]{Null: true}, Targets: spec.Nullable[[]acldef.AccessControlTargetStruct]{Null: true}, FabricIndex: 2}},
		[]mattercore.GroupcastMembershipStruct{{GroupID: 1, Endpoints: []datatype.EndpointNumber{1, 2}, KeySetID: ptr[uint16](3), HasAuxiliaryACL: true, McastAddrPolicy: 1, FabricIndex: 1}},
		[]mattercore.NetworkInterfaceStruct{{Name: "en0", IsOperational: true, HardwareAddress: []byte{1, 2, 3, 4, 5, 6}, IPv4Addresses: [][]byte{{10, 0, 0, 1}}, IPv6Addresses: [][]byte{make([]byte, 16)}, InterfaceType: gendiagdef.InterfaceTypeWiFi}},
		[]mattercore.FabricDescriptorStruct{{RootPublicKey: []byte{4, 1}, VendorID: 0xF1, FabricID: 1, NodeID: 2, Label: "x", FabricIndex: 1}},
		[]mattercore.NOCStruct{{NOC: []byte{1}, ICAC: []byte{2}, FabricIndex: 1}},
		[][]byte{{1, 2}, {3}},
		[]acldef.AccessControlExtensionStruct{ext},
		[]any{},
		[]uint32{0x28, 0xFFFC},
		[]uint16{1, 2},
		[]mattercore.NetworkInfoStruct{{NetworkID: []byte("eth0"), Connected: true}},
		[]gkmdef.GroupKeyMapStruct{{GroupId: 1, GroupKeySetId: 2, FabricIndex: 1}},
		[]mattercore.GroupInfoMapStruct{{GroupID: 1, Endpoints: []datatype.EndpointNumber{1}, GroupName: "g", FabricIndex: 1}},
		[]bindingdef.TargetStruct{{Node: ptr[datatype.NodeID](1), Endpoint: ptr[datatype.EndpointNumber](1), Cluster: ptr[datatype.ClusterID](6), FabricIndex: 1}, {Group: ptr[datatype.GroupID](1), FabricIndex: 1}},
		[]descdef.DeviceTypeStruct{{DeviceType: 0x0E, Revision: 1}},
		[]mattermeasure.AccuracyStruct{{MeasurementType: 5, Measured: true, MinMeasuredValue: -1, MaxMeasuredValue: 1, AccuracyRanges: []mattermeasure.AccuracyRangeStruct{{RangeMin: -1, RangeMax: 1, FixedMax: 1}}}},
		matterlock.LockOperationEvent{LockOperationType: 1, OperationSource: 2, UserIndex: ptr[uint16](1), FabricIndex: ptr[datatype.FabricIndex](1), SourceNode: ptr[datatype.NodeID](1)},
		mattercore.AccessControlEntryChangedEvent{AdminNodeID: ptr[datatype.NodeID](1), AdminPasscodeID: ptr[uint16](1), ChangeType: acldef.ChangeTypeAdded, LatestValue: &entry, FabricIndex: 1},
		mattercore.AuxiliaryAccessUpdatedEvent{AdminNodeID: ptr[datatype.NodeID](1), FabricIndex: 1},
		mattercore.GroupcastTestingEvent{SourceIPAddress: make([]byte, 16), GroupID: ptr[datatype.GroupID](1), AccessAllowed: ptr(true), GroupcastTestResult: 1, FabricIndex: 1},
		mattercore.AccessControlExtensionChangedEvent{AdminNodeID: ptr[datatype.NodeID](1), AdminPasscodeID: ptr[uint16](1), ChangeType: acldef.ChangeTypeAdded, LatestValue: &ext, FabricIndex: 1},
	}
}

// writerCaseVerdicts is what cluster/wire's AttributeValueWriter does
// with each case's filled sample, against the bridge's writer: "equal"
// bytes, "differs", or "unencodable" (wire refuses it). It is the
// measured state, by the case's spelling in reply.go.
var writerCaseVerdicts = map[string]string{
	"rawListValue": "unencodable", "rawListMember": "differs", "rawEncodedValue": "differs",
	"bool": "equal", "uint8": "equal", "uint16": "equal", "uint32": "equal", "uint64": "equal",
	"int8": "equal", "int16": "equal", "int32": "equal", "int64": "equal",
	"float32": "equal", "float64": "equal", "string": "equal", "tlv.BoundedString": "equal", "[]byte": "equal",
	"mattercore.BasicCommissioningInfoStruct":       "unencodable",
	"[]acldef.AccessControlEntryStruct":             "equal",
	"[]mattercore.GroupcastMembershipStruct":        "unencodable",
	"[]mattercore.NetworkInterfaceStruct":           "unencodable",
	"[]mattercore.FabricDescriptorStruct":           "unencodable",
	"[]mattercore.NOCStruct":                        "unencodable",
	"[][]byte":                                      "unencodable",
	"[]acldef.AccessControlExtensionStruct":         "equal",
	"[]any":                                         "unencodable",
	"[]uint32":                                      "differs",
	"[]uint16":                                      "differs",
	"[]mattercore.NetworkInfoStruct":                "unencodable",
	"[]gkmdef.GroupKeyMapStruct":                    "equal",
	"[]mattercore.GroupInfoMapStruct":               "unencodable",
	"[]bindingdef.TargetStruct":                     "differs",
	"[]descdef.DeviceTypeStruct":                    "differs",
	"[]mattermeasure.AccuracyStruct":                "equal",
	"matterlock.LockOperationEvent":                 "unencodable",
	"mattercore.AccessControlEntryChangedEvent":     "unencodable",
	"mattercore.AuxiliaryAccessUpdatedEvent":        "unencodable",
	"mattercore.GroupcastTestingEvent":              "unencodable",
	"mattercore.AccessControlExtensionChangedEvent": "unencodable",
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

// TestValueWriterCaseSamples is review finding #26's byte comparison with
// filled values: one sample per case of the bridge's attribute value
// writer — the case list parsed from reply.go, so a case without a sample
// or a sample without a case fails — encoded by the bridge's writer and
// by cluster/wire.AttributeValueWriter, against the verdict recorded for
// the case. TestValueWriterCasesOfTheFleet (examples/reference-bridge)
// measures which case the reference daemon's attributes take; an empty
// list there shows no byte difference, a filled sample here does.
func TestValueWriterCaseSamples(t *testing.T) {
	cases := readWriterCases(t)
	samples := map[string]any{}
	for _, v := range writerCaseSamples() {
		samples[canonOf(reflect.TypeOf(idvalue.Plain(v)))] = v
	}
	seen, spelled := map[string]bool{}, map[string]bool{}
	var got []string
	for _, c := range cases {
		seen[c.canon], spelled[c.expr] = true, true
		v, ok := samples[c.canon]
		if !ok {
			t.Errorf("case %s (%s): no sample in writerCaseSamples", c.expr, c.fn)
			continue
		}
		verdict, b, w := wireVerdict(t, v)
		want, recorded := writerCaseVerdicts[c.expr]
		if !recorded {
			t.Errorf("case %s: no verdict in writerCaseVerdicts (measured %q)", c.expr, verdict)
		} else if verdict != want {
			t.Errorf("case %s: cluster/wire %s, recorded %s\n bridge % X\n   wire % X", c.expr, verdict, want, b, w)
		}
		got = append(got, fmt.Sprintf("%s=%s", c.expr, verdict))
	}
	for k := range samples {
		if !seen[k] {
			t.Errorf("sample %s: no case of that type in reply.go", k)
		}
	}
	for expr := range writerCaseVerdicts {
		if !spelled[expr] {
			t.Errorf("writerCaseVerdicts names %s, which is no case of reply.go", expr)
		}
	}
	sort.Strings(got)
	t.Logf("verdicts:\n%s", strings.Join(got, "\n"))
}
