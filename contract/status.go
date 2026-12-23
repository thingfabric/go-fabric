// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "fmt"

// Status is a Matter Interaction Model status code per Core Spec §8.10
// Table 96 — the one type of the module for it: a [StatusError] carries
// it, the Interaction Model encodes it in a StatusIB, and a client reads
// it back from one. Only the values that have a non-trivial mapping to
// the module's dispatcher surface are spelled out — extending is a
// one-line constant addition.
type Status uint8

// Status values.
const (
	StatusSuccess               Status = 0x00
	StatusFailure               Status = 0x01
	StatusInvalidSubscription   Status = 0x7d
	StatusUnsupportedAccess     Status = 0x7e
	StatusUnsupportedEndpoint   Status = 0x7f
	StatusInvalidAction         Status = 0x80
	StatusUnsupportedCommand    Status = 0x81
	StatusInvalidCommand        Status = 0x85
	StatusUnsupportedAttribute  Status = 0x86
	StatusConstraintError       Status = 0x87
	StatusUnsupportedWrite      Status = 0x88
	StatusResourceExhausted     Status = 0x89
	StatusNotFound              Status = 0x8b
	StatusInvalidDataType       Status = 0x8d
	StatusUnsupportedRead       Status = 0x8f
	StatusDataVersionMismatch   Status = 0x92
	StatusTimeout               Status = 0x94
	StatusBusy                  Status = 0x9c
	StatusUnsupportedCluster    Status = 0xc3
	StatusNeedsTimedInteraction Status = 0xc6
	StatusUnsupportedEvent      Status = 0xc7

	// Matter 1.4–1.5 additions per matter.js
	// packages/types/src/globals/Status.ts:147-256 at effbe2151.
	StatusUnsupportedNode           Status = 0x9b
	StatusAccessRestricted          Status = 0x9d
	StatusPathsExhausted            Status = 0xc8
	StatusTimedRequestMismatch      Status = 0xc9
	StatusFailsafeRequired          Status = 0xca
	StatusInvalidInState            Status = 0xcb
	StatusNoCommandResponse         Status = 0xcc
	StatusTermsAndConditionsChanged Status = 0xcd
	StatusMaintenanceRequired       Status = 0xce
	StatusDynamicConstraintError    Status = 0xcf
	StatusAlreadyExists             Status = 0xd0
	StatusInvalidTransportType      Status = 0xd1
)

// String returns a short label for diagnostics; not part of the wire
// format.
func (s Status) String() string {
	switch s {
	case StatusSuccess:
		return "Success"
	case StatusFailure:
		return "Failure"
	case StatusUnsupportedAttribute:
		return "UnsupportedAttribute"
	case StatusUnsupportedCommand:
		return "UnsupportedCommand"
	case StatusUnsupportedCluster:
		return "UnsupportedCluster"
	case StatusUnsupportedEndpoint:
		return "UnsupportedEndpoint"
	case StatusUnsupportedWrite:
		return "UnsupportedWrite"
	case StatusUnsupportedRead:
		return "UnsupportedRead"
	case StatusInvalidAction:
		return "InvalidAction"
	case StatusInvalidCommand:
		return "InvalidCommand"
	case StatusConstraintError:
		return "ConstraintError"
	case StatusResourceExhausted:
		return "ResourceExhausted"
	case StatusBusy:
		return "Busy"
	case StatusTimeout:
		return "Timeout"
	default:
		return fmt.Sprintf("Status(0x%02X)", uint8(s))
	}
}

// IsSuccess reports whether the status code is the canonical success
// value (0x00). Used at every dispatcher boundary to short-circuit
// error paths.
func (s Status) IsSuccess() bool { return s == StatusSuccess }

// StatusError is a host handler's refusal with a Matter Interaction Model
// status: an OnWrite veto, a Handle<Command> handler, a cluster server's
// MatterWrite or MatterInvoke returns it (or wraps it) and the controller
// receives Status — and ClusterStatus when set — in place of FAILURE,
// which any other error answers. matter.js's StatusResponseError, which a
// behaviour throws to answer with a status of its own choice
// (packages/types/src/common/StatusResponseError.ts:18-25 at effbe2151,
// code and clusterCode).
//
// Status is the IM status code ([Status], Matter Core §8.10.1):
// [StatusTimeout] for an answer the host could not give in time,
// [StatusConstraintError], [StatusBusy], [StatusFailure] with
// ClusterStatus for a cluster-specific status, and the others declared
// above. A StatusError with status 0 (Success) answers FAILURE: an error
// never answers Success.
type StatusError struct {
	// Status is the IM status code.
	Status Status
	// ClusterStatus is the cluster-specific status; nil sends none.
	ClusterStatus *uint8
	// Message is the error text for the host's logs; it is not sent.
	Message string
}

// Error renders the status and the message.
func (e StatusError) Error() string {
	s := fmt.Sprintf("matter status 0x%02X", uint8(e.Status))
	if e.ClusterStatus != nil {
		s += fmt.Sprintf(", cluster status 0x%02X", *e.ClusterStatus)
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	return s
}
