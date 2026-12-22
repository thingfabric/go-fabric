// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/client/exchange"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/dcl"
)

// The node's own commands against the queue: OtaTest
// (packages/node/test/behaviors/ota/OtaTest.ts at effbe2151) where a device
// queries and applies, here the provider the controller builds over the
// manager, given the device's requests. The download itself is the
// controller's (TestOTATransfersAStoredLocalImageParity).

// servedRig is a serving rig whose node reaches the manager through the
// provider.
type servedRig struct {
	*managerRig
	p *mattercore.OTAProvider
}

// newServedRig builds the provider over the image lookup source makes of
// the manager's own; nil keeps the manager's.
func newServedRig(t *testing.T, edit func(*Config), source func(*Manager, providerPorts) mattercore.OTAImageSource) *servedRig {
	t.Helper()
	r := servingRig(t, edit)
	responder := bdx.NewResponder(nil)
	responder.SetClock(r.clock)
	var src mattercore.OTAImageSource = providerPorts{r.m}
	if source != nil {
		src = source(r.m, providerPorts{r.m})
	}
	return &servedRig{managerRig: r, p: providerOf(t, r, src, responder)}
}

func (r *servedRig) query(t *testing.T) provdef.QueryImageResponse {
	t.Helper()
	resp, err := r.p.MatterInvoke(attemptCtx(7), provdef.CmdQueryImage, provdef.QueryImageRequest{
		VendorId: 0xFFF1, ProductId: 0x8001, SoftwareVersion: r.basic.SoftwareVersion,
		ProtocolsSupported: []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous},
	})
	if err != nil {
		t.Fatalf("QueryImage: %v", err)
	}
	return resp.(provdef.QueryImageResponse)
}

func (r *servedRig) wantAnswer(t *testing.T, want provdef.StatusEnum) {
	t.Helper()
	if q := r.query(t); q.Status != want {
		t.Fatalf("query answered %+v, want status %v", q, want)
	}
}

// wantApplied has the node query and apply: it is offered version from file
// and allowed to apply it.
func (r *servedRig) wantApplied(t *testing.T, version uint32, file string) {
	t.Helper()
	q := r.query(t)
	if q.Status != provdef.StatusUpdateAvailable || q.SoftwareVersion == nil || *q.SoftwareVersion != version ||
		q.ImageUri == nil || !strings.HasSuffix(*q.ImageUri, "/"+file) {
		t.Fatalf("query answered %+v, want version %d from %s", q, version, file)
	}
	resp, err := r.p.MatterInvoke(attemptCtx(7), provdef.CmdApplyUpdateRequest, provdef.ApplyUpdateRequestRequest{UpdateToken: *q.UpdateToken, NewVersion: version})
	if err != nil {
		t.Fatalf("ApplyUpdateRequest: %v", err)
	}
	if a := resp.(provdef.ApplyUpdateResponse); a.Action != provdef.ApplyUpdateActionProceed {
		t.Fatalf("apply answered %+v, want Proceed", a)
	}
}

// wantNoAttempts fails while an update attempt of a node runs.
func wantNoAttempts(t *testing.T, r *managerRig) {
	t.Helper()
	if held := (providerPorts{r.m}).MatterHeldFabrics(); len(held) != 0 {
		t.Fatalf("update attempts run on the fabrics %v, want none", held)
	}
}

// answerSource answers every query with answer.
type answerSource struct {
	providerPorts
	answer func(ctx context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest) (mattercore.OTAImage, bool, error)
}

func (s answerSource) QueryImage(ctx context.Context, p mattercore.OTAPeer, req provdef.QueryImageRequest) (mattercore.OTAImage, bool, error) {
	return s.answer(ctx, p, req)
}

// TestManagerQueryAnswerParity: what the node's QueryImage is answered, and
// what the answer does to its queued update.
func TestManagerQueryAnswerParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:3992
	t.Run("answers not available and fails the queued update when the consented version is not stored", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, nil, nil)
		r.addSecondPeer()
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(answered)
		out := r.outcomes()
		r.force(t, 2)
		r.settle(t, l)
		r.secondConsentsTo(t, 1) // waits for the update of the first node to end
		r.settle(t, l)
		wantAnnouncedTo(t, l, testPeer)
		r.m.mu.Lock()
		r.m.startUpSuppress[testPeer] = 1
		r.m.mu.Unlock()

		r.wantAnswer(t, provdef.StatusNotAvailable)
		r.settle(t, l)
		out.want(t, "failed")
		wantPhases(t, r.managerRig, phase{2, "failed", ""}, phase{1, "announced", ""})
		wantAnnouncedTo(t, l, testPeer, secondPeer)
		r.m.mu.Lock()
		_, suppressed := r.m.startUpSuppress[testPeer]
		r.m.mu.Unlock()
		if suppressed || !r.m.HasConsent(testPeer, 2) {
			t.Fatalf("startUp suppressed %v, consent %v; want false and the consent kept", suppressed, r.m.HasConsent(testPeer, 2))
		}
		r.elapse(t, l, time.Hour)
		if n := len(slices.DeleteFunc(l.announcedTo(), func(p exchange.PeerAddress) bool { return p != testPeer })); n != 1 {
			t.Fatalf("%d announcements to the node of the failed update, want 1", n)
		}
	})
	// OtaTest.ts:4166
	t.Run("lets the device apply a failed update when it queries on its own, without announcing it again", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, nil, nil)
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(answered)
		r.force(t, 1)
		r.settle(t, l)
		r.m.dropUndeliverableUpdate(testPeer, 0)
		r.elapse(t, l, time.Hour)
		wantPhases(t, r.managerRig, phase{1, "failed", ""})
		r.wantApplied(t, 1, storedFile(1, softwareupdate.ModeProd))
		if got := r.phases(); len(got) != 1 || got[0].state != "progress" {
			t.Fatalf("phases %+v, want the update in progress again", got)
		}
		wantAnnouncements(t, l, 1)
	})
	// OtaTest.ts:3937
	t.Run("offers no image at the version the device already runs", func(t *testing.T) {
		t.Parallel()
		r, query := selectionRig(t, false, true)
		r.storeImage(t, r.basic.SoftwareVersion, softwareupdate.ModeProd)
		if n := len(r.m.cfg.Images.Find(context.Background(), softwareupdate.FindOptions{})); n != 1 {
			t.Fatalf("%d images stored, want 1: the test shows nothing", n)
		}
		if got := query(); len(got) != 0 {
			t.Fatalf("the check reported %+v, want nothing", got)
		}
		if d, ok := r.offerToRequestor(true); ok {
			t.Fatalf("offer %+v, want none", d)
		}
	})
	// OtaTest.ts:4931
	t.Run("does not offer an image on the consent of another product, also when its version matches", func(t *testing.T) {
		t.Parallel()
		r := servingRig(t, nil)
		r.storeImage(t, 1, softwareupdate.ModeProd)
		// The products are compared once the node is applicable.
		r.setApplicable(false)
		if _, err := r.m.AddUpdateConsent(context.Background(), testPeer, softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8002, TargetSoftwareVersion: 1}); err != nil {
			t.Fatal(err)
		}
		r.setApplicable(true)
		if !r.m.HasConsent(testPeer, 1) {
			t.Fatal("the consent of the other product is not stored: the test shows nothing")
		}
		if d, ok := r.offerToRequestor(false); ok {
			t.Fatalf("offer %+v, want none", d)
		}
	})
	// OtaTest.ts:5056
	t.Run("keeps the queued update when an overriding checkUpdateAvailable() finds nothing", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, nil, func(_ *Manager, pp providerPorts) mattercore.OTAImageSource {
			return answerSource{pp, func(context.Context, mattercore.OTAPeer, provdef.QueryImageRequest) (mattercore.OTAImage, bool, error) {
				return mattercore.OTAImage{}, false, nil
			}}
		})
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(answered)
		r.force(t, 1)
		r.settle(t, l)
		r.wantAnswer(t, provdef.StatusNotAvailable)
		wantPhases(t, r.managerRig, phase{1, "announced", ""})
		wantNoAttempts(t, r.managerRig)
	})
	// OtaTest.ts:5922
	t.Run("offers what an override makes without consentRequired, although the manager holds no consent for it", func(t *testing.T) {
		t.Parallel()
		file := storedFile(1, softwareupdate.ModeProd)
		r := newServedRig(t, nil, func(_ *Manager, pp providerPorts) mattercore.OTAImageSource {
			return answerSource{pp, func(context.Context, mattercore.OTAPeer, provdef.QueryImageRequest) (mattercore.OTAImage, bool, error) {
				return mattercore.OTAImage{FileDesignator: bdx.FileDesignator(file), SoftwareVersion: 1, SoftwareVersionString: "1.0.0"}, true, nil
			}}
		})
		r.storeImage(t, 1, softwareupdate.ModeProd)
		r.interceptAnnouncements(answered)
		r.consentTo(t, 2) // for another version
		r.wantApplied(t, 1, file)
	})
	// OtaTest.ts:5826
	t.Run("answers not available without a status when the attempt ended while the consent was asked for", func(t *testing.T) {
		t.Parallel()
		var r *servedRig
		var after []softwareupdate.UpdateEventKind
		var mu sync.Mutex
		r = newServedRig(t, func(c *Config) {
			c.RequestConsent = func(context.Context, exchange.PeerAddress, provdef.QueryImageRequest, softwareupdate.AvailableDetails) (mattercore.OTAConsentState, time.Duration) {
				r.m.Close() // the controller goes offline: every attempt ends
				r.onEvent(func(ev softwareupdate.UpdateEvent) {
					mu.Lock()
					defer mu.Unlock()
					after = append(after, ev.Kind)
				})
				return mattercore.OTAConsentGranted, 0
			}
		}, func(_ *Manager, pp providerPorts) mattercore.OTAImageSource { return consentAskingSource{pp} })
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(answered)
		r.force(t, 1)
		r.settle(t, l)
		r.wantAnswer(t, provdef.StatusNotAvailable)
		mu.Lock()
		defer mu.Unlock()
		if len(after) != 0 {
			t.Fatalf("events %v after the attempt ended, want no status", after)
		}
	})
}

// TestManagerUndeliveredOfferParity: an offer that does not reach the node
// leaves its queued update as it was.
func TestManagerUndeliveredOfferParity(t *testing.T) {
	t.Parallel()
	check := func(t *testing.T, r *managerRig, l *announceLog, target uint32) {
		t.Helper()
		wantNoAttempts(t, r)
		u := r.only(t)
		if u.TargetSoftwareVersion != target || u.Status != softwareupdate.PendingInProgress || u.LastProgressStatus != nil {
			t.Fatalf("queued %+v, want version %d in progress without a status", u, target)
		}
		wantAnnouncements(t, l, 1)
	}
	// OtaTest.ts:5109, both rows
	t.Run("keeps the queued update unchanged when its offer does not reach the node because BDX cannot be enabled", func(t *testing.T) {
		t.Parallel()
		r := newAttemptRig(t)
		l := r.interceptAnnouncements(answered)
		r.force(t, 2)
		r.settle(t, l)
		// A transfer over another storage holds the node's scope, unseen by
		// the admission, which would answer before BDX is enabled.
		other := bdx.Peer{FabricIndex: testPeer.FabricIndex, NodeID: testPeer.NodeID}
		held := &blobStorage{img: bytes.Repeat([]byte{0x11}, 3000)}
		if r.bdx.EnablePeerForScope(other, "ota", held, bdx.ScopeConfig{}) == nil {
			t.Fatal("the other storage was not enabled")
		}
		done := r.startTransfer(t, 7, bdx.FileDesignator("ota/other.ota").BdxURI(1))
		t.Cleanup(func() {
			if err := r.bdx.DisablePeerForScope(other, "ota", true); err != nil {
				t.Error(err)
			}
			<-done
		})
		r.m.seams().admitTransfer = func(exchange.PeerAddress) admissionTransfer { return nil }
		r.m.seams().bdxSession = func(exchange.PeerAddress) bdxTransfer { return nil }
		q := r.query(t, 7, 0)
		if q.Status != provdef.StatusBusy || q.DelayedActionTime == nil || *q.DelayedActionTime != 300 {
			t.Fatalf("query answered %+v, want Busy for 5 minutes, the answer to a refused BDX scope", q)
		}
		check(t, r.managerRig, l, 2)
	})
	t.Run("keeps the queued update unchanged when its offer does not reach the node because the consent for it is denied", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, func(c *Config) {
			c.RequestConsent = func(context.Context, exchange.PeerAddress, provdef.QueryImageRequest, softwareupdate.AvailableDetails) (mattercore.OTAConsentState, time.Duration) {
				return mattercore.OTAConsentDenied, 0
			}
		}, func(_ *Manager, pp providerPorts) mattercore.OTAImageSource { return consentAskingSource{pp} })
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(answered)
		r.force(t, 1)
		r.settle(t, l)
		r.wantAnswer(t, provdef.StatusNotAvailable)
		check(t, r.managerRig, l, 1)
	})
}

// blobStorage is a BDX storage of one image under any name.
type blobStorage struct{ img []byte }

func (s *blobStorage) Open(context.Context, string) (bdx.Blob, error) {
	return bytes.NewReader(s.img), nil
}

// TestManagerAnnouncesAgainParity: an announcement that failed or got no
// answer is repeated by the queue check, and the node then takes the update.
func TestManagerAnnouncesAgainParity(t *testing.T) {
	t.Parallel()
	// OtaTest.ts:4875
	t.Run("announces again after an announcement failed unexpectedly", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, nil, nil)
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(func(n int) (bool, error) {
			if n == 1 {
				return false, errors.New("simulated announcement failure")
			}
			return false, nil
		})
		r.force(t, 1)
		r.settle(t, l)
		wantStatus(t, r.only(t), softwareupdate.PendingQueued, mattercore.OTAUpdateUnknown)
		r.elapse(t, l, queueCheckInterval)
		wantAnnouncements(t, l, 2)
		r.wantApplied(t, 1, storedFile(1, softwareupdate.ModeProd))
	})
	// OtaTest.ts:4899
	t.Run("replaces an announcement that is stuck for longer than the progress timeout", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, nil, nil)
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(func(n int) (bool, error) { return n == 1, nil })
		r.force(t, 1)
		r.settle(t, l)
		r.clock.Advance(softwareupdate.ProgressTimeout + time.Second)
		r.settleAborted(t, l)
		r.elapse(t, l, queueCheckInterval)
		wantAnnouncements(t, l, 2)
		wantPhases(t, r.managerRig, phase{1, "announced", ""})
		r.wantApplied(t, 1, storedFile(1, softwareupdate.ModeProd))
	})
}

// modelLedger answers the version lookups of the test product with version
// 1 only and records every request.
type modelLedger struct {
	mu   sync.Mutex
	urls []string
}

func (m *modelLedger) RoundTrip(req *http.Request) (*http.Response, error) {
	m.mu.Lock()
	m.urls = append(m.urls, req.URL.String())
	m.mu.Unlock()
	const versions = "/dcl/model/versions/65521/32769"
	body, code := "", http.StatusNotFound
	switch req.URL.Path {
	case versions:
		body, code = `{"modelVersions":{"vid":65521,"pid":32769,"softwareVersions":[1],"schemaVersion":0}}`, http.StatusOK
	case versions + "/1":
		body, code = `{"modelVersion":{"vid":65521,"pid":32769,"softwareVersion":1,"softwareVersionString":"v1.0.0",`+
			`"cdVersionNumber":1,"creator":"c","firmwareInformation":"","softwareVersionValid":true,`+
			`"otaUrl":"https://images.invalid/v1.ota","otaFileSize":"1024","otaChecksum":"Y2hlY2tzdW0=","otaChecksumType":1,`+
			`"minApplicableSoftwareVersion":0,"maxApplicableSoftwareVersion":0,"releaseNotesUrl":"","specificationVersion":0,"schemaVersion":0}}`, http.StatusOK
	}
	return &http.Response{
		StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)), Request: req,
	}, nil
}

func (m *modelLedger) requested() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.urls)
}

// TestManagerLocalImageOverTheLedgerParity ports OtaTest.ts:3892 at
// effbe2151: a newer stored local image wins over the production ledger's
// version, whose image is not even downloaded.
func TestManagerLocalImageOverTheLedgerParity(t *testing.T) {
	t.Parallel()
	t.Run("offers a stored local image over an older version on the production DCL once test images are enabled", func(t *testing.T) {
		t.Parallel()
		ledger := &modelLedger{}
		withLedger := func(c *Config) {
			c.AllowTestImages, c.AllowLocalImages = true, true
			c.Images = softwareupdate.NewImages(softwareupdate.ImagesConfig{
				AllowUnverifiedLedgerImages: true, Logger: quietLog(),
				Ledger: &dcl.OTAVersions{Client: &dcl.Client{BaseURL: "https://ledger.invalid", HTTPClient: &http.Client{Transport: ledger}}},
			})
		}
		r, query := selectionRigWith(t, withLedger)
		if got := ledgerFinds(t, r); got != 1 {
			t.Fatalf("the ledger alone offers version %d, want 1: the test shows nothing", got)
		}
		r.storeImage(t, 2, softwareupdate.ModeLocal)
		if got := query(); !slices.Equal(got, []offered{{2, dcl.SourceLocal}}) {
			t.Fatalf("the check reported %+v, want version 2 from local", got)
		}
		for _, u := range ledger.requested() {
			if strings.HasPrefix(u, "https://images.invalid/") {
				t.Fatalf("the ledger's image was downloaded: %s", u)
			}
		}
		if d, ok := r.forceAndOffer(t, 2); !ok || d.Filename != storedFile(2, softwareupdate.ModeLocal) {
			t.Fatalf("offer %+v %v, want the stored local image", d, ok)
		}
	})
}

// ledgerFinds is the version the image lookup finds for the node, downloading
// nothing.
func ledgerFinds(t *testing.T, r *managerRig) uint32 {
	t.Helper()
	info, err := r.m.cfg.Images.CheckForUpdate(context.Background(), 0xFFF1, 0x8001, 0, softwareupdate.CheckOptions{IncludeStored: true, StoredModes: r.m.storedModes()})
	if err != nil {
		t.Fatal(err)
	}
	return info.SoftwareVersion
}

// TestManagerListenerParity: the manager's events reach a listener after
// the change, and what a listener does or fails at leaves the update alone
// (#mutate, SoftwareUpdateManager.ts:539-583 at effbe2151). The Go listener
// is a [Manager.Observe] callback, told on a goroutine of its own.
func TestManagerListenerParity(t *testing.T) {
	t.Parallel()
	listen := func(t *testing.T, r *managerRig, kind softwareupdate.UpdateEventKind, fn func(exchange.PeerAddress)) {
		t.Helper()
		t.Cleanup(r.m.Observe(func(_ context.Context, ev softwareupdate.UpdateEvent) {
			if ev.Kind == kind {
				fn(ev.Peer)
			}
		}))
	}
	// OtaTest.ts:5859
	t.Run("emits updateFailed once the state is final, so a listener sees it and its own removal stays", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 1)
		r.settle(t, l)
		type sight struct {
			phases []phase
			err    error
		}
		seen := make(chan sight, 4)
		listen(t, r, softwareupdate.UpdateFailed, func(p exchange.PeerAddress) {
			s := sight{phases: r.phases()}
			s.err = r.m.RemoveConsent(p, 0)
			seen <- s
		})
		r.m.dropUndeliverableUpdate(testPeer, 0)
		if s := receive(t, seen); s.err != nil || !slices.Equal(s.phases, []phase{{1, "failed", ""}}) {
			t.Fatalf("the listener saw %+v, removal %v; want the failed update and nil", s.phases, s.err)
		}
		wantConsentsAndTargets(t, r, []uint32{}, []uint32{})
	})
	// OtaTest.ts:5891
	t.Run("keeps the consent an updateFailed listener gives for another version", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 2)
		r.settle(t, l)
		queued := make(chan bool, 4)
		listen(t, r, softwareupdate.UpdateFailed, func(p exchange.PeerAddress) {
			ok, err := r.m.AddUpdateConsent(context.Background(), p, testTarget(1))
			queued <- ok && err == nil
		})
		r.m.dropUndeliverableUpdate(testPeer, 0)
		if !receive(t, queued) {
			t.Fatal("the listener's consent queued no update")
		}
		wantConsentsAndTargets(t, r, []uint32{1}, []uint32{1})
	})
	// OtaTest.ts:6216
	t.Run("emits the next event of a change when a listener of an earlier event fails", func(t *testing.T) {
		t.Parallel()
		r := newManagerRig(t, nil)
		r.addSecondPeer()
		l := r.interceptAnnouncements(answered)
		r.consentTo(t, 1)
		r.settle(t, l)
		// The second node applies an update whose consent was removed.
		r.secondConsentsTo(t, 1)
		pp, second := providerPorts{r.m}, mattercore.OTAPeer{FabricIndex: secondPeer.FabricIndex, NodeID: secondPeer.NodeID}
		if !pp.ApplyUpdate(context.Background(), second, unknownToken, 1, 0) {
			t.Fatal("the second node's apply was refused")
		}
		if err := r.m.RemoveConsent(secondPeer, 0); err != nil {
			t.Fatal(err)
		}
		reportStatus(t, r, 1, mattercore.OTAUpdateDownloading)
		failed := make(chan exchange.PeerAddress, 4)
		first := true
		listen(t, r, softwareupdate.UpdateFailed, func(p exchange.PeerAddress) {
			failed <- p
			if first {
				first = false
				panic("simulated listener failure")
			}
		})
		// Both failures have to come out of the one RemoveConsent below, so the
		// second entry goes stale by a wall step, which fires no queue timer.
		r.clock.StepWall(20 * time.Minute)
		r.removeConsent(t, 0)
		if a, b := receive(t, failed), receive(t, failed); a != testPeer || b != secondPeer {
			t.Fatalf("failures of %v and %v, want the first node's and the second's", a, b)
		}
	})
	// OtaTest.ts:6300
	t.Run("answers an apply request when an updateApplying listener throws", func(t *testing.T) {
		t.Parallel()
		r := newServedRig(t, nil, nil)
		r.storeImage(t, 1, softwareupdate.ModeProd)
		l := r.interceptAnnouncements(answered)
		seen := make(chan []softwareupdate.PendingUpdate, 4)
		listen(t, r.managerRig, softwareupdate.UpdateApplying, func(exchange.PeerAddress) { seen <- r.m.QueuedUpdates() })
		listen(t, r.managerRig, softwareupdate.UpdateApplying, func(exchange.PeerAddress) { panic("simulated listener failure") })
		r.force(t, 1)
		r.settle(t, l)
		r.wantApplied(t, 1, storedFile(1, softwareupdate.ModeProd))
		q := receive(t, seen)
		if len(q) != 1 || q[0].LastProgressStatus == nil || *q[0].LastProgressStatus != mattercore.OTAUpdateApplying {
			t.Fatalf("the listener saw %+v, want the update applying", q)
		}
	})
}

// receive takes the next value a listener sent.
func receive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case v := <-ch:
		return v
	case <-ctx.Done():
		t.Fatal("the listener was not told")
		panic("unreachable")
	}
}

// TestManagerAfterAControllerRestartParity ports what follows an update
// whose attempt ended because the controller went offline (OtaTest.ts:5341-5430
// at effbe2151). matter.js's manager keeps the queue entry and its ended
// attempt while it is offline; here the next manager restores the consents
// of the closed one and queues the update from them
// (BD-Matter-OTAManager-ConsentsPersist), so the update waits as queued, or
// as failed, instead of following the ended attempt.
func TestManagerAfterAControllerRestartParity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		suffix string
		failed bool
	}{{"failed false", false}, {"failed true", true}} {
		// reopened is the manager after a restart during the download of
		// version 1, with the announcements it sends left open.
		reopened := func(t *testing.T) (*managerRig, *announceLog, *outcomes) {
			t.Helper()
			db := &memConsents{}
			before := newManagerRig(t, func(c *Config) { c.Consents, c.UpdateCheck = db, softwareupdate.CheckOnRequestOnly() })
			l := before.interceptAnnouncements(answered)
			before.m.Start()
			before.force(t, 1)
			before.settle(t, l)
			if tc.failed {
				before.m.dropUndeliverableUpdate(testPeer, 0)
			}
			out := before.outcomes()
			a := reportStatus(t, before, 1, mattercore.OTAUpdateDownloading)
			before.m.Close()
			out.want(t)
			if !a.Ended() {
				t.Fatal("the attempt outlived the manager")
			}
			r := newManagerRig(t, func(c *Config) {
				c.Consents, c.UpdateCheck, c.Clock = db, softwareupdate.CheckOnRequestOnly(), before.clock
			})
			r.clock = before.clock
			out = r.outcomes()
			l = r.interceptAnnouncements(hanging)
			r.m.Start()
			r.settle(t, l)
			return r, l, out
		}
		t.Run("links an update that followed an ended attempt to the next answered offer of the node, "+tc.suffix, func(t *testing.T) {
			t.Parallel()
			r, _, out := reopened(t)
			next := reportStatus(t, r, 1, mattercore.OTAUpdateDownloading)
			wantPhases(t, r, phase{1, "progress", tokenHex(next)})
			if next.Ended() {
				t.Fatal("the new attempt ended")
			}
			out.want(t)
		})
		t.Run("resets an update that followed an ended attempt when the stall check finds no new attempt, "+tc.suffix, func(t *testing.T) {
			t.Parallel()
			r, l, out := reopened(t)
			// No query arrives here. Only a consent that has not failed earns
			// another announcement.
			if tc.failed {
				r.elapse(t, l, 25*time.Minute)
				wantPhases(t, r, phase{1, "failed", ""})
				wantAnnouncements(t, l, 0)
			} else {
				wantPhases(t, r, phase{1, "announcing", ""})
				wantAnnouncements(t, l, 1)
			}
			out.want(t)
		})
	}
}
