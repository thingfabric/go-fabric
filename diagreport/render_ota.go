// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"fmt"
	"strings"
)

// markdownOTA is an ota body: the side, the versions, then the lookups,
// queries, transfers, applies, states and events.
func markdownOTA(w writer, b *OTARecord) {
	w("### Update (%s side)\n\nTrigger %s, peer `%s` on fabric %d", b.Side, b.Trigger, nonEmpty(b.Peer, "-"), b.FabricIndex)
	if b.RunningVersion != nil {
		w(", running %d", *b.RunningVersion)
	}
	if b.TargetVersion != nil {
		w(", target %d", *b.TargetVersion)
	}
	if b.Consent != "" {
		w(", consent %s", b.Consent)
	}
	if b.PeerState != "" {
		w(", UpdateState %s", b.PeerState)
	}
	if b.Token != nil {
		w(", token %d bytes `%s`", b.Token.Bytes, b.Token.ID)
	}
	if b.ImageURI != "" {
		w(", image `%s`", b.ImageURI)
	}
	w(".\n\n")
	if len(b.Lookups) > 0 {
		w("| Time | Product | Current | Outcome | Duration | Detail |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, l := range b.Lookups {
			w("| %s | %04X-%04X | %d | %s | %d ms | %s |\n", clockOf(l.At), l.VendorID, l.ProductID, l.Current, l.Outcome, l.DurationMS, cell(l.Error))
		}
		w("\n")
	}
	if len(b.Queries) > 0 {
		w("| Time | Query version | Answer | Delay | Reason | Error |\n| --- | --- | --- | --- | --- | --- |\n")
		for _, q := range b.Queries {
			answer, delay := "-", ""
			if q.Status != nil {
				answer = fmt.Sprintf("%d %s", *q.Status, q.StatusName)
			}
			if q.DelayS != nil {
				delay = fmt.Sprintf("%d s", *q.DelayS)
			}
			w("| %s | %d | %s | %s | %s | %s |\n", clockOf(q.At), q.Version, cell(answer), delay, q.Reason, cell(q.Error))
		}
		w("\n")
	}
	if len(b.Transfers) > 0 {
		w("| Start | Attempt | Block | Bytes | Blocks | Last block | Result | Status |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for i := range b.Transfers {
			t := &b.Transfers[i]
			status := ""
			if t.Status != nil {
				status = fmt.Sprintf("0x%02X by %s", *t.Status, t.StatusBy)
			}
			w("| %s | %d | %d %s | %d | %d | %s | %s | %s |\n", clockOf(t.Start), t.Attempt, t.BlockSize, t.Drive, t.Bytes, t.Blocks,
				clockOf(t.LastBlock), t.Result, cell(strings.TrimSpace(status+" "+t.Error)))
		}
		w("\n")
	}
	for _, a := range b.Applies {
		w("- %s apply %d: %s (%s) %s\n", clockOf(a.At), a.Version, nonEmpty(a.Action, "-"), a.Reason, a.Error)
	}
	for _, s := range b.States {
		w("- %s state %s → %s (%s)\n", clockOf(s.At), s.From, s.To, s.Reason)
	}
	if len(b.Events) > 0 {
		w("\n| Time | Event | Version | Detail |\n| --- | --- | --- | --- |\n")
		for _, e := range b.Events {
			w("| %s | %s | %d | %s |\n", clockOf(e.At), e.Kind, e.Version, cell(e.Text))
		}
	}
	w("\n")
}

// markdownCamera is a camera body: the request, the failure or the
// streams, the signals and the end.
func markdownCamera(w writer, b *CameraSession) {
	w("### Camera session\n\nTrigger %s, camera `%s` endpoint %d, mode %s, usage %d", b.Trigger, nonEmpty(b.Node, "-"), b.Endpoint, nonEmpty(b.Mode, "-"), b.Request.Usage)
	if b.SessionID != nil {
		w(", session %d", *b.SessionID)
	}
	w(".\n\n")
	for _, s := range b.Request.ICEServers {
		w("- ICE server %s://%s:%s (user name %t, credential %t)\n", s.Scheme, s.Host, s.Port, s.HasUsername, s.HasCredential)
	}
	if o := b.Request.Offer; o != nil {
		w("- offer: %s\n", sdpText(o))
	}
	if f := b.Failure; f != nil {
		w("- failure: %s %s %s %s\n", f.Class, f.Reason, f.Track, cell(f.Text))
	}
	for _, s := range b.Streams {
		w("- stream %s %d %s\n", s.Kind, s.ID, s.Codec)
	}
	if len(b.Signals) > 0 {
		w("\n| Time | Signal | Detail |\n| --- | --- | --- |\n")
		for _, s := range b.Signals {
			detail := s.Refused
			if s.SDP != nil {
				detail = sdpText(s.SDP)
			}
			if len(s.Candidates) > 0 {
				parts := make([]string, len(s.Candidates))
				for i, c := range s.Candidates {
					parts[i] = strings.TrimSpace(c.Type + " " + c.Transport + " " + string(c.Class) + " " + c.Address)
				}
				detail = strings.Join(parts, "; ")
			}
			if s.Reason != nil {
				detail = fmt.Sprintf("reason %d", *s.Reason)
			}
			w("| %s | %s | %s |\n", clockOf(s.At), s.Kind, cell(detail))
		}
	}
	if t := b.SignalTimeout; t != nil {
		w("\nNo %s within %d ms of %s.\n", t.Expected, t.BoundMS, clockOf(t.Since))
	}
	if e := b.End; e != nil {
		w("\nEnded %s: %s", clockOf(e.At), e.Cause)
		if e.Reason != nil {
			w(" (reason %d)", *e.Reason)
		}
		w(".\n")
	}
	w("\n")
}

func sdpText(s *SDPSummary) string {
	return fmt.Sprintf("%d B, media %v, codecs %v, directions %v, ufrag %t, pwd %t, fingerprint %t",
		s.Length, s.Media, s.Codecs, s.Directions, s.ICEUfrag, s.ICEPwd, s.Fingerprint)
}
