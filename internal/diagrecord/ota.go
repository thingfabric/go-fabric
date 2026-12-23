// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	requestordef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/ordered"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The bounds of an [OTABook].
const (
	// otaPeers is how many peers a book keeps a record for: past it the
	// one touched longest ago goes.
	otaPeers = 64
	// otaEntries is how many queries, applies, states and events a peer's
	// record keeps; otaTransfers how many transfers; otaLookups how many
	// lookups per product, otaProducts how many products.
	otaEntries   = 64
	otaTransfers = 8
	otaLookups   = 4
	otaProducts  = 64
)

// OTAKey names a peer of an [OTABook]: its fabric index and node id. The
// requestor side has one record, the zero key.
type OTAKey struct {
	Fabric uint8
	Node   uint64
}

// OTABook keeps the update records of one side
// ([diagreport.OTASideProvider] or [diagreport.OTASideRequestor]): per
// peer the OTA signals (internal/pairsignal), the BDX transfers of the
// image, and per product the lookups — bounded, a peer's dropped on
// [OTABook.Forget] or [OTABook.Reset]. Its sink only appends under its
// lock and never calls out; it is safe for concurrent use.
type OTABook struct {
	side string
	now  func() time.Time
	// ended, when set, hears that k's update ended (why: the
	// diagreport TriggerUpdateEnded reasons below), after the book's lock
	// is released; it cuts the report off the caller's goroutine.
	ended func(k OTAKey)

	mu    sync.Mutex
	peers map[OTAKey]*otaPeer
	// lookups are the product checks, by vendor and product id; the product
	// first looked up longest ago goes when the book is full.
	lookups ordered.Map[[2]uint16, *Bounded[diagreport.OTALookup]]
}

// otaPeer is one peer's record.
type otaPeer struct {
	rec       diagreport.OTARecord
	started   time.Time
	touched   time.Time
	queries   Bounded[diagreport.OTAQuery]
	applies   Bounded[diagreport.OTAApply]
	states    Bounded[diagreport.OTAState]
	events    Bounded[diagreport.OTAEvent]
	transfers []*diagreport.OTATransfer
	dropped   int
	// reason is a manager's reason for an answer of no image, taken by the
	// query answer that follows it within the same QueryImage.
	reason string
}

// NewOTABook is a book of side, its times from now; ended, when not nil,
// hears that a peer's update ended — an update attempt, not a periodic
// query answered with no image (that one only keeps the newest query) —
// and must not block.
func NewOTABook(side string, now func() time.Time, ended func(k OTAKey)) *OTABook {
	return &OTABook{side: side, now: now, ended: ended, peers: map[OTAKey]*otaPeer{}}
}

func (b *OTABook) key(e pairsignal.Event) OTAKey {
	if b.side == diagreport.OTASideRequestor {
		return OTAKey{}
	}
	return OTAKey{Fabric: e.FabricIndex, Node: e.PeerNodeID}
}

// peerLocked is k's record, made on first use; the oldest record goes when
// the book is full.
func (b *OTABook) peerLocked(k OTAKey, at time.Time) *otaPeer {
	p := b.peers[k]
	if p == nil {
		if len(b.peers) >= otaPeers {
			var oldest OTAKey
			first := true
			for k2, p2 := range b.peers {
				if first || p2.touched.Before(b.peers[oldest].touched) {
					oldest, first = k2, false
				}
			}
			delete(b.peers, oldest)
		}
		p = &otaPeer{
			started: at, queries: Ring[diagreport.OTAQuery](otaEntries), applies: Ring[diagreport.OTAApply](otaEntries),
			states: Ring[diagreport.OTAState](otaEntries), events: Ring[diagreport.OTAEvent](otaEntries),
		}
		p.rec.Side = b.side
		if b.side == diagreport.OTASideProvider {
			p.rec.FabricIndex, p.rec.Peer = k.Fabric, fmt.Sprintf("%016X", k.Node)
		}
		b.peers[k] = p
	}
	p.touched = at
	return p
}

// Sink is the book's pairsignal sink: it takes the OTA signals and
// ignores the others.
func (b *OTABook) Sink(e pairsignal.Event) {
	if e.At.IsZero() {
		e.At = b.now()
	}
	switch e.Kind {
	case pairsignal.OTALookup:
		b.lookup(e)
		return
	case pairsignal.OTAQuery, pairsignal.OTAApply, pairsignal.OTANotify, pairsignal.OTAReason, pairsignal.OTAState,
		pairsignal.OTARequestorQuery, pairsignal.OTARequestorApply, pairsignal.OTADownload, pairsignal.OTARequestorEvent:
	default:
		return
	}
	k := b.key(e)
	b.mu.Lock()
	ended := b.signalLocked(k, e)
	b.mu.Unlock()
	if ended && b.ended != nil {
		b.ended(k)
	}
}

// signalLocked records e for k and reports whether it ended k's update.
func (b *OTABook) signalLocked(k OTAKey, e pairsignal.Event) bool {
	p := b.peerLocked(k, e.At)
	if e.PeerNodeID != 0 && b.side == diagreport.OTASideRequestor {
		p.rec.Peer, p.rec.FabricIndex = fmt.Sprintf("%016X", e.PeerNodeID), e.FabricIndex
	}
	switch e.Kind {
	case pairsignal.OTAQuery, pairsignal.OTARequestorQuery:
		p.query(e)
	case pairsignal.OTAApply, pairsignal.OTARequestorApply:
		a := diagreport.OTAApply{At: e.At, Version: e.Version, Reason: e.Cause, Error: e.DebugText}
		if e.HasStatus {
			a.Action = applyAction(e.Status)
			d := e.Seconds
			a.DelayS = &d
		}
		p.applies.Add(a)
	case pairsignal.OTANotify:
		p.events.Add(diagreport.OTAEvent{At: e.At, Kind: diagreport.OTAEventNotifyApplied, Version: e.Version})
	case pairsignal.OTAReason:
		p.reasonEvent(e)
	case pairsignal.OTAState:
		s := diagreport.OTAState{At: e.At, From: UpdateStateName(e.From), To: UpdateStateName(e.To), Reason: e.Cause}
		if e.TargetVersion != 0 {
			v := e.TargetVersion
			s.Target, p.rec.TargetVersion = &v, &v
		}
		p.rec.PeerState = s.To
		p.states.Add(s)
	case pairsignal.OTADownload:
		p.download(e)
	case pairsignal.OTARequestorEvent:
		p.requestorEvent(e)
	default:
		// Another recorder's signal; a lookup arrives through its own path.
	}
	return p.endedBy(b.side, e)
}

// endedBy reports whether e ends an update attempt of p: on the requestor
// side its return to Idle after more than a query answered with no image,
// and its verdict on an apply at start-up. On the provider side the
// attempt's status ends it ([OTABook.Status]): a failed transfer the
// requestor retries is the same attempt. A plain no-image cycle keeps
// only its newest query.
func (p *otaPeer) endedBy(side string, e pairsignal.Event) bool {
	switch {
	case e.Kind == pairsignal.OTARequestorEvent && (e.Cause == pairsignal.OTAVersionApplied || e.Cause == pairsignal.OTAVersionNotTaken):
		return true
	case side == diagreport.OTASideRequestor && e.Kind == pairsignal.OTAState && requestordef.UpdateStateEnum(e.To) == requestordef.UpdateStateIdle:
		if p.attempted() {
			return true
		}
		p.trim()
	case side == diagreport.OTASideProvider && e.Kind == pairsignal.OTAQuery && !p.attempted():
		// The provider has no Idle to wait for: the query just recorded stays.
		p.trim()
	}
	return false
}

// attempted reports whether p holds more than queries answered with no
// image: an offer, a Busy, an error, a transfer, an apply or an event.
func (p *otaPeer) attempted() bool {
	if len(p.transfers) > 0 || len(p.applies.Items()) > 0 || len(p.events.Items()) > 0 {
		return true
	}
	for _, q := range p.queries.Items() {
		if q.Status == nil || provdef.StatusEnum(*q.Status) != provdef.StatusNotAvailable || q.Error != "" {
			return true
		}
	}
	return false
}

// trim keeps only p's newest query, its states gone: the record of a
// no-image cycle does not grow into the next attempt's report.
func (p *otaPeer) trim() {
	items := p.queries.Items()
	p.queries = Ring[diagreport.OTAQuery](otaEntries)
	if len(items) > 0 {
		p.queries.Add(items[len(items)-1])
	}
	p.states = Ring[diagreport.OTAState](otaEntries)
}

// query records a query's answer, with the manager's reason for an answer
// of no image.
func (p *otaPeer) query(e pairsignal.Event) {
	q := diagreport.OTAQuery{At: e.At, Reason: e.Cause, Version: e.Version, CanConsent: e.CanConsent, ConsentNeeded: e.Extended, Error: e.DebugText}
	if e.HasStatus {
		st := e.Status
		q.Status, q.StatusName = &st, queryStatusName(st)
	}
	if e.HasDelay {
		d := e.Seconds
		q.DelayS = &d
	}
	if e.TargetVersion != 0 {
		v := e.TargetVersion
		q.Offered, p.rec.TargetVersion = &v, &v
	}
	if q.Reason == diagreport.ReasonNoImage && p.reason != "" {
		q.Reason = p.reason
	}
	p.reason = ""
	v := e.Version
	p.rec.RunningVersion = &v
	if e.VendorID != 0 {
		vid, pid := e.VendorID, e.ProductID
		p.rec.VendorID, p.rec.ProductID = &vid, &pid
	}
	if e.URI != "" {
		p.rec.ImageURI = imageURI(e.URI)
	}
	if e.TokenID != "" {
		p.rec.Token = &diagreport.OTAToken{Bytes: e.TokenBytes, ID: e.TokenID}
	}
	switch e.Cause {
	case diagreport.ReasonConsentObtaining:
		p.rec.Consent = "obtaining"
	case diagreport.ReasonConsentDenied:
		p.rec.Consent = "denied"
	case diagreport.ReasonConsentUnknown:
		p.rec.Consent = "unknown"
	case diagreport.ReasonConsentDelegated:
		p.rec.Consent = "delegated"
	}
	p.queries.Add(q)
}

// reasonEvent records a manager's reason: those that explain an answer of
// no image wait for it, the others are events.
func (p *otaPeer) reasonEvent(e pairsignal.Event) {
	switch e.Cause {
	case pairsignal.OTANoCandidate, pairsignal.OTANoConsent, pairsignal.OTAPeerMismatch:
		p.reason = e.Cause
		if e.Cause == pairsignal.OTANoConsent {
			p.rec.Consent = "none"
		}
		return
	}
	kind := e.Cause
	switch e.Cause {
	case pairsignal.OTAAnnounced:
		kind = diagreport.OTAEventAnnounced
	case pairsignal.OTAUnknownTokenVersion0:
		kind = diagreport.OTAEventApplyUnknownToken
	}
	if e.TargetVersion != 0 {
		v := e.TargetVersion
		p.rec.TargetVersion = &v
	}
	p.events.Add(diagreport.OTAEvent{At: e.At, Kind: kind, Version: e.Version})
}

// download records the requestor's download attempt.
func (p *otaPeer) download(e pairsignal.Event) {
	t := &diagreport.OTATransfer{
		Start: e.At, End: e.At, Attempt: e.Count, Bytes: e.Bytes, Length: e.Length, IdleBoundMS: bdx.TransferIdleTimeout.Milliseconds(),
		Result: diagreport.TransferFailed, Error: e.DebugText,
	}
	switch {
	case e.Cause == pairsignal.OTADownloadFinished:
		t.Result = diagreport.TransferFinished
	case e.Cause == pairsignal.OTADownloadTimeout:
		t.Error = "no message from the provider within the idle bound"
	case e.HasStatus:
		c := e.Code
		t.Status, t.StatusBy = &c, "peer"
	case e.Extended:
		c := e.Code
		t.Status, t.StatusBy = &c, "own"
	}
	if e.Cause == pairsignal.OTADownloadTimeout {
		// The idle bound passed: the last block came that long before.
		t.LastBlock = e.At.Add(-bdx.TransferIdleTimeout)
		t.Start = t.LastBlock
	}
	p.addTransfer(t)
}

// requestorEvent records the requestor's own events.
func (p *otaPeer) requestorEvent(e pairsignal.Event) {
	ev := diagreport.OTAEvent{At: e.At, Version: e.Version, Text: e.DebugText}
	switch e.Cause {
	case pairsignal.OTADownloadError:
		ev.Kind = diagreport.OTAEventDownloadError
		b := e.Bytes
		ev.Bytes, ev.Code = &b, e.PlatformCode
	case pairsignal.OTAVersionApplied:
		ev.Kind = diagreport.OTAEventVersionApplied
	case pairsignal.OTAVersionNotTaken:
		ev.Kind = diagreport.OTAEventAppliedBelowStartUp
		if e.TargetVersion != 0 {
			v := e.TargetVersion
			p.rec.TargetVersion = &v
		}
	case pairsignal.OTAImageInvalid:
		ev.Kind = diagreport.OTAEventImageInvalid
	case pairsignal.OTAStorageFailed:
		ev.Kind = diagreport.OTAEventStorageFailed
	case pairsignal.OTAConsentAsked:
		ev.Kind = diagreport.OTAEventConsentAsked
		p.rec.Consent = "asked"
	case pairsignal.OTAConsentDenied:
		ev.Kind = diagreport.OTAEventConsentChanged
		p.rec.Consent = "denied"
	case pairsignal.OTARefusedProtocol, pairsignal.OTARefusedIncomplete, pairsignal.OTARefusedURINode, pairsignal.OTARefusedVersion, pairsignal.OTARefusedNoConsent:
		// A refusal of the answer: the reason of the last query.
		if items := p.queries.Items(); len(items) > 0 {
			q := items[len(items)-1]
			q.Reason = e.Cause
			p.queries.replaceLast(q)
		}
		ev.Kind = e.Cause
	default:
		ev.Kind = e.Cause // one this recorder does not know says nothing of the query
	}
	p.events.Add(ev)
}

func (p *otaPeer) addTransfer(t *diagreport.OTATransfer) {
	if len(p.transfers) >= otaTransfers {
		p.transfers = slices.Delete(p.transfers, 0, 1)
		p.dropped++
	}
	p.transfers = append(p.transfers, t)
}

// Event records an update event of the controller's manager (the
// diagreport OTAEvent… kinds) for the peer k.
func (b *OTABook) Event(k OTAKey, e diagreport.OTAEvent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e.At.IsZero() {
		e.At = b.now()
	}
	p := b.peerLocked(k, e.At)
	if e.Version != 0 && (e.Kind == diagreport.OTAEventQueued || e.Kind == diagreport.OTAEventApplying) {
		v := e.Version
		p.rec.TargetVersion = &v
	}
	p.events.Add(e)
}

// lookup records a product check.
func (b *OTABook) lookup(e pairsignal.Event) {
	l := diagreport.OTALookup{
		At: e.At, VendorID: e.VendorID, ProductID: e.ProductID, Current: e.Version, Outcome: e.Cause,
		DurationMS: e.Duration.Milliseconds(), BoundMS: e.Bound.Milliseconds(), Error: e.DebugText,
	}
	if e.TargetVersion != 0 {
		v := e.TargetVersion
		l.Version = &v
	}
	if e.Code != 0 {
		c := int(e.Code)
		l.HTTPStatus = &c
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	k := [2]uint16{e.VendorID, e.ProductID}
	r, ok := b.lookups.Get(k)
	if !ok {
		if first, _, held := b.lookups.First(); held && b.lookups.Len() >= otaProducts {
			b.lookups.Delete(first)
		}
		ring := Ring[diagreport.OTALookup](otaLookups)
		r = &ring
		b.lookups.Set(k, r)
	}
	r.Add(l)
}

// Transfer follows one BDX transfer this side serves to the peer of s
// (the provider side): its negotiated parameters, blocks, bytes, the
// last block's time, a StatusReport either side sent, and its end. The
// callbacks run on the transfer's goroutine and only count under the
// book's lock.
func (b *OTABook) Transfer(s *bdx.ServerSession) {
	peer := s.Peer()
	k := OTAKey{Fabric: uint8(peer.FabricIndex), Node: uint64(peer.NodeID)}
	at := b.now()
	t := &diagreport.OTATransfer{Start: at, Result: diagreport.TransferRunning, IdleBoundMS: bdx.TransferIdleTimeout.Milliseconds()}
	b.mu.Lock()
	b.peerLocked(k, at).addTransfer(t)
	b.mu.Unlock()
	update := func(fn func(now time.Time)) {
		now := b.now()
		res, negotiated := s.Negotiated()
		b.mu.Lock()
		defer b.mu.Unlock()
		if negotiated && t.BlockSize == 0 {
			t.BlockSize, t.Drive, t.Length = res.BlockSize, driveName(res.Mode), res.Length
		}
		fn(now)
	}
	s.OnMessage(func(m bdx.MessageEvent) {
		switch {
		case m.ProtocolID == bdx.ProtocolID && (bdx.MessageType(m.Opcode) == bdx.MessageBlock || bdx.MessageType(m.Opcode) == bdx.MessageBlockEOF):
			update(func(now time.Time) { t.Blocks++; t.LastBlock = now })
		case m.ProtocolID == bdx.SecureChannelProtocolID && m.Opcode == bdx.OpcodeStatusReport && len(m.Payload) >= 8:
			general := binary.LittleEndian.Uint16(m.Payload[0:2])
			proto := binary.LittleEndian.Uint32(m.Payload[2:6])
			code := binary.LittleEndian.Uint16(m.Payload[6:8])
			if general == 0 || proto != uint32(bdx.ProtocolID) {
				return
			}
			by := "peer"
			if m.Sent {
				by = "own"
			}
			update(func(time.Time) { t.Status, t.StatusBy = &code, by })
		}
	})
	s.OnProgress(func(_ context.Context, transferred uint64, total *uint64) {
		update(func(time.Time) {
			t.Bytes = transferred
			if total != nil {
				l := *total
				t.Length = &l
			}
		})
	})
	s.OnFinished(func(_ context.Context, total uint64) {
		update(func(now time.Time) { t.Bytes, t.Result, t.End = total, diagreport.TransferFinished, now })
	})
	s.OnCancelled(func(context.Context) {
		update(func(now time.Time) {
			if t.Result == diagreport.TransferRunning {
				t.Result, t.End = diagreport.TransferCancelled, now
			}
		})
	})
	s.OnClosed(func(context.Context) {
		update(func(now time.Time) {
			if t.Result == diagreport.TransferRunning {
				t.Result, t.End = diagreport.TransferFailed, now
			}
		})
	})
}

// Status records the provider's status of k's update attempt: Done and
// Cancelled end the attempt, the others are events, named in the text.
func (b *OTABook) Status(k OTAKey, status core.OTAUpdateStatus, version uint32) {
	at := b.now()
	ev := diagreport.OTAEvent{At: at, Kind: diagreport.OTAEventStatus, Version: version, Text: status.String()}
	ended := false
	switch status {
	case core.OTAUpdateDone:
		ev.Kind, ev.Text, ended = diagreport.OTAEventDone, "", true
	case core.OTAUpdateCancelled:
		ev.Kind, ev.Text, ended = diagreport.OTAEventCancelled, "", true
	default: // under way
	}
	b.mu.Lock()
	b.peerLocked(k, at).events.Add(ev)
	b.mu.Unlock()
	if ended && b.ended != nil {
		b.ended(k)
	}
}

// SetPeerState records the requestor's UpdateState as the provider last
// read it (a controller's subscription cache), "" for unknown.
func (b *OTABook) SetPeerState(k OTAKey, state string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p := b.peers[k]; p != nil {
		p.rec.PeerState = state
	}
}

// Snapshot is k's record now: a copy, with the lookups of its product
// (vid and pid when the record names none), nil when the book holds none;
// started is when the record began.
func (b *OTABook) Snapshot(k OTAKey, vid, pid *uint16) (rec *diagreport.OTARecord, started time.Time, dropped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.snapshotLocked(k, vid, pid)
}

// snapshotLocked is [OTABook.Snapshot] under b.mu.
func (b *OTABook) snapshotLocked(k OTAKey, vid, pid *uint16) (rec *diagreport.OTARecord, started time.Time, dropped int) {
	p := b.peers[k]
	if p == nil {
		return nil, time.Time{}, 0
	}
	out := p.rec
	out.Queries, out.Applies, out.States, out.Events = p.queries.Items(), p.applies.Items(), p.states.Items(), p.events.Items()
	for _, t := range p.transfers {
		c := *t
		out.Transfers = append(out.Transfers, c)
	}
	if out.VendorID == nil && vid != nil && pid != nil {
		out.VendorID, out.ProductID = vid, pid
	}
	if out.VendorID != nil && out.ProductID != nil {
		if r, ok := b.lookups.Get([2]uint16{*out.VendorID, *out.ProductID}); ok {
			out.Lookups = r.Items()
		}
	}
	return &out, p.started, p.queries.Dropped + p.applies.Dropped + p.states.Dropped + p.events.Dropped + p.dropped
}

// Reset drops k's record after its report was cut: the next update of
// the peer starts a record of its own, so a report holds one update.
func (b *OTABook) Reset(k OTAKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.peers, k)
}

// Forget drops every record of fabric (a removed fabric: an index the
// next fabric reuses inherits nothing).
func (b *OTABook) Forget(fabric uint8) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, p := range b.peers {
		// A requestor's one record names its provider's fabric in the
		// record, not in the key.
		if k.Fabric == fabric || p.rec.FabricIndex == fabric {
			delete(b.peers, k)
		}
	}
}

// Has reports a record of k.
func (b *OTABook) Has(k OTAKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.peers[k] != nil
}

func driveName(m bdx.DriverMode) string {
	if m == bdx.SenderDrive {
		return "sender"
	}
	return "receiver"
}

// applyAction names an ApplyUpdateActionEnum.
func applyAction(a uint8) string {
	switch provdef.ApplyUpdateActionEnum(a) {
	case provdef.ApplyUpdateActionProceed:
		return diagreport.ApplyProceed
	case provdef.ApplyUpdateActionAwaitNextAction:
		return diagreport.ApplyAwaitNextAction
	case provdef.ApplyUpdateActionDiscontinue:
		return diagreport.ApplyDiscontinue
	}
	return fmt.Sprintf("action-%d", a)
}

// queryStatusName names a QueryImageResponse StatusEnum.
func queryStatusName(s uint8) string {
	switch provdef.StatusEnum(s) {
	case provdef.StatusUpdateAvailable:
		return "UpdateAvailable"
	case provdef.StatusBusy:
		return "Busy"
	case provdef.StatusNotAvailable:
		return "NotAvailable"
	case provdef.StatusDownloadProtocolNotSupported:
		return "DownloadProtocolNotSupported"
	}
	return fmt.Sprintf("status-%d", s)
}

// updateStateNames are the UpdateStateEnum values as the ota report spells
// them.
var updateStateNames = [...]string{
	requestordef.UpdateStateUnknown:              "unknown",
	requestordef.UpdateStateIdle:                 "idle",
	requestordef.UpdateStateQuerying:             "querying",
	requestordef.UpdateStateDelayedOnQuery:       "delayed-on-query",
	requestordef.UpdateStateDownloading:          "downloading",
	requestordef.UpdateStateApplying:             "applying",
	requestordef.UpdateStateDelayedOnApply:       "delayed-on-apply",
	requestordef.UpdateStateRollingBack:          "rolling-back",
	requestordef.UpdateStateDelayedOnUserConsent: "delayed-on-user-consent",
}

// UpdateStateName names an UpdateStateEnum as the ota report spells it.
func UpdateStateName(s uint8) string {
	if int(s) < len(updateStateNames) {
		return updateStateNames[s]
	}
	return fmt.Sprintf("state-%d", s)
}

// Report cuts k's report now: the record, its classification and the
// frame's fields a report of side has on both roles; nil when the book
// holds no record of k. The caller adds its environment, fabrics and
// sections, fits and keeps it. A report trigger TriggerUpdateEnded resets
// k's record, so the next update starts one of its own.
func (b *OTABook) Report(k OTAKey, role diagreport.Role, trigger string, vid, pid *uint16, extra func(*diagreport.OTARecord)) *diagreport.Report {
	// One lock for the copy and the reset: a signal between them would
	// be lost with the record.
	b.mu.Lock()
	rec, started, dropped := b.snapshotLocked(k, vid, pid)
	if rec != nil && trigger == diagreport.TriggerUpdateEnded {
		delete(b.peers, k)
	}
	b.mu.Unlock()
	if rec == nil {
		return nil
	}
	rec.Trigger = trigger
	if extra != nil {
		extra(rec)
	}
	now := b.now()
	r := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindOTA, Variant: diagreport.Full, ID: NewReportID(),
		Role: role, Start: started, End: now, Outcome: diagreport.OutcomeSucceeded,
		Module: ModuleInfo(), Salt: NewSalt(), Steps: []diagreport.Step{}, OTA: rec,
	}
	r.NoteTruncated("ota.entries", dropped)
	r.Diagnosis = diagreport.Classify(r)
	if r.Diagnosis.Code != "" && r.Diagnosis.Responsibility != diagreport.ResponsibilityNone {
		r.Outcome = diagreport.OutcomeFailed
		r.Error = r.Diagnosis.Summary
	}
	return r
}

// imageURI is an offered image's URI as a report keeps it in both
// variants: scheme, host and path, without user info, query or fragment
// — a signed download URL carries its credential there, as an ICE
// server's URL does its user name. A URI that does not parse keeps its
// scheme only.
func imageURI(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		scheme, _, _ := strings.Cut(raw, ":")
		return scheme + ":"
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}
