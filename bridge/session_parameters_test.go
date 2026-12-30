// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2023 Project CHIP Authors, Apache-2.0.

package bridge

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/secure/sigma"
)

// TestDefaultSessionParametersMatchBasicInformation pins what Sigma2 advertises
// with [DefaultSessionParameters]: matter.js SessionParameters.defaults, with
// MaxPathsPerInvoke, the revisions and SpecificationVersion equal to what
// BasicInformation reports. An adapter whose responder has no parameters refuses the Sigma1
// (ADR 0039).
// connectedhomeip's TC-IDM-1.4 reads MaxPathsPerInvoke from these CASE session
// parameters (maxPathsPerInvoke, TC_IDM_1_4.py:106 at 043d5633).
func TestDefaultSessionParametersMatchBasicInformation(t *testing.T) {
	t.Parallel()
	p := NewCaseAdapter(CaseConfig{Responder: sigma.ResponderConfig{SessionID: 1, SessionParameters: ownParameters()}}).responder.SessionParameters()
	if _, err := NewCaseAdapter(CaseConfig{}).ProcessSigma1(nil); !errors.Is(err, ErrSessionParametersMissing) {
		t.Errorf("an adapter without session parameters: %v, want ErrSessionParametersMissing", err)
	}
	bi, err := mattercore.NewBasicInformation(mattercore.BasicInformationConfig{Version: versiontest.Profile(), VendorID: 0xFFF1, ProductID: 0x8001, NodeLabel: "n", VendorName: "v", ProductName: "p", SerialNumber: "s"})
	if err != nil {
		t.Fatal(err)
	}
	read := func(id uint32) uint64 {
		v, _ := bi.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), datatype.AttributeID(id))
		switch x := v.(type) {
		case uint16:
			return uint64(x)
		case uint32:
			return uint64(x)
		}
		t.Fatalf("BasicInformation 0x%04X = %T", id, v)
		return 0
	}
	if uint64(p.MaxPathsPerInvoke) != read(0x0016) || p.MaxPathsPerInvoke != im.DefaultMaxPathsPerInvoke {
		t.Errorf("MaxPathsPerInvoke %d, BasicInformation says %d", p.MaxPathsPerInvoke, read(0x0016))
	}
	if uint64(p.DataModelRevision) != read(0x0000) {
		t.Errorf("DataModelRevision %d, BasicInformation says %d", p.DataModelRevision, read(0x0000))
	}
	if p.SpecificationVersion != versiontest.Profile().SpecificationVersion() || uint64(p.SpecificationVersion) != read(0x0015) {
		t.Errorf("SpecificationVersion 0x%08X", p.SpecificationVersion)
	}
	if p.InteractionModelRevision != uint16(versiontest.IM()) {
		t.Errorf("InteractionModelRevision %d", p.InteractionModelRevision)
	}
	if p.SessionIdleInterval != 500 || p.SessionActiveInterval != 300 || p.SessionActiveThreshold != 4000 {
		t.Errorf("MRP intervals %d/%d/%d, want matter.js SessionIntervals.defaults 500/300/4000",
			p.SessionIdleInterval, p.SessionActiveInterval, p.SessionActiveThreshold)
	}

	own := &sessionparams.Parameters{MaxPathsPerInvoke: 3}
	r2 := sigma.ResponderConfig{SessionID: 2, SessionParameters: own}
	if got := NewCaseAdapter(CaseConfig{Responder: r2}).responder.SessionParameters(); got == nil || *got != *own {
		t.Error("NewCaseAdapter replaced the host's own session parameters")
	}
}
