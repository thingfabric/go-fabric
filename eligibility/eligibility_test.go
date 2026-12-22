// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package eligibility_test

import (
	"context"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/eligibility"
)

// ---------------------------------------------------------------------------
// Minimal fakes — no real model packages imported.
// ---------------------------------------------------------------------------

// fakeClusterServer implements contract.ClusterServer.
type fakeClusterServer struct {
	clusterID datatype.ClusterID
}

func (f *fakeClusterServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (f *fakeClusterServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

func (f *fakeClusterServer) MatterInvoke(_ context.Context, _ datatype.CommandID, _ any) (any, error) {
	return nil, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (f *fakeClusterServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{
		ID:         f.clusterID,
		Reportable: nil,
	}
}

// fakeEndpointSource implements contract.EndpointSource.
type fakeEndpointSource struct {
	deviceType datatype.DeviceTypeID
	clusters   []contract.ClusterServer
}

func (f *fakeEndpointSource) MatterDeviceType() datatype.DeviceTypeID { return f.deviceType }
func (f *fakeEndpointSource) MatterClusterServers() []contract.ClusterServer {
	return f.clusters
}

// fakeMeasurementSource implements contract.MeasurementSource.
type fakeMeasurementSource struct {
	class contract.MeasurementClass
}

func (f *fakeMeasurementSource) MatterMeasurementClass() contract.MeasurementClass {
	return f.class
}

// fakeEligibilitySource implements both contract.EndpointSource AND
// MatterEligibilitySource. The latter overrides Classify's decision.
type fakeEligibilitySource struct {
	fakeEndpointSource
	verdict contract.EligibilityVerdict
}

func (f *fakeEligibilitySource) MatterEligibility() contract.EligibilityVerdict {
	return f.verdict
}

// opaqueSource implements neither endpoint nor measurement interface.
type opaqueSource struct{}

// ---------------------------------------------------------------------------
// Classify tests
// ---------------------------------------------------------------------------

func TestClassify_EndpointSource_Returns_Mappable(t *testing.T) {
	t.Parallel()
	src := &fakeEndpointSource{
		deviceType: 0x010A,
		clusters:   []contract.ClusterServer{&fakeClusterServer{clusterID: 0x0006}},
	}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityMappable {
		t.Errorf("expected Mappable, got %v (reason: %q)", got.State, got.Reason)
	}
	if got.DeviceType != 0x010A {
		t.Errorf("device type: got %d, want 0x010A", got.DeviceType)
	}
	if len(got.Clusters) != 1 || got.Clusters[0] != 0x0006 {
		t.Errorf("clusters: got %v, want [0x0006]", got.Clusters)
	}
}

func TestClassify_MeasurementSource_NonNone_Returns_Mappable(t *testing.T) {
	t.Parallel()
	src := &fakeMeasurementSource{class: contract.MeasurementTemperature}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityMappable {
		t.Errorf("expected Mappable, got %v (reason: %q)", got.State, got.Reason)
	}
	if len(got.Clusters) == 0 {
		t.Error("expected at least one cluster ID")
	}
}

func TestClassify_Nil_Returns_Unmappable_NilSource(t *testing.T) {
	t.Parallel()
	got := eligibility.Classify(nil)
	if got.State != contract.EligibilityUnmappable {
		t.Errorf("expected Unmappable, got %v", got.State)
	}
	if got.Reason != "nil source" {
		t.Errorf("reason: got %q, want %q", got.Reason, "nil source")
	}
}

func TestClassify_EndpointSource_ZeroDeviceType_Returns_Unmappable(t *testing.T) {
	t.Parallel()
	src := &fakeEndpointSource{
		deviceType: 0,
		clusters:   []contract.ClusterServer{&fakeClusterServer{clusterID: 0x0006}},
	}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityUnmappable {
		t.Errorf("expected Unmappable for zero device type, got %v", got.State)
	}
}

func TestClassify_EndpointSource_NoClusters_Returns_Unmappable(t *testing.T) {
	t.Parallel()
	src := &fakeEndpointSource{
		deviceType: 0x010A,
		clusters:   nil,
	}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityUnmappable {
		t.Errorf("expected Unmappable for empty clusters, got %v", got.State)
	}
}

func TestClassify_MeasurementSource_None_Returns_Unmappable(t *testing.T) {
	t.Parallel()
	src := &fakeMeasurementSource{class: contract.MeasurementNone}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityUnmappable {
		t.Errorf("expected Unmappable for None class, got %v", got.State)
	}
	if !strings.Contains(got.Reason, "None") && !strings.Contains(got.Reason, "none") && !strings.Contains(got.Reason, "measurement class") {
		t.Errorf("reason should mention measurement class, got %q", got.Reason)
	}
}

func TestClassify_OpaqueSource_Returns_Unmappable_NoProjection(t *testing.T) {
	t.Parallel()
	src := &opaqueSource{}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityUnmappable {
		t.Errorf("expected Unmappable for opaque source, got %v", got.State)
	}
	if !strings.Contains(got.Reason, "no Matter projection") {
		t.Errorf("reason should mention 'no Matter projection', got %q", got.Reason)
	}
}

func TestClassify_EligibilitySourceOverride_Partial(t *testing.T) {
	t.Parallel()
	// The source implements BOTH contract.EndpointSource (which would give
	// Mappable) AND MatterEligibilitySource (which returns Partial).
	// MatterEligibilitySource must win.
	src := &fakeEligibilitySource{
		deviceType: 0x0302,
		clusters:   []contract.ClusterServer{&fakeClusterServer{clusterID: 0x0402}},
		verdict: contract.EligibilityVerdict{
			State:  contract.EligibilityPartial,
			Reason: "siren tones not mappable",
		},
	}
	got := eligibility.Classify(src)
	if got.State != contract.EligibilityPartial {
		t.Errorf("expected Partial, got %v", got.State)
	}
	if got.Reason != "siren tones not mappable" {
		t.Errorf("reason: got %q, want %q", got.Reason, "siren tones not mappable")
	}
}

// ---------------------------------------------------------------------------
// DeriveMatterEligibility tests
// ---------------------------------------------------------------------------

func TestDeriveMatterEligibility_CustomDP_Returns_ClusterIDs(t *testing.T) {
	t.Parallel()
	srv1 := &fakeClusterServer{clusterID: 0x0006}
	srv2 := &fakeClusterServer{clusterID: 0x0008}
	src := &fakeEndpointSource{
		deviceType: 0x0100,
		clusters:   []contract.ClusterServer{srv1, srv2},
	}
	got := eligibility.DeriveMatterEligibility(src)
	if got.State != contract.EligibilityMappable {
		t.Errorf("expected Mappable, got %v", got.State)
	}
	if len(got.Clusters) != 2 {
		t.Fatalf("expected 2 clusters, got %d: %v", len(got.Clusters), got.Clusters)
	}
	if got.Clusters[0] != 0x0006 || got.Clusters[1] != 0x0008 {
		t.Errorf("cluster IDs: got %v", got.Clusters)
	}
}

func TestDeriveMatterEligibility_MeasurementSource_UsesClassDeviceTypeAndClusterID(t *testing.T) {
	t.Parallel()
	src := &fakeMeasurementSource{class: contract.MeasurementHumidity}
	got := eligibility.DeriveMatterEligibility(src)
	if got.State != contract.EligibilityMappable {
		t.Errorf("expected Mappable, got %v", got.State)
	}
	wantDT := contract.MeasurementClassDeviceType(contract.MeasurementHumidity)
	wantCl := contract.MeasurementClassClusterID(contract.MeasurementHumidity)
	if got.DeviceType != wantDT {
		t.Errorf("device type: got %d, want %d", got.DeviceType, wantDT)
	}
	if len(got.Clusters) != 1 || got.Clusters[0] != wantCl {
		t.Errorf("clusters: got %v, want [%d]", got.Clusters, wantCl)
	}
}

// TestDeriveMatterEligibility_NilClusterServerSkipped verifies that a nil
// entry in a source's cluster-server list is skipped rather than counted:
// counting it would let a source with no usable cluster read as Mappable.
func TestDeriveMatterEligibility_NilClusterServerSkipped(t *testing.T) {
	t.Parallel()
	src := &fakeEndpointSource{
		deviceType: 0x0100,
		clusters: []contract.ClusterServer{
			nil,                                   // nil server — must be skipped
			&fakeClusterServer{clusterID: 0x0006}, // valid server
		},
	}
	got := eligibility.DeriveMatterEligibility(src)
	// Should still be Mappable with 1 cluster (nil was skipped).
	if got.State != contract.EligibilityMappable {
		t.Errorf("expected Mappable, got %v (reason: %q)", got.State, got.Reason)
	}
	if len(got.Clusters) != 1 || got.Clusters[0] != 0x0006 {
		t.Errorf("clusters: got %v, want [0x0006]", got.Clusters)
	}
}
