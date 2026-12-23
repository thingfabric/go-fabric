// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// TestCheckComparedWithoutAClone: a row's file is looked up in the clone of
// its source, and a source that has no clone is not judged.
func TestCheckComparedWithoutAClone(t *testing.T) {
	t.Parallel()
	tree, err := fileheader.ReadTracked("../..", []string{"mdns/socket.go"})
	if err != nil {
		t.Fatal(err)
	}
	about := func(heads [fileheader.SourceCount]map[string]string) bool {
		return slices.Contains(checkCompared(tree, heads), "compared.tsv: mdns/socket.go: grandcat/zeroconf has no connection.go at its commit")
	}
	var heads [fileheader.SourceCount]map[string]string
	if about(heads) {
		t.Error("without a clone the row is a finding")
	}
	heads[fileheader.Zeroconf] = map[string]string{}
	if !about(heads) {
		t.Error("a clone without the file is no finding")
	}
}
