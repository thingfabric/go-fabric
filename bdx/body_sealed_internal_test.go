// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bdx

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// sealedBodies is the set of types that implement [Body], read from this
// package's source: the receivers of every bdxBody method.
func sealedBodies(t *testing.T) map[string]bool {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	out := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Name.Name != "bdxBody" {
				continue
			}
			if id, ok := fn.Recv.List[0].Type.(*ast.Ident); ok {
				out[id.Name] = true
			} else {
				t.Fatalf("%s: bdxBody on a receiver that is not a plain type name", fset.Position(fn.Pos()))
			}
		}
	}
	return out
}

// messageConstants is the set of MessageType constants this package
// declares, read from its source.
func messageConstants(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, f := range parseDir(t, func(name string) bool { return !strings.HasSuffix(name, "_test.go") }) {
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, sp := range g.Specs {
				vs := sp.(*ast.ValueSpec)
				if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "MessageType" {
					continue
				}
				for _, n := range vs.Names {
					out[n.Name] = true
				}
			}
		}
	}
	return out
}

// sampleKeys is the set of keys of the map[MessageType][]byte literal in
// this file, read from its source.
func sampleKeys(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, f := range parseDir(t, func(name string) bool { return name == "body_sealed_internal_test.go" }) {
		ast.Inspect(f, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			mt, ok := cl.Type.(*ast.MapType)
			if !ok {
				return true
			}
			if id, ok := mt.Key.(*ast.Ident); !ok || id.Name != "MessageType" {
				return true
			}
			for _, e := range cl.Elts {
				if id, ok := e.(*ast.KeyValueExpr).Key.(*ast.Ident); ok {
					out[id.Name] = true
				} else {
					t.Fatalf("sample key %T is not a constant's name", e.(*ast.KeyValueExpr).Key)
				}
			}
			return false
		})
	}
	return out
}

// parseDir parses the Go files of this directory that keep accepts.
func parseDir(t *testing.T, keep func(name string) bool) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []*ast.File
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || !keep(name) {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	return out
}

// TestSamplesNameEveryMessageConstant: the sample table below is keyed by
// exactly the MessageType constants the package declares, so a new
// constant fails here by name even before String learns it (review #35).
func TestSamplesNameEveryMessageConstant(t *testing.T) {
	t.Parallel()
	consts, keys := messageConstants(t), sampleKeys(t)
	if len(consts) == 0 {
		t.Fatal("no MessageType constants found")
	}
	if !maps.Equal(consts, keys) {
		t.Fatalf("MessageType constants %v, sample keys %v", slices.Sorted(maps.Keys(consts)), slices.Sorted(maps.Keys(keys)))
	}
}

// TestBodyIsSealedAndDecodeIsComplete: every known message type decodes to
// a [Body], and the bodies Decode produces are exactly the types that
// implement it — a type switch over the six is complete, and a seventh
// body or message type fails here until Decode and this table follow
// (review #35).
func TestBodyIsSealedAndDecodeIsComplete(t *testing.T) {
	t.Parallel()
	initPayload, err := Init{TransferControl: TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: []byte("f")}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	sendAccept, err := SendAccept{TransferControl: TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	receiveAccept, err := ReceiveAccept{TransferControl: TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	samples := map[MessageType][]byte{
		MessageSendInit:           initPayload,
		MessageReceiveInit:        initPayload,
		MessageSendAccept:         sendAccept,
		MessageReceiveAccept:      receiveAccept,
		MessageBlockQuery:         CounterOnly{BlockCounter: 1}.Encode(),
		MessageBlock:              Block{BlockCounter: 1, Data: []byte{1}}.Encode(),
		MessageBlockEOF:           Block{BlockCounter: 1}.Encode(),
		MessageBlockAck:           CounterOnly{BlockCounter: 1}.Encode(),
		MessageBlockAckEOF:        CounterOnly{BlockCounter: 1}.Encode(),
		MessageBlockQueryWithSkip: BlockQueryWithSkip{BlockCounter: 1, BytesToSkip: 2}.Encode(),
	}
	produced := map[string]bool{}
	for i := range 256 {
		mt := MessageType(i)
		payload, ok := samples[mt]
		if strings.HasPrefix(mt.String(), "unknown(") {
			if ok {
				t.Fatalf("sample for %s, which String does not name", mt)
			}
			if b, err := Decode(mt, nil); err == nil || b != nil {
				t.Fatalf("Decode(%s) = %v, %v; want nil and an error", mt, b, err)
			}
			continue
		}
		if !ok {
			t.Fatalf("message type %s has no sample here", mt)
		}
		b, err := Decode(mt, payload)
		if err != nil {
			t.Fatalf("Decode(%s): %v", mt, err)
		}
		produced[reflect.TypeOf(b).Name()] = true
		// A payload that does not decode is no body.
		if b, err := Decode(mt, payload[:1]); err == nil || b != nil {
			t.Fatalf("Decode(%s, truncated) = %v, %v; want nil and an error", mt, b, err)
		}
	}
	sealed := sealedBodies(t)
	if !maps.Equal(produced, sealed) {
		t.Fatalf("Decode produces %v, the types that implement Body are %v", slices.Sorted(maps.Keys(produced)), slices.Sorted(maps.Keys(sealed)))
	}
}
