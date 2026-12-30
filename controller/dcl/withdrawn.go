// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/dcl"
)

// The withdrawal of a root: a PAA the production ledger lists no more is kept,
// marked, and no answer of the store any longer. matter.js trusts it until the
// host deletes it (BD-Matter-Controller-DclWithdrawnRoots).

// LedgerSnapshot are roots a ledger listed when they were taken, such as the
// DCL snapshot of controller/dcl/snapshot.
type LedgerSnapshot interface {
	// Roots are the production roots by subject key identifier, and the base
	// URL of the ledger they were taken from.
	Roots() (ledger string, roots map[attestation.KeyID]attestation.PAA)
}

// minRootsForShare and maxWithdrawnShare guard against a listing that is
// complete in form and lacks most of its roots: of a store that knows at least
// minRootsForShare roots of the ledger, one listing withdraws at most one in
// maxWithdrawnShare; a listing that would withdraw more withdraws none and is
// logged. With fewer roots a share says nothing, and every listing counts. Both
// values are this module's judgement: the ledger withdraws a root at a time, or
// those of one vendor, and it listed 74 roots when the module's snapshot was
// taken (controller/dcl/snapshot/data/SOURCE).
const (
	minRootsForShare  = 16
	maxWithdrawnShare = 4
)

// judgeRoots compares what the store and the snapshot hold as roots of the
// production ledger with refs, a listing of it that arrived whole: a root that
// is missing is withdrawn, a withdrawn one that is listed counts again. An empty
// listing and one that would be cut to maxRootsPerUpdate change nothing. What a
// host added itself ([CertificateStore.AddCertificate]) and the roots of the
// test ledger and of GitHub are not the production ledger's to withdraw.
func (s *CertificateStore) judgeRoots(ctx context.Context, refs []dcl.SubjectReference) {
	listed := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if id := normalizeKeyID(ref.SubjectKeyID); id != "" {
			listed[id] = true
		}
	}
	if len(listed) == 0 || len(refs) > maxRootsPerUpdate {
		return
	}
	now := s.clock.Now().UTC().Truncate(time.Millisecond)
	s.mu.Lock()
	known := 0
	var absent, again []storedCertificate
	judge := func(e storedCertificate) {
		switch withdrawn := !e.WithdrawnAt.IsZero(); {
		case withdrawn && listed[e.SubjectKeyID]:
			e.WithdrawnAt = time.Time{}
			again = append(again, e)
		case !withdrawn:
			known++
			if !listed[e.SubjectKeyID] {
				e.WithdrawnAt = now
				absent = append(absent, e)
			}
		}
	}
	shipped := s.snapshotRoots()
	for id := range s.index {
		e := s.index[id]
		_, inSnapshot := shipped[id]
		switch {
		case e.HostAdded:
			delete(shipped, id)
		case e.kind() == KindPAA && e.IsProduction && (e.ProductionLedger || inSnapshot):
			judge(e)
			delete(shipped, id)
		}
	}
	for id := range shipped {
		judge(shipped[id])
	}
	refused := known >= minRootsForShare && len(absent)*maxWithdrawnShare > known
	if !refused {
		for i := range absent {
			s.index[absent[i].SubjectKeyID] = absent[i]
		}
	}
	for i := range again {
		s.index[again[i].SubjectKeyID] = again[i]
	}
	s.mu.Unlock()

	if refused {
		s.log.WarnContext(ctx, "dcl.certificates.withdrawals_refused", slog.Int("missing", len(absent)), slog.Int("known", known), slog.Int("listed", len(listed)),
			slog.String("message", "The production ledger's list lacks so many of the known roots that it is taken for incomplete; none of them is withdrawn"))
		absent = nil
	}
	for i := range absent {
		s.log.WarnContext(ctx, "dcl.certificates.withdrawn", slog.String("skid", absent[i].SubjectKeyID), slog.String("subject", absent[i].Subject),
			slog.String("message", "The production ledger lists this PAA no more; devices it attests are not trusted until it does again"))
	}
	for i := range again {
		s.log.InfoContext(ctx, "dcl.certificates.listed_again", slog.String("skid", again[i].SubjectKeyID), slog.String("subject", again[i].Subject),
			slog.String("message", "The production ledger lists this withdrawn PAA again; it counts from now on"))
	}
	if len(absent)+len(again) > 0 {
		// An update that ends early keeps it too.
		s.saveIndex(context.WithoutCancel(ctx))
	}
}

// snapshotRoots are the roots of the host's snapshot as entries of the store, by
// key identifier; none when it was taken from another ledger, whose roots this
// one's listing says nothing about.
func (s *CertificateStore) snapshotRoots() map[string]storedCertificate {
	if s.opts.Snapshot == nil {
		return nil
	}
	ledger, roots := s.opts.Snapshot.Roots()
	asked := s.opts.Client.BaseURL
	if asked == "" {
		asked = dcl.ProductionURL
	}
	if strings.TrimRight(ledger, "/") != strings.TrimRight(asked, "/") {
		return nil
	}
	out := make(map[string]storedCertificate, len(roots))
	for skid, root := range roots {
		if !root.Production {
			continue
		}
		id := hexUpper([]byte(skid))
		m := CertificateMetadata{SubjectKeyID: id, IsRoot: true, IsProduction: true, Kind: KindPAA}
		if c, err := parseTrustStoreCertificate(root.DER, KindPAA); err == nil {
			m = metadataOf(c, KindPAA, true)
		}
		m.FetchedAt = root.FetchedAt
		out[id] = storedCertificate{CertificateMetadata: m, DER: root.DER, ProductionLedger: true}
	}
	return out
}

// listedAgain ends the withdrawal of the root id, which the production ledger
// lists.
func (s *CertificateStore) listedAgain(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.index[id]; ok && !e.WithdrawnAt.IsZero() {
		e.WithdrawnAt = time.Time{}
		s.index[id] = e
	}
}
