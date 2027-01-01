// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package wpasupplicant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// The pauses between two attempts to reach wpa_supplicant again, and the bound
// of one attempt. The values are this module's own: the first lets a service
// manager restart the service before the driver's call would have the bus start
// it, and the longest keeps a radio that is away for good cheap.
const (
	resumeFirstPause = time.Second
	resumeMostPause  = time.Minute
	resumeTimeout    = 10 * time.Second
)

// The debug texts of a call made while the driver has no wpa_supplicant to ask,
// and the reasons its log gives for it.
const (
	debugBusGone     = "the driver's bus connection is gone"
	debugServiceGone = "wpa_supplicant is not running"
	debugIfaceGone   = "wpa_supplicant no longer manages the interface"
)

// process is the wpa_supplicant a session talks to: the bus daemon's id and the
// unique name the service's connection has on it. Two sessions with the same one
// reach the same process, which still holds what it was given; another one holds
// nothing of it.
type process struct {
	busID, name string
}

// same reports whether p and q are known to be one process.
func (p process) same(q process) bool {
	return p == q && p.busID != "" && p.name != ""
}

// session is the driver's hold on one interface of one wpa_supplicant over one
// bus connection. It ends for good with any of the three; the driver then opens
// the next one ([Driver.resume]). A scan or a join keeps the session it began
// with, and its calls go to that process by its unique name, so nothing meant for
// a process that ended reaches the next one.
type session struct {
	bus   bus
	iface dbus.ObjectPath
	proc  process
	log   *slog.Logger

	// register hands the run loop a join's attempt once the join has
	// selected nothing yet (listen).
	register chan *attempt
	// armScan hands the run loop a scan's waiter before its Scan call
	// (ScanNetworks).
	armScan chan *scanWaiter

	// ended closes once the session is over; why, written before, is the debug
	// text that says what is gone.
	ended chan struct{}
	why   string
	// closed closes with the driver.
	closed <-chan struct{}

	// held is what the driver has given the process.
	held *holdings
}

// holdings are the networks the driver gave one wpa_supplicant process. A later
// session with the same process takes them over.
type holdings struct {
	mu sync.Mutex
	// owed are networks whose RemoveNetwork failed — a failed join's own, the
	// one before a successful join — removed by sweep before the next join and
	// at Close while wpa_supplicant still lists them.
	owed map[dbus.ObjectPath]struct{}
	// joined is the network of the last join that ended in Success, the one a
	// later Success leaves behind even when its CurrentNetwork read fails, and
	// the one DisconnectNetwork removes. joinedSSID is its SSID as
	// wpa_supplicant writes it, "" when it could not be read.
	joined     dbus.ObjectPath
	joinedSSID string
	// unsettled, when not nil, is the Networks listed before an AddNetwork that
	// ended without wpa_supplicant's answer and whose settling read failed:
	// sweep diffs Networks against it before the next join and at Close; a path
	// AddNetwork hands the driver meanwhile is added to it.
	unsettled []dbus.ObjectPath
}

// joinedNow is the network of the last join that ended in Success.
func (h *holdings) joinedNow() dbus.ObjectPath {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.joined
}

func newSession(b bus, iface dbus.ObjectPath, proc process, log *slog.Logger, closed <-chan struct{}) *session {
	return &session{
		bus: b, iface: iface, proc: proc, log: log, closed: closed,
		register: make(chan *attempt), armScan: make(chan *scanWaiter), ended: make(chan struct{}),
		held: &holdings{owed: map[dbus.ObjectPath]struct{}{}},
	}
}

// call calls method on one of the process's objects.
func (s *session) call(ctx context.Context, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	return s.bus.Call(ctx, s.proc.name, path, method, args...)
}

// over is why the session ended, "" while it runs.
func (s *session) over() string {
	select {
	case <-s.ended:
		return s.why
	default:
		return ""
	}
}

// connection is one connection to the bus, with the interface objects whose
// signals it subscribed to: one that wpa_supplicant numbers the same after a
// restart needs no second subscription.
type connection struct {
	bus
	watched map[dbus.ObjectPath]bool
}

// dialBus dials the bus and has it tell what becomes of wpa_supplicant.
func (d *Driver) dialBus(ctx context.Context) (*connection, error) {
	b, err := d.dial()
	if err != nil {
		return nil, err
	}
	if err := b.WatchService(ctx); err != nil {
		_ = b.Close()
		return nil, err
	}
	return &connection{bus: b, watched: map[dbus.ObjectPath]bool{}}, nil
}

// open brings the interface up over c: a session with the wpa_supplicant that
// runs now, started by the call when none does and the bus knows how. Mirrors
// connectedhomeip
// src/platform/Linux/ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:484-544
// at 043d5633 (_OnWpaInterfaceReady): GetInterface(ifname), on failure
// CreateInterface({"Ifname": ifname}); then auto scan, which would block
// the driver's own scan, is switched off
// (the call of StopAutoScan,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:473-481; StopAutoScan,
// ConnectivityManagerImpl_NetworkManagementWpaSupplicant.cpp:1379-1399), a failure of that logged, not fatal.
func (d *Driver) open(ctx context.Context, c *connection) (*session, error) {
	before, _ := c.Process(ctx) // none when it does not run yet
	var path dbus.ObjectPath
	body, err := c.Call(ctx, service, rootPath, ifaceRoot+".GetInterface", d.ifname)
	if err == nil {
		err = dbus.Store(body, &path)
	}
	if err != nil {
		d.log.Debug("wpasupplicant: interface not found, creating it", slog.String("iface", d.ifname), slog.Any("err", err))
		body, err = c.Call(ctx, service, rootPath, ifaceRoot+".CreateInterface", map[string]dbus.Variant{"Ifname": dbus.MakeVariant(d.ifname)})
		if err == nil {
			err = dbus.Store(body, &path)
		}
		if err != nil {
			return nil, fmt.Errorf("wpasupplicant: create interface %s: %w", d.ifname, err)
		}
	}
	proc, err := c.Process(ctx)
	switch {
	case err != nil:
		return nil, fmt.Errorf("wpasupplicant: %s: %w", service, err)
	case before.name != "" && before != proc:
		// The path is an object of the process before. A change from here on is
		// signalled with the name read now.
		return nil, errors.New("wpasupplicant: wpa_supplicant started anew meanwhile")
	}
	if !c.watched[path] {
		if err := c.Watch(ctx, path); err != nil {
			return nil, err
		}
		c.watched[path] = true
	}
	s := newSession(c, path, proc, d.log, d.closed)
	if _, err := s.call(ctx, path, ifaceInterface+".AutoScan", ""); err != nil {
		d.log.Warn("wpasupplicant: failed to stop auto scan", slog.Any("err", err))
	}
	d.log.Info("wpasupplicant: interface ready", slog.String("iface", d.ifname), slog.String("path", string(path)))
	return s, nil
}

// run keeps the driver on wpa_supplicant until Close: it follows a session's
// signals and, when the session ends, opens the next one.
func (d *Driver) run(c *connection, s *session) {
	defer close(d.loopDone)
	for s != nil {
		why := d.follow(s)
		if why == "" {
			break // closed
		}
		d.endSession(s, why)
		c, s = d.resume(c, s)
	}
	if c != nil {
		d.mu.Lock()
		d.conn = c
		d.mu.Unlock()
	}
}

// endSession ends s, which ends the calls that wait on it, and tells of a link
// that went with it. The link of a radio whose wpa_supplicant may still run is
// left as it is until that is known.
func (d *Driver) endSession(s *session, why string) {
	d.log.Warn("wpasupplicant: lost the interface; trying until it is back", slog.String("iface", d.ifname), slog.String("reason", why))
	d.mu.Lock()
	defer d.mu.Unlock()
	s.why = why
	close(s.ended)
	if why != debugBusGone {
		d.link.lostLocked(nil)
	}
}

// resume opens the next session after s, at once when the bus names a new owner
// of the service and otherwise after a pause that grows from resumeFirstPause to
// resumeMostPause; nil once the driver closes. c is the connection s ran on, and
// the one returned is the one to go on with, nil when none is open.
//
// With the same process again the driver goes on where it was. Another one, or
// one that let go of the interface, knows none of the networks it was given: what
// the driver owed the one before is settled, and the link's watchers are told
// that the radio needs a join.
func (d *Driver) resume(c *connection, s *session) (*connection, *session) {
	if s.why == debugBusGone {
		_ = c.Close()
		c = nil
	}
	var last string
	for pause := resumeFirstPause; ; pause = min(2*pause, resumeMostPause) {
		var open bool
		if c, open = d.pause(c, pause); !open {
			return c, nil
		}
		next, conn, err := d.reopen(c)
		c = conn
		if err != nil {
			if text := err.Error(); text != last {
				last = text
				d.log.Info("wpasupplicant: the interface is not back yet", slog.String("iface", d.ifname), slog.String("reason", text))
			}
			continue
		}
		kept := next.proc.same(s.proc) && next.iface == s.iface && s.why != debugIfaceGone
		d.install(s, next, kept)
		return c, next
	}
}

// reopen is one attempt of resume, over a new connection without one. A
// connection that turned out closed is given up.
func (d *Driver) reopen(c *connection) (*session, *connection, error) {
	ctx, cancel := context.WithTimeout(d.life, resumeTimeout)
	defer cancel()
	if c == nil {
		var err error
		if c, err = d.dialBus(ctx); err != nil {
			return nil, nil, err
		}
	}
	s, err := d.open(ctx, c)
	if err != nil && errors.Is(err, dbus.ErrClosed) {
		_ = c.Close()
		c = nil
	}
	return s, c, err
}

// pause waits before the next attempt: for d, or until the bus names a new owner
// of the service. open is false once the driver closed. A connection that is lost
// meanwhile is closed, and nil is returned for it.
func (d *Driver) pause(c *connection, wait time.Duration) (_ *connection, open bool) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		var sigs <-chan *dbus.Signal
		if c != nil {
			sigs = c.Signals()
		}
		select {
		case <-d.closed:
			return c, false
		case <-timer.C:
			return c, true
		case sig, ok := <-sigs:
			if !ok {
				_ = c.Close()
				c = nil
				continue
			}
			if _, now, ok := ownerChange(sig); ok && now != "" {
				return c, true
			}
		}
	}
}

// install makes next the driver's session, after s. kept says that it reaches
// the process s did, with the networks it was given.
func (d *Driver) install(s, next *session, kept bool) {
	state := ""
	if kept {
		next.held = s.held
		ctx, cancel := context.WithTimeout(d.life, removeTimeout)
		if v, err := next.property(ctx, "State"); err == nil {
			state, _ = v.Value().(string)
		}
		cancel()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if next.held.joinedNow() == "" {
		d.link.forgottenLocked()
	} else {
		d.link.followLocked(state, nil)
	}
	d.cur = next
}

// ownerChange reads the bus's signal that wpa_supplicant's name changed hands.
func ownerChange(s *dbus.Signal) (old, now string, ok bool) {
	if s == nil || s.Name != sigOwnerChanged || len(s.Body) != 3 {
		return "", "", false
	}
	name, _ := s.Body[0].(string)
	old, _ = s.Body[1].(string)
	now, _ = s.Body[2].(string)
	return old, now, name == service
}

// gone reports whether sig tells that the session is over, by the reason.
func (s *session) gone(sig *dbus.Signal) string {
	if sig == nil {
		return ""
	}
	if old, _, ok := ownerChange(sig); ok && old == s.proc.name {
		return debugServiceGone
	}
	if sig.Name == sigIfaceRemoved && len(sig.Body) > 0 && sig.Path == rootPath {
		if path, _ := sig.Body[0].(dbus.ObjectPath); path == s.iface {
			return debugIfaceGone
		}
	}
	return ""
}
