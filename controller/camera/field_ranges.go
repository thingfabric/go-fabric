// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/cameraFieldRanges.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"errors"
	"fmt"
	"strconv"
	"unicode/utf16"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/schema"
)

// fieldRange is the inclusive range a numeric field takes. Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraFieldRanges.ts:11-14
// at 9df552b.
type fieldRange struct {
	min, max int64
}

// fieldRangeOf is a numeric field's range from the model: its constraint, with
// the type's width where the constraint states no ceiling. When the bound is
// the value of another field, as MinFrameRate's upper one is MaxFrameRate,
// only the device checks it. A type outside uint8, enum8, uint16 and uint32
// panics: the model is generated, so this is a build-time defect, as
// matterjs-server's InternalError at module load is.
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraFieldRanges.ts:16-22,
// :46-55 at 9df552b.
func fieldRangeOf(f *spec.Field) fieldRange {
	var typeMax int64
	switch {
	case f.Type.Kind == spec.KindUint && (f.Type.Bits == 8 || f.Type.Bits == 16 || f.Type.Bits == 32),
		f.Type.Kind == spec.KindEnum && f.Type.Bits == 8:
		typeMax = int64(1)<<f.Type.Bits - 1
	default:
		panic(fmt.Sprintf("camera: field %s has a scalar type without a range here: %s", f.Name, f.Type.Name))
	}
	r := fieldRange{min: 0, max: typeMax}
	if b := f.Constraint.Min; b.IsInt() {
		r.min = b.Int
	}
	if b := f.Constraint.Max; b.IsInt() {
		r.max = b.Int
	}
	return r
}

// requireField is the field name of fields, panicking when the model
// states none. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraFieldRanges.ts:24-31 at 9df552b.
func requireField(fields []spec.Field, owner, name string) *spec.Field {
	for i := range fields {
		if fields[i].Name == name {
			return &fields[i]
		}
	}
	panic(fmt.Sprintf("camera: the Matter model states no %s.%s", owner, name))
}

// commandFields are the fields of a request command of cluster, panicking
// when the model states no such command. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraFieldRanges.ts:57-63 at 9df552b.
func commandFields(cluster *spec.Cluster, name string) []spec.Field {
	for i := range cluster.Commands {
		if c := &cluster.Commands[i]; c.Name == name && c.Direction == spec.Request {
			return c.Fields
		}
	}
	panic(fmt.Sprintf("camera: the Matter model states no %s.%s", cluster.Name, name))
}

// maxOf is a field's length ceiling, panicking when the model states none.
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraFieldRanges.ts:65-71
// at 9df552b.
func maxOf(f *spec.Field) int {
	if !f.Constraint.Max.IsInt() {
		panic("camera: no maximum length in the model for field " + f.Name)
	}
	return int(f.Constraint.Max.Int)
}

// entryMaxOf is a list field's per-entry ceiling, panicking when the model
// states none. Mirrors matterjs-server
// packages/ws-controller/src/camera/cameraFieldRanges.ts:73-79 at 9df552b.
func entryMaxOf(f *spec.Field) int {
	if f.Constraint.Entry == nil || !f.Constraint.Entry.Max.IsInt() {
		panic("camera: no maximum entry length in the model for field " + f.Name)
	}
	return int(f.Constraint.Entry.Max.Int)
}

// cameraRanges are the ranges of the fields a camera request states, read
// from the model (§11.2.8.4 VideoStreamAllocate, §11.2.8.1
// AudioStreamAllocate, §11.2.6.7 VideoResolutionStruct). Mirrors
// matterjs-server packages/ws-controller/src/camera/cameraFieldRanges.ts:87-105
// at 9df552b.
type cameraRanges struct {
	resolutionWidth, resolutionHeight fieldRange
	minFrameRate, maxFrameRate        fieldRange
	minBitRate, maxBitRate            fieldRange
	channelCount, sampleRate          fieldRange
	audioBitRate                      fieldRange
	videoStreamID, audioStreamID      fieldRange
	snapshotStreamID                  fieldRange
	webRTCSessionID                   fieldRange
}

// cameraRangesAt reads the ranges from the definitions of p's version.
func cameraRangesAt(p *schema.VersionProfile) cameraRanges {
	avsm := csdef.Definition(p)
	res := csdef.VideoResolutionStructDef(p).Fields
	field := func(command, name string) fieldRange {
		return fieldRangeOf(requireField(commandFields(avsm, command), command, name))
	}
	return cameraRanges{
		resolutionWidth:  fieldRangeOf(requireField(res, "VideoResolutionStruct", "Width")),
		resolutionHeight: fieldRangeOf(requireField(res, "VideoResolutionStruct", "Height")),
		minFrameRate:     field("VideoStreamAllocate", "MinFrameRate"),
		maxFrameRate:     field("VideoStreamAllocate", "MaxFrameRate"),
		minBitRate:       field("VideoStreamAllocate", "MinBitRate"),
		maxBitRate:       field("VideoStreamAllocate", "MaxBitRate"),
		channelCount:     field("AudioStreamAllocate", "ChannelCount"),
		sampleRate:       field("AudioStreamAllocate", "SampleRate"),
		audioBitRate:     field("AudioStreamAllocate", "BitRate"),
		videoStreamID:    field("VideoStreamDeallocate", "VideoStreamId"),
		audioStreamID:    field("AudioStreamDeallocate", "AudioStreamId"),
		snapshotStreamID: field("SnapshotStreamDeallocate", "SnapshotStreamId"),
		webRTCSessionID:  fieldRangeOf(requireField(commandFields(wpdef.Definition(p), "EndSession"), "EndSession", "WebRtcSessionId")),
	}
}

// iceLimits are the bounds of an ICE server list, for both offer commands
// (§11.4.5.3 ICEServerStruct, §11.5.6.3 ProvideOffer).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/cameraFieldRanges.ts:107-125
// at 9df552b.
type iceLimits struct {
	maxServers, maxTransportPolicyLength int
	maxUrls, maxURLLength                int
	maxUsernameLength                    int
	maxCredentialLength                  int
	caid                                 fieldRange
}

// iceLimitsAt reads the limits from the definitions of p's version.
func iceLimitsAt(p *schema.VersionProfile) iceLimits {
	offer := commandFields(wpdef.Definition(p), "ProvideOffer")
	server := wpdef.ICEServerStructDef(p).Fields
	urls := requireField(server, "ICEServerStruct", "Urls")
	return iceLimits{
		maxServers:               maxOf(requireField(offer, "ProvideOffer", "IceServers")),
		maxTransportPolicyLength: maxOf(requireField(offer, "ProvideOffer", "IceTransportPolicy")),
		maxUrls:                  maxOf(urls),
		maxURLLength:             entryMaxOf(urls),
		maxUsernameLength:        maxOf(requireField(server, "ICEServerStruct", "Username")),
		maxCredentialLength:      maxOf(requireField(server, "ICEServerStruct", "Credential")),
		caid:                     fieldRangeOf(requireField(server, "ICEServerStruct", "Caid")),
	}
}

// argumentError refuses a caller's argument: matterjs-server's
// ServerError.invalidArguments, error 8 on its wire. Its text is the
// refusal as matterjs-server words it.
type argumentError struct {
	msg string
	// also is a further sentinel the refusal matches (nil: none).
	also error
}

func (e *argumentError) Error() string { return e.msg }

// Is makes every refusal of an argument [ErrInvalidArgument], and one with
// a further sentinel that one too.
func (e *argumentError) Is(target error) bool {
	return target == ErrInvalidArgument || (e.also != nil && target == e.also)
}

// ErrInvalidArgument is matterjs-server's error 8: a caller's argument the
// controller refuses before anything reaches a camera. Every such refusal
// matches it with errors.Is; its text names the argument.
var ErrInvalidArgument = errors.New("camera: invalid argument")

// invalidArguments is an argumentError with a formatted text.
func invalidArguments(format string, args ...any) error {
	return &argumentError{msg: fmt.Sprintf(format, args...)}
}

// rangeText words a range for a refusal. Mirrors matterjs-server
// packages/ws-controller/src/camera/wireArgumentChecks.ts:29-31 at 9df552b.
func rangeText(r fieldRange) string {
	return "an integer between " + strconv.FormatInt(r.min, 10) + " and " + strconv.FormatInt(r.max, 10)
}

// jsLength is a string's length as JavaScript counts it: UTF-16 code
// units. Only a bound of matterjs-server's own (client_session_key) counts
// it; a Matter string field's bound counts bytes (spec.StringLength).
func jsLength(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}
