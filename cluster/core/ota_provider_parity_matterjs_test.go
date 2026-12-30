// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/cluster/spec"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	"thingfabric.dev/go-fabric/datatype"
)

// TestParityMatterJS_OTAProviderDefinition: the server serves the generated
// definition, held against the snapshot (spectest.CheckDefinition) — the
// element file ota-software-update-provider.element.ts: cluster 0x29
// revision 1 (:18-20), no attribute but the globals, QueryImage 0x00 →
// QueryImageResponse 0x01, ApplyUpdateRequest 0x02 → ApplyUpdateResponse
// 0x03, NotifyUpdateApplied 0x04 → status (:22-80), every request at
// Operate access ("O").
func TestParityMatterJS_OTAProviderDefinition(t *testing.T) {
	t.Parallel()
	spectest.CheckDefinition(t, versiontest.Profile(), provdef.Definition(versiontest.Profile()))
	f := newOTAFixture(t, nil)
	if f.p.MatterDescribe().ID != 0x0029 || provdef.Definition(versiontest.Profile()).Revision != 1 {
		t.Fatalf("cluster 0x%04X revision %d", f.p.MatterDescribe().ID, provdef.Definition(versiontest.Profile()).Revision)
	}
	if v, ok := f.p.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), spec.AttrClusterRevision); !ok || v != uint16(1) {
		t.Fatalf("ClusterRevision %v %v", v, ok)
	}
	if got := f.p.MatterDescribe().AcceptedCommands; !slices.Equal(got, []datatype.CommandID{0x00, 0x02, 0x04}) {
		t.Errorf("AcceptedCommandList %v", got)
	}
	if got := f.p.MatterDescribe().GeneratedCommands; !slices.Equal(got, []datatype.CommandID{0x01, 0x03}) {
		t.Errorf("GeneratedCommandList %v", got)
	}
	for _, cmd := range []datatype.CommandID{provdef.CmdQueryImage, provdef.CmdApplyUpdateRequest, provdef.CmdNotifyUpdateApplied} {
		c := provdef.Definition(versiontest.Profile()).Command(cmd, spec.Request)
		if c == nil || c.Access.WritePrivilege() != datatype.PrivilegeOperate {
			t.Errorf("command 0x%02X access %+v, want Operate", cmd, c)
		}
	}
}

// TestParityMatterJS_OTAProviderConstants: the server's numbers are
// OtaSoftwareUpdateProviderServer.ts's — the 32-byte token (:42), the
// day-long DelayedActionTime cap (:40), Busy for two minutes while an
// update runs (:193) and five when BDX cannot be enabled (:271), the
// 120-second consent retry (:206), the two-minute Discontinue (:363), the
// five-minute transfer idle timeout (:262) and OTA_PROGRESS_TIMEOUT
// (OtaProgress.ts:14, 15 minutes).
func TestParityMatterJS_OTAProviderConstants(t *testing.T) {
	t.Parallel()
	for name, got := range map[string][2]time.Duration{
		"busy":         {otaBusyRetry, 2 * time.Minute},
		"bdx busy":     {otaBdxBusyRetry, 5 * time.Minute},
		"consent":      {otaConsentRetry, 120 * time.Second},
		"stale":        {otaProgressTimeout, 15 * time.Minute},
		"idle timeout": {otaBdxMessageTimeout, 5 * time.Minute},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %v, want %v", name, got[0], got[1])
		}
	}
	if otaUpdateTokenLength != 32 || otaMaxDelayedActionTime != 86_400 || otaScope != "ota" {
		t.Errorf("token %d, cap %d, scope %q", otaUpdateTokenLength, otaMaxDelayedActionTime, otaScope)
	}
}

// TestParityMatterJS_OTAProviderResponseFields: two answers go out with
// the fields matter.js gives them — UpdateAvailable with ImageUri,
// SoftwareVersion, SoftwareVersionString, UpdateToken, UserConsentNeeded
// and MetadataForRequestor (OtaSoftwareUpdateProviderServer.ts:313-321)
// and without DelayedActionTime, ApplyUpdateResponse Discontinue with a
// DelayedActionTime of 120 s (OtaSoftwareUpdateProviderServer.ts:360-365)
// — and decode with the generated codecs the requestor uses.
func TestParityMatterJS_OTAProviderResponseFields(t *testing.T) {
	t.Parallel()
	f := newOTAFixture(t, otaDelegatesConsent) // UserConsentNeeded goes out only for a delegated consent
	f.src.img.MetadataForRequestor = []byte{1, 2, 3}
	yes := true
	req := bdxQuery()
	req.RequestorCanConsent = &yes
	r := f.query(t, 7, req)
	b := spectest.Encode(t, r)
	back, err := spec.DecodeStruct[provdef.QueryImageResponse](spectest.Decode(t, b))
	if err != nil {
		t.Fatal(err)
	}
	if back.Status != provdef.StatusUpdateAvailable || back.ImageUri == nil || back.SoftwareVersion == nil || back.SoftwareVersionString == nil ||
		back.UpdateToken == nil || back.UserConsentNeeded == nil || !*back.UserConsentNeeded || back.MetadataForRequestor == nil ||
		back.DelayedActionTime != nil {
		t.Fatalf("UpdateAvailable %+v", back)
	}
	// A version other than the token's is refused (#applyAllowed,
	// SoftwareUpdateManager.ts:1961-1966).
	a := f.apply(t, *r.UpdateToken, 3)
	ab, err := spec.DecodeStruct[provdef.ApplyUpdateResponse](spectest.Decode(t, spectest.Encode(t, a)))
	if err != nil || ab.Action != provdef.ApplyUpdateActionDiscontinue || ab.DelayedActionTime != 120 {
		t.Fatalf("ApplyUpdateResponse %+v %v", ab, err)
	}
}

// The provider's answers of matter.js packages/node/test/behaviors/ota/OtaTest.ts
// at 2fc8945be. matter.js drives a requestor to the provider on a MockSite
// pair and rewrites its requests (applyRewritten :1778-1862, the admission
// table :5680-5824); the provider's answer is the observable, so these run
// on the provider (otaFixture) and its default manager
// (NewOTAStandaloneManager), the requests as the requestor sends them. A
// removed consent is the manager's removeConsent on the attempts
// (OTAUpdateAttempts.RemoveConsent, SoftwareUpdateManager.ts:1670-1692);
// the queue's half of each case is controller/internal/updates'.

// removeConsent is SoftwareUpdateManager.removeConsent's half on the
// attempts, as a manager with a consent list runs it.
func (f *otaFixture) removeConsent(version uint32, all bool) {
	m := f.p.mgr.(*otaStandaloneManager)
	m.mu.Lock()
	m.set.RemoveConsent(otaTestPeer, version, all)
	m.mu.Unlock()
}

// TestParityMatterJS_OTAProviderApplyTable ports the apply rows of
// OtaTest.ts:1864-1960 (applyRewritten), :1658 and :5227 at 2fc8945be:
// the table of applyUpdate (SoftwareUpdateManager.ts:1913-1972). The two
// rows whose consent moved to the next version (newVersion + 1,
// OtaTest.ts:1876-1882; consent "moved-to-next-version",
// OtaTest.ts:1896-1900) are controller/internal/updates'.
func TestParityMatterJS_OTAProviderApplyTable(t *testing.T) {
	t.Parallel()
	unknownToken := []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08}
	removed := func(f *otaFixture) { f.removeConsent(2, false) }
	staleAfterRemoval := func(f *otaFixture) {
		f.removeConsent(2, false)
		// The node's next query ends the attempt, which is stale by now.
		f.clock.Advance(16 * time.Minute)
		if r := f.query(t, 8, provdef.QueryImageRequest{VendorId: 0xFFF1, ProductId: 0x8001, SoftwareVersion: 1}); r.Status != provdef.StatusDownloadProtocolNotSupported {
			t.Fatalf("the query that ends the stale attempt: %+v", r)
		}
	}
	for _, tc := range []struct {
		name    string
		before  func(*otaFixture)
		token   []byte
		version uint32
		want    provdef.ApplyUpdateActionEnum
		status  OTAUpdateStatus
	}{
		{"applies the version of a known update token when the requestor asks for version 0", nil, nil, 0, provdef.ApplyUpdateActionProceed, OTAUpdateApplying},
		{"refuses a version other than 0 that differs from its update token", nil, nil, 3, provdef.ApplyUpdateActionDiscontinue, OTAUpdateCancelled},
		{"applies the version of its update token once its consent is gone without removeConsent(), as the offer allowed it", nil, nil, 2, provdef.ApplyUpdateActionProceed, OTAUpdateApplying},
		{"refuses the version of its update token once the consent is removed without a queued update", removed, nil, 2, provdef.ApplyUpdateActionDiscontinue, OTAUpdateCancelled},
		{"applies a consented version under an update token it does not know, as after a restart", nil, unknownToken, 2, provdef.ApplyUpdateActionProceed, OTAUpdateApplying},
		{"refuses version 0 under an update token it does not know", nil, unknownToken, 0, provdef.ApplyUpdateActionDiscontinue, OTAUpdateQuerying},
		{"applies a version above 0 under an update token it does not know, also without a consent", nil, unknownToken, 1, provdef.ApplyUpdateActionProceed, OTAUpdateApplying},
		{"applies a version above 0 under an update token whose attempt a new query ended as stale, also after its consent was removed", staleAfterRemoval, nil, 2, provdef.ApplyUpdateActionProceed, OTAUpdateApplying},
		{"refuses version 0 for a known update token once its consent is gone", removed, nil, 0, provdef.ApplyUpdateActionDiscontinue, OTAUpdateCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOTAFixture(t, nil)
			r := f.query(t, 7, bdxQuery())
			if tc.before != nil {
				tc.before(f)
			}
			token := tc.token
			if token == nil {
				token = *r.UpdateToken
			}
			if got := f.apply(t, token, tc.version).Action; got != tc.want {
				t.Fatalf("action %d, want %d", got, tc.want)
			}
			states := f.status.states()
			if last := states[len(states)-1]; last != tc.status {
				t.Errorf("last status %v, want %v (all %v)", last, tc.status, states)
			}
		})
	}

	t.Run("tracks an allowed apply under an update token it did not hand out as an applying update", func(t *testing.T) {
		t.Parallel()
		f := newOTAFixture(t, nil)
		f.query(t, 7, bdxQuery())
		f.apply(t, unknownToken, 2)
		a := f.p.mgr.AttemptFor(context.Background(), otaTestPeer, unknownToken)
		if a == nil || a.Status() != OTAUpdateApplying || !a.Answered() {
			t.Fatalf("attempt %v", a)
		}
		if f.attempts() != 1 {
			t.Errorf("%d attempts: the apply's attempt replaces the query's", f.attempts())
		}
	})

	// The provider's half of OtaTest.ts:1658-1691: both requests get
	// Proceed. That the update is reported applying once is not checked.
	t.Run("answers a resent apply request of an applying attempt again and reports it applying once", func(t *testing.T) {
		t.Parallel()
		f := newOTAFixture(t, nil)
		r := f.query(t, 7, bdxQuery())
		for range 2 {
			if a := f.apply(t, *r.UpdateToken, 2); a.Action != provdef.ApplyUpdateActionProceed {
				t.Fatalf("apply %+v", a)
			}
		}
	})

	// The removal of the consent of an applying update does not stop it
	// (OtaTest.ts:5227-5251).
	t.Run("lets an applying update apply again once its consent is removed, which hasConsent() no longer reports", func(t *testing.T) {
		t.Parallel()
		f := newOTAFixture(t, nil)
		r := f.query(t, 7, bdxQuery())
		f.apply(t, *r.UpdateToken, 2)
		f.removeConsent(0, true)
		if a := f.apply(t, *r.UpdateToken, 2); a.Action != provdef.ApplyUpdateActionProceed {
			t.Fatalf("apply after the removal %+v, want Proceed", a)
		}
	})
}

// TestParityMatterJS_OTAProviderApplyDelay ports the wire half of OtaTest.ts
// :2018-2038 at 2fc8945be: what a Proceed sends under the provider's apply
// delay, set by OTAProviderConfig's ApplyDelay field. The
// RebootResubscribeArmer half is SoftwareUpdateManager's (the register
// names it).
func TestParityMatterJS_OTAProviderApplyDelay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  uint32
	}{
		{"expects the device's return only after the delay it was allowed to apply with", 180 * time.Second, 180},
		{"rounds an apply delay up to whole seconds, since it is a minimum wait", 1500 * time.Millisecond, 2},
		{"sends at most a day of apply delay, which a requestor may treat a longer one as", 48 * time.Hour, 86_400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOTAFixture(t, func(c *OTAProviderConfig) { c.ApplyDelay = tc.delay })
			r := f.query(t, 7, bdxQuery())
			if a := f.apply(t, *r.UpdateToken, 2); a.Action != provdef.ApplyUpdateActionProceed || a.DelayedActionTime != tc.want {
				t.Errorf("ApplyUpdateResponse %+v, want Proceed %d", a, tc.want)
			}
			if a := f.p.mgr.AttemptFor(context.Background(), otaTestPeer, *r.UpdateToken); a == nil || a.ApplyDelay() != time.Duration(tc.want)*time.Second {
				t.Errorf("the attempt applies with %v, want %d s", a.ApplyDelay(), tc.want)
			}
		})
	}

	// The attempt of an apply with a delay is not stale while the device
	// waits it out (OtaTest.ts:2039, OtaUpdateAttempts.ts:107-110).
	t.Run("does not count an update as stalled while the device waits out its apply delay", func(t *testing.T) {
		t.Parallel()
		f := newOTAFixture(t, func(c *OTAProviderConfig) { c.ApplyDelay = time.Hour })
		r := f.query(t, 7, bdxQuery())
		f.apply(t, *r.UpdateToken, 2)
		a := f.p.mgr.AttemptFor(context.Background(), otaTestPeer, *r.UpdateToken)
		if a.IsStale(f.clock.Now().Add(time.Hour + 14*time.Minute)) {
			t.Error("stale within the apply delay and the progress timeout")
		}
		if !a.IsStale(f.clock.Now().Add(time.Hour + 16*time.Minute)) {
			t.Error("not stale after the apply delay and the progress timeout")
		}
	})
}

// TestParityMatterJS_OTAProviderAdmission ports the admission table of
// OtaTest.ts at 2fc8945be ("admits a new query of a node with a running
// attempt", the rows of 91df584ef included) on the default manager: the
// rows that read the attempts and the transfer (admitQuery,
// SoftwareUpdateManager.ts:1826-1897 at 2fc8945be). The linked-update half
// (stillLinked, the suppressed startUp) is controller/internal/updates';
// "answers busy and keeps the attempt when the transfer of a node that
// restarted cannot be cancelled" needs a failing cancel, which the BDX
// responder's forced close never is — it is ported on the manager's seam.
func TestParityMatterJS_OTAProviderAdmission(t *testing.T) {
	t.Parallel()
	// activity has the transfer's session (7) last active at transfer and
	// the query's (8) at query, relative to the fixture's start.
	activity := func(start time.Time, transfer, query time.Duration) func(datatype.SessionID) (time.Time, bool) {
		return func(id datatype.SessionID) (time.Time, bool) {
			switch id {
			case 7:
				return start.Add(transfer), true
			case 8:
				return start.Add(query), true
			default:
				return time.Time{}, false
			}
		}
	}
	for _, tc := range []struct {
		name            string
		transfer, query time.Duration
		download, stale bool
		// attemptEnded ends the attempt outside the manager, so that the
		// query meets a transfer without one.
		attemptEnded      bool
		querySession      uint16
		admitted, ended   bool
		rebootQueries     int
		transferCancelled bool
	}{
		{name: "ends a stale attempt, resets its update and cancels its BDX transfer, also when it looks newer", download: true, stale: true, transfer: time.Hour, querySession: 8, admitted: true, ended: true, transferCancelled: true},
		{name: "cancels a BDX transfer that is left without an attempt, on the session of the query", download: true, attemptEnded: true, querySession: 7, admitted: true, ended: true, transferCancelled: true},
		// The startUp suppression is the queue's (controller/internal/updates).
		{name: "cancels a BDX transfer that a restart left without an attempt", download: true, attemptEnded: true, query: time.Second, querySession: 8, admitted: true, ended: true, transferCancelled: true},
		{name: "ends an attempt without a BDX transfer and resets its update", querySession: 8, admitted: true, ended: true},
		{name: "cancels the transfer of a node that restarted, ends its attempt, resets its update and suppresses the startUp", download: true, query: time.Second, querySession: 8, admitted: true, ended: true, rebootQueries: 1, transferCancelled: true},
		{name: "answers busy while the transfer runs on the session of the query", download: true, querySession: 7},
		{name: "answers busy while the transfer on another session is as recent as the session of the query", download: true, querySession: 8},
		{name: "answers busy while the transfer is newer than the session of the query", download: true, transfer: time.Second, querySession: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			restarts := &restartLog{}
			start := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
			var mgr *otaStandaloneManager
			f := newOTAFixture(t, func(c *OTAProviderConfig) {
				m := NewOTAStandaloneManager(OTAStandaloneManagerConfig{
					BDX: c.BDX, Clock: c.Clock, Logger: slog.New(restarts),
					SessionActivity: activity(start, tc.transfer, tc.query),
				}).(*otaStandaloneManager)
				c.Manager = m
				mgr = m
			})
			r := f.query(t, 7, bdxQuery())
			var done chan struct{}
			if tc.stale {
				f.holdTransfers()
			}
			if tc.download {
				_, done = f.startDownload(t, 7, *r.ImageUri)
			}
			if tc.stale {
				f.clock.Advance(16 * time.Minute)
			}
			first := f.p.mgr.AttemptFor(context.Background(), otaTestPeer, *r.UpdateToken)
			if tc.attemptEnded {
				mgr.mu.Lock()
				mgr.set.EndAttempt(first)
				mgr.mu.Unlock()
			}
			second := f.query(t, datatype.SessionID(tc.querySession), bdxQuery())
			if admitted := second.Status == provdef.StatusUpdateAvailable; admitted != tc.admitted {
				t.Fatalf("second query %+v, admitted %v", second, tc.admitted)
			}
			if !tc.admitted && (second.Status != provdef.StatusBusy || *second.DelayedActionTime != 120) {
				t.Errorf("not admitted: %+v, want Busy 120", second)
			}
			if first.Ended() != tc.ended {
				t.Errorf("first attempt ended %v, want %v", first.Ended(), tc.ended)
			}
			if got := restarts.sessions(); len(got) != tc.rebootQueries || (tc.rebootQueries > 0 && got[0] != uint64(tc.querySession)) {
				t.Errorf("queries admitted for a restart %v, want %d on session %d", got, tc.rebootQueries, tc.querySession)
			}
			if done != nil {
				if tc.transferCancelled {
					limit, stop := context.WithTimeout(context.Background(), 5*time.Second)
					select {
					case <-done:
					case <-limit.Done():
						t.Fatal("the transfer of the restarted node was not cancelled")
					}
					stop()
				} else {
					_ = f.bdx.DisablePeerForScope(bdx.Peer{FabricIndex: datatype.FabricIndex(otaTestFabric), NodeID: datatype.NodeID(otaTestPeerNode)}, otaScope, true)
					<-done
				}
			}
		})
	}
}

// restartLog collects the sessions of the queries the manager logs as
// admitted for the requestor's restart: a cancelled transfer whose attempt
// still ran.
type restartLog struct {
	mu  sync.Mutex
	ids []uint64
}

func (l *restartLog) sessions() []uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.ids)
}

func (*restartLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *restartLog) WithAttrs([]slog.Attr) slog.Handler     { return l }
func (l *restartLog) WithGroup(string) slog.Handler          { return l }

func (l *restartLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message != "ota.provider.transfer_cancelled" {
		return nil
	}
	var session uint64
	orphaned := true
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "session_id":
			session = a.Value.Uint64()
		case "orphaned":
			orphaned = a.Value.Bool()
		}
		return true
	})
	if !orphaned {
		l.mu.Lock()
		l.ids = append(l.ids, session)
		l.mu.Unlock()
	}
	return nil
}

// TestParityMatterJS_OTAProviderConsentWhileQuerying ports OtaTest.ts
// :4985, :5826 and :6699 at 2fc8945be: a query whose attempt ends while the
// consent is asked for answers NotAvailable without a status of its own
// (offerUpdate false, SoftwareUpdateManager.ts:1754-1761), and one whose
// consent is granted reports Querying for its offer.
func TestParityMatterJS_OTAProviderConsentWhileQuerying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		remove   bool
		status   provdef.StatusEnum
		statuses []OTAUpdateStatus
	}{
		{"answers NotAvailable instead of an offer whose consent was removed while the query ran", true, provdef.StatusNotAvailable, []OTAUpdateStatus{OTAUpdateWaitForConsent}},
		{"reports Querying for an offer once the consent it waited for is granted", false, provdef.StatusUpdateAvailable, []OTAUpdateStatus{OTAUpdateWaitForConsent, OTAUpdateQuerying}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var f *otaFixture
			f = newOTAFixture(t, func(c *OTAProviderConfig) {
				otaNeedsRequestorConsent(c)
				c.Consent = otaConsentFunc(func() (OTAConsentState, time.Duration) {
					if tc.remove {
						f.removeConsent(0, true)
					}
					return OTAConsentGranted, 0
				})
			})
			r := f.query(t, 7, bdxQuery())
			if r.Status != tc.status || (r.UserConsentNeeded != nil && *r.UserConsentNeeded) {
				t.Fatalf("response %+v, want status %d without UserConsentNeeded", r, tc.status)
			}
			if got := f.status.states(); !statusesEqual(got, tc.statuses) {
				t.Errorf("states %v, want %v", got, tc.statuses)
			}
		})
	}

	// OtaTest.ts:4816: an offer whose consent the requestor obtains is its own
	// consent — the offer allows the apply (OtaUpdateAttempts.ts:81).
	t.Run("lets a requestor that obtains consent itself apply the newest image it was offered without a consent", func(t *testing.T) {
		t.Parallel()
		f := newOTAFixture(t, otaDelegatesConsent) // delegateConsent: true (OtaTest.ts:4819)
		r := f.query(t, 7, canConsentQuery())
		if r.UserConsentNeeded == nil || !*r.UserConsentNeeded {
			t.Fatalf("response %+v, want UserConsentNeeded", r)
		}
		if a := f.apply(t, *r.UpdateToken, 2); a.Action != provdef.ApplyUpdateActionProceed {
			t.Fatalf("apply %+v, want Proceed", a)
		}
	})

	// Delegation is off by default (SoftwareUpdateManager.ts:2187 at
	// 2fc8945be, mayDelegateConsentTo :638-647). Off, an image that needs a
	// consent is not delegated to a requestor that can consent: the
	// provider asks its consent port, which without one declines —
	// NotAvailable (OtaSoftwareUpdateProviderServer.ts:202-232, the default
	// hook :389-400); that is the mechanism of OtaTest.ts:4948, whose
	// assertion is the asked hook. On, the offer goes out with the newest
	// version (OtaSoftwareUpdateProviderServer.ts:202-203, :319).
	// OtaTest.ts:4918 itself is the manager's choice (updateExistsFor,
	// SoftwareUpdateManager.ts:673-715, the choice :698-705), ported in
	// controller/internal/updates:TestManagerDelegatesConsentOnlyWhenOnParity.
	t.Run("asks its consent port instead of delegating while delegation is off, and delegates while it is on", func(t *testing.T) {
		t.Parallel()
		off := newOTAFixture(t, otaNeedsRequestorConsent)
		if r := off.query(t, 7, canConsentQuery()); r.Status != provdef.StatusNotAvailable {
			t.Fatalf("delegation off: response %+v, want NotAvailable", r)
		}
		on := newOTAFixture(t, otaDelegatesConsent)
		if r := on.query(t, 7, canConsentQuery()); r.Status != provdef.StatusUpdateAvailable || r.SoftwareVersion == nil || *r.SoftwareVersion != 2 {
			t.Fatalf("delegation on: response %+v, want version 2", r)
		}
	})
}

// TestParityMatterJS_OTAProviderUpdateApplied ports the attempt's half of
// OtaTest.ts :1693 and :4609 at 2fc8945be: NotifyUpdateApplied ends the
// attempt of its token Done (#updateApplied,
// SoftwareUpdateManager.ts:1986-1996), and one under an unknown token
// ends none.
func TestParityMatterJS_OTAProviderUpdateApplied(t *testing.T) {
	t.Parallel()
	f := newOTAFixture(t, nil)
	r := f.query(t, 7, bdxQuery())
	a := f.p.mgr.AttemptFor(context.Background(), otaTestPeer, *r.UpdateToken)
	notify := func(token []byte) {
		if _, err := f.p.MatterInvoke(otaCtx(7), provdef.CmdNotifyUpdateApplied, provdef.NotifyUpdateAppliedRequest{UpdateToken: token, SoftwareVersion: 2}); err != nil {
			t.Fatal(err)
		}
	}
	notify([]byte{9, 9})
	if a.Ended() {
		t.Fatal("an unknown token ended the attempt")
	}
	notify(*r.UpdateToken)
	if !a.Ended() || a.Status() != OTAUpdateDone || f.p.mgr.AttemptFor(context.Background(), otaTestPeer, *r.UpdateToken) != nil {
		t.Errorf("attempt ended %v, status %v", a.Ended(), a.Status())
	}
}

// otaNeedsRequestorConsent offers an image that needs a consent.
func otaNeedsRequestorConsent(c *OTAProviderConfig) {
	src := c.ImageSource.(*otaTestSource)
	src.img.ConsentRequired = true
}

// otaDelegatesConsent offers an image that needs a consent, with the
// delegation to a requestor that can consent on.
func otaDelegatesConsent(c *OTAProviderConfig) {
	otaNeedsRequestorConsent(c)
	c.DelegateConsentToRequestor = true
}

func canConsentQuery() provdef.QueryImageRequest {
	q := bdxQuery()
	yes := true
	q.RequestorCanConsent = &yes
	return q
}
