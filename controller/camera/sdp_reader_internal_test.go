// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"reflect"
	"strings"
	"testing"
)

// TestReadSDPLineForms: what the policies take from each form of a line, and
// what a line outside the forms of RFC 8866 comes to.
func TestReadSDPLineForms(t *testing.T) {
	t.Parallel()
	const video = "m=video 9 UDP/TLS/RTP/SAVPF 96"
	section := func(edit func(*sdpSection)) sdpText {
		s := sdpSection{kind: "video", port: 9}
		edit(&s)
		return sdpText{sections: []sdpSection{s}}
	}
	nothing := section(func(*sdpSection) {})
	unreadable := section(func(s *sdpSection) { s.unreadable = true })
	direction := func(d string) sdpText { return section(func(s *sdpSection) { s.direction = d }) }
	codec := func(payload, codec string) sdpText {
		return section(func(s *sdpSection) { s.codecs = []payloadCodec{{payload, codec}} })
	}
	parameters := func(payload, text string) sdpText {
		return section(func(s *sdpSection) { s.parameters = []payloadParameters{{payload, text}} })
	}
	line := func(s sdpSection) sdpText { return sdpText{sections: []sdpSection{s}} }
	for name, c := range map[string]struct {
		text string
		want sdpText
	}{
		// The m-line.
		"a port without formats": {"m=audio 9 RTP/AVP", line(sdpSection{kind: "audio", port: 9})},
		"port 0 with a zero":     {"m=audio 00 RTP/AVP 0", line(sdpSection{kind: "audio"})},
		// Kept with its kind, so that its direction can still be rewritten.
		"no port":                 {"m=audio", line(sdpSection{kind: "audio", unreadable: true})},
		"no port, but the blanks": {"m=audio  RTP/AVP 0", line(sdpSection{kind: "audio", unreadable: true})},
		"a port out of range":     {"m=audio 65536 RTP/AVP 0", line(sdpSection{kind: "audio", unreadable: true, port: 65535})},
		"a count of ports":        {"m=audio 9/2 RTP/AVP 0", line(sdpSection{kind: "audio", unreadable: true})},
		"another line":            {"M=audio 9 RTP/AVP 0\nm audio 9", sdpText{}},

		// The direction is the whole word: one that only begins like it could
		// have meant a refusal, so nothing is sent for its section.
		"a direction":               {video + "\na=recvonly", direction("recvonly")},
		"a direction and blanks":    {video + "\na=recvonly \t", direction("recvonly")},
		"the last direction":        {video + "\na=recvonly\na=inactive", direction("inactive")},
		"a longer word":             {video + "\na=recvonly-ish", unreadable},
		"a direction with a value":  {video + "\na=recvonly:1", unreadable},
		"a direction in upper case": {video + "\na=RECVONLY", nothing},
		"the session's direction":   {"a=sendonly\n" + video, sdpText{direction: "sendonly", sections: nothing.sections}},
		"the session's longer word": {"a=inactive-x\n" + video, unreadable},
		"the section's own instead": {"a=inactive-x\n" + video + "\na=recvonly", direction("recvonly")},

		"bundle-only":        {video + "\na=bundle-only", section(func(s *sdpSection) { s.bundleOnly = true })},
		"bundle-only longer": {video + "\na=bundle-only-ish", nothing},

		// An rtpmap without a codec that can be named still counts as one: a
		// section without codecs is open to any.
		"a codec":                    {video + "\na=rtpmap:96 H264/90000", codec("96", "H264")},
		"a codec without clock rate": {video + "\na=rtpmap:96 H264", codec("96", "H264")},
		"a codec's whole name":       {video + "\na=rtpmap:96 VP8+x/90000", codec("96", "VP8+x")},
		"a mapping without a codec":  {video + "\na=rtpmap:96", codec("96", "")},
		"a mapping of a word":        {video + "\na=rtpmap:x H264/90000", codec("x H264/90000", "")},
		"a session's codec":          {"a=rtpmap:96 H264/90000\n" + video, nothing},

		// Format parameters are the format's own text: all of it is handed on.
		"parameters":             {video + "\na=fmtp:96  max-fs=900;x=a|b", parameters("96", "max-fs=900;x=a|b")},
		"parameters after a tab": {video + "\na=fmtp:96 max-fs=900;\tmax-br=1", parameters("96", "max-fs=900;\tmax-br=1")},
		"parameters of a word":   {video + "\na=fmtp:x max-fs=900", nothing},
	} {
		if got := readSDP(c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// TestUnreadableSDPLinesOpenNothing: an offer's line that cannot be read makes
// no stream available that a readable one would not, and no audio of the client
// goes out behind it.
func TestUnreadableSDPLinesOpenNothing(t *testing.T) {
	t.Parallel()
	for _, mline := range []string{"m=audio", "m=audio  9 RTP/AVP 0", "m=audio 9/2 RTP/AVP 0", "m=audio 70000 RTP/AVP 0"} {
		offer := mline + "\na=sendrecv\n"
		got := parseSdpVideoConstraints(offer)
		if got.audio.state != mediaRefused {
			t.Errorf("%q: audio %+v, want it refused", mline, got.audio)
		}
		if muted := withoutTalkback(offer, got.sendingAudioSections); muted != mline+"\na=recvonly\n" {
			t.Errorf("%q without talkback is %q", mline, muted)
		}
	}
	const rtp = "m=audio 9 RTP/AVP 0\n"
	for _, c := range [][2]string{
		{rtp + "a=inactive-x\n", rtp + "a=inactive-x\na=recvonly\n"},
		{rtp + "a=sendrecv-x\n", rtp + "a=sendrecv-x\na=recvonly\n"},
		{rtp + "a=sendonly\na=recvonly:1\n", rtp + "a=inactive\na=recvonly:1\n"},
		{"a=inactive-x\n" + rtp, "a=inactive-x\n" + rtp + "a=recvonly\n"},
	} {
		got := parseSdpVideoConstraints(c[0])
		if got.audio.state != mediaRefused {
			t.Errorf("%q: audio %+v, want it refused", c[0], got.audio)
		}
		if muted := withoutTalkback(c[0], got.sendingAudioSections); muted != c[1] {
			t.Errorf("%q without talkback is %q, want %q", c[0], muted, c[1])
		}
	}
	got := parseSdpVideoConstraints("m=video 9 RTP/AVP 96\na=rtpmap:96\n")
	if decodable, _, stated := decodableVideoCodecs(&got); !stated || len(decodable) != 1 || decodable[0] != "" {
		t.Errorf("a section whose one codec cannot be read offers %q, %v; want a codec no camera has", decodable, stated)
	}
}

// FuzzSDPOffer: every text is read, and an offer without talkback keeps its
// sections and sends no audio.
func FuzzSDPOffer(f *testing.F) {
	f.Add("v=0\r\na=sendrecv\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\na=rtpmap:111 opus/48000/2\r\nm=video 0 UDP/TLS/RTP/SAVPF 96\r\na=bundle-only\r\na=fmtp:96 max-fs=900;max-fr=30\r\n")
	f.Add("m=audio 9 RTP/AVP 0\ra=sendonly\r\na=sendrecvx\n\nm=audio")
	f.Fuzz(func(t *testing.T, offer string) {
		read := parseSdpVideoConstraints(offer)
		muted := withoutTalkback(offer, read.sendingAudioSections)
		if again := parseSdpVideoConstraints(muted); len(again.sendingAudioSections) != 0 {
			t.Fatalf("%q without talkback still sends audio: %q", offer, muted)
		}
		if before, after := len(readSDP(offer).sections), len(readSDP(muted).sections); before != after {
			t.Fatalf("%q has %d sections, %d without talkback", offer, before, after)
		}
		if answer, _ := answerWithinOfferedDirections(offer, muted); strings.Count(answer, "m=") != strings.Count(offer, "m=") {
			t.Fatalf("the answer %q lost a section: %q", offer, answer)
		}
	})
}
