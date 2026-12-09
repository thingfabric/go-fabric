// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package im

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/tlv"
)

// StatusCodeError is the interface the dispatcher reads an IM status
// through: an error that implements it answers its status
// (endpoint/dispatcher.go classifyError); any other error answers
// FAILURE — the dispatcher reads no status out of an error's text.
//
// A cluster server does not declare a type of its own for it: it spells
// its status with cluster/spec's Errorf or ClusterErrorf (one typed
// status error, ADR 0026 principle 8) or with [UnsupportedCommandf]. The
// interface stays so that the dispatcher needs no import of the type
// that carries the status.
type StatusCodeError interface {
	MatterStatusCode() StatusCode
	Error() string
}

// MatterClusterStatusError extends [StatusCodeError] with the
// cluster-specific status (Matter §10.6.2.2 Table 53) an error carries
// beside its IM status. When the dispatcher finds it via errors.As and
// MatterClusterStatus reports one, it encodes StatusIB with both
// Status and ClusterStatus; without one, the IM status alone.
//
// Use case: AdministratorCommissioning §11.19.7.3 PAKEParameterError,
// FAILURE with the cluster status 0x03 — a server spells it with
// cluster/spec's ClusterErrorf.
type MatterClusterStatusError interface {
	StatusCodeError
	// MatterClusterStatus returns the cluster-specific status code to
	// embed in StatusIB.ClusterStatus per Matter Core Spec §10.6.2.2,
	// and whether the error carries one.
	MatterClusterStatus() (uint8, bool)
}

// StatusCode is a Matter Interaction Model status code per Core Spec
// §8.10 Table 96. Only the values that have a non-trivial mapping to
// our [Dispatcher] surface are spelled out — extending is a one-line
// constant addition.
type StatusCode uint8

// StatusCode values.
const (
	StatusSuccess               StatusCode = 0x00
	StatusFailure               StatusCode = 0x01
	StatusInvalidSubscription   StatusCode = 0x7d
	StatusUnsupportedAccess     StatusCode = 0x7e
	StatusUnsupportedEndpoint   StatusCode = 0x7f
	StatusInvalidAction         StatusCode = 0x80
	StatusUnsupportedCommand    StatusCode = 0x81
	StatusInvalidCommand        StatusCode = 0x85
	StatusUnsupportedAttribute  StatusCode = 0x86
	StatusConstraintError       StatusCode = 0x87
	StatusUnsupportedWrite      StatusCode = 0x88
	StatusResourceExhausted     StatusCode = 0x89
	StatusNotFound              StatusCode = 0x8b
	StatusInvalidDataType       StatusCode = 0x8d
	StatusUnsupportedRead       StatusCode = 0x8f
	StatusDataVersionMismatch   StatusCode = 0x92
	StatusTimeout               StatusCode = 0x94
	StatusBusy                  StatusCode = 0x9c
	StatusUnsupportedCluster    StatusCode = 0xc3
	StatusNeedsTimedInteraction StatusCode = 0xc6
	StatusUnsupportedEvent      StatusCode = 0xc7

	// Matter 1.4–1.5 additions per matter.js
	// packages/types/src/globals/Status.ts (HEAD 2025-05).
	StatusUnsupportedNode           StatusCode = 0x9b
	StatusAccessRestricted          StatusCode = 0x9d
	StatusPathsExhausted            StatusCode = 0xc8
	StatusTimedRequestMismatch      StatusCode = 0xc9
	StatusFailsafeRequired          StatusCode = 0xca
	StatusInvalidInState            StatusCode = 0xcb
	StatusNoCommandResponse         StatusCode = 0xcc
	StatusTermsAndConditionsChanged StatusCode = 0xcd
	StatusMaintenanceRequired       StatusCode = 0xce
	StatusDynamicConstraintError    StatusCode = 0xcf
	StatusAlreadyExists             StatusCode = 0xd0
	StatusInvalidTransportType      StatusCode = 0xd1
)

// unsupportedCommandError is the typed carrier for "this cluster does
// not implement that command". Cluster servers return it from the
// default branch of MatterInvoke so the dispatcher maps the failure to
// UnsupportedCommand (0x81) by type rather than by matching prose in the
// error message — a controller probing an optional command must see
// 0x81, not FAILURE (0x01), which reads as a device fault.
type unsupportedCommandError struct{ msg string }

func (e unsupportedCommandError) Error() string { return e.msg }

// MatterStatusCode implements [StatusCodeError].
func (unsupportedCommandError) MatterStatusCode() StatusCode { return StatusUnsupportedCommand }

// Is makes every [UnsupportedCommandf] value match [ErrUnsupportedCommand]
// under errors.Is regardless of its message.
func (unsupportedCommandError) Is(target error) bool {
	_, ok := target.(unsupportedCommandError)
	return ok
}

// ErrUnsupportedCommand is the sentinel [UnsupportedCommandf] values
// match under errors.Is. Matter §10.6.7.4 UnsupportedCommand (0x81).
var ErrUnsupportedCommand StatusCodeError = unsupportedCommandError{"im: unsupported command"}

// UnsupportedCommandf builds an error that carries the message verbatim
// and maps to [StatusUnsupportedCommand]. Use it in the default branch
// of a cluster server's MatterInvoke.
func UnsupportedCommandf(format string, args ...any) error {
	return unsupportedCommandError{msg: fmt.Sprintf(format, args...)}
}

// String returns a short label for diagnostics; not part of the wire
// format.
func (s StatusCode) String() string {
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
// value (0x00). Used at every Dispatcher boundary to short-circuit
// error paths.
func (s StatusCode) IsSuccess() bool { return s == StatusSuccess }

// StatusIB tag numbers (Matter Core Spec §10.6.2).
const (
	tagStatusIBStatus        uint8 = 0
	tagStatusIBClusterStatus uint8 = 1
)

// StatusIB is the Status Information Block — the Matter-level
// (status, cluster-status) tuple that rides inside Read / Write /
// Invoke responses.
type StatusIB struct {
	Status           StatusCode
	ClusterStatus    uint8
	HasClusterStatus bool
}

// Errors.
var (
	// ErrInvalidStatusIB surfaces when a TLV-encoded StatusIB is
	// malformed — wrong container type, missing required field.
	ErrInvalidStatusIB = errors.New("im: invalid StatusIB")
)

// MarshalTLV encodes s as a StatusIB (Structure with two context tags).
func (s StatusIB) MarshalTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.PutUint(tlv.ContextTag(tagStatusIBStatus), uint64(s.Status))
	if s.HasClusterStatus {
		enc.PutUint(tlv.ContextTag(tagStatusIBClusterStatus), uint64(s.ClusterStatus))
	}
	_ = enc.EndContainer()
}

// statusIBField returns a StatusIB's Status or ClusterStatus: an unsigned
// integer of at most 8 bits. A wider value is refused, never masked — a
// masked 0x100 would read as Success. chip refuses it the same way
// (src/app/MessageDef/StatusIB.cpp:55-60 with
// src/lib/core/TLVReader.cpp:204-214 at 6170af84,
// CHIP_ERROR_INVALID_INTEGER_VALUE); matter.js reads both as a 32-bit enum
// (packages/types/src/protocol/types/TlvStatus.ts:15-16,
// packages/types/src/tlv/TlvNumber.ts:303 at db91886c) and keeps the
// number, which the 8-bit [StatusCode] cannot.
func statusIBField(el tlv.Element) (uint8, error) {
	return uint8Field(el)
}

// UnmarshalStatusIBTLV decodes a StatusIB from the next element in
// the decoder.
func UnmarshalStatusIBTLV(dec *tlv.Decoder) (StatusIB, error) {
	open, err := dec.Next()
	if err != nil {
		return StatusIB{}, err
	}
	if !open.IsContainer || open.Type != tlv.TypeStructure {
		return StatusIB{}, fmt.Errorf("%w: expected struct, got 0x%02X", ErrInvalidStatusIB, open.Type)
	}
	var sib StatusIB
	sawStatus := false
	for {
		el, err := dec.Next()
		if err != nil {
			return StatusIB{}, fmt.Errorf("%w: %w", ErrInvalidStatusIB, err)
		}
		if el.IsEndContainer {
			if !sawStatus {
				return StatusIB{}, fmt.Errorf("%w: missing Status", ErrInvalidStatusIB)
			}
			return sib, nil
		}
		if err := contextMember(el); err != nil {
			return StatusIB{}, fmt.Errorf("%w: %w", ErrInvalidStatusIB, err)
		}
		switch uint8(el.Tag.Number & 0xFF) {
		case tagStatusIBStatus:
			status, err := statusIBField(el)
			if err != nil {
				return StatusIB{}, fmt.Errorf("%w: %w", ErrInvalidStatusIB, err)
			}
			sib.Status = StatusCode(status)
			sawStatus = true
		case tagStatusIBClusterStatus:
			if sib.ClusterStatus, err = statusIBField(el); err != nil {
				return StatusIB{}, fmt.Errorf("%w: %w", ErrInvalidStatusIB, err)
			}
			sib.HasClusterStatus = true
		default:
			if err := skipField(dec, el); err != nil {
				return StatusIB{}, fmt.Errorf("%w: %w", ErrInvalidStatusIB, err)
			}
		}
	}
}
