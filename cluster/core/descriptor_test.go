// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package core_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
)

func defaultDescriptor(t *testing.T) *core.Descriptor {
	t.Helper()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 1}}, ServerList: []datatype.ClusterID{0x001D, 0x001E}, ClientList: []datatype.ClusterID{}, PartsList: []datatype.EndpointNumber{1, 2}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	return d
}

func TestDescriptor_NewEmptyDeviceTypes(t *testing.T) {
	t.Parallel()
	_, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile()})
	if err == nil {
		t.Fatal("expected error for empty deviceTypes, got nil")
	}
}

func TestDescriptor_NewEmptySliceDeviceTypes(t *testing.T) {
	t.Parallel()
	_, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{}})
	if err == nil {
		t.Fatal("expected error for empty deviceTypes slice, got nil")
	}
}

func TestDescriptor_ClusterID(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	if got := d.MatterDescribe().ID; got != 0x001D {
		t.Fatalf("description ID = 0x%04X, want 0x001D", got)
	}
}

func TestDescriptor_ReadClusterRevision(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision)
	if !ok {
		t.Fatal("ClusterRevision: ok=false")
	}
	if v.(uint16) != 3 {
		t.Fatalf("ClusterRevision = %v, want 3", v)
	}
}

func TestDescriptor_ReadFeatureMap(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrFeatureMap)
	if !ok {
		t.Fatal("FeatureMap: ok=false")
	}
	if v.(uint32) != 0 {
		t.Fatalf("FeatureMap = %v, want 0", v)
	}
}

func TestDescriptor_ReadDeviceTypeList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	if !ok {
		t.Fatal("DeviceTypeList: ok=false")
	}
	list := v.([]descdef.DeviceTypeStruct)
	if len(list) != 1 {
		t.Fatalf("DeviceTypeList len=%d, want 1", len(list))
	}
	if list[0].DeviceType != 0x000E {
		t.Fatalf("DeviceType = 0x%X, want 0x000E", list[0].DeviceType)
	}
}

func TestDescriptor_ReadServerList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("ServerList: ok=false")
	}
	list := v.([]datatype.ClusterID)
	if len(list) != 2 {
		t.Fatalf("ServerList len=%d, want 2", len(list))
	}
}

func TestDescriptor_ReadClientList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0002)
	if !ok {
		t.Fatal("ClientList: ok=false")
	}
	_ = v.([]datatype.ClusterID)
}

func TestDescriptor_ReadPartsList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("PartsList: ok=false")
	}
	list := v.([]datatype.EndpointNumber)
	if len(list) != 2 {
		t.Fatalf("PartsList len=%d, want 2", len(list))
	}
}

// TestDescriptor_TagListReportedUnsupported asserts that TagList
// (0x0004) is reported as unsupported when the TAGLIST feature bit
// is not advertised. matter.js `descriptor.element.ts` defines the
// attribute as conformance "TAGLIST", so it is absent under
// FeatureMap=0 (by_design L0-D04).
func TestDescriptor_TagListReportedUnsupported(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0004)
	if ok {
		t.Fatalf("TagList: ok=true (returned %v) — expected unsupported when TAGLIST feature is off", v)
	}
}

func TestDescriptor_ReadUnknownAttribute(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0xBEEF)
	if ok || v != nil {
		t.Fatalf("unknown attr: got (%v, %v), want (nil, false)", v, ok)
	}
}

func TestDescriptor_WriteReturnsError(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for attrID, want := range map[uint32]contract.Status{
		0x0000: contract.StatusUnsupportedWrite, 0x0001: contract.StatusUnsupportedWrite, 0x0002: contract.StatusUnsupportedWrite,
		0x0003: contract.StatusUnsupportedWrite, 0xFFFD: contract.StatusUnsupportedWrite,
	} {
		_, err := d.MatterWrite(ctx, datatype.AttributeID(attrID), nil)
		if specserver.StatusOf(err) != want {
			t.Errorf("MatterWrite(0x%04X): status %v (%v), want %v", attrID, specserver.StatusOf(err), err, want)
		}
	}
}

func TestDescriptor_InvokeReturnsError(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	for _, cmdID := range []uint32{0x00, 0x01, 0xFF} {
		_, err := d.MatterInvoke(ctx, datatype.CommandID(cmdID), nil)
		if specserver.StatusOf(err) != contract.StatusUnsupportedCommand {
			t.Errorf("MatterInvoke(0x%02X): status %v (%v), want %v", cmdID, specserver.StatusOf(err), err, contract.StatusUnsupportedCommand)
		}
	}
}

func TestDescriptor_SetPartsList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	d.SetPartsList([]datatype.EndpointNumber{10, 20, 30})
	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("PartsList after SetPartsList: ok=false")
	}
	list := v.([]datatype.EndpointNumber)
	if len(list) != 3 || list[0] != 10 || list[1] != 20 || list[2] != 30 {
		t.Fatalf("PartsList = %v, want [10 20 30]", list)
	}
}

func TestDescriptor_MatterReportableContainsPartsList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	reportable := d.MatterDescribe().Reportable
	found := slices.Contains(reportable, 0x0003)
	if !found {
		t.Fatalf("description Reportable = %v, expected PartsList (0x0003)", reportable)
	}
}

func TestDescriptor_ReadReturnsDefensiveCopy(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)

	// Mutate DeviceTypeList returned slice.
	v1, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	list1 := v1.([]descdef.DeviceTypeStruct)
	list1[0].DeviceType = 0xDEAD
	v2, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000)
	list2 := v2.([]descdef.DeviceTypeStruct)
	if list2[0].DeviceType == 0xDEAD {
		t.Fatal("DeviceTypeList: mutation of returned slice affected internal state")
	}

	// Mutate PartsList returned slice.
	vp1, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	plist1 := vp1.([]datatype.EndpointNumber)
	if len(plist1) > 0 {
		plist1[0] = 0xBEEF
		vp2, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
		plist2 := vp2.([]datatype.EndpointNumber)
		if len(plist2) > 0 && plist2[0] == 0xBEEF {
			t.Fatal("PartsList: mutation of returned slice affected internal state")
		}
	}

	// Mutate ServerList returned slice.
	vs1, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	slist1 := vs1.([]datatype.ClusterID)
	if len(slist1) > 0 {
		slist1[0] = 0xDEADBEEF
		vs2, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
		slist2 := vs2.([]datatype.ClusterID)
		if len(slist2) > 0 && slist2[0] == 0xDEADBEEF {
			t.Fatal("ServerList: mutation of returned slice affected internal state")
		}
	}
}

func TestDescriptor_WriteErrorWrapsReadOnly(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	_, err := d.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0000, nil)
	if specserver.StatusOf(err) != contract.StatusUnsupportedWrite {
		t.Fatalf("DeviceTypeList write: status %v (%v), want %v", specserver.StatusOf(err), err, contract.StatusUnsupportedWrite)
	}
	// Descriptor does not export errDescriptorReadOnly but we verify a non-nil error.
	_ = errors.Unwrap(err) // exercising wrapping chain; error existence already checked above.
}

// TestDescriptor_ServerListProvider_Overrides:
// SetServerListProvider replaces the static list and every MatterRead
// reflects the provider's current return value. Mirrors matter.js
// DescriptorServer.#serverList (DescriptorServer.ts:275-284 at 2fc8945be) — the
// advertised ServerList is always the set of mounted behaviors, never
// a hardcoded list that can drift when a cluster is added without
// updating the list.
func TestDescriptor_ServerListProvider_Overrides(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0016, Revision: 3}}, ServerList: []datatype.ClusterID{0xDEAD}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	calls := 0
	d.SetServerListProvider(func(_ context.Context) []datatype.ClusterID {
		calls++
		// Simulate the daemon-side "mounted clusters" iteration: every
		// call returns the live snapshot.
		return []datatype.ClusterID{0x001D, 0x001F, 0x0028, 0x002A, 0x0038}
	})

	v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	if !ok {
		t.Fatal("ServerList: ok=false")
	}
	got, ok := v.([]datatype.ClusterID)
	if !ok {
		t.Fatalf("ServerList type = %T, want []uint32", v)
	}
	want := []datatype.AttributeID{0x001D, 0x001F, 0x0028, 0x002A, 0x0038}
	if len(got) != len(want) {
		t.Fatalf("ServerList len=%d, want %d", len(got), len(want))
	}
	for i, id := range got {
		if datatype.AttributeID(id) != want[i] {
			t.Errorf("ServerList[%d]=0x%04X, want 0x%04X", i, id, want[i])
		}
	}
	// Guard: the static 0xDEAD entry must not leak through when a provider
	// is set: the list is derived from the mounted servers on every read.
	for _, id := range got {
		if id == 0xDEAD {
			t.Error("static ServerList leaked through provider")
		}
	}
	if calls == 0 {
		t.Error("provider was not consulted on MatterRead")
	}
}

// TestDescriptor_ServerListProvider_NilReverts verifies that passing
// nil to SetServerListProvider falls back to the static list. Unit
// tests rely on this to construct a deterministic ServerList without
// wiring a closure.
func TestDescriptor_ServerListProvider_NilReverts(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0016, Revision: 3}}, ServerList: []datatype.ClusterID{0x001D, 0x001F}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	d.SetServerListProvider(func(_ context.Context) []datatype.ClusterID { return []datatype.ClusterID{0xCAFE} })
	d.SetServerListProvider(nil)

	v, _ := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
	got := v.([]datatype.ClusterID)
	if len(got) != 2 || got[0] != 0x001D || got[1] != 0x001F {
		t.Errorf("ServerList = %v, want [0x001D 0x001F] after nil provider revert", got)
	}
}

func TestDescriptor_SetPartsListProvider(t *testing.T) {
	t.Parallel()
	desc, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0013, Revision: 3}}, ServerList: []datatype.ClusterID{}, ClientList: []datatype.ClusterID{}, PartsList: []datatype.EndpointNumber{}})
	if err != nil {
		t.Fatalf("NewDescriptor: %v", err)
	}
	called := false
	desc.SetPartsListProvider(func() []datatype.EndpointNumber {
		called = true
		return []datatype.EndpointNumber{1, 2, 3}
	})
	v, ok := desc.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003) // PartsList
	if !ok {
		t.Fatal("PartsList: ok=false after provider set")
	}
	parts := v.([]datatype.EndpointNumber)
	if !called {
		t.Fatal("provider was never called")
	}
	if len(parts) != 3 {
		t.Fatalf("PartsList len = %d, want 3", len(parts))
	}
}

// TestDescriptorProviderInstallRacesRead pins that installing the
// PartsList / ServerList providers is safe while the IM layer is already
// dispatching reads. The daemon attaches both well after the bridge
// started serving, so a previously-paired commissioner re-establishing
// CASE reads 0:0x001D:0x0003 concurrently with the install. Run under
// -race, which is where the unsynchronised field write shows up.
func TestDescriptorProviderInstallRacesRead(t *testing.T) {
	d := defaultDescriptor(t)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 500 {
			_, _ = d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
			_, _ = d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0001)
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 500 {
			parts := []datatype.EndpointNumber{datatype.EndpointNumber(i)}
			d.SetPartsListProvider(func() []datatype.EndpointNumber { return parts })
			d.SetServerListProvider(func(_ context.Context) []datatype.ClusterID { return []datatype.ClusterID{0x001D} })
			d.SetPartsList(parts)
		}
	}()
	wg.Wait()

	got, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0003)
	if !ok {
		t.Fatal("PartsList read failed after concurrent installs")
	}
	if _, isSlice := got.([]datatype.EndpointNumber); !isSlice {
		t.Fatalf("PartsList = %T, want []datatype.EndpointNumber", got)
	}
}

// TestDescriptor_ProviderReadDoesNotCopyStaticLists pins that a read
// answered by a provider costs the same whether the static fallback list
// is empty or large. Every assembled endpoint installs providers, so
// materialising the static copy before the provider check would allocate
// on every read and discard the result.
func TestDescriptor_ProviderReadDoesNotCopyStaticLists(t *testing.T) {
	build := func(t *testing.T, staticLen int) *core.Descriptor {
		t.Helper()
		servers := make([]datatype.ClusterID, staticLen)
		parts := make([]datatype.EndpointNumber, staticLen)
		for i := range servers {
			servers[i] = datatype.ClusterID(0x1000 + i)
			parts[i] = datatype.EndpointNumber(1 + i)
		}
		d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x000E, Revision: 1}}, ServerList: servers, ClientList: []datatype.ClusterID{}, PartsList: parts})
		if err != nil {
			t.Fatalf("NewDescriptor: %v", err)
		}
		providedServers := []datatype.ClusterID{0x001D}
		providedParts := []datatype.EndpointNumber{7}
		d.SetServerListProvider(func(_ context.Context) []datatype.ClusterID { return providedServers })
		d.SetPartsListProvider(func() []datatype.EndpointNumber { return providedParts })
		return d
	}

	for name, attrID := range map[string]uint32{"ServerList": 0x0001, "PartsList": 0x0003} {
		t.Run(name, func(t *testing.T) {
			empty := build(t, 0)
			large := build(t, 512)
			emptyAllocs := testing.AllocsPerRun(200, func() {
				_, _ = empty.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID))
			})
			largeAllocs := testing.AllocsPerRun(200, func() {
				_, _ = large.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(attrID))
			})
			if largeAllocs > emptyAllocs {
				t.Errorf("%s read with a provider allocates %.0f with a 512-entry static list vs %.0f with an empty one — the static copy is built and thrown away",
					name, largeAllocs, emptyAllocs)
			}
		})
	}
}

// TestDescriptorDataVersionFollowsItsLists pins the content-derived
// DataVersion: stable while ServerList and PartsList are unchanged (so a
// controller's DataVersionFilter matches — connectedhomeip's TC-IDM-2.2
// step 13), advancing
// when either changes, never the sentinel.
func TestDescriptorDataVersionFollowsItsLists(t *testing.T) {
	t.Parallel()
	d, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x16, Revision: 4}}})
	if err != nil {
		t.Fatal(err)
	}
	parts := []datatype.EndpointNumber{1, 2}
	d.SetPartsListProvider(func() []datatype.EndpointNumber { return parts })
	d.SetServerListProvider(func(_ context.Context) []datatype.ClusterID { return []datatype.ClusterID{0x1D, 0x28} })
	v1 := d.MatterDataVersion()
	if v1 <= 1 {
		t.Fatalf("DataVersion %d is the sentinel", v1)
	}
	if v2 := d.MatterDataVersion(); v2 != v1 {
		t.Errorf("unchanged lists moved the version %d → %d", v1, v2)
	}
	parts = []datatype.EndpointNumber{1, 2, 3}
	if v3 := d.MatterDataVersion(); v3 == v1 {
		t.Error("a changed PartsList kept the version")
	}
}

// TestDescriptorDataVersionAdvancesOncePerChange has one call observe the
// parts just before they change and a second one just after: the older
// observation, finishing last, must not count as another change.
func TestDescriptorDataVersionAdvancesOncePerChange(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	var parts atomic.Pointer[[]datatype.EndpointNumber]
	parts.Store(&[]datatype.EndpointNumber{1})
	var hold atomic.Bool
	observed, release := make(chan struct{}), make(chan struct{})
	d.SetPartsListProvider(func() []datatype.EndpointNumber {
		seen := *parts.Load()
		if hold.Swap(false) {
			close(observed)
			<-release
		}
		return seen
	})
	before := d.MatterDataVersion()

	hold.Store(true)
	first := make(chan struct{})
	go func() {
		defer close(first)
		d.MatterDataVersion()
	}()
	<-observed
	parts.Store(&[]datatype.EndpointNumber{1, 2})
	header := make(chan string, 1)
	second := make(chan struct{})
	go func() {
		defer close(second)
		header <- goroutineHeaderA2()
		d.MatterDataVersion()
	}()
	waitLockedOrDoneA2(t, <-header, "MatterDataVersion", second)
	close(release)
	<-first
	<-second
	if after := d.MatterDataVersion(); after-before != 1 {
		t.Fatalf("one change of PartsList advanced the version by %d", after-before)
	}
}

// TestDescriptorDataVersionFollowsTagList pins the TagList half of the
// content-derived DataVersion: stable across reads of an unchanged TagList,
// advancing when the feature is selected, when a tag is added and when a
// listed tag's label is replaced — and not when AddTags changes nothing.
// Every list the server serves is reportable; TagList only with the
// feature, since an attribute the server does not answer counts as changed
// on every notification.
func TestDescriptorDataVersionFollowsTagList(t *testing.T) {
	t.Parallel()
	d := defaultDescriptor(t)
	if got, want := d.MatterDescribe().Reportable, []datatype.AttributeID{0x0000, 0x0001, 0x0003}; !slices.Equal(got, want) {
		t.Errorf("description Reportable without TagList = %#x, want %#x", got, want)
	}
	v0 := d.MatterDataVersion()

	label := func(s string) *spec.Nullable[string] { return &spec.Nullable[string]{Value: s} }
	if err := d.EnableTagList(descdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 7, Tag: 1, Label: label("left")}); err != nil {
		t.Fatal(err)
	}
	v1 := d.MatterDataVersion()
	if v1 == v0 {
		t.Error("selecting the TagList feature kept the version")
	}
	if got, want := d.MatterDescribe().Reportable, []datatype.AttributeID{0x0000, 0x0001, 0x0003, 0x0004}; !slices.Equal(got, want) {
		t.Errorf("description Reportable with TagList = %#x, want %#x", got, want)
	}
	if v := d.MatterDataVersion(); v != v1 {
		t.Fatalf("an unchanged TagList moved the version %d → %d", v1, v)
	}

	if err := d.AddTags(descdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 7, Tag: 2}); err != nil {
		t.Fatal(err)
	}
	v2 := d.MatterDataVersion()
	if v2 == v1 {
		t.Error("AddTags after the first read kept the version")
	}

	if err := d.AddTags(descdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 7, Tag: 1, Label: label("right")}); err != nil {
		t.Fatal(err)
	}
	v3 := d.MatterDataVersion()
	if v3 == v2 {
		t.Error("a replaced label kept the version")
	}

	if err := d.AddTags(descdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 7, Tag: 2}); err != nil {
		t.Fatal(err)
	}
	if v := d.MatterDataVersion(); v != v3 {
		t.Errorf("AddTags that changed nothing moved the version %d → %d", v3, v)
	}
}

// TestDescriptorRefusesAManufacturerTagWithoutLabel: a tag with a manufacturer
// code and no label is refused and nothing of the call kept, where matter.js
// lists it; a listed one may be given again without its label. A null label is a
// label that is there: it is listed, as in matter.js. The absent label is what
// TC-DESC-2.1 checks (src/python_testing/TC_DeviceBasicComposition.py:1303-1305
// at 043d5633, fail_current_test).
func TestDescriptorRefusesAManufacturerTagWithoutLabel(t *testing.T) {
	t.Parallel()
	standard := descdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 7, Tag: 1}
	mfg := func(label *spec.Nullable[string]) descdef.Semtag {
		return descdef.Semtag{MfgCode: spec.Nullable[datatype.VendorID]{Value: 0xFFF1}, NamespaceId: 7, Tag: 2, Label: label}
	}
	tags := func(d *core.Descriptor) int {
		v, ok := d.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), descdef.AttrTagList)
		if !ok {
			return -1
		}
		return len(v.([]descdef.Semtag))
	}
	unlabelled, null := mfg(nil), mfg(&spec.Nullable[string]{Null: true})
	d := defaultDescriptor(t)
	if err := d.EnableTagList(standard, unlabelled); !errors.Is(err, core.ErrTagWithoutLabel) || tags(d) != -1 {
		t.Errorf("EnableTagList %v, %d tags; want ErrTagWithoutLabel and no TagList", err, tags(d))
	}
	if err := d.EnableTagList(); err != nil {
		t.Fatal(err)
	}
	if err := d.AddTags(standard, unlabelled); !errors.Is(err, core.ErrTagWithoutLabel) || tags(d) != 0 {
		t.Errorf("AddTags %v, %d tags; want ErrTagWithoutLabel and none", err, tags(d))
	}
	if err := d.AddTags(null, unlabelled); err != nil || tags(d) != 1 {
		t.Errorf("AddTags with a null label, and again without one: %v, %d tags; want one", err, tags(d))
	}
	if err := d.AddTags(mfg(&spec.Nullable[string]{Value: "Porch"}), unlabelled); err != nil || tags(d) != 1 {
		t.Errorf("the label, and the tag again without: %v, %d tags; want one", err, tags(d))
	}
	d = defaultDescriptor(t)
	if err := d.EnableTagList(standard, null); err != nil || tags(d) != 2 {
		t.Errorf("EnableTagList with a null label: %v, %d tags; want two", err, tags(d))
	}
}
