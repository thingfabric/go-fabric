// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "encoding/json"

// Fit shortens r until its JSON — indented, as [Report.JSON] writes it —
// is at most limit bytes (≤ 0 is [MaxBytes]). It drops entries from the
// middle of the log, then of the messages and then of a camera session's
// signals — the first entries show how the attempt began, the last how it
// ended — then the host's sections, then the steps' data, and names each cut in r.Truncated, adding to a
// cut a recorder made before. A report still over the limit after every
// cut carries the cut "over-limit" with its excess in bytes: it is never
// given up on silently. Fit reports whether it cut anything.
func (r *Report) Fit(limit int) bool {
	if limit <= 0 {
		limit = MaxBytes
	}
	cut := false
	for {
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil || len(b) <= limit {
			return cut
		}
		over := len(b) - limit
		switch {
		case len(r.Log) > 2 && logBytes(r.Log) >= over/2:
			r.Log = dropMiddle(r, "log", r.Log, over, recordBytes)
		case len(r.Messages) > 2:
			r.Messages = dropMiddle(r, "messages", r.Messages, over, func(Message) int { return messageBytes })
		case len(r.Log) > 2:
			r.Log = dropMiddle(r, "log", r.Log, over, recordBytes)
		case r.Camera != nil && len(r.Camera.Signals) > 2:
			r.Camera.Signals = dropMiddle(r, "camera.signals", r.Camera.Signals, over, signalBytes)
		case len(r.Sections) > 0:
			r.noteTruncated("sections", len(r.Sections))
			r.Sections = nil
		case r.dropStepData():
		default:
			r.noteTruncated("over-limit", over)
			return true
		}
		cut = true
	}
}

// dropStepData removes the steps' data, last step first, one per call,
// noting it; it reports whether there was any.
func (r *Report) dropStepData() bool {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Data != nil {
			r.Steps[i].Data = nil
			r.noteTruncated("step-data", 1)
			return true
		}
	}
	return false
}

// messageBytes is about one message's JSON.
const messageBytes = 420

// signalBytes is a camera signal's size in a report's indented JSON.
func signalBytes(s CameraSignal) int {
	b, err := json.MarshalIndent(s, "      ", "  ")
	if err != nil {
		return messageBytes
	}
	return len(b)
}

func recordBytes(l LogRecord) int {
	n := 80 + len(l.Message)
	for _, a := range l.Attrs {
		n += 24 + len(a.Key) + len(a.Value)
	}
	return n
}

func logBytes(log []LogRecord) int {
	n := 0
	for _, l := range log {
		n += recordBytes(l)
	}
	return n
}

// dropMiddle removes from the middle of list at least over bytes (by
// size), at least one entry and never the first or the last, and counts
// them under section in r.Truncated.
func dropMiddle[T any](r *Report, section string, list []T, over int, size func(T) int) []T {
	mid := len(list) / 2
	lo, hi := mid, mid
	freed := 0
	for freed < over && (lo > 1 || hi < len(list)-1) {
		if lo > 1 {
			lo--
			freed += size(list[lo])
		}
		if freed < over && hi < len(list)-1 {
			freed += size(list[hi])
			hi++
		}
	}
	if hi == lo {
		hi = lo + 1
	}
	r.noteTruncated(section, hi-lo)
	return append(list[:lo:lo], list[hi:]...)
}

// noteTruncated adds n dropped entries of section to r.Truncated.
func (r *Report) noteTruncated(section string, n int) {
	for i := range r.Truncated {
		if r.Truncated[i].Section == section {
			r.Truncated[i].Dropped += n
			return
		}
	}
	r.Truncated = append(r.Truncated, Truncation{Section: section, Dropped: n})
}

// NoteTruncated adds n entries of section that a recorder dropped before
// they reached the report — its own bound on what it keeps while the
// attempt runs.
func (r *Report) NoteTruncated(section string, n int) {
	if n > 0 {
		r.noteTruncated(section, n)
	}
}

// MessageName is the name of a Secure Channel or Interaction Model
// message, "" for another.
func MessageName(protocolID uint16, opcode uint8) string {
	switch protocolID {
	case 0x0000:
		return secureChannelNames[opcode]
	case 0x0001:
		return interactionNames[opcode]
	case 0x0002:
		return "BDX"
	}
	return ""
}

var secureChannelNames = map[uint8]string{
	0x00: "MsgCounterSyncReq", 0x01: "MsgCounterSyncRsp", 0x10: "StandaloneAck",
	0x20: "PBKDFParamRequest", 0x21: "PBKDFParamResponse", 0x22: "Pake1", 0x23: "Pake2", 0x24: "Pake3",
	0x30: "Sigma1", 0x31: "Sigma2", 0x32: "Sigma3", 0x33: "Sigma2Resume", 0x40: "StatusReport", 0x50: "ICDCheckIn",
}

var interactionNames = map[uint8]string{
	0x01: "StatusResponse", 0x02: "ReadRequest", 0x03: "SubscribeRequest", 0x04: "SubscribeResponse",
	0x05: "ReportData", 0x06: "WriteRequest", 0x07: "WriteResponse", 0x08: "InvokeRequest",
	0x09: "InvokeResponse", 0x0a: "TimedRequest",
}
