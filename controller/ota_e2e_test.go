// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller_test

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bdx/otaimage"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/internal/controllerseam"
	"thingfabric.dev/go-fabric/node"
)

// otaRig is a site with a controller whose OTA push runs on its own identity
// and a device with the module's OTA requestor (in harness mode its applier
// applies in place and reports the new version, ota_applier_test.go) — the
// setting of matter.js's OtaTest: a controller with the provider, a device
// with the requestor (initOtaSite, ota-utils.ts:204-246 at 2fc8945be).
type otaRig struct {
	site   *fabrictest.Site
	dev    *fabrictest.Device
	c      *controller.Controller
	n      *client.Node
	images *softwareupdate.Images
	// version, when not 0, is the SoftwareVersion the device starts with;
	// prepare, when set, runs with its node before each start.
	version atomic.Uint32
	prepare atomic.Pointer[func(*node.Node)]

	mu       sync.Mutex
	statuses []mattercore.OTAUpdateStatus
	// logs are the messages the controller logged.
	logs []string
	// text is the controller's whole log, at debug.
	text     bytes.Buffer
	done     []exchange.PeerAddress
	failed   []exchange.PeerAddress
	applying []exchange.PeerAddress
	avail    []softwareupdate.SoftwareUpdateInfo
}

func newOTARig(t *testing.T, edit func(*controller.OTAConfig)) *otaRig {
	t.Helper()
	return newOTARigHarness(t, edit, &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota")}, true)
}

// newOTARigWith is newOTARig with the device's OTA requestor configured
// by devOTA, outside harness mode; nil runs the device without one.
func newOTARigWith(t *testing.T, edit func(*controller.OTAConfig), devOTA *node.OTAConfig) *otaRig {
	t.Helper()
	return newOTARigHarness(t, edit, devOTA, false)
}

// newOTARigHarness is newOTARigWith with the requestor in harness mode
// when harness is set: devOTA without an Applier gets the rig's
// (ota_applier_test.go) — in harness mode one that consents and applies
// in place, with CanConsent declared and, unless devOTA sets one, the
// 250 ms wait after an announcement the reference daemon's --ota-harness
// sets; otherwise one that declines consent and keeps the version.
func newOTARigHarness(t *testing.T, edit func(*controller.OTAConfig), devOTA *node.OTAConfig, harness bool) *otaRig {
	t.Helper()
	r := &otaRig{site: fabrictest.NewSite(t, fabrictest.Options{}), images: softwareupdate.NewImages(softwareupdate.ImagesConfig{})}
	var dev atomic.Pointer[fabrictest.Device]
	if devOTA != nil {
		o := *devOTA
		if o.Applier == nil {
			o.Applier = newRigOTAApplier(t, harness, func() *node.Node {
				if d := dev.Load(); d != nil {
					return d.Node()
				}
				return nil
			})
		}
		if harness {
			o.CanConsent = true
			if o.AnnouncedUpdateQueryDelay == 0 {
				quick := 250 * time.Millisecond
				o.AnnouncedUpdateQueryDelay = quick
			}
		}
		devOTA = &o
	}
	r.dev = r.site.AddDevice(fabrictest.Topology{Configure: func(cfg *node.Config) {
		cfg.OTA = devOTA
		if v := r.version.Load(); v != 0 {
			// The string follows the number (BasicInformationServer.ts:71).
			cfg.BasicInformation.SoftwareVersion, cfg.BasicInformation.SoftwareVersionString = v, ""
		}
	}, Prepare: func(n *node.Node) {
		if fn := r.prepare.Load(); fn != nil {
			(*fn)(n)
		}
	}})
	dev.Store(r.dev)
	ota := &controller.OTAConfig{Images: r.images, AllowTestImages: true}
	if edit != nil {
		edit(ota)
	}
	cfg := r.site.ControllerConfig(fabrictest.ControllerOptions{OTA: ota})
	next := slog.DiscardHandler
	if cfg.Logger != nil {
		next = cfg.Logger.Handler()
	}
	cfg.Logger = slog.New(newLogCapture(next, r))
	r.run(t, func(ctx context.Context) (err error) {
		r.c, err = controller.New(ctx, cfg)
		return err
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = r.site.Run(ctx, r.c.Close)
	})
	// The rig records first, then the case's own hooks run.
	r.c.SoftwareUpdates().Observe(r.record)
	installHooks(r.c, ota)
	r.run(t, func(ctx context.Context) (err error) {
		r.n, err = r.c.Pair(ctx, controller.ByCode(manualCode(t, r.dev)), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	r.eventually(t, "the default subscription", r.n.SubscriptionActive)
	return r
}

// logCapture records the message and the text of every log record for the rig
// and passes the record on.
type logCapture struct {
	next slog.Handler
	text slog.Handler
	r    *otaRig
}

func newLogCapture(next slog.Handler, r *otaRig) *logCapture {
	return &logCapture{next: next, text: slog.NewTextHandler(&r.text, &slog.HandlerOptions{Level: slog.LevelDebug}), r: r}
}

func (h *logCapture) Enabled(context.Context, slog.Level) bool { return true }

func (h *logCapture) Handle(ctx context.Context, rec slog.Record) error {
	h.r.mu.Lock()
	h.r.logs = append(h.r.logs, rec.Message)
	_ = h.text.Handle(ctx, rec)
	h.r.mu.Unlock()
	if !h.next.Enabled(ctx, rec.Level) {
		return nil
	}
	return h.next.Handle(ctx, rec)
}

func (h *logCapture) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &logCapture{next: h.next.WithAttrs(attrs), text: h.text.WithAttrs(attrs), r: h.r}
}

func (h *logCapture) WithGroup(name string) slog.Handler {
	return &logCapture{next: h.next.WithGroup(name), text: h.text.WithGroup(name), r: h.r}
}

// logText is the controller's log so far, every level, as text.
func (r *otaRig) logText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()
}

// logged reports whether the controller logged msg.
func (r *otaRig) logged(msg string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Contains(r.logs, msg)
}

func (r *otaRig) run(t *testing.T, fn func(ctx context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := r.site.Run(ctx, fn); err != nil {
		t.Fatal(err)
	}
}

func (r *otaRig) eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := r.site.Eventually(ctx, what, cond); err != nil {
		t.Fatal(err)
	}
}

// isolate drops every datagram to and from the device while on: an
// announcement the manager sends then waits out its retransmissions, and
// the queued entry stays queued.
func (r *otaRig) isolate(on bool) {
	if !on {
		r.site.Net().Filter(nil)
		return
	}
	dev := r.dev.Addr().String()
	r.site.Net().Filter(func(d fabrictest.Datagram) bool { return d.From.String() != dev && d.To.String() != dev })
}

func (r *otaRig) peer(t *testing.T) exchange.PeerAddress {
	t.Helper()
	p, ok := r.n.PeerAddress()
	if !ok {
		t.Fatal("not commissioned")
	}
	return p
}

// storeImage stores an image of the device's next version (addTestOtaImage,
// ota-utils.ts:179-202).
func (r *otaRig) storeImage(t *testing.T, version uint32) {
	t.Helper()
	r.storeImageAs(t, version, softwareupdate.ModeTest)
}

func (r *otaRig) storeImageAs(t *testing.T, version uint32, mode softwareupdate.Mode) {
	t.Helper()
	image, err := otaimage.Create(otaimage.CreateOptions{
		VendorID: 0xFFF1, ProductID: 0x8001, SoftwareVersion: version, SoftwareVersionString: "v2.0.0",
		Payload: bytes.Repeat([]byte{0x5A, 0xA5}, 25*1024),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.images.Store(context.Background(), image, mode, nil); err != nil {
		t.Fatal(err)
	}
}

func (r *otaRig) snapshot() (statuses []mattercore.OTAUpdateStatus, done, failed int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.statuses), len(r.done), len(r.failed)
}

// updateDone reports the update done and its Done status recorded: the
// two arrive as separate events, so the one can be seen before the other.
func (r *otaRig) updateDone() bool {
	statuses, done, _ := r.snapshot()
	return done > 0 && len(statuses) > 0 && statuses[len(statuses)-1] == mattercore.OTAUpdateDone
}

// TestOTAPushFromTheController: the controller serves an image
// the controller pushes to a device — consent, announcement, the image query,
// a BDX download, the apply request and the applied notification — and the
// device runs the new version (OtaTest.ts:273 at 2fc8945be, "Successfully
// processes a software update", the download followed by the
// applyUpdateRequest at :284 and :353). It is the end-to-end proof of the OTA
// push. The provider reports the states in their order: the final BlockAckEof
// marks the download finished — WaitForApply — before the ApplyUpdateRequest
// that follows it is served (issue 462).
func TestOTAPushFromTheController(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	mgr := r.c.SoftwareUpdates()
	if mgr == nil {
		t.Fatal("no update manager")
	}
	var queued bool
	r.run(t, func(ctx context.Context) (err error) {
		queued, err = mgr.AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	if !queued {
		t.Fatal("the update was not queued")
	}
	r.eventually(t, "the update done", r.updateDone)
	statuses, _, failed := r.snapshot()
	if failed != 0 {
		t.Fatalf("an update failed: %v", statuses)
	}
	if !slices.Equal(statuses, wantPushStatuses) {
		t.Errorf("statuses %v, want %v in this order", statuses, wantPushStatuses)
	}
	if v, _ := r.dev.Node().Root().BasicInformation.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), 0x0009); v != uint32(2) {
		t.Errorf("device SoftwareVersion %v, want 2", v)
	}
	if q := mgr.QueuedUpdates(); len(q) != 0 {
		t.Errorf("queue %v after the update", q)
	}
}

// wantPushStatuses is the provider's status sequence of a pushed update.
var wantPushStatuses = []mattercore.OTAUpdateStatus{mattercore.OTAUpdateQuerying, mattercore.OTAUpdateDownloading, mattercore.OTAUpdateWaitForApply, mattercore.OTAUpdateApplying, mattercore.OTAUpdateDone}

// TestOTAPushApplyServedBeforeTheQueuedEOFAck: the flow's goroutine is held
// on the queued BlockAckEof until the ApplyUpdateRequest that follows it
// has been served. A provider that counted the transfer as finished only
// once the flow took the ack would force-close a completed transfer here
// (issue 452). The ack finishes the download at its arrival, so the order
// still holds, the provider closes the transfer
// without force — no ota.provider.bdx_close_failed, no failed transfer —
// as matter.js's provider does once the transfer is known as completed
// (OtaSoftwareUpdateProviderServer.ts:341-347 at 2fc8945be).
func TestOTAPushApplyServedBeforeTheQueuedEOFAck(t *testing.T) {
	t.Parallel()
	applying := make(chan struct{})
	var once sync.Once
	r := newOTARig(t, func(o *controller.OTAConfig) {
		hooksOf(o).OnStatus = func(_ exchange.PeerAddress, s mattercore.OTAUpdateStatus, _ uint32) {
			if s == mattercore.OTAUpdateApplying {
				once.Do(func() { close(applying) })
			}
		}
	})
	var held atomic.Bool
	controller.HoldBDXReceive(r.c, func(ctx context.Context, m bdx.Message) {
		if m.ProtocolID != bdx.ProtocolID || bdx.MessageType(m.Opcode) != bdx.MessageBlockAckEOF {
			return
		}
		select {
		case <-applying:
			held.Store(true)
		case <-ctx.Done():
		}
	})
	r.storeImage(t, 2)
	mgr := r.c.SoftwareUpdates()
	r.run(t, func(ctx context.Context) error {
		_, err := mgr.AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	r.eventually(t, "the update done", r.updateDone)
	statuses, _, failed := r.snapshot()
	if !held.Load() {
		t.Fatal("the ApplyUpdateRequest was not served while the flow held the queued BlockAckEof")
	}
	if failed != 0 || !slices.Equal(statuses, wantPushStatuses) {
		t.Fatalf("statuses %v (%d failed), want %v in this order", statuses, failed, wantPushStatuses)
	}
	for _, msg := range []string{"ota.provider.bdx_close_failed", "bdx.transfer_failed"} {
		if r.logged(msg) {
			t.Errorf("logged %s", msg)
		}
	}
}

// TestOTAQueryDuringTheTransferIsBusy: a query the requestor repeats on the
// session its transfer runs on is Busy, and the transfer goes on to the
// update's end; a provider that took it for the requestor's restart would
// cancel the transfer and offer the image again. Mirrors matter.js
// packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:1826-1866 at 2fc8945be
// (admitQuery).
func TestOTAQueryDuringTheTransferIsBusy(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	var again atomic.Pointer[func() (provdef.QueryImageResponse, error)]
	controller.OnQueryImage(r.c, func(ctx context.Context, own func(context.Context) (provdef.QueryImageResponse, error)) {
		repeat := func() (provdef.QueryImageResponse, error) { return own(context.WithoutCancel(ctx)) }
		again.Store(&repeat)
	})
	var once sync.Once
	var during atomic.Pointer[provdef.QueryImageResponse]
	controller.HoldBDXReceive(r.c, func(ctx context.Context, m bdx.Message) {
		if k := bdx.MessageType(m.Opcode); m.ProtocolID != bdx.ProtocolID || (k != bdx.MessageBlockQuery && k != bdx.MessageBlockAck) {
			return
		}
		once.Do(func() {
			// Later than the transfer's last block, as a repeated query is.
			later := r.site.Clock().NewTimer(time.Second)
			defer later.Stop()
			<-later.C()
			query := again.Load()
			if query == nil {
				return
			}
			answered := make(chan struct{})
			go func() {
				defer close(answered)
				if resp, err := (*query)(); err == nil {
					during.Store(&resp)
				}
			}()
			select {
			case <-answered:
			case <-ctx.Done(): // the query cancels the transfer and waits for its end
			}
		})
	})
	r.storeImage(t, 2)
	r.forceUpdate(t, 2)
	r.eventually(t, "the update done", func() bool {
		resp := during.Load()
		return r.updateDone() || resp != nil && resp.Status != provdef.StatusBusy
	})
	resp := during.Load()
	if resp == nil {
		t.Fatal("no query during the transfer")
	}
	if resp.Status != provdef.StatusBusy {
		t.Errorf("answered %+v, want Busy", *resp)
	}
	if statuses, _, failed := r.snapshot(); failed != 0 || !slices.Equal(statuses, wantPushStatuses) {
		t.Errorf("statuses %v (%d failed), want %v", statuses, failed, wantPushStatuses)
	}
}

// TestOTAPushScriptedProvider: the manager's script and exchange observer
// reach the controller's provider on the wire (controller/ota_provider.go
// installs them): a scripted Proceed with a DelayedActionTime is what the device
// gets, and the QueryImage, the ApplyUpdateRequest and the
// NotifyUpdateApplied are each reported with the answer — the record
// matter.js's cert harness keeps (InProcessControllerAdapter.ts:632-818 at
// 2fc8945be).
func TestOTAPushScriptedProvider(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var exchanges []controllerseam.ProviderExchange
	scripted := false
	r := newOTARig(t, func(o *controller.OTAConfig) {
		hooksOf(o).Script.OnExchange = func(x controllerseam.ProviderExchange) { mu.Lock(); exchanges = append(exchanges, x); mu.Unlock() }
		hooksOf(o).Script.ApplyUpdate = func(exchange.PeerAddress, provdef.ApplyUpdateRequestRequest) (controllerseam.ApplyUpdateScript, bool) {
			mu.Lock()
			defer mu.Unlock()
			if scripted {
				return controllerseam.ApplyUpdateScript{}, false
			}
			scripted = true
			d := uint32(1)
			return controllerseam.ApplyUpdateScript{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: &d}, true
		}
	})
	r.storeImage(t, 2)
	r.run(t, func(ctx context.Context) error {
		_, err := r.c.SoftwareUpdates().AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	r.eventually(t, "the NotifyUpdateApplied reported", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(exchanges) > 0 && exchanges[len(exchanges)-1].NotifyUpdateApplied != nil
	})
	mu.Lock()
	defer mu.Unlock()
	var query *controllerseam.QueryImageExchange
	var apply *controllerseam.ApplyUpdateExchange
	for _, x := range exchanges {
		if x.QueryImage != nil && query == nil {
			query = x.QueryImage
		}
		if x.ApplyUpdate != nil && apply == nil {
			apply = x.ApplyUpdate
		}
	}
	if query == nil || query.Response.Status != provdef.StatusUpdateAvailable || query.Request.SoftwareVersion != 1 {
		t.Fatalf("QueryImage exchange %+v", query)
	}
	if apply == nil || apply.Response != (provdef.ApplyUpdateResponse{Action: provdef.ApplyUpdateActionProceed, DelayedActionTime: 1}) {
		t.Fatalf("ApplyUpdateRequest exchange %+v", apply)
	}
	if n := exchanges[len(exchanges)-1].NotifyUpdateApplied; n.SoftwareVersion != 2 || !bytes.Equal(n.UpdateToken, *query.Response.UpdateToken) {
		t.Fatalf("NotifyUpdateApplied %+v against the token %x", n, *query.Response.UpdateToken)
	}
}

// record is the rig's observer of the update manager: the statuses and
// the updates done, failed, applying and available.
func (r *otaRig) record(_ context.Context, ev softwareupdate.UpdateEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch ev.Kind { //nolint:exhaustive // the rig records what its cases count
	case softwareupdate.UpdateStatus:
		r.statuses = append(r.statuses, ev.Status)
	case softwareupdate.UpdateDone:
		r.done = append(r.done, ev.Peer)
	case softwareupdate.UpdateFailed:
		r.failed = append(r.failed, ev.Peer)
	case softwareupdate.UpdateApplying:
		r.applying = append(r.applying, ev.Peer)
	case softwareupdate.UpdateAvailable:
		r.avail = append(r.avail, ev.Info)
	}
}
