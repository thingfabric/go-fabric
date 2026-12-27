// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/fabrictest"
)

// TestInterfacesUnknownNameFailsNew: a name the host does not have fails New
// and is in the error, and the DNS-SD browser is not opened.
func TestInterfacesUnknownNameFailsNew(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{"gofabric-none0": `no interface "gofabric-none0"`, "": "Interfaces[0] is empty"} {
		site := fabrictest.NewSite(t, fabrictest.Options{})
		cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
		cfg.Interfaces = []string{name}
		cfg.Names = nil
		c, err := controller.New(context.Background(), cfg)
		if !errors.Is(err, controller.ErrConfiguration) || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", name, err, want)
		}
		if c != nil {
			t.Errorf("%q: a controller beside the error", name)
		}
	}
}

// TestInterfacesPairAddress: a pairing at a link-local address of an
// interface the controller is not held to is refused before anything is sent.
func TestInterfacesPairAddress(t *testing.T) {
	t.Parallel()
	first, err := net.InterfaceByIndex(1)
	if err != nil {
		t.Fatal(err)
	}
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.Interfaces = []string{first.Name} })
	_, err = c.Pair(context.Background(), controller.ByCode("34970112332"), controller.PairOptions{Address: &net.UDPAddr{IP: net.ParseIP("fe80::1"), Zone: "gofabric-none0", Port: 5540}})
	if !errors.Is(err, controller.ErrConfiguration) || !strings.Contains(err.Error(), "gofabric-none0") || !strings.Contains(err.Error(), first.Name) {
		t.Fatalf("Pair: %v, want the address and the interface named", err)
	}
}
