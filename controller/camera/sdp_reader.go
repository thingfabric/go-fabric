// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"slices"
	"strconv"
	"strings"
)

// The reader takes from an SDP text what the camera policies ask of it, by the
// line forms of RFC 8866: the m-lines and, of the attributes, the direction,
// bundle-only, rtpmap and fmtp. It reads every text: an m-line, a direction or
// a codec it cannot read is kept as one that nothing can be sent for, and an
// attribute it does not know is passed over.

// sdpText is what the policies see of an SDP text.
type sdpText struct {
	// direction is the session's, for the sections without one of their own;
	// "" when it states none.
	direction string
	sections  []sdpSection
}

// sdpSection is one m-line with the attributes up to the next.
type sdpSection struct {
	// kind is the media type.
	kind string
	// unreadable is an m-line without a port or a protocol, or a direction
	// nobody can read. The section keeps its number, so that a direction can
	// still be written into it.
	unreadable bool
	port       uint16
	direction  string
	bundleOnly bool
	codecs     []payloadCodec
	parameters []payloadParameters
}

// payloadCodec is the codec a payload type stands for in its section.
type payloadCodec struct{ payload, codec string }

// payloadParameters are the format parameters of a payload type.
type payloadParameters struct{ payload, parameters string }

// readSDP reads a text. Its sections have the numbers withSectionDirections
// counts by.
func readSDP(text string) sdpText {
	var out sdpText
	unreadable := false // the session's direction
	for _, line := range splitSDPLines(text) {
		if value, ok := strings.CutPrefix(line.text, "m="); ok {
			out.sections = append(out.sections, readMediaLine(value))
			continue
		}
		a, ok := readAttribute(line.text)
		if !ok {
			continue
		}
		if n := len(out.sections); n > 0 {
			out.sections[n-1].add(a)
			continue
		}
		if d, ok := a.direction(); ok {
			out.direction = d
		} else if a.likeDirection() {
			unreadable = true
		}
	}
	if unreadable {
		// It would hold for the sections without one of their own.
		for i := range out.sections {
			s := &out.sections[i]
			s.unreadable = s.unreadable || s.direction == ""
		}
	}
	return out
}

// readMediaLine reads "<media> <port> <proto> …" (RFC 8866 §5.14). A port with
// a count of ports is not read: WebRTC has no such section.
func readMediaLine(value string) sdpSection {
	fields := strings.Split(value, " ")
	if len(fields) < 3 {
		return sdpSection{kind: strings.TrimRight(fields[0], " \t"), unreadable: true}
	}
	port, err := strconv.ParseUint(fields[1], 10, 16)
	return sdpSection{kind: fields[0], unreadable: err != nil, port: uint16(port)}
}

// add takes in an attribute of the section; one the policies do not ask for is
// passed over. The last direction counts.
func (s *sdpSection) add(a sdpAttribute) {
	if d, ok := a.direction(); ok {
		s.direction = d
		return
	}
	switch {
	case a.likeDirection():
		s.unreadable = true
	case a.is("bundle-only"):
		s.bundleOnly = true
	case a.name == "rtpmap":
		s.codecs = append(s.codecs, readRtpmap(a.value))
	case a.name == "fmtp":
		if payload, parameters, ok := cutPayload(a.value); ok {
			s.parameters = append(s.parameters, payloadParameters{payload, parameters})
		}
	}
}

// sdpAttribute is an a-line, "a=<name>" or "a=<name>:<value>" (RFC 8866 §5.13).
type sdpAttribute struct {
	name, value string
	hasValue    bool
}

// readAttribute reads a line as an attribute, false for another line. Blanks at
// its end are not part of it.
func readAttribute(line string) (sdpAttribute, bool) {
	text, ok := strings.CutPrefix(line, "a=")
	if !ok {
		return sdpAttribute{}, false
	}
	var a sdpAttribute
	a.name, a.value, a.hasValue = strings.Cut(strings.TrimRight(text, " \t"), ":")
	return a, true
}

// is reports whether a is the property name, which has no value.
func (a sdpAttribute) is(name string) bool { return a.name == name && !a.hasValue }

var sdpDirections = []string{"sendrecv", "sendonly", "recvonly", "inactive"}

// likeDirection reports that a begins like a direction. When it is none it may
// be a refusal somebody misspelled: it is not passed over as unknown.
func (a sdpAttribute) likeDirection() bool {
	return slices.ContainsFunc(sdpDirections, func(d string) bool { return strings.HasPrefix(a.name, d) })
}

// direction is the direction a states (RFC 8866 §6.7), its name being the whole
// word; false for another attribute.
func (a sdpAttribute) direction() (string, bool) {
	for _, d := range sdpDirections {
		if a.is(d) {
			return d, true
		}
	}
	return "", false
}

// readRtpmap reads "<payload> <encoding>/<clock rate>…" (RFC 8866 §6.6); the
// policies do not need the clock rate. A line without a payload type or an
// encoding stands for a codec without a name, which no camera has: passed over,
// it could leave the section without codecs, and that is open to any.
func readRtpmap(value string) payloadCodec {
	payload, mapped, ok := cutPayload(value)
	if !ok {
		return payloadCodec{payload: value}
	}
	encoding, _, _ := strings.Cut(mapped, "/")
	return payloadCodec{payload: payload, codec: strings.TrimRight(encoding, " \t")}
}

// cutPayload splits "<payload> <rest>" after a payload type, a decimal number.
func cutPayload(value string) (payload, rest string, ok bool) {
	payload, rest, ok = strings.Cut(value, " ")
	if !ok || payload == "" || strings.Trim(payload, "0123456789") != "" {
		return "", "", false
	}
	return payload, strings.TrimLeft(rest, " \t"), true
}
