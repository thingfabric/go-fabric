// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"sort"
	"strings"
	"testing"
)

// portTypeExceptions are parameters the guard would hold but lets pass,
// each with its reason; a key is "<Cluster>.<Method>.<param>". None at
// present.
var portTypeExceptions = map[string]string{}

// portTypeOutOfReach are the table methods that carry an enum or bitmap
// value as a bare integer on purpose (plan decision G1-5), outside the
// guard's reach because no command or attribute of the cluster is named
// as them. Key "<Cluster>.<Interface>.<Method>"; the test fails when one
// is gone, so the list stays true.
var portTypeOutOfReach = map[string]string{
	"DishwasherAlarm.Host.ResetLatchedAlarms":    "alarmbase.Server implements one Host for three AlarmBase derivations, each with its own AlarmBitmap",
	"RefrigeratorAlarm.Host.ResetLatchedAlarms":  "as DishwasherAlarm",
	"TemperatureAlarm.Host.ResetLatchedAlarms":   "as DishwasherAlarm",
	"MicrowaveOvenControl.Oven.OperationalState": "OperationalState is another cluster's attribute; microwaveovencontrol declares no OperationalStateEnum",
}

// portMethod is one method of a hand-written port or host table.
type portMethod struct {
	cluster, iface, name string
	params               []portParam // after the context
}

type portParam struct{ name, typ string }

// tableMethods parses every port and host table's method lines into
// portMethods: each table is wrapped into an interface declaration and
// read with go/parser, so the guard reads the same text the generator
// writes.
func tableMethods(t *testing.T) []portMethod {
	t.Helper()
	var out []portMethod
	parse := func(cluster, iface string, lines []string) {
		src := "package p\ntype I interface {\n" + strings.Join(lines, "\n") + "\n}\n"
		f, err := parser.ParseFile(token.NewFileSet(), "", src, 0)
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", cluster, iface, err, src)
		}
		it := f.Decls[0].(*ast.GenDecl).Specs[0].(*ast.TypeSpec).Type.(*ast.InterfaceType) //nolint:forcetypeassert // the source above
		for _, m := range it.Methods.List {
			ft, ok := m.Type.(*ast.FuncType)
			if !ok || len(m.Names) == 0 {
				continue // an embedded interface
			}
			pm := portMethod{cluster: cluster, iface: iface, name: m.Names[0].Name}
			for _, p := range ft.Params.List {
				typ := types(p.Type)
				if typ == "context.Context" {
					continue
				}
				if len(p.Names) == 0 {
					pm.params = append(pm.params, portParam{typ: typ})
				}
				for _, n := range p.Names {
					pm.params = append(pm.params, portParam{name: n.Name, typ: typ})
				}
			}
			out = append(out, pm)
		}
	}
	names := make([]string, 0, len(ports))
	for n := range ports {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, c := range names {
		for _, p := range ports[c].ports {
			parse(c, p.name, p.methods)
		}
	}
	names = names[:0]
	for n := range hosts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, c := range names {
		parse(c, "Host", hosts[c].methods)
	}
	return out
}

// types renders a parameter type as source text.
func types(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return types(x.X) + "." + x.Sel.Name
	case *ast.StarExpr:
		return "*" + types(x.X)
	case *ast.ArrayType:
		return "[]" + types(x.Elt)
	default:
		return "?"
	}
}

// elemType is a parameter type without its pointer and slice marks.
func elemType(typ string) string {
	return strings.TrimLeft(typ, "*[]")
}

// isBareInt reports whether typ is a plain Go integer.
func isBareInt(typ string) bool {
	switch elemType(typ) {
	case "uint8", "uint16", "uint32", "uint64", "int8", "int16", "int32", "int64", "int", "uint":
		return true
	default:
		return false
	}
}

// fieldGoType is the Go name the generated package gives the datatype of
// an enum or bitmap value: its own declaration, or the declaration of a
// definition-only cluster or of the global datatype it names ("status"
// is Status). "" for any other value.
func fieldGoType(v *value) string {
	if v.Metatype != "enum" && v.Metatype != "bitmap" {
		return ""
	}
	if v.Type == "" || strings.HasPrefix(v.Type, "enum") || strings.HasPrefix(v.Type, "map") {
		return "" // an enum8 / map16 without a datatype: an integer
	}
	_, local, ok := strings.Cut(v.Type, ".")
	if !ok {
		local = v.Type
	}
	return exportName(local)
}

// payloadType reports whether a parameter carries a whole payload or a
// struct (SendKeyRequest, OfferArgs, WebRTCSessionStruct): such a method
// does not spell its fields one per parameter, so no field pairs with a
// parameter by position.
func payloadType(typ string) bool {
	t := elemType(typ)
	for _, suffix := range []string{"Request", "Struct", "Args", "Options", "Patch"} {
		if strings.HasSuffix(t, suffix) {
			return true
		}
	}
	return false
}

// portTypeViolations holds the methods against the snapshot: a method
// named as a command of its cluster, or as Set plus an attribute, takes
// each enum or bitmap field as the generated type of that field. It
// returns the violations and how many parameters it held.
func portTypeViolations(snap *snapshot, methods []portMethod) (violations []string, checked int) {
	for _, m := range methods {
		c := snap.cluster(m.cluster)
		if c == nil {
			continue
		}
		var fields []*value
		for _, cmd := range c.Commands {
			if cmd.Name == m.name && cmd.Effective.Direction == "request" {
				fields = cmd.Effective.Fields
			}
		}
		if fields == nil && strings.HasPrefix(m.name, "Set") && len(m.params) == 1 {
			for _, a := range c.Attributes {
				if exportName(a.Name) == strings.TrimPrefix(m.name, "Set") {
					v := a.Effective.value
					v.Name = m.params[0].name
					fields = []*value{&v}
				}
			}
		}
		if fields == nil {
			continue
		}
		positional := len(fields) == len(m.params)
		for _, p := range m.params {
			if payloadType(p.typ) {
				positional = false
			}
		}
		for i, p := range m.params {
			var f *value
			if positional {
				f = fields[i]
			} else {
				for _, cand := range fields {
					if p.name != "" && strings.EqualFold(cand.Name, p.name) {
						f = cand
					}
				}
			}
			if f == nil {
				continue
			}
			want := fieldGoType(f)
			if want == "" {
				continue
			}
			checked++
			key := m.cluster + "." + m.name + "." + p.name
			if _, ok := portTypeExceptions[key]; ok {
				continue
			}
			got := elemType(p.typ)
			if isBareInt(p.typ) || (got != want && !strings.HasSuffix(got, "."+want)) {
				violations = append(violations, m.cluster+" "+m.iface+"."+m.name+"("+p.name+" "+p.typ+"): field "+f.Name+" is "+f.Metatype+" "+f.Type+", want the generated "+want)
			}
		}
	}
	return violations, checked
}

// TestPortParametersTakeTheFieldTypes (#41, plan decision G1-11): a port
// or host method named as a command of its cluster, or as Set plus an
// attribute, takes each enum or bitmap field as the generated type of that
// field — never a bare integer, never another named type. A command's
// fields pair with the parameters by position when the counts agree and
// no parameter is a whole payload, else by name; an attribute's value is
// the setter's one parameter. The type comes from the snapshot's field.
func TestPortParametersTakeTheFieldTypes(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	methods := tableMethods(t)
	violations, checked := portTypeViolations(snap, methods)
	for key, why := range portTypeOutOfReach {
		found := false
		for _, m := range methods {
			found = found || m.cluster+"."+m.iface+"."+m.name == key
		}
		if !found {
			t.Errorf("out-of-reach method %s (%s) is gone from the tables: drop it from the list", key, why)
		}
	}
	for _, v := range violations {
		t.Error(v)
	}
	if checked < 10 {
		t.Fatalf("the guard held %d parameters, want the tables' enum and bitmap parameters", checked)
	}
	// The guard refuses what #41 fixed: the bare reason and mode.
	bad := []portMethod{
		{cluster: "WebRtcTransportProvider", iface: "ProviderPort", name: "EndSession", params: []portParam{{"sessionID", "uint16"}, {"reason", "uint8"}}},
		{cluster: "Thermostat", iface: "Sink", name: "SetSystemMode", params: []portParam{{"mode", "uint8"}}},
		{cluster: "DishwasherAlarm", iface: "Delegate", name: "ModifyEnabledAlarms", params: []portParam{{"mask", "SomeOtherBitmap"}}},
	}
	if got, _ := portTypeViolations(snap, bad); len(got) != len(bad) {
		t.Errorf("the guard refused %d of the %d bare parameters: %v", len(got), len(bad), got)
	}
}
