// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"reflect"
	"slices"
	"testing"
)

// TestEveryDeclareSaysWhatOnlyTheKitServerTakes holds, for every field of
// every generated Declare, whether a declaration with that field alone
// counts as one with a host port or a setting of the kit's server — what is
// refused beside a HostServer. The fields every Declare may have do not
// count, nor do the hooks; every other one does.
func TestEveryDeclareSaysWhatOnlyTheKitServerTakes(t *testing.T) {
	t.Parallel()
	common := []string{"Initial", "Features", "NoFeatures", "Commands", "Events", "Transitions", "HostServer"}
	ports, settings := 0, 0
	for id, declare := range hostServers {
		typ := reflect.TypeOf(declare(nil))
		if kitOnly(declare(nil)) {
			t.Errorf("0x%04X: an empty %s states something of the kit's server", id, typ)
		}
		for _, f := range reflect.VisibleFields(typ) {
			v := reflect.New(typ).Elem()
			switch f.Type.Kind() {
			case reflect.Interface:
				if f.Name == "HostServer" {
					v.FieldByIndex(f.Index).Set(reflect.ValueOf(describedServer{id: id}))
					break
				}
				// Any type with the interface's methods will do: a struct that
				// embeds it.
				holder := reflect.StructOf([]reflect.StructField{{Name: f.Type.Name(), Type: f.Type, Anonymous: true}})
				v.FieldByIndex(f.Index).Set(reflect.New(holder).Elem())
				ports++
			case reflect.Func:
				v.FieldByIndex(f.Index).Set(reflect.MakeFunc(f.Type, func([]reflect.Value) []reflect.Value { return nil }))
			case reflect.Bool:
				v.FieldByIndex(f.Index).SetBool(true)
			case reflect.Int, reflect.Int64:
				v.FieldByIndex(f.Index).SetInt(1)
				settings++
			case reflect.Uint32:
				v.FieldByIndex(f.Index).SetUint(1)
			case reflect.Slice:
				v.FieldByIndex(f.Index).Set(reflect.MakeSlice(f.Type, 1, 1))
			case reflect.Struct:
			default:
				t.Fatalf("%s.%s is a %s: say here how it is set", typ, f.Name, f.Type)
			}
			d, ok := v.Interface().(Declaration)
			if !ok {
				t.Fatalf("%s is no Declaration", typ)
			}
			want := f.Type.Kind() != reflect.Func && !slices.Contains(common, f.Name)
			if got := kitOnly(d); got != want {
				t.Errorf("%s.%s: %t, want %t", typ, f.Name, got, want)
			}
		}
	}
	if ports < 30 || settings < 3 {
		t.Errorf("%d ports and %d settings were set, want those of every cluster", ports, settings)
	}
}

// kitOnly is what the device layer reads of d.
func kitOnly(d Declaration) bool { return hasPorts(d.ClusterDeclaration().Ports) }
