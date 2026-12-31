// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// heardAttrs collects the attributes a server's change listener hears.
type heardAttrs struct {
	mu    sync.Mutex
	attrs []datatype.AttributeID
}

func (h *heardAttrs) listen(_ context.Context, c contract.Change) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.attrs = append(h.attrs, c.Attributes...)
}

// take answers what was heard since the last take.
func (h *heardAttrs) take() []datatype.AttributeID {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.attrs
	h.attrs = nil
	return out
}

func threadChangeListener(t *testing.T, srv any) *heardAttrs {
	t.Helper()
	notifier, ok := srv.(contract.AttributeChangeNotifier)
	if !ok {
		t.Fatalf("%T implements no contract.AttributeChangeNotifier: its changes outside a command reach no subscriber", srv)
	}
	h := &heardAttrs{}
	t.Cleanup(notifier.OnAttributeChange(h.listen))
	return h
}

func hasAll(got []datatype.AttributeID, want ...datatype.AttributeID) bool {
	for _, w := range want {
		if !slices.Contains(got, w) {
			return false
		}
	}
	return true
}

// The Thread server reports what it changes outside a command of its own:
// the fail-safe's expiry reverts Networks, InterfaceEnabled and — with an
// empty backup — the three Last… attributes; Refresh and the re-attach
// after an abandoned ConnectNetwork move Networks' Connected.
func TestThreadNetworkCommissioningReportsChangesOutsideACommand(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModePASE})
	t.Run("fail-safe expiry", func(t *testing.T) {
		t.Parallel()
		br := &simBorderRouter{}
		armed, crumbs := true, []uint64{}
		n := newThreadNC(t, br, &armed, &crumbs)
		heard := threadChangeListener(t, n)
		if _, err := n.MatterInvoke(ctx, netcommdef.CmdAddOrUpdateThreadNetwork, netcommdef.AddOrUpdateThreadNetworkRequest{OperationalDataset: threadDataset}); err != nil {
			t.Fatal(err)
		}
		if _, err := n.MatterInvoke(ctx, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: threadExtPANID}); err != nil {
			t.Fatal(err)
		}
		heard.take() // the commands' own changes the bridge reports
		n.OnFailSafeExpired(ctx, 0)
		if got := heard.take(); !hasAll(got, netcommAttrNetworks, netcommAttrInterfaceEnabled,
			netcommAttrLastNetworkingStatus, netcommAttrLastNetworkID, netcommAttrLastConnectErrorValue) {
			t.Errorf("the expiry's revert to an empty backup reported %v, want Networks, InterfaceEnabled and the three Last… attributes", got)
		}
	})

	t.Run("refresh", func(t *testing.T) {
		t.Parallel()
		br := &simBorderRouter{active: threadDataset, attached: true, enabled: true}
		armed, crumbs := false, []uint64{}
		n := newThreadNC(t, br, &armed, &crumbs)
		heard := threadChangeListener(t, n)
		n.Refresh(ctx)
		if got := heard.take(); len(got) != 0 {
			t.Errorf("a Refresh that found nothing moved reported %v", got)
		}
		br.mu.Lock()
		br.attached = false
		br.mu.Unlock()
		n.Refresh(ctx)
		if got := heard.take(); !hasAll(got, netcommAttrNetworks) {
			t.Errorf("a Refresh over a border router that detached reported %v, want Networks", got)
		}
	})

	t.Run("re-attach after an abandoned connect", func(t *testing.T) {
		t.Parallel()
		br := &simBorderRouter{active: threadDataset, attached: true, enabled: true}
		armed, crumbs := false, []uint64{}
		n := newThreadNC(t, br, &armed, &crumbs)
		heard := threadChangeListener(t, n)
		// The state the expiry left: the reverted network staged, read as
		// not attached while the abandoned attach still ran.
		n.mu.Lock()
		n.connected, n.enabled = false, false
		n.expiries = 1
		n.mu.Unlock()
		n.reattachReverted(ctx, 0)
		if got := heard.take(); !hasAll(got, netcommAttrNetworks, netcommAttrInterfaceEnabled) {
			t.Errorf("the re-attach reported %v, want Networks and InterfaceEnabled", got)
		}
	})
}

// TestFailSafeParticipantsReportTheirChanges is a standing guard: every
// server of this package that changes state at the fail-safe's expiry (an
// OnFailSafeExpired method) does so outside a command, so it has an
// OnAttributeChange through which the bridge hears it. Read from the
// package source, so a new participant is checked without a list to
// extend.
func TestFailSafeParticipantsReportTheirChanges(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	methods := map[string]map[string]bool{} // receiver type → method names
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			typ := fn.Recv.List[0].Type
			if star, ok := typ.(*ast.StarExpr); ok {
				typ = star.X
			}
			id, ok := typ.(*ast.Ident)
			if !ok {
				continue
			}
			if methods[id.Name] == nil {
				methods[id.Name] = map[string]bool{}
			}
			methods[id.Name][fn.Name.Name] = true
		}
	}
	participants := 0
	for typ, ms := range methods {
		if !ms["OnFailSafeExpired"] {
			continue
		}
		participants++
		if !ms["OnAttributeChange"] {
			t.Errorf("%s changes state at the fail-safe's expiry but has no OnAttributeChange: a subscriber is not told", typ)
		}
	}
	if participants == 0 {
		t.Fatal("no OnFailSafeExpired found: the guard reads nothing")
	}
}

// TestThreadExpiryRevertsThoughAListenerBlocks: the border router is back on the
// dataset of before when a listener of the expiry's change runs, however long
// that takes.
func TestThreadExpiryRevertsThoughAListenerBlocks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE})
		br := &simBorderRouter{}
		armed, crumbs := true, []uint64{}
		n := newThreadNC(t, br, &armed, &crumbs)
		if _, err := n.MatterInvoke(ctx, netcommdef.CmdAddOrUpdateThreadNetwork, netcommdef.AddOrUpdateThreadNetworkRequest{OperationalDataset: threadDataset}); err != nil {
			t.Fatal(err)
		}
		if _, err := n.MatterInvoke(ctx, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: threadExtPANID}); err != nil {
			t.Fatal(err)
		}
		active := func() []byte {
			br.mu.Lock()
			defer br.mu.Unlock()
			return slices.Clone(br.active)
		}
		if !slices.Equal(active(), threadDataset) {
			t.Fatal("the border router did not take the dataset of the commissioning")
		}
		release := make(chan struct{})
		n.OnAttributeChange(func(context.Context, contract.Change) { <-release })
		go n.OnFailSafeExpired(ctx, 0)
		synctest.Wait()
		if len(active()) != 0 {
			t.Error("the border router keeps the dataset of the failed commissioning while a listener runs")
		}
		close(release)
		synctest.Wait()
	})
}

// TestThreadConnectCountsTheInterface: a ConnectNetwork that moves nothing but
// InterfaceEnabled advances the DataVersion, or a read filtered by the old
// version kept the old value.
func TestThreadConnectCountsTheInterface(t *testing.T) {
	t.Parallel()
	ctx := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModePASE})
	br := &simBorderRouter{active: threadDataset, attached: true, enabled: true}
	armed, crumbs := true, []uint64{}
	n := newThreadNC(t, br, &armed, &crumbs)
	connect := func() {
		t.Helper()
		if _, err := n.MatterInvoke(ctx, netcommdef.CmdConnectNetwork, netcommdef.ConnectNetworkRequest{NetworkId: threadExtPANID}); err != nil {
			t.Fatal(err)
		}
	}
	interfaceEnabled := func() any {
		v, _ := n.MatterRead(ctx, netcommAttrInterfaceEnabled)
		return v
	}
	connect()
	version := n.MatterDataVersion()
	connect()
	if got := n.MatterDataVersion(); got != version {
		t.Errorf("a connect that moved nothing advanced the DataVersion by %d", got-version)
	}
	br.mu.Lock()
	br.enabled = false
	br.mu.Unlock()
	n.Refresh(ctx)
	if v := interfaceEnabled(); v != false {
		t.Fatalf("InterfaceEnabled %v after the interface went down", v)
	}
	version = n.MatterDataVersion()
	connect()
	if v, got := interfaceEnabled(), n.MatterDataVersion(); v != true || got != version+1 {
		t.Errorf("InterfaceEnabled %v and the DataVersion moved by %d, want true and 1", v, got-version)
	}
}
