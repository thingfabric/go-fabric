// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagrecord

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"modernc.org/sqlite"

	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/portbind"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/udp"
)

// StartRecorder records one start of a role, or a self-test, into a
// [diagreport.KindStartup] report: the steps with their outcome and
// duration, the log of the start at debug level, and what the log says of
// the DNS-SD responder's sockets, joins and publication (the module's start
// signals). Both roles share it.
type StartRecorder struct {
	hub  *Hub
	role diagreport.Role
	now  func() time.Time
	id   string

	mu      sync.Mutex
	start   time.Time
	steps   []diagreport.Step
	body    diagreport.Startup
	log     Bounded[diagreport.LogRecord]
	stopped bool
}

// NewStartRecorder starts recording a start of role on the trigger
// ([diagreport.TriggerStart], [diagreport.TriggerSelfTest]); hub nil
// records no log.
func NewStartRecorder(role diagreport.Role, trigger string, now func() time.Time, hub *Hub) *StartRecorder {
	r := &StartRecorder{hub: hub, role: role, now: now, id: NewReportID(), start: now()}
	r.body.Trigger = trigger
	if hub != nil {
		hub.Add(r)
	}
	return r
}

// ReportID implements [Capturer].
func (r *StartRecorder) ReportID() string { return r.id }

// Secrets implements [Capturer]: a start's records carry no secret of
// the recorder's own; secret attributes are dropped by key.
func (r *StartRecorder) Secrets() *strings.Replacer { return strings.NewReplacer() }

// Capture implements [Capturer]: the record is kept, and the responder's
// start records fill the body's DNS-SD part.
func (r *StartRecorder) Capture(at time.Time, level slog.Level, msg string, attrs []slog.Attr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	r.log.Add(LogRecord(r.Secrets(), at, level, msg, attrs))
	r.mdnsRecordLocked(msg, attrs)
}

// The responder's and the bridge's start records the recorder reads
// (mdns/socket.go, bridge/bridge_lifecycle.go).
const (
	recJoined     = "mdns.responder.joined"
	recJoinFailed = "mdns.responder.join_failed"
	recNoIface    = "mdns.responder.no_interface"
	recStarted    = "mdns.responder.started"
	recPublish    = "matter.mdns.publish"
	bindBothText  = "bind udp4 and udp6 port 5353"
)

// mdnsRecordLocked reads one responder record into the body.
func (r *StartRecorder) mdnsRecordLocked(msg string, attrs []slog.Attr) {
	get := func(key string) string {
		for _, a := range attrs {
			if a.Key == key {
				return a.Value.String()
			}
		}
		return ""
	}
	switch msg {
	case recJoined, recJoinFailed, recNoIface, recStarted, recPublish:
	default:
		return
	}
	m := r.body.MDNS
	if m == nil {
		m = &diagreport.StartMDNS{}
		r.body.MDNS = m
	}
	iface := get("iface")
	v4 := get("ipv4")
	v6 := get("ipv6")
	errText := get("err")
	switch msg {
	case recJoined:
		if v4 == "true" {
			m.Joins = append(m.Joins, diagreport.StartJoin{Interface: iface, Family: "ipv4", OK: true})
		}
		if v6 == "true" {
			m.Joins = append(m.Joins, diagreport.StartJoin{Interface: iface, Family: "ipv6", OK: true})
		}
	case recJoinFailed:
		family := "ipv6"
		if v4 == "true" {
			family = "ipv4"
		}
		m.Joins = append(m.Joins, diagreport.StartJoin{Interface: iface, Family: family, Error: errText})
	case recNoIface:
		m.NoInterface = true
	case recStarted:
		m.IPv4, m.IPv6 = v4 == "true", v6 == "true"
	case recPublish:
		notPublished(m, errText)
	}
}

// notPublished enters a refused publication: the sockets that did not open, or
// another reason.
func notPublished(m *diagreport.StartMDNS, errText string) {
	if strings.Contains(errText, bindBothText) {
		m.BindError = errText
	} else {
		m.PublishError = errText
	}
}

// Observe records a responder's announcement (mdns.Responder.OnObserve):
// the last reach per interface while the start is recorded.
func (r *StartRecorder) Observe(e mdns.ResponderEvent) {
	if e.Kind != mdns.ResponderAnnounced || e.Interface == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	if r.body.MDNS == nil {
		r.body.MDNS = &diagreport.StartMDNS{}
	}
	m := r.body.MDNS
	for i := range m.Sends {
		if m.Sends[i].Interface == e.Interface {
			m.Sends[i].Reach = diagreport.SendReach(e.Reach)
			return
		}
	}
	if len(m.Sends) < maxStartSends {
		m.Sends = append(m.Sends, diagreport.StartSend{Interface: e.Interface, Reach: diagreport.SendReach(e.Reach)})
	}
}

// maxStartSends bounds the interfaces a start report lists sends for.
const maxStartSends = 32

// Started is when the recording began.
func (r *StartRecorder) Started() time.Time { return r.start }

// Failed reports a failed step.
func (r *StartRecorder) Failed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.steps {
		if r.steps[i].Result == diagreport.StepFailed {
			return true
		}
	}
	return false
}

// Abandon ends the recording without a report: a node stopped before it
// started.
func (r *StartRecorder) Abandon() {
	if r.hub != nil {
		r.hub.Remove(r)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
}

// Now is the recorder's clock.
func (r *StartRecorder) Now() time.Time { return r.now() }

// Step records step name, begun at begun, with err's result: its classes
// are [StartErrorKinds]' and extra. A nil err is a succeeded step.
func (r *StartRecorder) Step(name string, begun time.Time, err error, extra ...diagreport.ErrorKind) {
	st := diagreport.Step{Number: 0, Name: name, Start: begun, DurationMS: r.now().Sub(begun).Milliseconds(), Result: diagreport.StepSucceeded}
	if err != nil {
		st.Result = diagreport.StepFailed
		st.Error = &diagreport.StepError{Text: err.Error(), Kinds: append(StartErrorKinds(name, err), extra...)}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	st.Number = uint8(min(len(r.steps)+1, 255)) //nolint:gosec // bounded by min
	r.steps = append(r.steps, st)
}

// Body changes the body under the recorder's lock.
func (r *StartRecorder) Body(fn func(*diagreport.Startup)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.body)
}

// Finish ends the recording and returns the report: outcome and errText
// as the start ended, env the host, findings the probes. A start that
// succeeded with no diagnosis and no failed finding is kept compact.
func (r *StartRecorder) Finish(outcome diagreport.Outcome, errText string, env diagreport.Environment, findings []diagreport.Finding) *diagreport.Report {
	if r.hub != nil {
		r.hub.Remove(r)
	}
	r.mu.Lock()
	r.stopped = true
	body := r.body
	rep := &diagreport.Report{
		Schema: diagreport.SchemaID, Kind: diagreport.KindStartup, Variant: diagreport.Full, ID: r.id, Role: r.role,
		Start: r.start, End: r.now(), Outcome: outcome, Error: errText, Module: ModuleInfo(), Environment: env,
		Startup: &body, Steps: append([]diagreport.Step{}, r.steps...), Findings: findings, Salt: NewSalt(),
	}
	rep.Log = r.log.Items()
	rep.NoteTruncated("log", r.log.Dropped)
	r.mu.Unlock()
	rep = rep.Clone()
	if st := rep.FailedStep(); st != nil && outcome == diagreport.OutcomeFailed {
		rep.Failure = st.Error
	}
	rep.Diagnosis = diagreport.Classify(rep)
	healthy := rep.Diagnosis.Code == ""
	for i := range rep.Findings {
		healthy = healthy && rep.Findings[i].OK
	}
	if outcome == diagreport.OutcomeSucceeded && healthy {
		rep = rep.Compacted()
	}
	rep.Fit(diagreport.MaxBytes)
	return rep
}

// StartErrorKinds are the classes of a start step's error: for the store
// step its sentinels and SQLite's result codes, for the network step the
// bind errno, and the operational group join's want of an interface.
func StartErrorKinds(step string, err error) []diagreport.ErrorKind {
	var out []diagreport.ErrorKind
	add := func(k diagreport.ErrorKind) { out = append(out, k) }
	if errors.Is(err, udp.ErrNoMulticastInterface) {
		add(diagreport.KindNoMulticastInterface)
	}
	// A start the host's context ended is no fault of the step: it stays
	// unclassified (start-failed), never a failed migration.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return out
	}
	switch step {
	case diagreport.StepStore:
		storeKinds(err, add)
	case diagreport.StepNetwork:
		switch {
		case portbind.Taken(err):
			add(diagreport.KindAddressInUse)
		case errors.Is(err, syscall.EADDRNOTAVAIL):
			add(diagreport.KindAddressUnavailable)
		case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
			add(diagreport.KindPermissionDenied)
		}
	}
	return out
}

// The SQLite primary result codes the store step reads.
const (
	sqliteBusy     = 5
	sqliteLocked   = 6
	sqliteReadOnly = 8
	sqliteIOErr    = 10
	sqliteCorrupt  = 11
	sqliteFull     = 13
	sqliteCantOpen = 14
	sqliteNotADB   = 26
)

// storeKinds classifies a store step's error.
func storeKinds(err error, add func(diagreport.ErrorKind)) {
	switch {
	case errors.Is(err, store.ErrLocked):
		add(diagreport.KindStoreLocked)
		return
	case errors.Is(err, store.ErrSchemaNewer):
		add(diagreport.KindStoreSchemaNewer)
		return
	case errors.Is(err, store.ErrNoStore):
		add(diagreport.KindStoreMissing)
		return
	case errors.Is(err, store.ErrForeignKeysOff):
		add(diagreport.KindStoreForeignKeysOff)
		return
	case errors.Is(err, store.ErrNoSealer):
		add(diagreport.KindStoreNoSealer)
		return
	case errors.Is(err, store.ErrUnseal):
		add(diagreport.KindStoreUnseal)
		return
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff {
		case sqliteCorrupt, sqliteNotADB:
			add(diagreport.KindStoreCorrupt)
			return
		case sqliteBusy, sqliteLocked:
			add(diagreport.KindStoreBusy)
			return
		case sqliteReadOnly, sqliteIOErr, sqliteFull, sqliteCantOpen:
			add(diagreport.KindStoreOpen)
			return
		}
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		add(diagreport.KindStoreOpen)
		return
	}
	if t := err.Error(); strings.Contains(t, "store: upgrade:") || strings.Contains(t, "store: apply schema:") {
		add(diagreport.KindStoreMigration)
	}
}

// releaseFloor is a time before this release existed ([clockFloor]).
func releaseFloor() time.Time { return clockFloor }

// BuildFloor is the latest time the build itself proves passed: the
// release floor, or the build's version-control commit time when the
// binary records one (debug.BuildInfo's vcs.time) and it is later.
func BuildFloor() (floor time.Time, source string) {
	floor, source = releaseFloor(), diagreport.FloorRelease
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key != "vcs.time" {
				continue
			}
			if t, err := time.Parse(time.RFC3339, s.Value); err == nil && t.After(floor) {
				floor, source = t, diagreport.FloorBuild
			}
		}
	}
	return floor, source
}

// LastKnownGood reads the persisted last-known-good time under key and
// keeps it at least at build: a stored value older than build — or none —
// is replaced by build and written back, as connectedhomeip initialises
// its Last Known Good Time from the firmware build time
// (src/credentials/LastKnownGoodTime.cpp:88-121 at 043d5633). The value
// returned is the floor a correct clock is not behind. A store that
// cannot be read or written is not fatal (chip's init failure is not,
// LastKnownGoodTime.cpp:122-125, FabricTable.cpp:1099-1103): build is
// returned with the error.
func LastKnownGood(ctx context.Context, st store.Settings, key store.SettingKey, build time.Time) (time.Time, error) {
	if st == nil {
		return build, nil
	}
	v, ok, err := st.GetSetting(ctx, key)
	if err != nil {
		return build, fmt.Errorf("diagrecord: read the last known good time: %w", err)
	}
	if ok {
		if t, perr := time.Parse(time.RFC3339, v); perr == nil && !t.Before(build) {
			return t, nil
		}
	}
	if err := st.SetSetting(ctx, key, build.UTC().Format(time.RFC3339)); err != nil {
		return build, fmt.Errorf("diagrecord: write the last known good time: %w", err)
	}
	return build, nil
}

// ClockFloor is the floor of [ClockCheck] on its own: the later of the build
// floor and the last-known-good time st keeps under key. A store that cannot
// be written does not matter, as for [LastKnownGood].
func ClockFloor(ctx context.Context, st store.Settings, key store.SettingKey) time.Time {
	build, _ := BuildFloor()
	floor, _ := LastKnownGood(ctx, st, key, build)
	return floor
}

// ClockCheck is the start's clock check: now against floor, the later of
// the build floor and the last-known-good time — the persisted floor, the
// newest build time seen on this store. A clock behind it is
// [diagreport.CodeClockImplausible] — a finding: only "before the
// release" is decidable from one host.
func ClockCheck(now, build time.Time, buildSource string, lastKnownGood time.Time) (*diagreport.StartClock, diagreport.Finding) {
	c := &diagreport.StartClock{Now: now, Floor: build, Source: buildSource}
	if lastKnownGood.After(build) {
		c.Floor, c.Source = lastKnownGood, diagreport.FloorLastKnownGood
	}
	if now.Before(c.Floor) {
		return c, finding(diagreport.ProbeClock, diagreport.CodeClockImplausible,
			fmt.Sprintf("The host's clock reads %s: before the release (floor %s, %s).", now.UTC().Format(time.RFC3339), c.Floor.UTC().Format(time.RFC3339), c.Source))
	}
	return c, diagreport.Finding{Probe: diagreport.ProbeClock, OK: true}
}

// V6OnlyDefault is the host's default for an IPv6 socket — Linux's
// net.ipv6.bindv6only — nil where it cannot be read: true means IPv4 does
// not reach a socket bound to [::].
func V6OnlyDefault() *bool {
	b, err := os.ReadFile("/proc/sys/net/ipv6/bindv6only")
	if err != nil {
		return nil
	}
	v := strings.TrimSpace(string(b)) == "1"
	return &v
}
