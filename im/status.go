// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/contract"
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
	MatterStatusCode() contract.Status
	Error() string
}

// StatusOf is the status err answers with: the one it carries
// ([StatusCodeError]), FAILURE for an error that carries none.
func StatusOf(err error) contract.Status {
	if sce, ok := errors.AsType[StatusCodeError](err); ok {
		return sce.MatterStatusCode()
	}
	return contract.StatusFailure
}

// MatterClusterStatusError extends [StatusCodeError] with the
// cluster-specific status (Matter §10.6.17) an error carries
// beside its IM status. When the dispatcher finds it via errors.As and
// MatterClusterStatus reports one, it encodes StatusIB with both
// Status and ClusterStatus; without one, the IM status alone.
//
// Use case: AdministratorCommissioning §11.19.6.1 PAKEParameterError,
// FAILURE with the cluster status 0x03 — a server spells it with
// cluster/spec's ClusterErrorf.
type MatterClusterStatusError interface {
	StatusCodeError
	// MatterClusterStatus returns the cluster-specific status code to
	// embed in StatusIB.ClusterStatus per Matter Core Spec §10.6.17,
	// and whether the error carries one.
	MatterClusterStatus() (uint8, bool)
}

// unsupportedCommandError is the typed carrier for "this cluster does
// not implement that command". Cluster servers return it from the
// default branch of MatterInvoke so the dispatcher maps the failure to
// UnsupportedCommand (0x81) by type rather than by matching prose in the
// error message — a controller probing an optional command must see
// 0x81, not FAILURE (0x01), which reads as a device fault.
type unsupportedCommandError struct{ msg string }

func (e unsupportedCommandError) Error() string { return e.msg }

// MatterStatusCode implements [StatusCodeError].
func (unsupportedCommandError) MatterStatusCode() contract.Status {
	return contract.StatusUnsupportedCommand
}

// Is makes every [UnsupportedCommandf] value match [ErrUnsupportedCommand]
// under errors.Is regardless of its message.
func (unsupportedCommandError) Is(target error) bool {
	_, ok := target.(unsupportedCommandError)
	return ok
}

// ErrUnsupportedCommand is the sentinel [UnsupportedCommandf] values
// match under errors.Is. Matter §8.10.1 UnsupportedCommand (0x81).
var ErrUnsupportedCommand StatusCodeError = unsupportedCommandError{"im: unsupported command"}

// UnsupportedCommandf builds an error that carries the message verbatim
// and maps to [contract.StatusUnsupportedCommand]. Use it in the default branch
// of a cluster server's MatterInvoke.
func UnsupportedCommandf(format string, args ...any) error {
	return unsupportedCommandError{msg: fmt.Sprintf(format, args...)}
}

// StatusIB tag numbers (Matter Core Spec §10.6.17).
const (
	tagStatusIBStatus        uint8 = 0
	tagStatusIBClusterStatus uint8 = 1
)

// StatusIB is the Status Information Block — the Matter-level
// (status, cluster-status) tuple that rides inside Read / Write /
// Invoke responses.
type StatusIB struct {
	Status           contract.Status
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
// src/lib/core/TLVReader.cpp:207-217 at 043d5633,
// CHIP_ERROR_INVALID_INTEGER_VALUE); matter.js reads both as a 32-bit enum
// (packages/types/src/protocol/types/TlvStatus.ts:15-16,
// packages/types/src/tlv/TlvNumber.ts:303 at effbe2151) and keeps the
// number, which the 8-bit [contract.Status] cannot.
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
			sib.Status = contract.Status(status)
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
