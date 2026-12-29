// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"slices"
	"testing"
	"time"

	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// fabricList is a core.FabricSource over a fixed set of indices.
type fabricList []uint8

func (l fabricList) ListFabrics(context.Context) ([]store.FabricRecord, error) {
	out := make([]store.FabricRecord, 0, len(l))
	for _, f := range l {
		out = append(out, store.FabricRecord{FabricIndex: datatype.FabricIndex(f)})
	}
	return out, nil
}

// TestBindingRefusesARemovedFabricsWrite: a persisted Binding checks a
// request's fabric against the node's fabric list — the source
// AccessControl uses — and refuses, with nothing stored, a write of a
// fabric the list no longer holds; without a fabric source a persisted
// Binding refuses every request write (fail closed).
func TestBindingRefusesARemovedFabricsWrite(t *testing.T) {
	t.Parallel()
	entry := bindingdef.TargetStruct{Node: new(datatype.NodeID(7)), Endpoint: new(datatype.EndpointNumber(1))}
	st := &bindingStore{}
	b := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	cfg := st.config()
	cfg.Fabrics = fabricList{1}
	if err := b.Persist(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	_, err := b.MatterWrite(fabricCtx(2), 0x0000, []bindingdef.TargetStruct{entry})
	if code := statusOf(err); code != contract.StatusUnsupportedAccess {
		t.Errorf("write of removed fabric 2: %v, want UNSUPPORTED_ACCESS", err)
	}
	if got := st.stored(); len(got) != 0 {
		t.Errorf("stored %+v for a removed fabric", got)
	}
	if _, err := b.MatterWrite(fabricCtx(1), 0x0000, []bindingdef.TargetStruct{entry}); err != nil {
		t.Errorf("write of fabric 1: %v", err)
	}

	closed := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	if err := closed.Persist(context.Background(), core.BindingConfig{Version: versiontest.Profile(), Save: (&bindingStore{}).save}); err != nil {
		t.Fatal(err)
	}
	if _, err := closed.MatterWrite(fabricCtx(1), 0x0000, []bindingdef.TargetStruct{entry}); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Errorf("persisted Binding without a fabric source: %v, want UNSUPPORTED_ACCESS", err)
	}
}

// TestICDRegistrationOfARemovedFabricStoresNothing: RegisterClient of a
// fabric the store no longer lists is refused and nothing is stored.
func TestICDRegistrationOfARemovedFabricStoresNothing(t *testing.T) {
	t.Parallel()
	st := icdStore(t)
	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile(), Store: st})
	if err := st.RemoveFabric(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	_, err := s.MatterInvoke(icdInvokeCtx(2, privAdminister), icddef.CmdRegisterClient,
		icddef.RegisterClientRequest{CheckInNodeId: 9, MonitoredSubject: 9, Key: icdKey(1)})
	if icdStatus(err) != contract.StatusUnsupportedAccess {
		t.Errorf("RegisterClient of removed fabric 2: %v, want UNSUPPORTED_ACCESS", err)
	}
	regs, err := st.ListICDRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(regs, func(r store.ICDRegistration) bool { return r.FabricIndex == 2 }) {
		t.Errorf("registrations %+v stored for a removed fabric", regs)
	}
}

// TestFabricChecksFailClosedWithoutASource: a Binding given a source is
// checked although it persists nothing, a Binding without a source and
// an ICD Management without a Store refuse UNSUPPORTED_ACCESS, nothing
// kept.
func TestFabricChecksFailClosedWithoutASource(t *testing.T) {
	t.Parallel()
	entry := bindingdef.TargetStruct{Node: new(datatype.NodeID(7)), Endpoint: new(datatype.EndpointNumber(1))}
	withSource := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	if err := withSource.Persist(context.Background(), core.BindingConfig{Version: versiontest.Profile(), Fabrics: fabricList{1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := withSource.MatterWrite(fabricCtx(2), 0x0000, []bindingdef.TargetStruct{entry}); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Errorf("in-memory Binding with a source, removed fabric 2: %v, want UNSUPPORTED_ACCESS", err)
	}
	if _, err := withSource.MatterWrite(fabricCtx(1), 0x0000, []bindingdef.TargetStruct{entry}); err != nil {
		t.Errorf("in-memory Binding with a source, fabric 1: %v", err)
	}

	// Neither persisted nor given a source: refused as well.
	bare := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	if _, err := bare.MatterWrite(fabricCtx(1), 0x0000, []bindingdef.TargetStruct{entry}); statusOf(err) != contract.StatusUnsupportedAccess {
		t.Errorf("Binding without a source: %v, want UNSUPPORTED_ACCESS", err)
	}
	if v, _ := bare.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000); len(v.([]bindingdef.TargetStruct)) != 0 {
		t.Errorf("Binding without a source kept %v", v)
	}

	s := newICDServer(t, core.ICDManagementConfig{Version: versiontest.Profile()})
	_, err := s.MatterInvoke(icdInvokeCtx(1, privAdminister), icddef.CmdRegisterClient,
		icddef.RegisterClientRequest{CheckInNodeId: 9, MonitoredSubject: 9, Key: icdKey(1)})
	if icdStatus(err) != contract.StatusUnsupportedAccess {
		t.Errorf("ICD without a Store: %v, want UNSUPPORTED_ACCESS", err)
	}
}

// everyFabric lists every fabric index, 1 to 254: a test's Binding that is
// not about the fabric check takes it as its source.
var everyFabric = func() fabricList {
	l := make(fabricList, 0, 254)
	for f := 1; f <= 254; f++ {
		l = append(l, uint8(f))
	}
	return l
}()

// sourcedBinding is core.NewBinding with every fabric listed as its source
// (a Binding without one refuses every request write).
func sourcedBinding() *core.Binding {
	b := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	b.SetFabricSource(everyFabric)
	return b
}

// TestSetFabricSourceDoesNotWaitForAStore: the assembler hands the
// source on every ClusterServers call; it must not wait behind a write
// whose store call is under way.
func TestSetFabricSourceDoesNotWaitForAStore(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	b := mustNew(core.NewBinding(core.BindingConfig{Version: versiontest.Profile()}))
	if err := b.Persist(context.Background(), core.BindingConfig{Version: versiontest.Profile(), Fabrics: everyFabric, Save: func(context.Context, []bindingdef.TargetStruct) error {
		close(entered)
		<-release
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = b.MatterWrite(fabricCtx(1), 0x0000, []bindingdef.TargetStruct{{Node: new(datatype.NodeID(7)), Endpoint: new(datatype.EndpointNumber(1))}})
	}()
	<-entered
	set := make(chan struct{})
	go func() {
		b.SetFabricSource(everyFabric)
		close(set)
	}()
	limit, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	select {
	case <-set:
	case <-limit.Done():
		t.Error("SetFabricSource waited behind the store call")
	}
	close(release)
	<-set
}
