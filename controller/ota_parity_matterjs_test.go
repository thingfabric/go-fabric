// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/contract"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	otaprov "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otareq "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
)

// The SoftwareUpdateManager cases of matter.js's OtaTest
// (packages/node/test/behaviors/ota/OtaTest.ts at effbe2151) that run a
// device: the transfer options of a consent, the queued path and the
// cancel by removing the consent. The cases that set the queue's state
// directly are the manager's (controller/softwareupdate).

func u16(v uint16) *uint16 { return &v }

func dur(d time.Duration) *time.Duration { return &d }

func eqU16(a, b *uint16) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func eqDur(a, b *time.Duration) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

// optionsRig is otaSiteWithImage (OtaTest.ts:1311-1338): a commissioned
// pair whose device is isolated, so a consent's update stays queued.
func optionsRig(t *testing.T, edit func(*controller.OTAConfig)) (r *otaRig, consentTo func(softwareupdate.Target) error, expect func(maxBlock *uint16, delay *time.Duration)) {
	t.Helper()
	r = newOTARig(t, edit)
	r.storeImage(t, 2)
	r.isolate(true)
	mgr := r.c.SoftwareUpdates()
	consentTo = func(tg softwareupdate.Target) error {
		tg.VendorID, tg.ProductID, tg.TargetSoftwareVersion = 0xFFF1, 0x8001, 2
		_, err := mgr.AddUpdateConsent(context.Background(), r.peer(t), tg)
		return err
	}
	expect = func(maxBlock *uint16, delay *time.Duration) {
		t.Helper()
		got := controller.UpdateManager(r.c).TransferOptionsFor(r.peer(t))
		if !eqU16(got.MaxBlockSize, maxBlock) || !eqDur(got.AdditionalMrpDelay, delay) {
			t.Errorf("transfer options %v/%v, want %v/%v", got.MaxBlockSize, got.AdditionalMrpDelay, maxBlock, delay)
		}
	}
	return r, consentTo, expect
}

// TestOTATransferOptionsParity: nothing configured leaves the options to
// the peer and its medium; the defaults, then a consent's options, decide
// — OtaTest.ts:1340-1357, bdxTransferOptionsFor
// (SoftwareUpdateManager.ts:1526-1536). matter.js sets the defaults on the
// running manager's state; here they are the configuration of a second
// rig.
func TestOTATransferOptionsParity(t *testing.T) {
	t.Parallel()
	t.Run("nothing configured", func(t *testing.T) {
		t.Parallel()
		_, _, expect := optionsRig(t, nil)
		expect(nil, nil)
	})
	t.Run("defaults, then the consent's", func(t *testing.T) {
		t.Parallel()
		_, consentTo, expect := optionsRig(t, func(o *controller.OTAConfig) {
			o.MaxBDXBlockSize, o.BDXAdditionalMrpDelay = 512, dur(2*time.Second)
		})
		expect(u16(512), dur(2*time.Second))
		if err := consentTo(softwareupdate.Target{MaxBDXBlockSize: u16(256), BDXAdditionalMrpDelay: dur(500 * time.Millisecond)}); err != nil {
			t.Fatal(err)
		}
		expect(u16(256), dur(500*time.Millisecond))
	})
}

// TestOTAConsentChangesQueuedOptionsParity: a later consent changes and
// clears the options of a queued update — OtaTest.ts:1359-1371,
// #storeConsent (SoftwareUpdateManager.ts:1595-1625).
func TestOTAConsentChangesQueuedOptionsParity(t *testing.T) {
	t.Parallel()
	r, consentTo, expect := optionsRig(t, nil)
	for _, step := range []struct {
		tg       softwareupdate.Target
		maxBlock *uint16
		delay    *time.Duration
	}{
		{softwareupdate.Target{MaxBDXBlockSize: u16(256), BDXAdditionalMrpDelay: dur(500 * time.Millisecond)}, u16(256), dur(500 * time.Millisecond)},
		{softwareupdate.Target{MaxBDXBlockSize: u16(128)}, u16(128), nil},
		{softwareupdate.Target{}, nil, nil},
	} {
		if err := consentTo(step.tg); err != nil {
			t.Fatal(err)
		}
		expect(step.maxBlock, step.delay)
	}
	// The one entry: queued, or announcing already — an announcing entry
	// lists in-progress (queuedUpdates, SoftwareUpdateManager.ts:401-407 at
	// effbe2151).
	if q := r.c.SoftwareUpdates().QueuedUpdates(); len(q) != 1 || q[0].Status == softwareupdate.PendingStalled {
		t.Errorf("queue %+v, want the one entry", q)
	}
}

// TestOTARejectsInvalidTransferOptionsParity: invalid options are refused
// before any state moves, by AddUpdateConsent and by ForceUpdate —
// OtaTest.ts:1373-1397, assertTransferOptions. A negative, fractional or
// NaN block size and a NaN delay are not representable in Go's types;
// the cases left are a block size of 0 and a negative delay.
func TestOTARejectsInvalidTransferOptionsParity(t *testing.T) {
	t.Parallel()
	r, consentTo, _ := optionsRig(t, nil)
	for _, tg := range []softwareupdate.Target{
		{MaxBDXBlockSize: u16(0)},
		{BDXAdditionalMrpDelay: dur(-time.Millisecond)},
	} {
		if err := consentTo(tg); !errors.Is(err, softwareupdate.ErrTransferOptions) {
			t.Errorf("consent %+v: %v, want ErrTransferOptions", tg, err)
		}
	}
	mgr := r.c.SoftwareUpdates()
	err := mgr.ForceUpdate(context.Background(), r.peer(t), softwareupdate.Target{TargetSoftwareVersion: 1, MaxBDXBlockSize: u16(0)})
	if !errors.Is(err, softwareupdate.ErrTransferOptions) {
		t.Errorf("ForceUpdate: %v, want ErrTransferOptions", err)
	}
	if q := mgr.QueuedUpdates(); len(q) != 0 {
		t.Errorf("queue %+v, want empty", q)
	}
	if mgr.HasConsent(r.peer(t), 0) {
		t.Error("a consent was added")
	}
}

// TestOTAQueuedUpdateViaConsentParity: AddUpdateConsent queues the
// update — one entry for the target version — which goes in progress with
// the announcement and leaves the queue once the device runs the new
// version — OtaTest.ts:1399-1474, addUpdateConsent
// (SoftwareUpdateManager.ts:1538-1567).
func TestOTAQueuedUpdateViaConsentParity(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	r.isolate(true)
	mgr := r.c.SoftwareUpdates()
	var added bool
	r.run(t, func(ctx context.Context) (err error) {
		added, err = mgr.AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	if !added {
		t.Fatal("not queued")
	}
	if q := mgr.QueuedUpdates(); len(q) != 1 || q[0].TargetSoftwareVersion != 2 {
		t.Fatalf("queue %+v, want one entry for version 2", q)
	}
	r.isolate(false)
	r.eventually(t, "the update in progress", func() bool {
		q := mgr.QueuedUpdates()
		return len(q) == 1 && q[0].Status == softwareupdate.PendingInProgress || len(q) == 0
	})
	r.eventually(t, "the update done", func() bool { _, done, _ := r.snapshot(); return done > 0 })
	if q := mgr.QueuedUpdates(); len(q) != 0 {
		t.Errorf("queue %+v after the update, want empty", q)
	}
}

// TestOTANoUpdatesWithoutRequestorParity: a node without an OTA requestor
// is no update target: the check reports nothing — OtaTest.ts:1476-1530.
// The rule is #preparePeerForUpdate (SoftwareUpdateManager.ts:946-992).
func TestOTANoUpdatesWithoutRequestorParity(t *testing.T) {
	t.Parallel()
	r := newOTARigWith(t, nil, nil)
	r.storeImage(t, 2)
	var got []softwareupdate.PeerUpdate
	r.run(t, func(ctx context.Context) (err error) {
		got, err = r.c.SoftwareUpdates().QueryUpdates(ctx, nil, false)
		return err
	})
	if len(got) != 0 {
		t.Errorf("updates %+v, want none", got)
	}
	// OtaTest.ts:1532 at effbe2151, "refuses to force an update of a node
	// without OTA requestor, storing no consent".
	r.run(t, func(ctx context.Context) error {
		err := r.c.SoftwareUpdates().ForceUpdate(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		if !errors.Is(err, softwareupdate.ErrNotApplicable) || r.c.SoftwareUpdates().HasConsent(r.peer(t), 0) {
			t.Errorf("ForceUpdate = %v, consent %v; want ErrNotApplicable and none", err, r.c.SoftwareUpdates().HasConsent(r.peer(t), 0))
		}
		return nil
	})
	r.run(t, func(ctx context.Context) error {
		if ok, err := r.c.SoftwareUpdates().AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}); ok || err != nil {
			t.Errorf("AddUpdateConsent = %v, %v; want not applicable", ok, err)
		}
		return nil
	})
}

// TestOTACancelByRemovingConsentParity: a forced update whose consent is
// removed before the device queries is not downloaded: the device returns
// to Idle on the old version and the manager reports the update failed —
// OtaTest.ts:1232-1309, removeConsent
// (SoftwareUpdateManager.ts:1670-1723). As there, no clock moves between the
// force and the removal: the announcement reaches the device — the site's
// network delivers without the clock — and the device's query waits for its
// announced delay, which Eventually lets pass as MockTime.resolve does
// (OtaTest.ts:1291). The device was isolated here before, and the
// announcement's retransmissions could all be spent while it was; the
// query then never came (#306). The jitter was then stepped over in
// 15-minute slices: one Advance fires every timer of the slice in order
// while the device's query runs beside it uncounted, and under the
// coverage job's load its 90 s connect deadline fired before the site's
// resolver had answered — the query failed, the next one was 24 h away
// (#361, #363: `resolve_failed took=5m0.1s`, `query_scheduled in=24h`).
func TestOTACancelByRemovingConsentParity(t *testing.T) {
	t.Parallel()
	// A requestor that cannot consent, as matter.js's requestUserConsent:
	// false (outside harness mode, node/ota.go).
	// The query one second after the announcement instead of the random
	// 1-600 s (matter.js's announcedUpdateQueryDelay, the cert requestor's
	// setting): the clock below walks timer by timer, and the bridge's ack
	// pump stands every 50 ms of it.
	announced := time.Second
	r := newOTARigWith(t, nil, &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota"), AnnouncedUpdateQueryDelay: announced})
	r.storeImage(t, 2)
	mgr := r.c.SoftwareUpdates()
	provider := r.c.Addr()
	dev := r.dev.Addr().String()
	var consentGone, queried atomic.Bool
	r.site.Net().Filter(func(d fabrictest.Datagram) bool {
		if consentGone.Load() && d.From.String() == dev && d.To.String() == provider.String() {
			queried.Store(true)
		}
		return true
	})
	tg := softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2}
	// ForceUpdate consents and returns; the manager announces from its
	// own goroutine, as matter.js's forceUpdate starts the announcement
	// without awaiting it (SoftwareUpdateManager.ts:1510-1523, :1375-1397).
	if err := mgr.ForceUpdate(context.Background(), r.peer(t), tg); err != nil {
		t.Fatal(err)
	}
	// The device answered the announcement — the entry is in progress —
	// before the consent goes, as matter.js's forceUpdate has sent it when
	// removeConsent follows; its query is scheduled, the clock still.
	// Settle, not under Run: Run advances the clock to its next deadline
	// whenever the site is quiet before fn returns (50-250 ms in the
	// coverage job), and no clock moves here. Once the site is quiet the
	// network has delivered the announcement and its answer.
	settleCtx, settleCancel := context.WithTimeout(context.Background(), 2*time.Minute)
	if err := r.site.Settle(settleCtx); err != nil {
		t.Fatal(err)
	}
	settleCancel()
	if q := mgr.QueuedUpdates(); len(q) != 1 || q[0].Status != softwareupdate.PendingInProgress {
		t.Fatalf("queue %+v once the site settled, want the announced entry in progress", q)
	}
	mgr.RemoveConsent(r.peer(t), 0)
	consentGone.Store(true)
	r.eventually(t, "the update failed", func() bool { _, _, failed := r.snapshot(); return failed > 0 })
	if q := mgr.QueuedUpdates(); len(q) != 0 {
		t.Errorf("queue %+v, want empty", q)
	}
	// The requestor queries after its announced delay
	// (OtaSoftwareUpdateRequestorServer.ts:410): the clock walks timer by
	// timer, each move once the site is quiet, so the device's resolution
	// and CASE run between the moves rather than against the deadlines
	// one long step fires — MockTime.resolve(queryImagePromise)
	// (OtaTest.ts:1291).
	r.eventually(t, "the device's query", queried.Load)
	r.eventually(t, "the requestor idle", func() bool {
		v, _ := r.dev.Node().Root().OTARequestor.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), otareq.AttrUpdateState)
		return fmt.Sprint(v) == strconv.Itoa(int(otareq.UpdateStateIdle))
	})
	statuses, done, _ := r.snapshot()
	if done != 0 || slices.Contains(statuses, mattercore.OTAUpdateDownloading) {
		t.Errorf("statuses %v, done %d: the image was downloaded", statuses, done)
	}
	if v, _ := r.dev.Node().Root().BasicInformation.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0009); v != uint32(1) {
		t.Errorf("device SoftwareVersion %v, want 1", v)
	}
}

// TestOTADelegatesConsentOnlyWhenOnParity: the controller hands
// OTAConfig.DelegateConsentToRequestor to its update manager. Off (the
// default), a node that says it can consent is offered nothing without a
// consent given to the manager; on, it is offered the newest stored image,
// consent-required — OtaTest.ts:4918 at effbe2151, through the controller's
// configuration.
func TestOTADelegatesConsentOnlyWhenOnParity(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(strconv.FormatBool(on), func(t *testing.T) {
			t.Parallel()
			r := newOTARig(t, func(o *controller.OTAConfig) { o.DelegateConsentToRequestor = on })
			r.storeImage(t, 2)
			yes := true
			req := otaprov.QueryImageRequest{VendorId: 0xFFF1, ProductId: 0x8001, SoftwareVersion: 1, RequestorCanConsent: &yes}
			var got softwareupdate.AvailableDetails
			var ok bool
			r.run(t, func(ctx context.Context) error {
				got, ok = controller.UpdateManager(r.c).UpdateExistsFor(ctx, r.peer(t), req)
				return nil
			})
			if ok != on || (on && (got.NewSoftwareVersion != 2 || !got.ConsentRequired)) {
				t.Errorf("delegation %v: offer %+v, %v; want offered=%v (version 2, consent required)", on, got, ok, on)
			}
		})
	}
}
