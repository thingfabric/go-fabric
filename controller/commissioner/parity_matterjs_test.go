// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package commissioner

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// TestParityConstants: matter.js packages/protocol/src/peer/ at effbe2151 —
// ControllerCommissioningFlow.ts:305-317, ControllerCommissioner.ts:125,
// :282, :674-675, :763 and CommissioningConnection.ts:36.
func TestParityConstants(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		got, want time.Duration
	}{
		{"DEFAULT_FAILSAFE_TIME (ControllerCommissioningFlow.ts:305)", DefaultFailSafeTime, time.Minute},
		{"CASE_RECONNECT_TIMEOUT (ControllerCommissioningFlow.ts:311)", CASEReconnectTimeout, 5 * time.Minute},
		{"FAILSAFE_PROCESSING_MARGIN (ControllerCommissioningFlow.ts:314)", FailSafeProcessingMargin, 10 * time.Second},
		{"FAILSAFE_MAX_SEND_TIME (ControllerCommissioningFlow.ts:317)", FailSafeMaxSendTime, 10 * time.Second},
		{"DEFAULT_CASE_CONNECTION_TIMEOUT (ControllerCommissioner.ts:125)", DefaultCASEConnectionTimeout, 255 * time.Second},
		{"PASE timeout (ControllerCommissioner.ts:282)", DefaultPASETimeout, 30 * time.Second},
		{"NoSharedTrustRoots retry (ControllerCommissioner.ts:763)", noSharedTrustRootsRetry, 15 * time.Second},
		{"DELAY_BEFORE_NEXT_ADDRESS (CommissioningConnection.ts:36)", DelayBeforeNextAddress, 10 * time.Second},
	}
	for _, r := range rows {
		if r.got != r.want {
			t.Errorf("%s = %v, want %v", r.name, r.got, r.want)
		}
	}
	if DefaultRegulatoryLocation != gencomm.RegulatoryLocationTypeOutdoor || DefaultRegulatoryCountryCode != "XX" {
		t.Error("regulatory defaults differ from ControllerCommissioner.ts:674-675")
	}
	if rootEndpoint != 0 || attestationNonceSize != 32 || csrNonceSize != 32 {
		t.Error("RootEndpointNumber (ControllerCommissioningFlow.ts:329) or the nonce sizes (ControllerCommissioningFlow.ts:1354, :1509) differ")
	}
}

// TestParityStepTable: the steps of an IP channel and their order
// (ControllerCommissioningFlow.ts:565-692): 0.1, 7.1, 8.1, 8.2, 10.1, 11.1, 15.1, 18.1, 20.1, 98.1,
// and after 8.2 this module's 8.3 (terms and conditions), a step
// matter.js does not have (BD-Matter-Commissioner-TermsRequirementRead) —
// no NetworkCommissioning steps (BLE only, ControllerCommissioningFlow.ts:624-654), no OTA provider step
// (its option, :677-684); the breadcrumb starts at 1 (:349).
func TestParityStepTable(t *testing.T) {
	t.Parallel()
	f, _ := newTestFlow(t, func(imRequest) (uint8, []byte, bool) { return 0, nil, false })
	want := []string{
		"0.1 GetInitialData",
		"7.1 GeneralCommissioning.ArmFailsafe",
		"8.1 GeneralCommissioning.ConfigureRegulatoryInformation",
		"8.2 TimeSynchronization.SynchronizeTime",
		"8.3 GeneralCommissioning.ConfigureTCAcknowledgements",
		"10.1 OperationalCredentials.DeviceAttestation",
		"11.1 OperationalCredentials.Certificates",
		"15.1 AccessControl",
		"18.1 Reconnect",
		"20.1 GeneralCommissioning.Complete",
		"98.1 OperationalCredentials.UpdateFabricLabel",
	}
	if len(f.steps) != len(want) {
		t.Fatalf("%d steps, want %d", len(f.steps), len(want))
	}
	for i, s := range f.steps {
		if got := fmt.Sprintf("%d.%d %s", s.number, s.sub, s.name); got != want[i] {
			t.Errorf("step %d = %q, want %q", i, got, want[i])
		}
	}
	if f.lastBreadcrumb != 1 || f.defaultFailSafe != time.Minute {
		t.Error("initial breadcrumb (ControllerCommissioningFlow.ts:349) or default failsafe (ControllerCommissioningFlow.ts:351) differ")
	}
	for _, name := range []string{"8.2", "15.1"} {
		for _, s := range f.steps {
			if fmt.Sprintf("%d.%d", s.number, s.sub) == name {
				if r, err := s.run(context.Background()); r != stepSkipped || err != nil {
					t.Errorf("step %s: %v %v, want Skipped (ControllerCommissioningFlow.ts:1306-1318, :1629-1636)", name, r, err)
				}
			}
		}
	}
}

// TestParityErrorClassification: which errors count as a commissioning
// failure and which as a status error (causedBy,
// ControllerCommissioningFlow.ts:468) — what the flow does with each is
// TestFlowErrorClasses' — and kinds of ControllerCommissioningFlow.ts:239-270
// (the three network kinds are not among them).
func TestParityErrorClassification(t *testing.T) {
	t.Parallel()
	status := &interaction.StatusError{Status: 1}
	rows := []struct {
		name string
		err  error
		// commission is causedBy(error, CommissioningError), statusError
		// causedBy(error, StatusResponseError).
		commission  bool
		statusError bool
	}{
		{"CommissioningError", newError(ErrCommissioning, "x", nil), true, false},
		{"DeviceAttestationError", &attestation.Error{Check: attestation.PaaNotTrusted}, true, false},
		{"wrapped CommissioningError", fmt.Errorf("w: %w", newError(ErrOperativeConnectionFailed, "x", nil)), true, false},
		{"StatusResponseError", status, false, true},
		{"CommissioningError caused by a status", newError(ErrCommissioning, "x", status), true, true},
		{"PairRetransmissionLimitReachedError", &PairRetransmissionLimitReachedError{Message: "x"}, false, false},
		{"exchange error", exchange.ErrTransient, false, false},
		{"unexpected data", errUnexpectedResponse, false, false},
	}
	for _, r := range rows {
		if isCommissioningError(r.err) != r.commission || isStatusError(r.err) != r.statusError {
			t.Errorf("%s: commissioning %v status %v", r.name, isCommissioningError(r.err), isStatusError(r.err))
		}
	}
	for _, kind := range []error{
		ErrMaximumCommissionedFabricsReached, ErrCommissioningTimeout, ErrDeviceAlreadyCommissionedToThisFabric,
		ErrFabricLabelConflict, ErrNodeIDConflict, ErrOperativeConnectionFailed, errRecoverable,
	} {
		e := newError(kind, "m", nil)
		if !errors.Is(e, kind) || !errors.Is(e, ErrCommissioning) {
			t.Errorf("%v does not match its kind and ErrCommissioning", kind)
		}
	}
	if (&PeerCommunicationError{Message: "m"}).Error() == "" || (&CommissioningTransitionError{Message: "m"}).Error() == "" {
		t.Error("error text")
	}
}

// TestParityOperationalCredentialsResults: #ensureOperationalCredentialsSuccess
// (ControllerCommissioningFlow.ts:703-738) and #ensureGeneralCommissioningSuccess (ControllerCommissioningFlow.ts:741-748).
func TestParityOperationalCredentialsResults(t *testing.T) {
	t.Parallel()
	f, _ := newTestFlow(t, func(imRequest) (uint8, []byte, bool) { return 0, nil, false })
	idx, debug := datatype.FabricIndex(3), "dbg"
	rows := []struct {
		context datatype.CommandID
		status  opcredsdef.NodeOperationalCertStatusEnum
		kind    error
		msg     string
	}{
		{opcredsdef.CmdAddNoc, nocStatusOk, nil, ""},
		{opcredsdef.CmdAddNoc, nocStatusFabricConflict, ErrDeviceAlreadyCommissionedToThisFabric, "The device is on this fabric already and cannot join it twice."},
		{opcredsdef.CmdAddNoc, nocStatusTableFull, ErrMaximumCommissionedFabricsReached, "The device has no room for another fabric. Take it off one of its fabrics first."},
		{opcredsdef.CmdUpdateFabricLabel, nocStatusLabelConflict, ErrFabricLabelConflict, `The label "test" is taken on this device, by another of its fabrics. Give this fabric another label.`},
		{opcredsdef.CmdUpdateFabricLabel, nocStatusFabricConflict, ErrCommissioning, `Commission error for "updateFabricLabel": FabricConflict (9), dbg, fabricIndex: 3`},
		{opcredsdef.CmdAddNoc, 3, ErrCommissioning, `Commission error for "addNoc": InvalidNoc (3), dbg, fabricIndex: 3`},
	}
	for _, r := range rows {
		err := f.ensureOperationalCredentialsSuccess(r.context, nocResponse{status: r.status, fabricIndex: &idx, debugText: &debug})
		if r.kind == nil {
			if err != nil {
				t.Errorf("0x%02X %d: %v", r.context, r.status, err)
			}
			continue
		}
		var ce *CommissioningError
		if !errors.As(err, &ce) || ce.Kind != r.kind || ce.Message != r.msg { //nolint:errorlint // the identity of the kind
			t.Errorf("0x%02X %d: %v, want %v %q", r.context, r.status, err, r.kind, r.msg)
		}
	}
	err := f.ensureGeneralCommissioningSuccess("setRegulatoryConfig", gencomm.CommissioningErrorValueOutsideRange, "too far")
	if err == nil || err.Error() != `commissioner: Commission error for "setRegulatoryConfig": ValueOutsideRange (1), too far` {
		t.Errorf("general commissioning: %v", err)
	}
	if enumName(gencomm.CommissioningErrorEnumDef, 99) != "undefined" {
		t.Error("an unknown enum value")
	}
}

// TestParityAddNOCFields: AddNoc's fields (ControllerCommissioningFlow.ts:1555-1571) — the NOC, the
// ICAC or an empty value, the raw IPK, the root node id as
// CaseAdminSubject, the root vendor id as AdminVendorId.
func TestParityAddNOCFields(t *testing.T) {
	t.Parallel()
	e := tlv.NewEncoder()
	addNOCRequest([]byte{1}, nil, make([]byte, 16), 112233, 0xFFF1).EncodeTLV(e, tlv.AnonymousTag())
	b, _ := e.Bytes()
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		t.Fatal(err)
	}
	var noc, icac, ipk []byte
	var subject uint64
	var vendor datatype.VendorID
	err = spec.DecodeFields(n, "AddNoc",
		spec.Bind(0, "NocValue", true, &noc, spec.DecodeBytes),
		spec.Bind(1, "IcacValue", true, &icac, spec.DecodeBytes),
		spec.Bind(2, "IpkValue", true, &ipk, spec.DecodeBytesIn(16, 16)),
		spec.Bind(3, "CaseAdminSubject", true, &subject, spec.DecodeUint[uint64](64)),
		spec.Bind(4, "AdminVendorId", true, &vendor, spec.DecodeUint[datatype.VendorID](16)))
	if err != nil || len(icac) != 0 || subject != 112233 || vendor != 0xFFF1 {
		t.Fatalf("AddNoc %v: icac %x subject %d vendor %x", err, icac, subject, vendor)
	}
	addr := (&Fabric{FabricIndex: 4}).AddressOf(9)
	if addr != (exchange.PeerAddress{FabricIndex: 4, NodeID: 9}) {
		t.Fatalf("AddressOf %+v", addr)
	}
	if !isOperationalNodeID(1) || isOperationalNodeID(0) || !isOperationalNodeID(0xFFFF_FFEF_FFFF_FFFF) || isOperationalNodeID(0xFFFF_FFF0_0000_0000) {
		t.Fatal("the operational node id range differs from NodeId.ts:27-28")
	}
}
