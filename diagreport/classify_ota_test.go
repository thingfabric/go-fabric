// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport_test

import (
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/diagreport"
)

// The ota and camera classifiers (concept v14 §H rows `ota` and
// `camera`; notes/reads/2026-12-14-fact-ota-camera-report.md §D, §E).

func otaReport(b diagreport.OTARecord) *diagreport.Report {
	if b.Side == "" {
		b.Side = diagreport.OTASideProvider
	}
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindOTA, Role: diagreport.RoleController, Start: reachT0, End: rt(time.Hour),
		Outcome: diagreport.OutcomeSucceeded, OTA: &b,
	}
}

func u32(v uint32) *uint32 { return &v }

func query(at time.Duration, status uint8, reason string) diagreport.OTAQuery {
	return diagreport.OTAQuery{At: rt(at), Status: u8(status), Reason: reason, Version: 1}
}

func otaCases() []struct {
	name string
	r    *diagreport.Report
	want diagreport.Code
} {
	type c = struct {
		name string
		r    *diagreport.Report
		want diagreport.Code
	}
	stalled := diagreport.OTATransfer{Start: reachT0, LastBlock: rt(time.Minute), Bytes: 4096, Blocks: 4, Result: diagreport.TransferRunning, IdleBoundMS: (5 * time.Minute).Milliseconds()}
	aborted := func(status uint16, state string) *diagreport.Report {
		return otaReport(diagreport.OTARecord{PeerState: state, Transfers: []diagreport.OTATransfer{{
			Start: reachT0, End: rt(time.Minute), LastBlock: rt(time.Minute), Result: diagreport.TransferFailed, Status: u16(status), StatusBy: "peer",
		}}})
	}
	return []c{
		{"no image", otaReport(diagreport.OTARecord{Queries: []diagreport.OTAQuery{query(0, 2, diagreport.ReasonNoCandidate)}}), diagreport.CodeOTANoImage},
		{"dcl unreachable", otaReport(diagreport.OTARecord{
			Queries: []diagreport.OTAQuery{query(0, 2, diagreport.ReasonNoCandidate)},
			Lookups: []diagreport.OTALookup{{At: reachT0, VendorID: 0xFFF1, ProductID: 0x8000, Outcome: diagreport.LookupTimeout, DurationMS: 5000, BoundMS: 5000}},
		}), diagreport.CodeOTADCLUnreachable},
		{"not applicable", otaReport(diagreport.OTARecord{
			Queries: []diagreport.OTAQuery{query(0, 2, diagreport.ReasonNoCandidate)},
			Lookups: []diagreport.OTALookup{{At: reachT0, VendorID: 0xFFF1, ProductID: 0x8000, Current: 1, Outcome: diagreport.LookupNotApplicable}},
		}), diagreport.CodeOTANotApplicable},
		{"consent missing", otaReport(diagreport.OTARecord{Queries: []diagreport.OTAQuery{query(0, 2, diagreport.ReasonNoConsent)}}), diagreport.CodeOTAConsentMissing},
		{"device not querying", otaReport(diagreport.OTARecord{Events: []diagreport.OTAEvent{
			{At: reachT0, Kind: diagreport.OTAEventQueued, Version: 2}, {At: rt(time.Minute), Kind: diagreport.OTAEventAnnounceUnanswered},
		}}), diagreport.CodeOTADeviceNotQuerying},
		{"provider unreachable", otaReport(diagreport.OTARecord{Side: diagreport.OTASideRequestor, Queries: []diagreport.OTAQuery{
			{At: reachT0, Reason: diagreport.ReasonProviderUnreachable, Error: "no route"},
		}}), diagreport.CodeOTAProviderUnreachable},
		{"provider busy", otaReport(diagreport.OTARecord{Side: diagreport.OTASideRequestor, Queries: []diagreport.OTAQuery{
			query(0, 1, ""), query(time.Minute, 1, ""), query(2*time.Minute, 1, ""), query(3*time.Minute, 1, ""),
		}}), diagreport.CodeOTAProviderBusy},
		{"download stalled", otaReport(diagreport.OTARecord{Transfers: []diagreport.OTATransfer{stalled}}), diagreport.CodeOTADownloadStalled},
		{"transfer aborted", aborted(0x51, ""), diagreport.CodeOTATransferAborted},
		{"image rejected", aborted(0x16, "idle"), diagreport.CodeOTAImageRejected},
		{"storage failed", aborted(0x1F, ""), diagreport.CodeOTAStorageFailed},
		{"peer stuck downloading", aborted(0x1F, "downloading"), diagreport.CodeOTAPeerStuckDownloading},
		{"apply refused", otaReport(diagreport.OTARecord{Applies: []diagreport.OTAApply{{At: reachT0, Version: 2, Action: diagreport.ApplyDiscontinue, Reason: diagreport.ReasonUnknownToken}}}), diagreport.CodeOTAApplyRefused},
		{"version unchanged", otaReport(diagreport.OTARecord{TargetVersion: u32(2), Events: []diagreport.OTAEvent{
			{At: rt(time.Minute), Kind: diagreport.OTAEventAppliedBelowResub, Version: 1},
		}}), diagreport.CodeOTAAppliedVersionUnchanged},
		{"restart not observed", otaReport(diagreport.OTARecord{Applies: []diagreport.OTAApply{{At: reachT0, Version: 2, Action: diagreport.ApplyProceed, DelayS: u32(0)}}}), diagreport.CodeOTARestartNotObserved},
	}
}

func TestClassifyOTA(t *testing.T) {
	covered := map[diagreport.Code]bool{}
	for _, c := range otaCases() {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(c.r)
			if d.Code != c.want {
				t.Fatalf("code %q, want %q; evidence %q", d.Code, c.want, d.Evidence)
			}
			if d.Summary == "" || len(d.Evidence) == 0 || d.Responsibility == "" {
				t.Errorf("diagnosis %+v: want a summary, a responsibility and evidence", d)
			}
		})
		covered[c.want] = true
	}
	for _, code := range diagreport.OTACodes() {
		if !covered[code] {
			t.Errorf("code %q has no case", code)
		}
		if !slices.Contains(diagreport.Codes(diagreport.KindOTA), code) {
			t.Errorf("%q missing from Codes(ota)", code)
		}
	}
	// Three Busy answers leave a retry: the fourth in a row is the
	// finding (MAX_BUSY_RETRIES, kMaxBusyProviderRetryCount).
	if d := diagreport.Classify(otaReport(diagreport.OTARecord{Side: diagreport.OTASideRequestor, Queries: []diagreport.OTAQuery{
		query(0, 1, ""), query(time.Minute, 1, ""), query(2*time.Minute, 1, ""),
	}})); d.Code != "" {
		t.Errorf("three Busy answers: code %q, want none", d.Code)
	}
	// An image refusal read from the device's BDX status alone is Likely;
	// this node's own image check is certain.
	if d := diagreport.Classify(otaCases()[findOTACase("image rejected")].r); !d.Likely || !strings.HasPrefix(d.Summary, "Likely:") {
		t.Errorf("peer 0x16: diagnosis %+v, want Likely", d)
	}
	own := diagreport.Classify(otaReport(diagreport.OTARecord{Side: diagreport.OTASideRequestor, Events: []diagreport.OTAEvent{
		{At: reachT0, Kind: diagreport.OTAEventImageInvalid, Text: "header"},
	}}))
	if own.Code != diagreport.CodeOTAImageRejected || own.Likely {
		t.Errorf("own image check: diagnosis %+v, want a certain image rejection", own)
	}
	// No update and an unreachable ledger answer the device alike; the
	// lookup tells them apart.
	none := diagreport.Classify(otaReport(diagreport.OTARecord{
		Queries: []diagreport.OTAQuery{query(0, 2, diagreport.ReasonNoCandidate)},
		Lookups: []diagreport.OTALookup{{At: reachT0, Outcome: diagreport.LookupNone}},
	}))
	if none.Code != diagreport.CodeOTANoImage {
		t.Errorf("none published: %q, want ota-no-image", none.Code)
	}
	// The same 0x1F from a requestor that stays Downloading and from one
	// that does not are two verdicts.
	if a, b := diagreport.Classify(otaCases()[10].r), diagreport.Classify(otaCases()[11].r); a.Code == b.Code {
		t.Errorf("0x1F idle and downloading both %q", a.Code)
	}
	// An update done is nothing to diagnose, whatever came before.
	done := otaReport(diagreport.OTARecord{
		Transfers: []diagreport.OTATransfer{{Start: reachT0, End: rt(time.Minute), Result: diagreport.TransferFinished}},
		Applies:   []diagreport.OTAApply{{At: rt(time.Minute), Version: 2, Action: diagreport.ApplyProceed}},
		Events:    []diagreport.OTAEvent{{At: rt(2 * time.Minute), Kind: diagreport.OTAEventDone, Version: 2}},
	})
	if d := diagreport.Classify(done); d.Code != "" {
		t.Errorf("done: %q, want none", d.Code)
	}
	// Busy while the consent is being obtained is the consent, not the
	// provider's load.
	if d := diagreport.Classify(otaReport(diagreport.OTARecord{Queries: []diagreport.OTAQuery{query(0, 1, diagreport.ReasonConsentObtaining)}})); d.Code != diagreport.CodeOTAConsentMissing {
		t.Errorf("busy obtaining consent: %q", d.Code)
	}
}

func camReport(b diagreport.CameraSession, sections ...diagreport.Section) *diagreport.Report {
	return &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindCamera, Role: diagreport.RoleController, Start: reachT0, End: rt(time.Minute),
		Outcome: diagreport.OutcomeSucceeded, Camera: &b, Sections: sections,
	}
}

func hostState(ice, media string) diagreport.Section {
	return diagreport.Section{Source: "host", Title: "Peer connection", Attrs: []diagreport.Attr{
		{Key: diagreport.CameraHostICEState, Value: ice}, {Key: diagreport.CameraHostMedia, Value: media},
	}}
}

func camCases() []struct {
	name string
	r    *diagreport.Report
	want diagreport.Code
} {
	type c = struct {
		name string
		r    *diagreport.Report
		want diagreport.Code
	}
	fail := func(f diagreport.CameraFailure, servers ...diagreport.ICEServer) *diagreport.Report {
		return camReport(diagreport.CameraSession{Trigger: diagreport.TriggerStartFailed, Failure: &f, Request: diagreport.CameraRequest{ICEServers: servers}})
	}
	end := func(cause string, reason *uint8) *diagreport.Report {
		return camReport(diagreport.CameraSession{Trigger: diagreport.TriggerSessionEnded, End: &diagreport.CameraEnd{At: rt(time.Minute), Cause: cause, Reason: reason}})
	}
	return []c{
		{"privacy", fail(diagreport.CameraFailure{Class: diagreport.CameraPrivacy, Status: u8(0xcb), Modes: []string{"hard_mode_on"}}), diagreport.CodeCameraPrivacyMode},
		{"time not set", fail(diagreport.CameraFailure{Class: diagreport.CameraStatus, Status: u8(0xcb)}, diagreport.ICEServer{Scheme: "turns", Host: "turn.example", Port: "5349"}), diagreport.CodeCameraTimeNotSet},
		{"incompatible", fail(diagreport.CameraFailure{Class: diagreport.CameraIncompatible, Reason: "codec", Track: "video"}), diagreport.CodeCameraStreamUnsupported},
		{"exhausted", fail(diagreport.CameraFailure{Class: diagreport.CameraExhausted}), diagreport.CodeCameraOutOfResources},
		{"usage unsupported", fail(diagreport.CameraFailure{Class: diagreport.CameraStatus, Status: u8(0xcb)}), diagreport.CodeCameraStreamUsageUnsupported},
		{"signalling timeout", camReport(diagreport.CameraSession{SignalTimeout: &diagreport.CameraTimeout{Since: reachT0, Expected: "offer", BoundMS: 5000}}), diagreport.CodeCameraSignallingTimeout},
		{"signal refused", camReport(diagreport.CameraSession{Signals: []diagreport.CameraSignal{{At: reachT0, Kind: "refused", Refused: "ICECandidates"}}}), diagreport.CodeCameraSignalRefused},
		{"ice failed (peer)", end("peer", u8(0)), diagreport.CodeCameraICEFailed},
		{"no media", camReport(diagreport.CameraSession{End: &diagreport.CameraEnd{At: rt(time.Minute), Cause: "released"}}, hostState("connected", "no")), diagreport.CodeCameraNoMedia},
		{"dropped", end("camera_dropped", nil), diagreport.CodeCameraSessionDropped},
		{"restarted", end("camera_restarted", nil), diagreport.CodeCameraRestarted},
		{"tcp", fail(diagreport.CameraFailure{Class: diagreport.CameraTCP, Text: "peer: no TCP"}), diagreport.CodeCameraTCPUnavailable},
		{"host not reading", end("signal_overflow", nil), diagreport.CodeCameraHostNotReading},
		{"not supported", fail(diagreport.CameraFailure{Class: diagreport.CameraNotSupported, Missing: []uint32{0x0553}}), diagreport.CodeCameraNotSupported},
		{"in use", fail(diagreport.CameraFailure{Class: diagreport.CameraInUse}), diagreport.CodeCameraStreamInUse},
		{"protocol violation", fail(diagreport.CameraFailure{Class: diagreport.CameraStack, Text: "answer without session"}), diagreport.CodeCameraProtocolViolation},
		{"invalid request", fail(diagreport.CameraFailure{Class: diagreport.CameraInvalidArgument, Text: "no track"}), diagreport.CodeCameraInvalidRequest},
	}
}

func TestClassifyCamera(t *testing.T) {
	covered := map[diagreport.Code]bool{}
	for _, c := range camCases() {
		t.Run(c.name, func(t *testing.T) {
			d := diagreport.Classify(c.r)
			if d.Code != c.want {
				t.Fatalf("code %q, want %q; evidence %q", d.Code, c.want, d.Evidence)
			}
			if d.Summary == "" || len(d.Evidence) == 0 || d.Responsibility == "" {
				t.Errorf("diagnosis %+v: want a summary, a responsibility and evidence", d)
			}
		})
		covered[c.want] = true
	}
	for _, code := range diagreport.CameraCodes() {
		if !covered[code] {
			t.Errorf("code %q has no case", code)
		}
		if !slices.Contains(diagreport.Codes(diagreport.KindCamera), code) {
			t.Errorf("%q missing from Codes(camera)", code)
		}
	}
	// The host's ICE state decides a dropped session's cause where it
	// knows one.
	dropped := camReport(diagreport.CameraSession{End: &diagreport.CameraEnd{At: rt(time.Minute), Cause: "camera_dropped"}}, hostState("failed", ""))
	if d := diagreport.Classify(dropped); d.Code != diagreport.CodeCameraICEFailed {
		t.Errorf("dropped with ICE failed: %q", d.Code)
	}
	// A session the application released, media flowing, is nothing to
	// diagnose.
	if d := diagreport.Classify(camReport(diagreport.CameraSession{End: &diagreport.CameraEnd{At: rt(time.Minute), Cause: "released"}}, hostState("connected", "yes"))); d.Code != "" {
		t.Errorf("released: %q, want none", d.Code)
	}
}

// TestOTAAndCameraPublicLeakNothing holds the public variant of both
// bodies free of the update token, the image URI's host, ICE credentials,
// SDP bodies, candidate addresses and node ids — in the JSON, the
// Markdown and the evidence.
func TestOTAAndCameraPublicLeakNothing(t *testing.T) {
	const (
		token    = "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
		tokenID  = "deadbeef"
		host     = "firmware.vendor-example.net"
		node     = "000000000001B669"
		turnHost = "turn.secret-example.org"
		candIP   = "192.0.2.77"
		ufrag    = "Xy7uFrAgQz"
		pwd      = "pW0rdS3cr3tValue1234567"
		user     = "camuser-42"
	)
	o := otaReport(diagreport.OTARecord{
		Peer: node, FabricIndex: 1, ImageURI: "https://" + user + ":" + pwd + "@" + host + "/fw/v2.bin",
		Token:   &diagreport.OTAToken{Bytes: 32, ID: tokenID},
		Queries: []diagreport.OTAQuery{query(0, 0, diagreport.ReasonOffered)},
		Lookups: []diagreport.OTALookup{{At: reachT0, Outcome: diagreport.LookupError, Error: "GET https://" + host + "/dcl failed, token " + token}},
		Events:  []diagreport.OTAEvent{{At: reachT0, Kind: diagreport.OTAEventFailed, Text: "node " + node + " refused bdx://" + node + "/ota/" + token}},
	})
	sdp := "v=0\r\na=ice-ufrag:" + ufrag + "\r\na=ice-pwd:" + pwd + "\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H264/90000\r\na=sendonly\r\n"
	c := camReport(diagreport.CameraSession{
		Node: node, Endpoint: 1, Mode: "provide_offer",
		Request: diagreport.CameraRequest{
			Offer:      &diagreport.SDPSummary{Length: len(sdp), Media: []string{"video"}, ICEUfrag: true, ICEPwd: true},
			ICEServers: []diagreport.ICEServer{{Scheme: "turns", Host: turnHost, Port: "5349", HasUsername: true, HasCredential: true}},
		},
		Signals: []diagreport.CameraSignal{{At: reachT0, Kind: "ice-candidates", Candidates: []diagreport.ICECandidate{
			{Type: "srflx", Transport: "udp", Class: diagreport.ClassOf(netip.MustParseAddr(candIP)), Address: candIP},
			{Type: "host", Transport: "udp", Address: "0f1e2d3c.local", MDNS: true},
		}}},
		Failure: &diagreport.CameraFailure{Class: diagreport.CameraOther, Text: "sdp " + sdp + " via turns:" + turnHost + ":5349 user " + user + " from " + candIP},
	})
	// A probe's finding quotes identifiers too; a stack failure's text
	// reaches the evidence through the classifier's own wording.
	finding := diagreport.Finding{Probe: "dcl", Diagnosis: diagreport.Diagnosis{Code: diagreport.CodeOTADCLUnreachable, Evidence: []string{
		"GET https://" + host + "/dcl for node " + node + " token " + token,
	}}}
	stack := camReport(diagreport.CameraSession{Node: node, Endpoint: 1, Failure: &diagreport.CameraFailure{
		Class: diagreport.CameraStack, Text: "answer a=ice-pwd:" + pwd + " for " + user,
	}})
	for _, r := range []*diagreport.Report{o, c, stack} {
		r.Salt = []byte("0123456789abcdef")
		r.Diagnosis = diagreport.Classify(r)
		r.Findings = []diagreport.Finding{finding}
		pub := r.Public()
		raw, err := json.Marshal(pub)
		if err != nil {
			t.Fatal(err)
		}
		md := pub.Markdown(diagreport.Public)
		for _, secret := range []string{token, tokenID, host, node, turnHost, candIP, ufrag, pwd, user, "0f1e2d3c.local", "a=ice"} {
			if strings.Contains(strings.ToLower(string(raw)), strings.ToLower(secret)) {
				t.Errorf("%s: public JSON holds %q", r.Kind, secret)
			}
			if strings.Contains(strings.ToLower(md), strings.ToLower(secret)) {
				t.Errorf("%s: public Markdown holds %q", r.Kind, secret)
			}
		}
	}
	pc := c.Public().Camera
	if s := pc.Request.ICEServers[0]; s.Scheme != "turns" || s.Port != "5349" || s.Host == "" {
		t.Errorf("public ICE server %+v: want the scheme and port kept, the host hashed", s)
	}
	if cand := pc.Signals[0].Candidates[0]; cand.Type != "srflx" || cand.Class == "" || cand.Address == "" {
		t.Errorf("public candidate %+v: want type and class kept, the address hashed", cand)
	}
	po := o.Public()
	if !strings.HasPrefix(po.OTA.ImageURI, "https://") || po.OTA.Token == nil || po.OTA.Token.Bytes != 32 {
		t.Errorf("public ota %+v: want the URI's scheme and the token's size kept", po.OTA)
	}
	// One host, one hash: the image URI's host and the same host in free
	// text (the lookup's error, the finding) hash alike.
	hostHash := strings.TrimSuffix(strings.TrimPrefix(po.OTA.ImageURI, "https://"), "/…")
	if !strings.Contains(po.OTA.Lookups[0].Error, "https://"+hostHash+"/") || !strings.Contains(po.Findings[0].Diagnosis.Evidence[0], "https://"+hostHash+"/") {
		t.Errorf("host hashed twice: URI %q, lookup %q, finding %q", po.OTA.ImageURI, po.OTA.Lookups[0].Error, po.Findings[0].Diagnosis.Evidence[0])
	}
	// The stack failure's evidence keeps the classifier's sentence without
	// the text.
	if ev := stack.Public().Diagnosis.Evidence; len(ev) == 0 || strings.Contains(strings.Join(ev, " "), "ice-pwd") {
		t.Errorf("stack failure evidence %q", ev)
	}
	if md := o.Markdown(diagreport.Full); !strings.Contains(md, "### Update") {
		t.Error("full Markdown lacks the update section")
	}
	if md := c.Markdown(diagreport.Full); !strings.Contains(md, "### Camera") {
		t.Error("full Markdown lacks the camera section")
	}
}

// TestOTAQuietAndRendering: the quiet device in its three forms, the
// verdicts that are none, and both bodies rendered in full with their
// sections.
func TestOTAQuietAndRendering(t *testing.T) {
	off := false
	for name, r := range map[string]*diagreport.Report{
		"announced long ago": otaReport(diagreport.OTARecord{PeerState: "applying", Events: []diagreport.OTAEvent{{At: reachT0, Kind: diagreport.OTAEventAnnounced}}}),
		"not subscribed":     otaReport(diagreport.OTARecord{Subscribed: &off, Events: []diagreport.OTAEvent{{At: rt(59 * time.Minute), Kind: diagreport.OTAEventQueued, Version: 2}}}),
	} {
		if d := diagreport.Classify(r); d.Code != diagreport.CodeOTADeviceNotQuerying || !d.Likely {
			t.Errorf("%s: %q likely=%v", name, d.Code, d.Likely)
		}
	}
	answered := otaReport(diagreport.OTARecord{
		Events:  []diagreport.OTAEvent{{At: reachT0, Kind: diagreport.OTAEventAnnounced}},
		Queries: []diagreport.OTAQuery{query(time.Minute, 0, diagreport.ReasonOffered)},
	})
	for name, r := range map[string]*diagreport.Report{
		"announced and answered":  answered,
		"two busy":                otaReport(diagreport.OTARecord{Side: diagreport.OTASideRequestor, Queries: []diagreport.OTAQuery{query(0, 1, ""), query(time.Minute, 1, "")}}),
		"requestor not available": otaReport(diagreport.OTARecord{Side: diagreport.OTASideRequestor, Queries: []diagreport.OTAQuery{query(0, 2, "")}}),
		"apply proceed ended":     otaReport(diagreport.OTARecord{Applies: []diagreport.OTAApply{{At: reachT0, Version: 2, Action: diagreport.ApplyProceed}}, Events: []diagreport.OTAEvent{{At: rt(time.Minute), Kind: diagreport.OTAEventFailed, Text: "gone"}}}),
	} {
		d := diagreport.Classify(r)
		if name == "requestor not available" {
			if d.Code != diagreport.CodeOTANoImage || len(d.Evidence) == 0 {
				t.Errorf("%s: %q %q", name, d.Code, d.Evidence)
			}
			continue
		}
		if d.Code != "" {
			t.Errorf("%s: %q, want none", name, d.Code)
		}
	}
	denied := otaReport(diagreport.OTARecord{Consent: "denied", Queries: []diagreport.OTAQuery{query(0, 0, diagreport.ReasonOffered)}})
	if d := diagreport.Classify(denied); d.Code != diagreport.CodeOTAConsentMissing {
		t.Errorf("denied: %q", d.Code)
	}

	full := otaReport(diagreport.OTARecord{
		Trigger: diagreport.TriggerUpdateEnded, Peer: "000000000000ABCD", FabricIndex: 1, VendorID: u16(0xFFF1), ProductID: u16(0x8001),
		RunningVersion: u32(1), TargetVersion: u32(2), ImageURI: "bdx://000000000001B669/ota/img", Token: &diagreport.OTAToken{Bytes: 32, ID: "0a1b2c3d"},
		Consent: "given", PeerState: "idle", Subscribed: &off,
		Lookups:   []diagreport.OTALookup{{At: reachT0, VendorID: 0xFFF1, ProductID: 0x8001, Current: 1, Outcome: diagreport.LookupUpdate, Version: u32(2), DurationMS: 120, BoundMS: 5000}},
		Queries:   []diagreport.OTAQuery{{At: reachT0, Status: u8(0), StatusName: "UpdateAvailable", DelayS: u32(0), Reason: diagreport.ReasonOffered, Version: 1, Offered: u32(2), CanConsent: true, ConsentNeeded: true}},
		Transfers: []diagreport.OTATransfer{{Start: reachT0, End: rt(time.Minute), Attempt: 1, BlockSize: 1024, Drive: "receiver", Bytes: 51200, Length: func() *uint64 { v := uint64(51200); return &v }(), Blocks: 50, LastBlock: rt(time.Minute), IdleBoundMS: 300000, Result: diagreport.TransferFinished}},
		Applies:   []diagreport.OTAApply{{At: rt(time.Minute), Version: 2, Action: diagreport.ApplyProceed, DelayS: u32(0), Reason: diagreport.ReasonApplyAllowed}},
		States:    []diagreport.OTAState{{At: reachT0, From: "idle", To: "querying", Reason: "success", Target: u32(2), Progress: u8(10)}},
		Events:    []diagreport.OTAEvent{{At: rt(2 * time.Minute), Kind: diagreport.OTAEventDownloadError, Version: 2, Bytes: func() *uint64 { v := uint64(4); return &v }(), Code: func() *int64 { v := int64(31); return &v }(), Text: "x"}},
	})
	full.Diagnosis = diagreport.Classify(full)
	cam := camReport(diagreport.CameraSession{
		Trigger: diagreport.TriggerSessionEnded, Node: "000000000000ABCD", Endpoint: 1, SessionID: u16(11), Mode: "provide_offer",
		Request: diagreport.CameraRequest{
			Usage: 3, Video: "demanded", Audio: "declined", Codecs: []string{"H264"}, Talkback: true, ICETransportPolicy: "relay",
			Offer:      &diagreport.SDPSummary{Length: 120, Media: []string{"video"}, Codecs: []string{"H264"}, Directions: []string{"recvonly"}, ICEUfrag: true, ICEPwd: true, Fingerprint: true},
			ICEServers: []diagreport.ICEServer{{Scheme: "stun", Host: "stun.example.org", Port: "3478"}},
		},
		Streams:       []diagreport.CameraStream{{Kind: "video", ID: 1, Codec: "H264", Degraded: true}},
		Signals:       []diagreport.CameraSignal{{At: reachT0, Kind: "answer", SDP: &diagreport.SDPSummary{Length: 80}}, {At: rt(time.Second), Kind: "end", Reason: u8(3)}},
		SignalTimeout: &diagreport.CameraTimeout{Since: reachT0, Expected: "answer", BoundMS: 5000},
		Failure:       &diagreport.CameraFailure{Class: diagreport.CameraIncompatible, Reason: "bounds", Bound: "min_frame_rate", Status: u8(0x87), ClusterStatus: u8(2), Modes: []string{"x"}, Missing: []uint32{1}, Text: "t"},
		End:           &diagreport.CameraEnd{At: rt(time.Minute), Cause: "peer", Reason: u8(3)},
	})
	cam.Diagnosis = diagreport.Classify(cam)
	for _, r := range []*diagreport.Report{full, cam} {
		for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
			rr := r
			if v == diagreport.Public {
				rr = r.Public()
			}
			if md := rr.Markdown(v); len(md) < 200 {
				t.Errorf("%s %s Markdown: %q", r.Kind, v, md)
			}
		}
	}
}

// findOTACase is the index of the named case of otaCases.
func findOTACase(name string) int {
	for i, c := range otaCases() {
		if c.name == name {
			return i
		}
	}
	panic("no ota case " + name)
}
