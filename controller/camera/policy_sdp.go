// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

// Structure: parallel to packages/ws-controller/src/camera/sdpConstraints.ts (matterjs-server) — pin lifts are followed function by function.

package camera

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"

	"thingfabric.dev/go-fabric/internal/ordered"
)

// ceiling is an upper bound an offer may state: a JavaScript number in
// matterjs-server, so a float64 here (H.265's max-fps divides by 100), and
// set only when the offer states it. 0 is a stated ceiling.
type ceiling struct {
	value float64
	set   bool
}

// stated is the ceiling v.
func stated(v float64) ceiling { return ceiling{value: v, set: true} }

// tighter keeps the smaller of two ceilings, either of which may be unset.
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:194-198
// at 0bd06f2.
func (c ceiling) tighter(o ceiling) ceiling {
	switch {
	case !c.set:
		return o
	case !o.set:
		return c
	default:
		return stated(math.Min(c.value, o.value))
	}
}

// videoCodecLimits join what an offer says of one codec in several records: of
// each value the least counts. In a record the level gives the values its
// parameters leave out (RFC 6184 §8.1, RFC 7798 §7.1).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:20-31
// at 0bd06f2.
type videoCodecLimits struct {
	maxPixels          ceiling
	maxPixelsPerSecond ceiling
	// maxFrameRate is per second. It comes from max-fr or, for H.265, from
	// max-fps (RFC 7741 §6.1, RFC 7798 §7.1).
	maxFrameRate ceiling
	maxBitRate   ceiling
}

// selectedVideoCodecLimits keep the codec's name with its limits, so a mix-up
// can be seen.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:33-36
// at 0bd06f2.
type selectedVideoCodecLimits struct {
	codec csdef.VideoCodecEnum
	videoCodecLimits
}

// dispositionState is what an offer says about one kind of media.
type dispositionState uint8

// The dispositions. Port 0 is a refusal (RFC 3264 §6); no direction means
// receiving (RFC 4566 §6).
const (
	mediaAbsent dispositionState = iota
	mediaRefused
	mediaNotReceiving
	mediaReceiving
)

// mediaDisposition is what the offer says on audio or on video. Two fields
// have a condition: codecs is nil if no receiving section names one, and
// direction is set for mediaNotReceiving only.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:38-48
// at 0bd06f2.
type mediaDisposition struct {
	state     dispositionState
	direction string
	codecs    []string
}

// sendingAudioSection is where the client's voice would come in.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:50-56
// at 0bd06f2.
type sendingAudioSection struct {
	// index counts the offer's sections of any kind, from 0.
	index int
	// direction is effectiveDirection's.
	direction string
}

// sdpVideoConstraints is what an SDP offer constrains. Mirrors
// matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:58-70
// at 0bd06f2.
type sdpVideoConstraints struct {
	video mediaDisposition
	audio mediaDisposition
	// sendingAudioSections is what withoutTalkback works on.
	sendingAudioSections []sendingAudioSection
	// limitsByCodec has the fmtp limits by codec name, in upper case.
	limitsByCodec map[string]videoCodecLimits
	// unreadableCeilingCodecs are not to be chosen. Deleting them from the
	// codec list instead could leave it empty, and empty is "any".
	unreadableCeilingCodecs map[string]bool
	// notices are what matterjs-server logs as notices while reading the
	// offer, for the caller to log.
	notices []string
}

// mediaRefusal tells whether the client's offer rules kind ("video" or
// "audio") out, and how. A missing section does (RFC 3264 §6), a missing offer
// does not.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:72-90
// at 0bd06f2.
func mediaRefusal(offer *sdpVideoConstraints, kind string) (mediaDisposition, bool) {
	if offer == nil {
		return mediaDisposition{}, false
	}
	d := offer.audio
	if kind == "video" {
		d = offer.video
	}
	if d.state == mediaReceiving {
		return mediaDisposition{}, false
	}
	return d, true
}

// receivableCodecs has an answer for a receiving disposition only. Ask
// mediaRefusal before it: nil alone does not say why.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:92-95
// at 0bd06f2.
func receivableCodecs(d mediaDisposition) []string {
	if d.state != mediaReceiving {
		return nil
	}
	return d.codecs
}

// fmtpValue reads one parameter of an fmtp config, in any case (RFC 8866
// §6.15, RFC 6838 §4.3).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:97-101
// at 0bd06f2.
func fmtpValue(params, key string) (string, bool) {
	pattern, ok := fmtpPatterns[key]
	if !ok {
		pattern = fmtpPattern(key)
	}
	m := pattern.FindStringSubmatch(params)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// fmtpPattern matches the parameter key of an fmtp config.
func fmtpPattern(key string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|;)\s*` + regexp.QuoteMeta(key) + `=([^;\s]+)`)
}

// fmtpPatterns are the patterns of the parameters the policies read,
// compiled once.
var fmtpPatterns = func() map[string]*regexp.Regexp {
	keys := []string{"profile-level-id", "level-id", "max-fs", "max-mbps", "max-fr", "max-lps", "max-lsr", "max-fps", maxBitRateParameter}
	patterns := make(map[string]*regexp.Regexp, len(keys))
	for _, k := range keys {
		patterns[k] = fmtpPattern(k)
	}
	return patterns
}()

// fmtpReading separates the three outcomes of reading an fmtp number. A caller
// may fall back to a default for a missing one, but not for one it cannot
// read.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:103-109
// at 0bd06f2.
type fmtpReading struct {
	present    bool
	unreadable bool
	value      float64
	raw        string
}

var digitsPattern = regexp.MustCompile(`^\d+$`)

// fmtpNumber reads one numeric fmtp parameter. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:111-120 at 0bd06f2.
func fmtpNumber(params, key string) fmtpReading {
	value, ok := fmtpValue(params, key)
	if !ok {
		return fmtpReading{}
	}
	if !digitsPattern.MatchString(value) {
		return fmtpReading{present: true, unreadable: true, raw: value}
	}
	n, _ := strconv.ParseFloat(value, 64) // digits only; an overlong one reads as +Inf, as Number does
	return fmtpReading{present: true, value: n, raw: value}
}

// statedNumber is a read reading's value as a ceiling.
func (r fmtpReading) statedNumber() ceiling {
	if !r.present || r.unreadable {
		return ceiling{}
	}
	return stated(r.value)
}

// maxBitRateParameter is the bit-rate parameter of both RFC 6184 §8.1 and
// RFC 7798 §7.1. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:131 at 0bd06f2.
const maxBitRateParameter = "max-br"

// codecFmtpParameters say under which names a codec's fmtp has its limits (RFC
// 6184 §8.1, RFC 7798 §7.1), and by what each is multiplied to give pixels or
// frames per second.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:133-144
// at 0bd06f2.
type codecFmtpParameters struct {
	levelName        string
	readLevel        func(string) (videoCodecLimits, bool)
	maxFrameSize     string
	maxSampleRate    string
	maxFrameRate     string
	pixelsPerUnit    float64
	frameRatePerUnit float64
}

// defaultFmtpParameters serve a codec that is not in the table: read like
// H.264, but nothing is concluded from a level.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:146-153
// at 0bd06f2.
var defaultFmtpParameters = codecFmtpParameters{
	maxFrameSize:     "max-fs",
	maxSampleRate:    "max-mbps",
	maxFrameRate:     "max-fr",
	pixelsPerUnit:    pixelsPerMacroblock,
	frameRatePerUnit: 1,
}

// frameRatePeriodSeconds turns H.265's max-fps into a rate (RFC 7798 §7.1).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:17-18
// at 0bd06f2.
const frameRatePeriodSeconds = 100

// fmtpParametersOf are the per-codec fmtp names. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:155-174 at 0bd06f2.
func fmtpParametersOf(codec string) codecFmtpParameters {
	switch codec {
	case "H264":
		p := defaultFmtpParameters
		p.levelName, p.readLevel = "profile-level-id", h264ProfileLevelIDLimits
		return p
	case "H265":
		return codecFmtpParameters{
			levelName:        "level-id",
			readLevel:        h265LevelIDLimits,
			maxFrameSize:     "max-lps",
			maxSampleRate:    "max-lsr",
			maxFrameRate:     "max-fps",
			pixelsPerUnit:    1,
			frameRatePerUnit: 1.0 / frameRatePeriodSeconds,
		}
	default:
		return defaultFmtpParameters
	}
}

// levelStatement reads the level out of a record, if it has one that can be
// read. The RFC's default for H.264, 42000A, is not put in for a missing one:
// at level 1 no 1080p stream would pass.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:176-192
// at 0bd06f2.
type levelStatement struct {
	read       bool
	unreadable bool
	limits     videoCodecLimits
	value      string
}

func statedLevel(p codecFmtpParameters, config string) levelStatement {
	if p.readLevel == nil {
		return levelStatement{}
	}
	value, ok := fmtpValue(config, p.levelName)
	if !ok {
		return levelStatement{}
	}
	limits, ok := p.readLevel(value)
	if !ok {
		return levelStatement{unreadable: true, value: value}
	}
	return levelStatement{read: true, limits: limits}
}

// tighten merges the limits of two payload types.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:200-213
// at 0bd06f2.
func tighten(into map[string]videoCodecLimits, codec string, limits videoCodecLimits) {
	known := into[codec]
	into[codec] = videoCodecLimits{
		maxPixels:          known.maxPixels.tighter(limits.maxPixels),
		maxPixelsPerSecond: known.maxPixelsPerSecond.tighter(limits.maxPixelsPerSecond),
		maxFrameRate:       known.maxFrameRate.tighter(limits.maxFrameRate),
		maxBitRate:         known.maxBitRate.tighter(limits.maxBitRate),
	}
}

// mediaSections gathers the sections of one kind. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:215-221 at 0bd06f2.
type mediaSections struct {
	receiving bool
	// notReceiving is for the refusal's text: the direction that kept the
	// first live section from receiving.
	notReceiving string
	refused      bool
	codecs       []string
}

// disposition sums up the sections of one kind, by the most willing.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:223-232
// at 0bd06f2.
func (s *mediaSections) disposition() mediaDisposition {
	switch {
	case s.receiving:
		if len(s.codecs) == 0 {
			return mediaDisposition{state: mediaReceiving}
		}
		return mediaDisposition{state: mediaReceiving, codecs: s.codecs}
	case s.notReceiving != "":
		return mediaDisposition{state: mediaNotReceiving, direction: s.notReceiving}
	case s.refused:
		return mediaDisposition{state: mediaRefused}
	default:
		return mediaDisposition{state: mediaAbsent}
	}
}

// decodableVideoCodecs splits the offer's receivable video codecs into
// those whose ceilings it can read and those it cannot; ok false when the
// offer names no video codec to narrow by. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:234-243 at 0bd06f2.
func decodableVideoCodecs(sdp *sdpVideoConstraints) (decodable, unreadable []string, ok bool) {
	offered := receivableCodecs(sdp.video)
	if offered == nil {
		return nil, nil, false
	}
	decodable, unreadable = []string{}, []string{}
	for _, name := range offered {
		if sdp.unreadableCeilingCodecs[name] {
			unreadable = append(unreadable, name)
		} else {
			decodable = append(decodable, name)
		}
	}
	return decodable, unreadable, true
}

// videoCodecLimitsOf picks codec's limits out of the offer's.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:245-249
// at 0bd06f2.
func videoCodecLimitsOf(sdp *sdpVideoConstraints, codec csdef.VideoCodecEnum) selectedVideoCodecLimits {
	out := selectedVideoCodecLimits{codec: codec}
	if sdp != nil {
		out.videoCodecLimits = sdp.limitsByCodec[VideoCodecName(codec)]
	}
	return out
}

// parseSdpVideoConstraints reads an offer for what the client can receive and
// decode; none of it is a wish. matterjs-server catches an unparseable offer;
// parseSDP reads every input, and an offer with no media line reads as absent
// for both kinds.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:251-359
// at 0bd06f2.
func parseSdpVideoConstraints(sdp string) sdpVideoConstraints {
	out := sdpVideoConstraints{
		limitsByCodec:           map[string]videoCodecLimits{},
		unreadableCeilingCodecs: map[string]bool{},
	}
	var video, audio mediaSections
	parsed := parseSDP(sdp)
	for index, media := range parsed.media {
		var sections *mediaSections
		switch media.mediaType {
		case "video":
			sections = &video
		case "audio":
			sections = &audio
		default:
			continue
		}
		// With a=bundle-only a port of 0 refuses nothing: the section uses the
		// transport of its bundle (RFC 8843 §7.1.2).
		if media.port == "0" && !media.bundleOnly {
			sections.refused = true
			continue
		}
		// See effectiveDirection.
		direction := effectiveDirection(media.direction, parsed.direction)
		if media.mediaType == "audio" && (direction == "sendonly" || direction == "sendrecv") {
			out.sendingAudioSections = append(out.sendingAudioSections, sendingAudioSection{index: index, direction: direction})
		}
		if direction == "sendonly" || direction == "inactive" {
			if sections.notReceiving == "" {
				sections.notReceiving = direction
			}
			continue
		}
		sections.receiving = true
		var codecsByPayload ordered.Map[string, string]
		for _, entry := range media.rtp {
			codecsByPayload.Set(entry.payload, strings.ToUpper(entry.codec))
		}
		for codec := range codecsByPayload.Values() {
			if !slices.Contains(sections.codecs, codec) {
				sections.codecs = append(sections.codecs, codec)
			}
		}
		if media.mediaType == "video" {
			out.readVideoFmtp(media.fmtp, &codecsByPayload)
		}
	}
	out.video = video.disposition()
	out.audio = audio.disposition()
	return out
}

// readVideoFmtp folds the a=fmtp records of one receiving video section
// into the per-codec limits. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:299-348 at 0bd06f2.
func (out *sdpVideoConstraints) readVideoFmtp(records []sdpFmtp, codecsByPayload *ordered.Map[string, string]) {
	for _, entry := range records {
		codec, ok := codecsByPayload.Get(entry.payload)
		// A payload type without an a=rtpmap line is a static one, and none of
		// the codecs to choose from has such a type.
		if !ok {
			continue
		}
		p := fmtpParametersOf(codec)
		level := statedLevel(p, entry.config)
		if level.unreadable {
			out.unreadableCeilingCodecs[codec] = true
			out.notices = append(out.notices, "The offer's "+codec+" parameter "+p.levelName+"="+level.value+
				" names an unknown level, so "+codec+" cannot be used with this offer")
			continue
		}
		names := []string{p.maxFrameSize, p.maxSampleRate, p.maxFrameRate, maxBitRateParameter}
		readings := make([]fmtpReading, len(names))
		for i, name := range names {
			readings[i] = fmtpNumber(entry.config, name)
		}
		if i := slices.IndexFunc(readings, func(r fmtpReading) bool { return r.unreadable }); i >= 0 {
			// The level must not fill in for it.
			out.unreadableCeilingCodecs[codec] = true
			out.notices = append(out.notices, "The offer's "+codec+" parameter "+names[i]+"="+readings[i].raw+
				" is not a readable limit, so "+codec+" cannot be used with this offer")
			continue
		}
		limits := videoCodecLimits{}
		if level.read {
			limits = level.limits
			limits.maxFrameRate = ceiling{}
		}
		if r := readings[0].statedNumber(); r.set {
			limits.maxPixels = stated(r.value * p.pixelsPerUnit)
		}
		if r := readings[1].statedNumber(); r.set {
			limits.maxPixelsPerSecond = stated(r.value * p.pixelsPerUnit)
		}
		if r := readings[2].statedNumber(); r.set {
			limits.maxFrameRate = stated(r.value * p.frameRatePerUnit)
		}
		if r := readings[3].statedNumber(); r.set {
			limits.maxBitRate = stated(r.value * bitsPerKilobit)
		}
		tighten(out.limitsByCodec, codec, limits)
	}
}

// effectiveDirection resolves a direction by RFC 4566 §5 and §6.
func effectiveDirection(section, session string) string {
	switch {
	case section != "":
		return section
	case session != "":
		return session
	default:
		return "sendrecv"
	}
}

// directionLine has sdp-transform's grammar for a direction, prefix match
// included, since parseSDP reads by it: what was read must be what is
// rewritten.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:363-364
// at 0bd06f2.
var directionLine = regexp.MustCompile(`^a=(?:sendrecv|sendonly|recvonly|inactive)`)

// talkbackRefused is the non-sending direction for each sending one.
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:365-368
// at 0bd06f2.
var talkbackRefused = map[string]string{"sendrecv": "recvonly", "sendonly": "inactive"}

// withoutTalkback makes an offer that does not send audio out of one that
// does, for a start without talkback. sections must be
// parseSdpVideoConstraints's for this sdp.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:370-382
// at 0bd06f2.
func withoutTalkback(sdp string, sections []sendingAudioSection) string {
	if len(sections) == 0 {
		return sdp
	}
	directions := make(map[int]string, len(sections))
	for _, s := range sections {
		directions[s.index] = talkbackRefused[s.direction]
	}
	return withSectionDirections(sdp, directions)
}

// sdpLine is one line of an SDP text and the line break after it.
type sdpLine struct {
	text, eol string
}

// splitSDPLines splits sdp at every \r\n, \r or \n, keeping each break:
// the parts of sdp.split(/(\r\n|\r|\n)/).
func splitSDPLines(sdp string) []sdpLine {
	var lines []sdpLine
	start := 0
	for i := 0; i < len(sdp); i++ {
		switch sdp[i] {
		case '\r':
			eol := "\r"
			if i+1 < len(sdp) && sdp[i+1] == '\n' {
				eol = "\r\n"
			}
			lines = append(lines, sdpLine{text: sdp[start:i], eol: eol})
			i += len(eol) - 1
			start = i + 1
		case '\n':
			lines = append(lines, sdpLine{text: sdp[start:i], eol: "\n"})
			start = i + 1
		}
	}
	return append(lines, sdpLine{text: sdp[start:]})
}

// withSectionDirections rewrites the direction lines of the sections in
// directions, a map by section number from 0. A section that had only the
// session's direction gets a line of its own (RFC 4566 §5).
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:384-422
// at 0bd06f2.
func withSectionDirections(sdp string, directions map[int]string) string {
	lines := splitSDPLines(sdp)
	var sectionStarts []int
	for i, l := range lines {
		if strings.HasPrefix(l.text, "m=") {
			sectionStarts = append(sectionStarts, i)
		}
	}
	indexes := make([]int, 0, len(directions))
	for index := range directions {
		indexes = append(indexes, index)
	}
	// Backwards, so the indexes ahead stay valid.
	slices.Sort(indexes)
	slices.Reverse(indexes)
	for _, index := range indexes {
		if index < 0 || index >= len(sectionStarts) {
			continue
		}
		start := sectionStarts[index]
		end := len(lines)
		if index+1 < len(sectionStarts) {
			end = sectionStarts[index+1]
		}
		target := "a=" + directions[index]
		statedHere := false
		last := start
		for i := start; i < end; i++ {
			if lines[i].text != "" {
				last = i
			}
			if directionLine.MatchString(lines[i].text) {
				lines[i].text = target
				statedHere = true
			}
		}
		if statedHere {
			continue
		}
		afterEOL := lines[last].eol
		eol := afterEOL
		if eol == "" {
			eol = lines[start].eol
			if eol == "" {
				eol = "\r\n"
			}
		}
		lines = slices.Insert(lines, last+1, sdpLine{text: target, eol: afterEOL})
		lines[last].eol = eol
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.text)
		b.WriteString(l.eol)
	}
	return b.String()
}

// sends reports whether a direction sends. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:424-426 at 0bd06f2.
func sends(direction string) bool { return direction == "sendrecv" || direction == "sendonly" }

// receives reports whether a direction receives. Mirrors matterjs-server
// packages/ws-controller/src/camera/sdpConstraints.ts:428-430 at 0bd06f2.
func receives(direction string) bool { return direction == "sendrecv" || direction == "recvonly" }

// directionOf is the direction that sends and receives as stated. Mirrors
// matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:432-435
// at 0bd06f2.
func directionOf(send, receive bool) string {
	switch {
	case send && receive:
		return "sendrecv"
	case send:
		return "sendonly"
	case receive:
		return "recvonly"
	default:
		return "inactive"
	}
}

// answerWithinOfferedDirections repairs the answer of a camera that says
// sendrecv to a recvonly offer, which a WebRTC stack refuses to apply
// ([answerDirectionsNarrowed]). Only the direction lines that go beyond the
// offer change (RFC 3264 §6.1); corrected has the numbers of their sections,
// from 0.
//
// Mirrors matterjs-server packages/ws-controller/src/camera/sdpConstraints.ts:437-467
// at 0bd06f2.
func answerWithinOfferedDirections(answer, offer string) (sdp string, corrected []int) {
	offered := parseSDP(offer)
	answered := parseSDP(answer)
	narrowed := map[int]string{}
	corrected = []int{}
	for section, media := range answered.media {
		if section >= len(offered.media) {
			continue
		}
		offeredDirection := effectiveDirection(offered.media[section].direction, offered.direction)
		statedDirection := effectiveDirection(media.direction, answered.direction)
		allowed := directionOf(
			sends(statedDirection) && receives(offeredDirection),
			receives(statedDirection) && sends(offeredDirection),
		)
		if allowed != statedDirection {
			narrowed[section] = allowed
			corrected = append(corrected, section)
		}
	}
	if len(narrowed) == 0 {
		return answer, corrected
	}
	return withSectionDirections(answer, narrowed), corrected
}

// sdpRtp is one a=rtpmap record.
type sdpRtp struct {
	payload, codec string
}

// sdpFmtp is one a=fmtp record.
type sdpFmtp struct {
	payload, config string
}

// sdpMedia is one m-section as sdp-transform reads it.
type sdpMedia struct {
	// mediaType is "" when the m-line did not match the grammar.
	mediaType  string
	port       string
	direction  string
	bundleOnly bool
	rtp        []sdpRtp
	fmtp       []sdpFmtp
}

// sdpSession is an SDP text as sdp-transform reads it, the parts the
// camera policies use.
type sdpSession struct {
	direction string
	media     []sdpMedia
}

// The sdp-transform 3.0.0 grammar lines the policies read
// (lib/grammar.js), anchored as it anchors them.
var (
	sdpValidLine  = regexp.MustCompile(`^([a-z])=`)
	sdpMediaLine  = regexp.MustCompile(`^(\w*) (\d*) ([\w/]*)(?: (.*))?`)
	sdpRtpmapLine = regexp.MustCompile(`^rtpmap:(\d*) ([\w\-.]*)(?:\s*/(\d*)(?:\s*/(\S*))?)?`)
	// sdpFmtpLine is sdp-transform's ^fmtp:(\d*) ([\S| ]*), whose "|" the
	// class \S already holds.
	sdpFmtpLine   = regexp.MustCompile(`^fmtp:(\d*) ([\S ]*)`)
	sdpDirection  = regexp.MustCompile(`^(sendrecv|recvonly|sendonly|inactive)`)
	sdpBundleOnly = regexp.MustCompile(`^bundle-only`)
)

// parseSDP reads sdp the way sdp-transform's parse does
// (lib/parser.js of sdp-transform 3.0.0, the parser matterjs-server's
// sdpConstraints uses), for the attributes the camera policies read: every
// line of the form <letter>=<content>, an m-line opening a section, and
// a=rtpmap, a=fmtp, a direction and a=bundle-only going to the section (or,
// before the first m-line, to the session). Payload types are kept as
// written; sdp-transform turns a canonical decimal into a number, which
// compares the same.
func parseSDP(sdp string) sdpSession {
	var session sdpSession
	var current *sdpMedia
	for _, l := range splitSDPLines(sdp) {
		line := l.text
		if !sdpValidLine.MatchString(line) {
			continue
		}
		kind, content := line[0], line[2:]
		switch kind {
		case 'm':
			session.media = append(session.media, sdpMedia{})
			current = &session.media[len(session.media)-1]
			if m := sdpMediaLine.FindStringSubmatch(content); m != nil {
				current.mediaType, current.port = m[1], m[2]
			}
		case 'a':
			parseSDPAttribute(content, &session, current)
		}
	}
	return session
}

// parseSDPAttribute applies one a-line to the section, or to the session
// before the first m-line.
func parseSDPAttribute(content string, session *sdpSession, media *sdpMedia) {
	switch {
	case sdpRtpmapLine.MatchString(content):
		if media != nil {
			m := sdpRtpmapLine.FindStringSubmatch(content)
			media.rtp = append(media.rtp, sdpRtp{payload: m[1], codec: m[2]})
		}
	case sdpFmtpLine.MatchString(content):
		if media != nil {
			m := sdpFmtpLine.FindStringSubmatch(content)
			media.fmtp = append(media.fmtp, sdpFmtp{payload: m[1], config: m[2]})
		}
	case sdpDirection.MatchString(content):
		d := sdpDirection.FindStringSubmatch(content)[1]
		if media != nil {
			media.direction = d
		} else {
			session.direction = d
		}
	case sdpBundleOnly.MatchString(content):
		if media != nil {
			media.bundleOnly = true
		}
	}
}
