// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// Advertise is the commissioner record a controller publishes over DNS-SD
// (`_matterd._udp`, Matter §4.3.3), so a device that offers
// commissioner discovery (user-directed commissioning) finds it: matter.js's
// ServiceDescription.Commissioner (packages/protocol/src/advertisement/
// ServiceDescription.ts:93-109 at 2fc8945be), broadcast by its
// CommissionerMdnsAdvertisement (packages/protocol/src/advertisement/mdns/
// CommissionerMdnsAdvertisement.ts:21-76). matter.js advertises it only
// when the program asks; so does [Config].Advertise.
type Advertise struct {
	// Name is the DN TXT key (the device name a device shows); "" omits it.
	Name string
	// DeviceType is the commissioner's device type (DT and `_T<type>`);
	// 0 omits both, as matter.js's optional deviceType.
	DeviceType datatype.DeviceTypeID
	// VendorID and ProductID are the VP TXT key and the `_V<vendor>`
	// subtype; a VendorID of 0 is our fabric's vendor ID.
	VendorID  datatype.VendorID
	ProductID uint16
	// PrivacyMasked omits VP and `_V<vendor>`, matter.js's
	// omitPrivateDetails (packages/protocol/src/advertisement/
	// Advertisement.ts:189-191).
	PrivacyMasked bool
}

// advertise publishes the commissioner record of a on the controller's UDP
// port. The instance id is 8 random bytes, as matter.js's
// MdnsAdvertiser.createInstanceId (MdnsAdvertiser.ts:102-104).
func (c *Controller) advertise(ctx context.Context, a Advertise, vendor datatype.VendorID) error {
	if a.VendorID == 0 {
		a.VendorID = vendor
	}
	cfg := mdns.CommissionerServiceConfig{
		DeviceName: a.Name, DeviceTypeID: a.DeviceType, VendorID: a.VendorID, ProductID: a.ProductID,
		PrivacyMasked: a.PrivacyMasked, Port: uint16(c.udp.LocalAddr().Port), //nolint:gosec // G115: a UDP port
	}
	_, _ = rand.Read(cfg.InstanceID[:])
	return c.announced.publish(ctx, mdns.BuildCommissionerService(cfg))
}

// A record the advertiser refused is offered again after publishRetryFirst, then
// after twice the time before, publishRetryMost at the longest: a device that looks
// for the controller waits for it, and an attempt costs no more than a bind.
const (
	publishRetryFirst = 15 * time.Second
	publishRetryMost  = 10 * time.Minute
)

// announced are the records the controller publishes over DNS-SD, from New until
// Close. None is needed for the controller to reach its nodes, so an advertiser
// that refuses one — its port is taken, the host's service is not up yet — stops
// nothing: the record is offered again until it is taken.
type announced struct {
	adv Advertiser
	// own says that the advertiser is the controller's, which Close closes.
	own   bool
	clock clock.Clock
	log   *slog.Logger
	// life is the context of the later attempts; end ends it.
	life context.Context //nolint:containedctx // the attempts outlive New's call
	end  context.CancelFunc

	// mu guards what follows, never held across a call of the advertiser.
	mu      sync.Mutex
	records []*announcement
	closed  bool
	// abandoned: close no longer waits, so an attempt that still succeeds
	// takes its record back itself.
	abandoned bool
	// running counts the attempts under way; idle, when set, is closed as the
	// last one ends.
	running int
	idle    chan struct{}
}

// announcement is one record: published, or refused with err and waiting for its
// next attempt.
type announcement struct {
	svc       mdns.Service
	published bool
	err       error
	retry     clock.Timer
	wait      time.Duration
}

// openAnnounced is the publication of the controller's records through
// [Config].Advertiser, else through a responder of its own on the interfaces the
// controller is held to ([Config].Interfaces).
func (c *Controller) openAnnounced(adv Advertiser) *announced {
	a := &announced{adv: adv, clock: c.clock, log: c.log}
	a.life, a.end = context.WithCancel(c.lifeValues())
	if adv == nil {
		r := mdns.NewResponder()
		r.SetLogger(c.log)
		if len(c.interfaces) > 0 {
			r.InterfaceFilter = func(name string) bool { return !slices.Contains(c.interfaces, name) }
		}
		a.adv, a.own = r, true
	}
	return a
}

// publish publishes svc, now or later. The error is ctx's, when it ended.
func (a *announced) publish(ctx context.Context, svc mdns.Service) error {
	r := &announcement{svc: svc}
	a.mu.Lock()
	a.records = append(a.records, r)
	a.mu.Unlock()
	a.attempt(ctx, r)
	return ctx.Err()
}

// attempt offers r to the advertiser, unless the records are withdrawn.
func (a *announced) attempt(ctx context.Context, r *announcement) {
	a.mu.Lock()
	r.retry = nil
	if a.closed {
		a.mu.Unlock()
		return
	}
	a.running++
	a.mu.Unlock()
	err := a.adv.Publish(ctx, r.svc, mdns.EventStartup)
	if a.attempted(ctx, r, err) {
		_ = a.adv.Withdraw(context.WithoutCancel(ctx), r.svc.InstanceName, r.svc.ServiceType)
	}
}

// attempted takes the outcome of an attempt for r, and reports whether the record
// was published for nobody: close has returned.
func (a *announced) attempted(ctx context.Context, r *announcement, err error) (late bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.running--
	if a.running == 0 && a.idle != nil {
		close(a.idle)
		a.idle = nil
	}
	before := r.err
	r.err, r.published = err, err == nil
	record := []any{slog.String("instance", r.svc.InstanceName), slog.String("service", r.svc.ServiceType)}
	if err == nil {
		a.log.InfoContext(ctx, "controller.serve.advertised", append(record, slog.Int("port", int(r.svc.Port)))...)
		return a.abandoned
	}
	if a.closed {
		return false
	}
	r.wait = min(max(2*r.wait, publishRetryFirst), publishRetryMost)
	level := slog.LevelWarn
	if before != nil && before.Error() == err.Error() {
		level = slog.LevelDebug // said already
	}
	a.log.Log(ctx, level, "matter.mdns.publish", append(record, slog.Any("err", err), slog.Duration("again_in", r.wait))...)
	r.retry = a.clock.AfterFunc(r.wait, func() { a.attempt(a.life, r) })
	return false
}

// refused are the records the advertiser has not taken, with its error.
func (a *announced) refused() (out []announcement) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, r := range a.records {
		if r.err != nil {
			out = append(out, announcement{svc: r.svc, err: r.err})
		}
	}
	return out
}

// close ends the attempts, withdraws the records that are published, the
// operational one first, and closes the advertiser when it is the controller's.
// It waits for an attempt under way within ctx.
func (a *announced) close(ctx context.Context) error {
	a.mu.Lock()
	a.closed = true
	for _, r := range a.records {
		if r.retry != nil {
			r.retry.Stop()
			r.retry = nil
		}
	}
	var idle chan struct{}
	if a.running > 0 {
		idle = make(chan struct{})
		a.idle = idle
	}
	a.mu.Unlock()
	a.end()
	var errs []error
	if idle != nil {
		select {
		case <-idle:
		case <-ctx.Done():
			a.mu.Lock()
			a.abandoned = a.running > 0
			a.mu.Unlock()
			errs = append(errs, fmt.Errorf("controller: the advertiser has not returned from a publication: %w", ctx.Err()))
		}
	}
	a.mu.Lock()
	var published []mdns.Service
	for _, r := range slices.Backward(a.records) {
		if r.published {
			published = append(published, r.svc)
		}
	}
	a.mu.Unlock()
	for i := range published {
		errs = append(errs, a.adv.Withdraw(ctx, published[i].InstanceName, published[i].ServiceType))
	}
	if a.own {
		errs = append(errs, a.adv.Close())
	}
	return errors.Join(errs...)
}
