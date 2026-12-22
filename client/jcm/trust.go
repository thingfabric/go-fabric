// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package jcm

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// InvalidEndpointID says that no administrator endpoint is known.
const InvalidEndpointID datatype.EndpointNumber = 0xFFFF

// Info is what a trust verification collects about the other side's
// administrator: the endpoint of its JointFabricAdministrator, the
// AdministratorFabricIndex there, and of the fabric with that index the vendor
// id, the fabric id, the root public key and the certificates. Mirrors
// connectedhomeip TrustVerification.h:39-63 at 043d5633
// (TrustVerificationInfo).
type Info struct {
	AdminEndpointID  datatype.EndpointNumber
	AdminFabricIndex datatype.FabricIndex
	AdminVendorID    datatype.VendorID
	AdminFabricID    datatype.FabricID
	RootPublicKey    []byte
	AdminRCAC        []byte
	AdminICAC        []byte
	AdminNOC         []byte
	// AdminVIDVerificationStatement and AdminVVSC are the administrator
	// fabric's VID Verification Statement (FabricDescriptorStruct field 6)
	// and VID Verification Signer Certificate (NOCStruct field 3), empty
	// when the fabric has none; [Verify] takes the statement path with
	// them. The JCM trust verification refuses a statement, as chip's
	// does, so only a direct [Verify] sets them.
	AdminVIDVerificationStatement []byte
	AdminVVSC                     []byte
}

// NewInfo is an Info with nothing known: the invalid endpoint, fabric index 0.
func NewInfo() Info { return Info{AdminEndpointID: InvalidEndpointID} }

// Cleanup makes i a [NewInfo]: nothing collected stays (TrustVerification.h:52-62
// at 043d5633).
func (i *Info) Cleanup() { *i = NewInfo() }

// Stage is a stage of the trust verification, with connectedhomeip's values
// (TrustVerification.h:82-95 at 043d5633, TrustVerificationStage). The
// commissioner runs VerifyingAdministratorInformation,
// PerformingVendorIDVerification and AskingUserForConsent, the administrator
// StoringEndpointID, ReadingCommissionerAdminFabricIndex,
// PerformingVendorIDVerification and CrossCheckingAdministratorIDs. Idle is
// before the first, Complete after the last.
type Stage uint8

// The stages.
const (
	StageIdle Stage = iota
	StageVerifyingAdministratorInformation
	StagePerformingVendorIDVerification
	StageAskingUserForConsent
	StageStoringEndpointID
	StageReadingCommissionerAdminFabricIndex
	StageCrossCheckingAdministratorIDs
	StageComplete
	StageError
)

// String is connectedhomeip's name of the stage (TrustVerification.h:143-169 at
// 043d5633, EnumToString).
func (s Stage) String() string {
	switch s {
	case StageIdle:
		return "IDLE"
	case StageVerifyingAdministratorInformation:
		return "VERIFYING_ADMINISTRATOR_INFORMATION"
	case StagePerformingVendorIDVerification:
		return "PERFORMING_VENDOR_ID_VERIFICATION_PROCEDURE"
	case StageAskingUserForConsent:
		return "ASKING_USER_FOR_CONSENT"
	case StageStoringEndpointID:
		return "STORING_ENDPOINT_ID"
	case StageReadingCommissionerAdminFabricIndex:
		return "READING_COMMISSIONER_ADMIN_FABRIC_INDEX"
	case StageCrossCheckingAdministratorIDs:
		return "CROSS_CHECKING_ADMINISTRATOR_IDS"
	case StageComplete:
		return "COMPLETE"
	case StageError:
		return "ERROR"
	}
	return "UNKNOWN"
}

// Result is the outcome of a stage, with connectedhomeip's values
// (TrustVerification.h:65-80 at 043d5633, TrustVerificationError). Its value 1,
// a stage still waiting for its callback, has no counterpart: a [Step] returns
// when its stage has ended.
type Result uint16

// The results.
const (
	Success                         Result = 0
	InvalidAdministratorEndpointID  Result = 100
	InvalidAdministratorFabricIndex Result = 101
	InvalidAdministratorCAT         Result = 102
	TrustVerificationDelegateNotSet Result = 103
	UserDeniedConsent               Result = 104
	VendorIDVerificationFailed      Result = 105
	ReadAdminAttributeFailed        Result = 106
	AdministratorIDMismatched       Result = 107
	InternalError                   Result = 200
)

// String is connectedhomeip's name of the result (TrustVerification.h:104-134 at
// 043d5633, EnumToString).
func (r Result) String() string {
	switch r {
	case Success:
		return "SUCCESS"
	case InvalidAdministratorEndpointID:
		return "INVALID_ADMINISTRATOR_ENDPOINT_ID"
	case InvalidAdministratorFabricIndex:
		return "INVALID_ADMINISTRATOR_FABRIC_INDEX"
	case InvalidAdministratorCAT:
		return "INVALID_ADMINISTRATOR_CAT"
	case TrustVerificationDelegateNotSet:
		return "TRUST_VERIFICATION_DELEGATE_NOT_SET"
	case UserDeniedConsent:
		return "USER_DENIED_CONSENT"
	case VendorIDVerificationFailed:
		return "VENDOR_ID_VERIFICATION_FAILED"
	case ReadAdminAttributeFailed:
		return "READ_ADMIN_ATTRIBUTE_FAILED"
	case AdministratorIDMismatched:
		return "ADMINISTRATOR_ID_MISMATCHED"
	case InternalError:
		return "INTERNAL_ERROR"
	}
	return "UNKNOWN_ERROR"
}

// Failure is a trust verification that ended at a stage with a result
// other than Success.
type Failure struct {
	Stage  Stage
	Result Result
}

// Error implements error.
func (f Failure) Error() string {
	return fmt.Sprintf("jcm: trust verification failed at %s: %s", f.Stage, f.Result)
}

// Step is one stage of a trust verification.
type Step struct {
	Stage Stage
	// Do runs the stage and returns its result. The error is what lies
	// behind a result other than Success, nil where the result says it all;
	// an error with Success fails the stage with InternalError.
	Do func(ctx context.Context) (Result, error)
}

// Run runs steps in their order and stops at the first whose result is not
// Success: its error is then a [Failure] with that stage and result, joined
// with the error the step gave. nil is a verification every step of which
// succeeded; one without steps verified nothing and is an InternalError at
// StageError.
//
// progress, when set, hears each stage as it ends, the failed one included,
// and around them StageIdle at the start and StageComplete at the end of a
// success. The order of the reports is connectedhomeip's
// (TrustVerification.cpp:45-76 at 043d5633, TrustVerificationStageFinished).
func Run(ctx context.Context, steps []Step, progress func(Stage, Result)) error {
	report := func(s Stage, r Result) {
		if progress != nil {
			progress(s, r)
		}
	}
	report(StageIdle, Success)
	if len(steps) == 0 {
		report(StageError, InternalError)
		return Failure{Stage: StageError, Result: InternalError}
	}
	for _, s := range steps {
		result, cause := s.Do(ctx)
		if result == Success && cause != nil {
			result = InternalError
		}
		report(s.Stage, result)
		if result != Success {
			return errors.Join(Failure{Stage: s.Stage, Result: result}, cause)
		}
	}
	report(StageComplete, Success)
	return nil
}
