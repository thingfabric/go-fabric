// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/door-lock/DoorLockServer.ts (matter.js) — pin lifts are followed function by function.

// Package lock contains the DoorLock cluster server (0x0101), with the
// behaviour of matter.js DoorLockBaseServer (packages/node/src/behaviors/
// door-lock/DoorLockServer.ts, LockAuth.ts and LockSchedule.ts at
// 2fc8945be).
//
// The cluster's identity is the generated definition (cluster/spec/
// doorlock, ADR 0013): ids, revision, the enums, the attribute, command
// and event lists of the feature selection ([Config].Features,
// matter.js DoorLockServer.with(...)), the event priorities, the write
// statuses and checks and the privileges. The behaviour is matter.js's,
// each part behind its feature bit:
//
//   - LockDoor, UnlockDoor, UnlockWithTimeout and UnboltDoor pass one
//     authorization (#authorize, DoorLockServer.ts:1049-1080) before the lock moves: the
//     operating mode, the wrong-code lockout, the PIN a COTA lock may
//     require, the user the PIN identifies, that user's status, type and
//     schedules; then the hardware moves ([LockOperationHandler], matter.js
//     handleLockOperation, :236) and the lock reports the operation.
//   - Users, credentials and the three schedule kinds (USR, PIN, RID, FGP,
//     FACE, WDSCH, YDSCH, HDSCH) with every status matter.js answers, the
//     LockUserChange events, auto-relock (AutoRelockTime, UnlockWithTimeout)
//     and ExpiringUser timeouts on [clock.Clock].
//   - The records persist through an [lockdef.AuthStore] — every store.Port is one —
//     with every credential encrypted under the node's credential key.
//
// The lock state comes from one of two places. A server with a
// [lockdef.StateSource] projects the host's lock (IsLocked, IsJammed) and moves it
// through LockDoor / UnlockDoor / UnboltDoor, as the module's server did before it grew users; a
// server without one keeps LockState itself, as matter.js does, and moves
// the lock through [Config].Hardware.
package lock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/opqueue"
	"thingfabric.dev/go-fabric/internal/timedstate"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// servedFeatures are the bits this server implements.
const servedFeatures = lockdef.FeaturePinCredential | lockdef.FeatureRfidCredential | lockdef.FeatureFingerCredentials | lockdef.FeatureFaceCredentials | lockdef.FeatureWeekDayAccessSchedules | lockdef.FeatureDoorPositionSensor |
	lockdef.FeatureCredentialOverTheAirAccess | lockdef.FeatureUser | lockdef.FeatureYearDayAccessSchedules | lockdef.FeatureHolidaySchedules | lockdef.FeatureUnbolting

// defaultSupportedOperatingModes is matter.js's default
// SupportedOperatingModes, { vacation, privacy, passage, alwaysSet: 2047 }
// (DoorLockServer.ts:117-119): a set bit marks a mode as NOT supported, so
// Normal and NoRemoteLockUnlock are the supported ones — 0xFFF6.
const defaultSupportedOperatingModes = lockdef.OperatingModesAlwaysSet | lockdef.OperatingModesVacation |
	lockdef.OperatingModesPrivacy | lockdef.OperatingModesPassage

// ErrConfig reports a configuration the cluster's model, or matter.js's
// initialize, refuses.
var ErrConfig = errors.New("lock: configuration outside the cluster's model")

var errUnknownCommand = errors.New("lock: unknown command")

// Actuation is matter.js's DoorLockBaseServer.Actuation
// (DoorLockServer.ts:1530).
type Actuation uint8

// The actuations.
const (
	ActuationLock Actuation = iota
	ActuationUnlock
	ActuationUnbolt
)

// String names the actuation as matter.js does ("lock", "unlock",
// "unbolt").
func (a Actuation) String() string {
	switch a {
	case ActuationLock:
		return "lock"
	case ActuationUnlock:
		return "unlock"
	case ActuationUnbolt:
		return "unbolt"
	}
	return fmt.Sprintf("actuation(%d)", uint8(a))
}

// LockOperation is one movement of the lock hardware and who asked for
// it: matter.js DoorLockBaseServer.LockOperation (DoorLockServer.ts:1533-1541).
//
//nolint:revive // LockOperation mirrors matter.js DoorLockBaseServer.LockOperation.
type LockOperation struct {
	Actuation Actuation
	// Source is OperationSourceRemote for the commands and
	// OperationSourceAuto for the auto-relock.
	Source lockdef.OperationSourceEnum
	// UserIndex is set when a command's PIN belongs to a user.
	UserIndex *uint16
}

// LockOperationHandler moves the lock hardware, one call at a time, for the
// commands and the auto-relock. LockState changes only after it returned nil.
// Its error becomes a LockOperationError, with the reason of a
// [LockOperationFailedError] or else Unspecified; the command answers the
// error's IM status if it carries one, FAILURE otherwise, and an auto-relock
// is not tried again. An error says that the lock did not move: a
// DisposableUser gets its use back. Mirrors matter.js handleLockOperation
// (DoorLockServer.ts:218-236).
//
//nolint:revive // LockOperationHandler mirrors matter.js handleLockOperation.
type LockOperationHandler interface {
	HandleLockOperation(ctx context.Context, op LockOperation) error
}

// LockOperationFailedError is the error a [LockOperationHandler] returns
// to name the reason the LockOperationError event reports: matter.js
// LockOperationFailedError (DoorLockServer.ts:76-84).
//
//nolint:revive // LockOperationFailedError mirrors the matter.js error class.
type LockOperationFailedError struct {
	Reason  lockdef.OperationErrorEnum
	Message string
}

func (e *LockOperationFailedError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("lock: lock operation failed: operation error %d", uint8(e.Reason))
}

// Config holds the construction parameters for [New]. The zero
// value of a field is the default its comment names; a count or a length
// the feature selection serves is the attribute's value, which the model
// gives no default.
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Source provides live lock state and command dispatch. nil makes the
	// server keep LockState itself and move the lock through Hardware.
	Source lockdef.StateSource

	// Features is the FeatureMap selection; zero is none, matter.js's
	// DoorLockServer without features. The server accepts
	// UnlockWithTimeout whatever the selection, as matter.js's does.
	Features lockdef.Feature
	// Hardware moves the lock of a server without Source; nil does
	// nothing (matter.js's default handleLockOperation).
	Hardware LockOperationHandler
	// The fields below are attributes, in the order of their ids.

	// LockState is the LockState a server without Source starts with; nil
	// is null, which a host gives whose lock has not answered yet: a relock an
	// earlier run left goes with a lock that is known to be locked at the start.
	LockState *lockdef.LockStateEnum
	// LockType is the attribute; zero is DeadBolt.
	LockType lockdef.LockTypeEnum
	// DoorState is the DoorState a DPS lock starts with; nil is null.
	DoorState *lockdef.DoorStateEnum
	// The numbers belong to the features USR, PIN, RID, WDSCH, YDSCH and
	// HDSCH. A stored user with an index above NumberOfTotalUsersSupported
	// has no access: GetUser, SetUser and ClearUser refuse its index.
	NumberOfTotalUsersSupported              uint16
	NumberOfPinUsersSupported                uint16
	NumberOfRfidUsersSupported               uint16
	NumberOfWeekDaySchedulesSupportedPerUser uint8
	NumberOfYearDaySchedulesSupportedPerUser uint8
	NumberOfHolidaySchedulesSupported        uint8
	// The code lengths belong to PIN and RID.
	MaxPinCodeLength  uint8
	MinPinCodeLength  uint8
	MaxRfidCodeLength uint8
	MinRfidCodeLength uint8
	// CredentialRulesSupport and NumberOfCredentialsSupportedPerUser belong
	// to USR.
	CredentialRulesSupport              lockdef.CredentialRulesBitmap
	NumberOfCredentialsSupportedPerUser uint8
	// AutoRelockTime is the attribute in seconds (optional); nil does not
	// serve it. Unless it is 0, every unlock starts it, one the host reports
	// too ([DoorLockServer.SetLockState], Source).
	AutoRelockTime *uint32
	// OperatingMode is the mode the lock starts in; a mode
	// SupportedOperatingModes does not support is switched to Normal
	// (DoorLockServer.ts:129-133).
	OperatingMode lockdef.OperatingModeEnum
	// SupportedOperatingModes is the attribute, a set bit marking a mode
	// NOT supported; zero is matter.js's default 0xFFF6 (vacation, privacy
	// and passage not supported). The alwaysSet bits must be set and
	// Normal supported (DoorLockServer.ts:117-128).
	SupportedOperatingModes lockdef.OperatingModesBitmap
	// WrongCodeEntryLimit and UserCodeTemporaryDisableTime (seconds) are
	// the lockout attributes of PIN or RID, both 1 to 255.
	WrongCodeEntryLimit          uint8
	UserCodeTemporaryDisableTime uint8
	// RequirePinForRemoteOperation is the attribute of COTA and PIN.
	RequirePinForRemoteOperation bool
	// ExpiringUserTimeout is the attribute in minutes ([USR], optional);
	// nil does not serve it, and an ExpiringUser is then denied.
	ExpiringUserTimeout *uint16

	// Initial holds the users, credentials and schedules a lock starts
	// with when its AuthStore holds none for it, or without an AuthStore:
	// matter.js's state given at endpoint creation. Credential data is in
	// clear here; the server encrypts it. A seeded record keeps
	// CreatedThroughMatter and ModifiedThroughMatter false, so GetUser and
	// GetCredentialStatus answer its fabric indexes null until a Matter
	// command changes it.
	Initial store.DoorLockAuth
	// Auth persists the records; nil keeps them in memory. AuthKey names
	// this lock's records in it.
	Auth    lockdef.AuthStore
	AuthKey string
	// Cipher encrypts the stored credential data; nil is AES-128-GCM under
	// the node's credential key ([store.SettingDoorLockCredentialKey], a key
	// in memory without Auth). matter.js DoorLockServer.cipher
	// (DoorLockServer.ts:248-250), which a server overrides for an HSM.
	Cipher Cipher

	// Clock runs the auto-relock, lockout and expiry timers; nil is
	// [clock.System].
	Clock clock.Clock
	// Location is the time zone schedules are read in; nil is time.Local,
	// the zone matter.js's localInstant reads a Date in
	// (LockSchedule.ts:97-112).
	Location *time.Location
	// Logger receives the server's diagnostics; nil logs to
	// slog.Default().
	Logger *slog.Logger
}

// DoorLockServer implements [contract.ClusterServer] for the DoorLock
// cluster (0x0101) through the generated [specserver.Server] it embeds: reads,
// writes and their checks, the element lists, the data version and the
// change notification. It adds matter.js's DoorLockServer behaviour.
//
// Locking. op is matter.js's behaviour lock: every command and every
// timer action runs under it, so lock operations never overlap
// (DoorLockServer.ts:221-222). mu guards the records and the counters for
// the accessors; events leave the server with mu released.
type DoorLockServer struct {
	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile

	*specserver.Server

	src        lockdef.StateSource
	hardware   LockOperationHandler
	clock      clock.Clock
	loc        *time.Location
	auth       lockdef.AuthStore
	recordsKey string
	cipher     Cipher

	usr, pin, rid, fgp, cota, wdsch, ydsch, hdsch, dps bool

	supportedModes lockdef.OperatingModesBitmap

	// op serialises lock operations end to end — the hardware move
	// included, as matter.js runs them under `{ lock: true }` — and is
	// taken before mu. A command that waits gives up when its request ends
	// ([DoorLockServer.enter]), so none moves the lock after that.
	op opqueue.Queue

	// mu guards the fields below.
	mu       sync.Mutex
	endpoint datatype.EndpointNumber
	data     store.DoorLockAuth
	dirty    bool
	queue    []queuedEvent
	// initial are Config.Initial's records with their credentials
	// encrypted. stored says that the AuthStore held data when it was last
	// loaded or saved, served that the topology serves the server
	// (MatterStart to MatterClose): [DoorLockServer.renewRecords].
	initial        store.DoorLockAuth
	stored, served bool

	// attempts is the count of wrong codes and the lockout (wrongCodeCount and
	// lockoutEndsAt of Internal, DoorLockServer.ts:1581-1583). It also has each
	// fabric's tries to set a credential whose data another fabric may have; guard
	// is the limit of the latter ([credentialGuesses]). lockoutTimer ends a lockout for the lockoutObservers
	// while follows: from MatterStart until MatterClose begins.
	attempts         *attempts
	guard            guessGuard
	lockoutTimer     *serverTimer
	lockoutObservers map[*func(context.Context)]struct{}
	follows          bool
	autoRelock       *serverTimer
	// timed is the relock's duration, which outlives the server
	// ([contract.KeptState]). seen is the state of the lock judged last, nil
	// when none was since the start or since a relock was scheduled; asked counts the
	// questions for it ([DoorLockServer.lockStateReported]).
	timed        timedstate.State
	seen         *lockdef.LockStateEnum
	asked        uint64
	expiryTimers map[uint16]*serverTimer
	// actions counts the timer actions running on goroutines of their own
	// (goTimerAction); idle, on mu, signals it reached zero, which
	// MatterClose waits for.
	actions int
	idle    sync.Cond
	// stopSource ends the subscription on the Source while served.
	stopSource func()
	// log is Config.Logger; nil logs to slog.Default() ([DoorLockServer.logger]).
	log *slog.Logger
}

// queuedEvent is an event decided under mu and emitted after it.
type queuedEvent struct {
	id      datatype.EventID
	payload any
}

// serverTimer is one armed timer; its identity tells a superseded run to
// do nothing (DoorLockServer.ts:969-972). stopped, guarded by the
// server's mu, tells a callback that fired as the timer was stopped not
// to start its action. ctx is the context its action runs under: the
// values of the call that armed it ([timerContext]).
type serverTimer struct {
	t       clock.Timer
	stopped bool
	ctx     context.Context
	// ends is when the auto-relock is due, a [clock.MonotonicOf] reading.
	ends time.Duration
}

// timerContext is the context a timer armed under ctx runs its action
// under: ctx's values — the host's handler context among them
// (node.Config.HandlerContext, issue 810), so a relock or an expiry a
// controller's command armed does not reach the host context-less —
// without ctx's cancellation and deadline: the action is never cancelled
// (goTimerAction).
//
// It is entered (hostcall.Enter): the arming call's host values, none of its
// request's module values. The timer's events name no source: matter.js emits the
// auto relock and the expiry with fabricIndex and sourceNode null
// (DoorLockServer.ts:984-1010, :1273-1284 at 2fc8945be), chip locks with kAuto
// and null defaults (door-lock-server/CodegenIntegration.cpp:4379-4389 at
// 043d5633), and emitAuto / disableUserLocked pass nulls.
func timerContext(ctx context.Context) context.Context {
	return hostcall.Enter(ctx)
}

// stop stops the timer; the caller holds the server's mu.
func (t *serverTimer) stop() {
	if t != nil {
		t.stopped = true
		if t.t != nil {
			t.t.Stop()
		}
	}
}

// goTimerAction runs fn, the action of t, on a goroutine the server owns
// — fn takes op, which a lock operation may hold, so the clock's callback
// does not wait for it — unless t was stopped meanwhile. MatterClose
// waits for the running actions. No request carries a timer action: its
// context carries the arming call's values but never ends ([timerContext]),
// so a hardware move it started finishes (MatterClose waits for it).
// matter.js's dispose, DoorLockServer.ts:182-189, stops the auto-relock and
// expiry timers and aborts no running action; that a running relock ends is
// this module's conclusion from that absence, not a line of matter.js.
func (s *DoorLockServer) goTimerAction(t *serverTimer, fn func(ctx context.Context)) {
	s.mu.Lock()
	if t.stopped {
		s.mu.Unlock()
		return
	}
	s.actions++
	ctx := t.ctx
	s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		defer func() {
			s.mu.Lock()
			s.actions--
			if s.actions == 0 {
				s.idle.Broadcast()
			}
			s.mu.Unlock()
		}()
		// The host's lock is asked there, and no request is above it.
		observe.Contain(nil, "matter.doorlock.panic", "timer_action", func() { fn(ctx) })
	}()
}

// Compile-time assertions.
var (
	_ contract.ClusterServer      = (*DoorLockServer)(nil)
	_ contract.ClusterDataVersion = (*DoorLockServer)(nil)
	_ contract.EventReceiver      = (*DoorLockServer)(nil)
	_ contract.Lifecycle          = (*DoorLockServer)(nil)
	_ contract.KeptStateKeeper    = (*DoorLockServer)(nil)
)

// New builds a DoorLock server. The feature selection is held to the
// definition's conformance and to the features this server serves, each
// attribute to its model, SupportedOperatingModes to matter.js's rules.
// The records come from the AuthStore when it saved some for AuthKey,
// from Initial otherwise; an ExpiringUser's pending deadline is armed
// again. A saved credential that does not decrypt under the loaded
// credential key refuses the start with ErrConfig, and so does a user or a
// credential with a value its enum does not define, saved or in Initial, which
// is logged as matter.doorlock.records_refused. Mirrors matter.js
// DoorLockServer.ts:114-180 (initialize), but for the first refusal, which is
// this module's (by_design.md). ctx bounds the reads and the write of the
// records and the credential key in the AuthStore; the server keeps it
// beyond New in no form.
func New(ctx context.Context, cfg Config) (*DoorLockServer, error) {
	if err := versiondef.Check(cfg.Version, "lock.Config"); err != nil {
		return nil, err
	}
	features := cfg.Features
	if features&^servedFeatures != 0 {
		return nil, fmt.Errorf("%w: features 0x%X are not served", ErrConfig, uint32(features&^servedFeatures))
	}
	s := &DoorLockServer{
		profile:      cfg.Version,
		log:          cfg.Logger,
		src:          cfg.Source,
		hardware:     cfg.Hardware,
		clock:        clock.Or(cfg.Clock),
		loc:          cfg.Location,
		auth:         cfg.Auth,
		recordsKey:   cfg.AuthKey,
		cipher:       cfg.Cipher,
		usr:          features&lockdef.FeatureUser != 0,
		pin:          features&lockdef.FeaturePinCredential != 0,
		rid:          features&lockdef.FeatureRfidCredential != 0,
		fgp:          features&lockdef.FeatureFingerCredentials != 0,
		cota:         features&lockdef.FeatureCredentialOverTheAirAccess != 0,
		wdsch:        features&lockdef.FeatureWeekDayAccessSchedules != 0,
		ydsch:        features&lockdef.FeatureYearDayAccessSchedules != 0,
		hdsch:        features&lockdef.FeatureHolidaySchedules != 0,
		dps:          features&lockdef.FeatureDoorPositionSensor != 0,
		expiryTimers: map[uint16]*serverTimer{},
	}
	s.attempts = &attempts{clock: s.clock}
	s.idle.L = &s.mu
	if s.loc == nil {
		s.loc = time.Local
	}

	supported := cfg.SupportedOperatingModes
	switch {
	case supported == 0:
		supported = defaultSupportedOperatingModes
	case supported&lockdef.OperatingModesAlwaysSet != lockdef.OperatingModesAlwaysSet:
		// matter.js DoorLockServer.ts:120-125.
		return nil, fmt.Errorf("%w: the alwaysSet bits of SupportedOperatingModes must be set (the bits are inverted: a set bit marks a mode not supported)", ErrConfig)
	}
	if !modeSupported(supported, lockdef.OperatingModeNormal) {
		// matter.js DoorLockServer.ts:126-128.
		return nil, fmt.Errorf("%w: %s", ErrConfig, unsupportedOperatingMode(lockdef.OperatingModeNormal))
	}
	s.supportedModes = supported
	mode := cfg.OperatingMode
	if !modeSupported(supported, mode) {
		// SupportedOperatingModes can be another than when the mode was
		// stored (DoorLockServer.ts:129-133).
		mode = lockdef.OperatingModeNormal
	}

	opts := specserver.Selection{Features: uint32(features), Commands: []datatype.CommandID{lockdef.CmdUnlockWithTimeout}}
	initial := s.initialAttributes(cfg, mode, supported, &opts)
	srvCfg := specserver.Config{Initial: initial, Sink: s, Handlers: s.handlers()}
	if s.src != nil {
		srvCfg.Source = sourceAdapter{s.src}
	}
	srv, err := specserver.New(lockdef.Definition(cfg.Version), opts, srvCfg)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	s.Server = srv
	srv.OnAttributeChange(func(ctx context.Context, c contract.Change) {
		if s.src == nil && slices.Contains(c.Attributes, lockdef.AttrLockState) {
			s.lockStateReported(ctx)
		}
	})

	if err := s.loadRecords(ctx, cfg.Initial); err != nil {
		if errors.Is(err, specserver.ErrUnknownEnumValue) {
			s.logger().ErrorContext(ctx, "matter.doorlock.records_refused", slog.String("key", s.recordsKey), slog.String("reason", err.Error()))
		}
		return nil, err
	}
	s.armExpiryTimers(ctx)
	return s, nil
}

// armExpiryTimers arms the deadline of every ExpiringUser that is still
// running (DoorLockServer.ts:166-176). The caller holds mu (or is New).
func (s *DoorLockServer) armExpiryTimers(ctx context.Context) {
	for _, u := range s.data.Users {
		if lockdef.UserTypeEnum(u.UserType) == lockdef.UserTypeExpiringUser &&
			lockdef.UserStatusEnum(u.UserStatus) != lockdef.UserStatusOccupiedDisabled &&
			u.ExpiringUserExpiresAt != nil {
			s.armExpiryTimer(ctx, u.UserIndex, *u.ExpiringUserExpiresAt)
		}
	}
}

// initialAttributes are the values the server starts with, and the
// optional attributes the configuration serves.
func (s *DoorLockServer) initialAttributes(cfg Config, mode lockdef.OperatingModeEnum,
	supported lockdef.OperatingModesBitmap, opts *specserver.Selection,
) map[datatype.AttributeID]any {
	initial := map[datatype.AttributeID]any{
		lockdef.AttrLockType:                uint8(cfg.LockType),
		lockdef.AttrActuatorEnabled:         true,
		lockdef.AttrOperatingMode:           uint8(mode),
		lockdef.AttrSupportedOperatingModes: uint16(supported),
	}
	if s.src == nil {
		initial[lockdef.AttrLockState] = nullableEnum(cfg.LockState)
	}
	if cfg.AutoRelockTime != nil {
		opts.Attributes = append(opts.Attributes, lockdef.AttrAutoRelockTime)
		initial[lockdef.AttrAutoRelockTime] = *cfg.AutoRelockTime
	}
	if s.usr {
		initial[lockdef.AttrNumberOfTotalUsersSupported] = cfg.NumberOfTotalUsersSupported
		initial[lockdef.AttrNumberOfCredentialsSupportedPerUser] = cfg.NumberOfCredentialsSupportedPerUser
		initial[lockdef.AttrCredentialRulesSupport] = uint8(cfg.CredentialRulesSupport)
		if cfg.ExpiringUserTimeout != nil {
			opts.Attributes = append(opts.Attributes, lockdef.AttrExpiringUserTimeout)
			initial[lockdef.AttrExpiringUserTimeout] = *cfg.ExpiringUserTimeout
		}
	}
	if s.pin {
		initial[lockdef.AttrNumberOfPinUsersSupported] = cfg.NumberOfPinUsersSupported
		initial[lockdef.AttrMaxPinCodeLength] = cfg.MaxPinCodeLength
		initial[lockdef.AttrMinPinCodeLength] = cfg.MinPinCodeLength
	}
	if s.rid {
		initial[lockdef.AttrNumberOfRfidUsersSupported] = cfg.NumberOfRfidUsersSupported
		initial[lockdef.AttrMaxRfidCodeLength] = cfg.MaxRfidCodeLength
		initial[lockdef.AttrMinRfidCodeLength] = cfg.MinRfidCodeLength
	}
	if s.pin || s.rid {
		initial[lockdef.AttrWrongCodeEntryLimit] = cfg.WrongCodeEntryLimit
		initial[lockdef.AttrUserCodeTemporaryDisableTime] = cfg.UserCodeTemporaryDisableTime
		s.guard = guessGuard{limit: cfg.WrongCodeEntryLimit, disable: cfg.UserCodeTemporaryDisableTime}
	}
	if s.cota && s.pin {
		initial[lockdef.AttrRequirePinForRemoteOperation] = cfg.RequirePinForRemoteOperation
	}
	if s.wdsch {
		initial[lockdef.AttrNumberOfWeekDaySchedulesSupportedPerUser] = cfg.NumberOfWeekDaySchedulesSupportedPerUser
	}
	if s.ydsch {
		initial[lockdef.AttrNumberOfYearDaySchedulesSupportedPerUser] = cfg.NumberOfYearDaySchedulesSupportedPerUser
	}
	if s.hdsch {
		initial[lockdef.AttrNumberOfHolidaySchedulesSupported] = cfg.NumberOfHolidaySchedulesSupported
	}
	if s.dps {
		initial[lockdef.AttrDoorState] = nullableEnum(cfg.DoorState)
	}
	return initial
}

// loadRecords reads the credential key and the records: from the
// AuthStore when it saved some, else from initial with its credentials
// encrypted (DoorLockServer.ts:153-164).
//
// A key generated here is created in the AuthStore only once the records
// passed their check, so a refused start leaves the store as it found it:
// created first, the key of a start refused for saved credentials it does
// not open would be the key every later start loads. The creation is the
// store's atomic CreateSetting, so servers that start together on one
// store end on one key: a server whose key another one created first
// takes its records again under that key.
func (s *DoorLockServer) loadRecords(ctx context.Context, initial store.DoorLockAuth) error {
	if s.cipher != nil {
		return s.takeRecords(ctx, initial)
	}
	key, generated, err := s.credentialKey(ctx)
	if err != nil {
		return err
	}
	if err := s.takeRecordsUnder(ctx, key, initial); err != nil {
		return err
	}
	if !generated || s.auth == nil {
		return nil
	}
	stored, created, err := s.auth.CreateSetting(ctx, store.SettingDoorLockCredentialKey, hex.EncodeToString(key))
	if err != nil {
		return fmt.Errorf("lock: store the credential key: %w", err)
	}
	if created {
		return nil
	}
	// Another server on the store created the key between this one's read
	// and its create: the records are taken again under that key.
	if key, err = decodeCredentialKey(stored); err != nil {
		return err
	}
	return s.takeRecordsUnder(ctx, key, initial)
}

// takeRecordsUnder takes the records ([DoorLockServer.takeRecords]) with
// the cipher of the credential key key.
func (s *DoorLockServer) takeRecordsUnder(ctx context.Context, key []byte, initial store.DoorLockAuth) error {
	c, err := NewCredentialCipher(key)
	if err != nil {
		return err
	}
	s.cipher = c
	return s.takeRecords(ctx, initial)
}

// takeRecords takes the records under s.cipher: the AuthStore's when it
// saved some, each of whose credentials must decrypt, else initial's with
// their credentials encrypted, which it keeps ([DoorLockServer.renewRecords]).
// Both pass [DoorLockServer.checkRecords]. It runs in New alone.
func (s *DoorLockServer) takeRecords(ctx context.Context, initial store.DoorLockAuth) error {
	if err := s.checkRecords(&initial); err != nil {
		return err
	}
	data := cloneAuth(initial)
	for i := range data.Credentials {
		enc, err := s.cipher.Encrypt(data.Credentials[i].Data)
		if err != nil {
			return fmt.Errorf("lock: encrypt an initial credential: %w", err)
		}
		data.Credentials[i].Data = enc
	}
	s.initial, s.stored = data, false
	if s.auth != nil {
		saved, ok, err := s.auth.LoadDoorLockAuth(ctx, s.recordsKey)
		if err != nil {
			return fmt.Errorf("lock: load records: %w", err)
		}
		if ok {
			if err := s.checkRecords(&saved); err != nil {
				return err
			}
			// The key and the records live in two areas of the store that
			// can drift apart; a record the loaded key does not open would
			// refuse its PIN on every use, so the start is refused instead
			// (a hardening, see by_design.md).
			for _, c := range saved.Credentials {
				if _, err := s.cipher.Decrypt(c.Data); err != nil {
					return fmt.Errorf("%w: stored credential %d (type %d) does not decrypt under the loaded credential key: %w", ErrConfig, c.Index, c.Type, err)
				}
			}
			s.data, s.stored = saved, true
			return nil
		}
	}
	s.data = cloneAuth(data)
	return nil
}

// renewRecords starts the lock over from its initial records when the
// AuthStore had its records and holds none any more: the host forgot the
// endpoint key they were kept under (node.Aggregator.Forget) after New took
// them, or after this server saved them, and whoever is mounted under the
// key next is a new lock, with none of the former users. It runs before a
// topology serves the server; while one does, its records are its own.
func (s *DoorLockServer) renewRecords(ctx context.Context) error {
	s.mu.Lock()
	check := s.auth != nil && s.stored && !s.served
	s.mu.Unlock()
	if !check {
		return nil
	}
	if _, saved, err := s.auth.LoadDoorLockAuth(ctx, s.recordsKey); err != nil {
		return fmt.Errorf("lock: load records: %w", err)
	} else if saved {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		s.stopExpiryTimerLocked(u.UserIndex)
	}
	s.data, s.dirty, s.stored = cloneAuth(s.initial), false, false
	s.armExpiryTimers(ctx)
	return nil
}

// credentialKey returns the node's credential key: the stored one, or a
// generated one (generated true) the caller creates in the AuthStore once
// the records passed ([DoorLockServer.loadRecords]); without an AuthStore
// it is a key of this server alone. matter.js DoorLockServer.ts:153-155
// generates 16 random bytes once.
func (s *DoorLockServer) credentialKey(ctx context.Context) (key []byte, generated bool, err error) {
	if s.auth != nil {
		v, ok, err := s.auth.GetSetting(ctx, store.SettingDoorLockCredentialKey)
		if err != nil {
			return nil, false, fmt.Errorf("lock: read the credential key: %w", err)
		}
		if ok {
			key, err := decodeCredentialKey(v)
			return key, false, err
		}
	}
	key = make([]byte, credentialKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, false, fmt.Errorf("lock: generate the credential key: %w", err)
	}
	return key, true, nil
}

// decodeCredentialKey decodes a stored credential key.
func decodeCredentialKey(v string) ([]byte, error) {
	key, err := hex.DecodeString(v)
	if err != nil || len(key) != credentialKeySize {
		return nil, fmt.Errorf("%w: the stored credential key is not %d hex-encoded bytes", ErrConfig, credentialKeySize)
	}
	return key, nil
}

// sourceAdapter answers LockState from a [lockdef.StateSource]: NotFullyLocked
// while jammed, null while the state is unknown.
type sourceAdapter struct{ src lockdef.StateSource }

// The source is asked under ctx: the read's, with its cancellation.
func (a sourceAdapter) MatterAttribute(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != lockdef.AttrLockState {
		return nil, false
	}
	if a.src.IsJammed(ctx) {
		return uint8(lockdef.LockStateNotFullyLocked), true
	}
	locked, observed := a.src.IsLocked(ctx)
	switch {
	case !observed:
		return nil, true
	case locked:
		return uint8(lockdef.LockStateLocked), true
	default:
		return uint8(lockdef.LockStateUnlocked), true
	}
}

// handlers are the command handlers, by request command id.
func (s *DoorLockServer) handlers() map[datatype.CommandID]specserver.CommandHandler {
	return map[datatype.CommandID]specserver.CommandHandler{
		lockdef.CmdLockDoor:             s.lockCommand(ActuationLock),
		lockdef.CmdUnlockDoor:           s.lockCommand(ActuationUnlock),
		lockdef.CmdUnlockWithTimeout:    s.lockCommand(ActuationUnlock),
		lockdef.CmdUnboltDoor:           s.lockCommand(ActuationUnbolt),
		lockdef.CmdSetUser:              s.handleSetUser,
		lockdef.CmdGetUser:              s.handleGetUser,
		lockdef.CmdClearUser:            s.handleClearUser,
		lockdef.CmdSetCredential:        s.handleSetCredential,
		lockdef.CmdGetCredentialStatus:  s.handleGetCredentialStatus,
		lockdef.CmdClearCredential:      s.handleClearCredential,
		lockdef.CmdSetWeekDaySchedule:   s.handleSetWeekDaySchedule,
		lockdef.CmdGetWeekDaySchedule:   s.handleGetWeekDaySchedule,
		lockdef.CmdClearWeekDaySchedule: s.handleClearWeekDaySchedule,
		lockdef.CmdSetYearDaySchedule:   s.handleSetYearDaySchedule,
		lockdef.CmdGetYearDaySchedule:   s.handleGetYearDaySchedule,
		lockdef.CmdClearYearDaySchedule: s.handleClearYearDaySchedule,
		lockdef.CmdSetHolidaySchedule:   s.handleSetHolidaySchedule,
		lockdef.CmdGetHolidaySchedule:   s.handleGetHolidaySchedule,
		lockdef.CmdClearHolidaySchedule: s.handleClearHolidaySchedule,
	}
}

// MatterInvoke implements [contract.ClusterServer]: an accepted command
// goes to its handler, an unknown one is refused.
func (s *DoorLockServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !s.Accepts(cmdID) {
		return nil, spec.Errorf(contract.StatusUnsupportedCommand, "%w: 0x%02X", errUnknownCommand, cmdID)
	}
	resp, err := s.Server.MatterInvoke(ctx, cmdID, fields)
	observe.Raise(err)
	return resp, err
}

// MatterWriteAttribute implements [specserver.Sink]: a write of an
// OperatingMode SupportedOperatingModes does not support is
// CONSTRAINT_ERROR. Mirrors matter.js DoorLockServer.ts:1197-1201
// (#assertOperatingModeSupported, the operatingMode$Changing reactor :134).
func (s *DoorLockServer) MatterWriteAttribute(_ context.Context, attrID datatype.AttributeID, value any) error {
	if attrID != lockdef.AttrOperatingMode {
		return nil
	}
	m, _ := value.(uint8)
	if !modeSupported(s.supportedModes, lockdef.OperatingModeEnum(m)) {
		return spec.Errorf(contract.StatusConstraintError, "lock: %s", unsupportedOperatingMode(lockdef.OperatingModeEnum(m)))
	}
	return nil
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's ID returns 0x0101 (DoorLock).
//
// The description's Reportable returns the attribute IDs that change on wire events.
func (s *DoorLockServer) MatterDescribe() contract.ClusterDescription {
	desc := s.Server.MatterDescribe()
	desc.ID = lockdef.ClusterID
	desc.Reportable = []datatype.AttributeID{lockdef.AttrLockState}
	return desc
}

// SetMatterEventEmitter implements [contract.EventReceiver].
// Called by the bridge during topology assembly so the server can fire
// its events without holding a bridge reference. Idempotent — re-wiring
// during topology rebuild replaces the emitter.
func (s *DoorLockServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.Server.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint id this DoorLock server is mounted
// on. Matter events carry the (endpoint, cluster, event) triple; the
// endpoint is captured at assembly time because the server is built by
// the model layer before the bridge assigns endpoint ids.
func (s *DoorLockServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.Server.SetEndpoint(endpoint) // the store's EmitEvent, the typed Record<Event>
}

// MatterClose implements [contract.Lifecycle]: the auto-relock
// and expiry timers stop, as matter.js stops them on dispose
// (DoorLockServer.ts:182-189). A relock that was running is not lost with it: the
// bridge hands it to the server that takes this one's place, and a start that
// finds the lock still unlocked gives it its whole time again
// ([contract.KeptState]). An ExpiringUser's deadline stays stored and is
// checked on its next use. A timer action already running (an auto-relock moving the
// hardware) finishes first, and so does a running command, whose relock is then
// kept as well: MatterClose returns once they have returned, or with ctx's error
// when ctx ends before. It waits for neither from inside the host's call of one,
// under the call's context.
func (s *DoorLockServer) MatterClose(ctx context.Context) error {
	inside := ctx.Value(operationKey{}) == s
	s.mu.Lock()
	stop := s.stopSource
	s.stopSource = nil
	s.mu.Unlock()
	if stop != nil {
		stop()
	}
	if err := s.quiesce(ctx, inside); err != nil || inside {
		return err
	}
	return s.awaitOperation(ctx)
}

// quiesce stops the timers and, unless inside one, waits for their actions.
func (s *DoorLockServer) quiesce(ctx context.Context, inside bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeTimedLocked()
	s.closeLockoutLocked()
	for idx, t := range s.expiryTimers {
		t.stop()
		delete(s.expiryTimers, idx)
	}
	defer context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.idle.Broadcast()
	})()
	for s.actions > 0 && !inside {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("lock: a timer action still runs: %w", err)
		}
		s.idle.Wait() // releases mu: the action takes op, then mu
	}
	s.served = false
	return nil
}

// MatterStart implements [contract.Lifecycle]: a lock whose records the
// AuthStore no longer holds starts over from its initial ones
// ([DoorLockServer.renewRecords]). A relock another start left running gets its whole
// time again if the lock is known to be unlocked, now or once it is told
// ([DoorLockServer.lockStateReported]). Otherwise nothing is armed ahead; the work MatterClose
// ends starts with the command or report that needs it. Stored users the lock
// has no index for are logged as matter.doorlock.users_beyond_capacity: they
// have no access until NumberOfTotalUsersSupported includes them.
func (s *DoorLockServer) MatterStart(ctx context.Context) error {
	err := s.renewRecords(ctx)
	s.mu.Lock()
	if !s.served {
		s.served, s.seen = true, nil
	}
	s.timed.Start()
	beyond := 0
	for i := range s.data.Users {
		if s.beyondCapacity(s.data.Users[i].UserIndex) {
			beyond++
		}
	}
	endpoint := s.endpoint
	s.mu.Unlock()
	s.startLockout(ctx)
	s.followSource()
	s.lockStateReported(ctx)
	if beyond > 0 {
		supported, _ := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
		s.logger().WarnContext(ctx, "matter.doorlock.users_beyond_capacity",
			slog.Int("endpoint", int(endpoint)), slog.Int("users", beyond), slog.Int("supported", int(supported)))
	}
	return err
}

// Users returns a copy of the user database, matter.js state.users.
func (s *DoorLockServer) Users() []store.DoorLockUser {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneAuth(store.DoorLockAuth{Users: s.data.Users}).Users
}

// User returns the user at index, matter.js auth.findUser.
func (s *DoorLockServer) User(index uint16) (store.DoorLockUser, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if u := s.findUser(index); u != nil {
		return cloneUser(*u), true
	}
	return store.DoorLockUser{}, false
}

// SetLockState records a lock state the lock reached by itself (a server
// without Source): matter.js's application writing state.lockState.
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *DoorLockServer) SetLockState(ctx context.Context, state lockdef.LockStateEnum) error {
	return s.Set(ctx, lockdef.AttrLockState, uint8(state))
}

// SetDoorState records the door's state (DPS) and emits DoorStateChange;
// DoorOpen and DoorClosed count in DoorOpenEvents and DoorClosedEvents
// when they are served. Mirrors matter.js DoorLockServer.ts:1345-1361
// (#handleDoorStateChange, the doorState$Changed reactor :179). A state
// equal to the stored one is no change: matter.js's $Changed does not
// fire for it (packages/node/src/behavior/state/managed/Datasource.ts:1692-1697
// at 2fc8945be, #noteIfChanged: an equal value notes no change), so
// nothing is emitted or counted.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers and the event see it, and the call is not abortable.
func (s *DoorLockServer) SetDoorState(ctx context.Context, state lockdef.DoorStateEnum) error {
	ctx = hostcall.Enter(ctx)
	if v, ok := s.Value(lockdef.AttrDoorState); ok && v == uint8(state) {
		return nil
	}
	if err := s.Set(ctx, lockdef.AttrDoorState, uint8(state)); err != nil {
		return err
	}
	s.emit(ctx, []queuedEvent{{lockdef.EventDoorStateChange, lockdef.DoorStateChangeEvent{DoorState: state}}})
	var counter datatype.AttributeID
	switch state {
	case lockdef.DoorStateDoorOpen:
		counter = lockdef.AttrDoorOpenEvents
	case lockdef.DoorStateDoorClosed:
		counter = lockdef.AttrDoorClosedEvents
	default:
		return nil
	}
	if v, ok := s.Value(counter); ok {
		n, _ := v.(uint32)
		return s.Set(ctx, counter, n+1)
	}
	return nil
}

// ReportAlarm emits DoorLockAlarm with code, the way a lock reports a jam
// (DoorLockServer.ts:228). ctx is the host's, entered
// (internal/hostcall.Enter): the event's emitter sees it.
func (s *DoorLockServer) ReportAlarm(ctx context.Context, code lockdef.AlarmCodeEnum) {
	s.emit(hostcall.Enter(ctx), []queuedEvent{{lockdef.EventDoorLockAlarm, lockdef.DoorLockAlarmEvent{AlarmCode: code}}})
}

// enter takes op for a command, waiting until ctx, the request's, ends at
// most.
func (s *DoorLockServer) enter(ctx context.Context) error {
	if err := s.op.LockContext(ctx); err != nil {
		return fmt.Errorf("lock: waiting for the running operation: %w", err)
	}
	return nil
}

// ── Core lock operations ────────────────────────────────────────────────

// lockCommand is LockDoor, UnlockDoor, UnlockWithTimeout or UnboltDoor:
// matter.js DoorLockServer.ts:193-216. The lock moves (#actuate), then a
// lock stops auto-relock and an unlock or unbolt arms it — with the
// request's timeout for UnlockWithTimeout.
func (s *DoorLockServer) lockCommand(actuation Actuation) specserver.CommandHandler {
	return func(ctx context.Context, fields any) (any, error) {
		pinCode, timeout, err := lockRequest(fields)
		if err != nil {
			return nil, err
		}
		// The PINCode is authorized whatever the features, although its
		// conformance is "[COTA & PIN]": matter.js passes request.pinCode
		// to #actuate and #authorize identifies it without a feature test
		// (DoorLockServer.ts:198-201, :1049-1080 at 2fc8945be).
		if err := s.enter(ctx); err != nil {
			return nil, err
		}
		defer s.passTimed(ctx)
		defer s.op.Unlock()
		err = s.actuate(s.operation(ctx), actuation, pinCode)
		// The lock moved but its records were not saved: the physical
		// outcome stands, so the relock follows the lock as after a
		// success, and the command answers FAILURE.
		// It stands as well when the host's clock panicked after the move.
		if err != nil && !errors.Is(err, errRecordsNotSaved) && !errors.Is(err, errNotCompleted) {
			return nil, err
		}
		s.relockAfter(ctx, actuation, timeout)
		s.timed.Tell(ctx)
		s.lockStateReported(ctx) // moved
		return nil, err
	}
}

// relockAfter has the auto-relock follow a lock that moved.
func (s *DoorLockServer) relockAfter(ctx context.Context, actuation Actuation, timeout *uint16) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if actuation == ActuationLock {
		s.stopAutoRelockLocked()
		s.timed.Command(0)
	} else {
		s.scheduleAutoRelockLocked(ctx, timeout)
	}
}

// errNotCompleted marks a lock operation the hardware carried out whose completion, its
// records and timers, a panic of the host's code cut short. The physical outcome stands.
var errNotCompleted = errors.New("lock: complete the operation")

// errRecordsNotSaved marks a lock operation the hardware carried out whose records
// the AuthStore refused to save. The physical outcome stands: the records
// keep what the operation did — an ExpiringUser's deadline runs, the lock
// state is the hardware's — and the auto-relock follows the lock. The
// command answers FAILURE, as matter.js answers a commit that fails after
// the hardware moved: it moves the hardware inside the command
// (DoorLockServer.ts:1033-1041 at 2fc8945be), saves at the transaction
// commit after it (CommandInvokeResponse.ts:499) and answers a failed
// commit FAILURE (:515-526) with the state rolled back
// (Datasource.ts:1539-1550), where go-fabric keeps it.
var errRecordsNotSaved = errors.New("lock: save records")

// lockRequest reads the PINCode and the UnlockWithTimeout timeout of a
// lock command — its generated request by value or by pointer
// ([specserver.RequestOf]); a command without fields carries neither, and
// a nil pointer is no request.
func lockRequest(fields any) (pinCode *[]byte, timeout *uint16, err error) {
	if fields == nil {
		return nil, nil, nil
	}
	if r, ok := specserver.RequestOf[lockdef.LockDoorRequest](fields); ok {
		return r.PinCode, nil, nil
	}
	if r, ok := specserver.RequestOf[lockdef.UnlockDoorRequest](fields); ok {
		return r.PinCode, nil, nil
	}
	if r, ok := specserver.RequestOf[lockdef.UnboltDoorRequest](fields); ok {
		return r.PinCode, nil, nil
	}
	if r, ok := specserver.RequestOf[lockdef.UnlockWithTimeoutRequest](fields); ok {
		return r.PinCode, &r.Timeout, nil
	}
	return nil, nil, spec.Errorf(contract.StatusInvalidCommand, "lock: lock command fields %T", fields)
}

// requester is who asks for a lock operation, as far as the credential
// identifies them: matter.js LockRequester (DoorLockServer.ts:59-65).
type requester struct {
	user        *store.DoorLockUser
	credentials []lockdef.CredentialStruct
}

// anonymous is ANONYMOUS (DoorLockServer.ts:65).
var anonymous = requester{}

func (r requester) userIndex() *uint16 {
	if r.user == nil {
		return nil
	}
	idx := r.user.UserIndex
	return &idx
}

// actuate mirrors matter.js DoorLockServer.ts:1015-1042 (#actuate); the
// caller holds op.
func (s *DoorLockServer) actuate(ctx context.Context, actuation Actuation, pinCode *[]byte) error {
	// As matter.js, no command without an accessing fabric
	// (DoorLockServer.ts:1016-1022).
	if fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric(); fabricIndex == 0 {
		return spec.Errorf(contract.StatusUnsupportedAccess, "lock: a lock command without an accessing fabric")
	}
	// Only the hardware tells an unbolt from an unlock (§ 5.2.10.25, §
	// 5.2.11.3; DoorLockServer.ts:1024-1025).
	locking := actuation == ActuationLock
	opType := lockdef.LockOperationTypeUnlock
	if locking {
		opType = lockdef.LockOperationTypeLock
	}

	s.mu.Lock()
	var req requester
	err := observe.Caught(func() (err error) { // the Cipher may be the host's
		req, err = s.authorizeLocked(ctx, opType, pinCode)
		return err
	})
	events := s.takeQueueLocked()
	s.mu.Unlock()
	s.tellLockout(ctx)
	s.emit(ctx, events)
	if err != nil {
		return err
	}
	disposable := req.spentBy(opType)
	if disposable {
		if err := s.spendUser(ctx, opType, req); err != nil {
			return err
		}
	}

	op := LockOperation{Actuation: actuation, Source: lockdef.OperationSourceRemote, UserIndex: req.userIndex()}
	if err := s.moveHardware(ctx, op); err != nil {
		// The records are saved whether or not the request still lives: a
		// user the door did not open for keeps its use.
		saved := s.commitMoved(context.WithoutCancel(ctx), func() { // logged there, and saved by the next commit
			if disposable {
				s.setUserStatusLocked(*req.userIndex(), lockdef.UserStatusEnum(req.user.UserStatus))
			}
			s.emitLockOperationErrorLocked(ctx, opType, hardwareFailureReason(err), req)
		})
		observe.Raise(saved)
		if specserver.CarriesStatus(err) { // a host's contract.StatusError or an im.StatusCodeError
			return err
		}
		return spec.Errorf(contract.StatusFailure, "lock: lock hardware failed to %s: %w", actuation, err)
	}

	if err := s.setActuated(ctx, locking); err != nil {
		return err
	}
	return s.commitMoved(ctx, func() {
		s.completeOperationLocked(ctx, opType, req)
	})
}

// spentBy reports whether an operation of opType uses up the requester: an
// unlock by a DisposableUser (DoorLockServer.ts:1138-1141).
func (r requester) spentBy(opType lockdef.LockOperationTypeEnum) bool {
	return r.user != nil && lockdef.UserTypeEnum(r.user.UserType) == lockdef.UserTypeDisposableUser && opType == lockdef.LockOperationTypeUnlock
}

// spendUser disables the DisposableUser of req and saves the records before
// the lock moves, so a process that stops in between has not left the user a
// second use. Records the AuthStore refuses leave the user enabled and the
// lock where it is. The change is told once the lock moved
// ([DoorLockServer.completeOperationLocked]). The caller holds op.
func (s *DoorLockServer) spendUser(ctx context.Context, opType lockdef.LockOperationTypeEnum, req requester) error {
	err := s.commit(ctx, func() error {
		s.setUserStatusLocked(req.user.UserIndex, lockdef.UserStatusOccupiedDisabled)
		return nil
	})
	if err == nil {
		return nil
	}
	s.mu.Lock()
	s.emitLockOperationErrorLocked(ctx, opType, lockdef.OperationErrorUnspecified, req)
	events := s.takeQueueLocked()
	s.mu.Unlock()
	s.emit(ctx, events)
	return err
}

// moveHardware runs one lock operation on the hardware: the configured
// handler, the source's, or the source's operation of the actuation.
func (s *DoorLockServer) moveHardware(ctx context.Context, op LockOperation) error {
	if s.hardware != nil {
		return s.hardware.HandleLockOperation(ctx, op)
	}
	if s.src == nil {
		return nil
	}
	if h, ok := s.src.(LockOperationHandler); ok {
		return h.HandleLockOperation(ctx, op)
	}
	switch op.Actuation {
	case ActuationLock:
		return s.src.LockDoor(ctx)
	case ActuationUnbolt:
		return s.src.UnboltDoor(ctx)
	case ActuationUnlock:
	}
	return s.src.UnlockDoor(ctx)
}

// setActuated records the lock state an operation reached: a server without
// Source sets LockState (DoorLockServer.ts:1040); one with a Source marks
// LockState changed ([specserver.Server.MarkChanged]: the data version
// advances and the change is reported), which the host's lock now answers.
// The change is told under ctx.
func (s *DoorLockServer) setActuated(ctx context.Context, locked bool) error {
	if s.src != nil {
		return s.MarkChanged(ctx, lockdef.AttrLockState)
	}
	state := lockdef.LockStateUnlocked
	if locked {
		state = lockdef.LockStateLocked
	}
	return s.Set(ctx, lockdef.AttrLockState, uint8(state))
}

// isLocked reports whether LockState is Locked.
//
//nolint:contextcheck // a local read with no request behind it: no accessing fabric may filter what it sees
func (s *DoorLockServer) isLocked() bool {
	state, known := s.lockState()
	return known && state == lockdef.LockStateLocked
}

// lockState reads LockState; known is false while it is null.
//
//nolint:contextcheck // as isLocked
func (s *DoorLockServer) lockState() (state lockdef.LockStateEnum, known bool) {
	v, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), lockdef.AttrLockState)
	n, known := v.(uint8)
	return lockdef.LockStateEnum(n), known
}

// ── Auto-relock (§ 5.2.9.22) ────────────────────────────────────────────

// stopAutoRelockLocked mirrors matter.js DoorLockServer.ts:951-954.
func (s *DoorLockServer) stopAutoRelockLocked() {
	s.autoRelock.stop()
	s.autoRelock = nil
}

// scheduleAutoRelockLocked mirrors matter.js DoorLockServer.ts:956-967:
// the timeout of UnlockWithTimeout, else AutoRelockTime; none or zero
// arms nothing. A timeout of 0 is none, and has AutoRelockTime as every unlock has;
// in matter.js it has no relock (:959-961). The relock runs under ctx's values
// ([timerContext]).
func (s *DoorLockServer) scheduleAutoRelockLocked(ctx context.Context, timeoutSeconds *uint16) {
	s.stopAutoRelockLocked()
	d := s.autoRelockTime()
	if timeoutSeconds != nil && *timeoutSeconds != 0 {
		d = time.Duration(*timeoutSeconds) * time.Second
	}
	s.timed.Command(d)
	if d > 0 {
		s.armAutoRelockLocked(ctx, d)
	}
}

// autoRelockTime is AutoRelockTime, zero also where it is not served.
func (s *DoorLockServer) autoRelockTime() time.Duration {
	v, _ := s.Value(lockdef.AttrAutoRelockTime)
	seconds, _ := v.(uint32)
	return time.Duration(seconds) * time.Second
}

// armAutoRelockLocked starts the relock timer, d from now. The caller holds mu and,
// without it, looks at the lock next ([DoorLockServer.lockStateReported]).
func (s *DoorLockServer) armAutoRelockLocked(ctx context.Context, d time.Duration) {
	s.stopAutoRelockLocked()
	t := &serverTimer{ctx: timerContext(ctx), ends: clock.MonotonicOf(s.clock) + d}
	// The action takes op, which a lock operation may hold: it runs in a
	// goroutine of its own, as matter.js's callback waits for the lock
	// (DoorLockServer.ts:167, `{ lock: true }`).
	t.t = s.clock.AfterFunc(d, func() { s.goTimerAction(t, func(ctx context.Context) { s.runAutoRelock(ctx, t) }) }) //nolint:contextcheck // the action runs under t.ctx, the arming call's values (timerContext), never cancelled
	s.autoRelock, s.seen = t, nil
}

// runAutoRelock mirrors matter.js DoorLockServer.ts:969-1011 (#autoRelock).
func (s *DoorLockServer) runAutoRelock(ctx context.Context, t *serverTimer) {
	defer s.passTimed(ctx)
	s.op.Lock()
	defer s.op.Unlock()
	locked := s.isLocked()
	s.mu.Lock()
	// Stale: the relock was armed anew or stopped before op was free, or the
	// lock is locked already (DoorLockServer.ts:970-972).
	if t != s.autoRelock || locked {
		if t == s.autoRelock {
			s.autoRelock = nil
			s.timed.Drop()
		}
		s.mu.Unlock()
		s.timed.Tell(ctx)
		s.lockStateReported(ctx)
		return
	}
	s.autoRelock = nil
	s.mu.Unlock()

	op := LockOperation{Actuation: ActuationLock, Source: lockdef.OperationSourceAuto}
	if err := s.moveHardware(s.operation(ctx), op); err != nil {
		// The lock is not tried again while the server runs, as in matter.js
		// (lockOperationError, DoorLockServer.ts:981-997 at 2fc8945be); the duration
		// stays kept, so the next start does.
		s.emitAuto(ctx, lockdef.EventLockOperationError, hardwareFailureReason(err))
		return
	}
	s.mu.Lock()
	if s.autoRelock == nil { // no unlock started one meanwhile
		s.timed.Drop()
	}
	s.mu.Unlock()
	s.timed.Tell(ctx)
	if s.setActuated(ctx, true) != nil {
		return
	}
	s.lockStateReported(ctx) // locked: the next unlock is a new one
	s.emitAuto(ctx, lockdef.EventLockOperation, 0)
}

// emitAuto emits the LockOperation or LockOperationError of an
// auto-relock: Lock, source Auto, every requester field null
// (DoorLockServer.ts:984-1010), under ctx.
func (s *DoorLockServer) emitAuto(ctx context.Context, eventID datatype.EventID, operationError lockdef.OperationErrorEnum) {
	var payload any
	if eventID == lockdef.EventLockOperationError {
		ev := lockdef.LockOperationErrorEvent{
			LockOperationType: lockdef.LockOperationTypeLock,
			OperationSource:   lockdef.OperationSourceAuto,
			OperationError:    operationError,
			UserIndex:         spec.NullOf[uint16](),
			FabricIndex:       spec.NullOf[datatype.FabricIndex](),
			SourceNode:        spec.NullOf[datatype.NodeID](),
		}
		if s.usr {
			ev.Credentials = nullCredentials()
		}
		payload = ev
	} else {
		payload = s.lockOperationPayload(lockdef.LockOperationTypeLock, lockdef.OperationSourceAuto, nil, 0, nil, nil, false)
	}
	s.emit(ctx, []queuedEvent{{eventID, payload}})
}

// ── Authorization ───────────────────────────────────────────────────────

// authorizeLocked returns the requester a remote operation is reported with,
// or the refusal the command answers. Mirrors matter.js
// DoorLockServer.ts:1049-1080 (#authorize); the caller holds op and mu.
func (s *DoorLockServer) authorizeLocked(ctx context.Context, opType lockdef.LockOperationTypeEnum, pinCode *[]byte) (requester, error) {
	mode := s.operatingMode()
	if mode == lockdef.OperatingModePrivacy || mode == lockdef.OperatingModeNoRemoteLockUnlock {
		s.emitLockOperationErrorLocked(ctx, opType, lockdef.OperationErrorUnspecified, anonymous)
		return anonymous, spec.Errorf(contract.StatusFailure, "lock: operating mode %d allows no remote operation", mode)
	}
	defer s.attempts.attempt()()
	if s.isLockedOutLocked() {
		return anonymous, spec.Errorf(contract.StatusFailure, "lock: locked out after wrong codes")
	}
	if pinCode == nil {
		if s.requirePin() {
			return anonymous, s.refuseWrongCodeLocked(ctx, opType, "PIN required for remote operation")
		}
		return anonymous, nil
	}
	req, ok := s.identifyPinLocked(*pinCode)
	if !ok {
		return anonymous, s.refuseWrongCodeLocked(ctx, opType, "invalid PIN code")
	}
	if req.user != nil {
		if err := s.authorizeUserLocked(ctx, opType, req); err != nil {
			return anonymous, err
		}
	}
	return req, nil
}

// authorizeUserLocked mirrors matter.js DoorLockServer.ts:1082-1119
// (#authorizeUser).
func (s *DoorLockServer) authorizeUserLocked(ctx context.Context, opType lockdef.LockOperationTypeEnum, req requester) error {
	user := req.user
	expired := s.hasExpired(user)
	status := lockdef.UserStatusEnum(user.UserStatus)
	if expired && status != lockdef.UserStatusOccupiedDisabled {
		s.armExpiryTimer(ctx, user.UserIndex, *user.ExpiringUserExpiresAt)
	}
	if status == lockdef.UserStatusOccupiedDisabled || expired {
		s.emitLockOperationErrorLocked(ctx, opType, lockdef.OperationErrorDisabledUserDenied, req)
		return spec.Errorf(contract.StatusFailure, "lock: user %d is disabled", user.UserIndex)
	}
	userType := lockdef.UserTypeEnum(user.UserType)
	if !IsAccessGranted(userType, user.UserIndex, s.data.WeekDaySchedules, s.data.YearDaySchedules, LocalInstantOf(s.clock.Now().In(s.loc))) {
		s.emitLockOperationErrorLocked(ctx, opType, lockdef.OperationErrorRestricted, req)
		return spec.Errorf(contract.StatusFailure, "lock: access denied by schedule")
	}
	if userType == lockdef.UserTypeExpiringUser && !s.Serves(lockdef.AttrExpiringUserTimeout) {
		s.emitLockOperationErrorLocked(ctx, opType, lockdef.OperationErrorRestricted, req)
		return spec.Errorf(contract.StatusFailure, "lock: an ExpiringUser, but no ExpiringUserTimeout is served")
	}
	if userType == lockdef.UserTypeNonAccessUser {
		s.emitLockOperationLocked(ctx, lockdef.LockOperationTypeNonAccessUserEvent, req)
		return spec.Errorf(contract.StatusFailure, "lock: a NonAccessUser cannot operate the lock")
	}
	return nil
}

// completeOperationLocked mirrors matter.js DoorLockServer.ts:1121-1143
// (#completeOperation).
func (s *DoorLockServer) completeOperationLocked(ctx context.Context, opType lockdef.LockOperationTypeEnum, req requester) {
	if req.credentials != nil {
		s.attempts.right()
	}
	user := req.user
	if user != nil && lockdef.UserTypeEnum(user.UserType) == lockdef.UserTypeForcedUser {
		s.emitLockOperationLocked(ctx, lockdef.LockOperationTypeForcedUserEvent, req)
		s.queue = append(s.queue, queuedEvent{lockdef.EventDoorLockAlarm, lockdef.DoorLockAlarmEvent{AlarmCode: lockdef.AlarmCodeForcedUser}})
	} else {
		s.emitLockOperationLocked(ctx, opType, req)
	}
	if user == nil {
		return
	}
	if req.spentBy(opType) { // disabled before the lock moved ([DoorLockServer.spendUser])
		s.queueUserModifiedLocked(user.UserIndex)
	}
	s.armExpiringUserOnFirstUseLocked(ctx, *user)
}

// identifyPinLocked mirrors matter.js DoorLockServer.ts:1145-1167
// (#identifyPin): the first PIN credential whose data matches; one no
// user holds is a wrong code (§ 5.2.4.1, as in CHIP), and so is one whose
// user the lock has no index for ([DoorLockServer.beyondCapacity]).
func (s *DoorLockServer) identifyPinLocked(pinCode []byte) (requester, bool) {
	for _, c := range s.data.Credentials {
		if lockdef.CredentialTypeEnum(c.Type) != lockdef.CredentialTypePin || !s.matches(c, pinCode) {
			continue
		}
		owner, ok := s.findUserIndexForCredential(c.Type, c.Index)
		if !ok {
			return anonymous, false
		}
		user := s.findUser(owner)
		if user == nil || s.beyondCapacity(owner) {
			return anonymous, false
		}
		u := cloneUser(*user)
		return requester{user: &u, credentials: []lockdef.CredentialStruct{{CredentialType: lockdef.CredentialTypePin, CredentialIndex: c.Index}}}, true
	}
	return anonymous, false
}

// refuseWrongCodeLocked answers FAILURE and queues LockOperationError
// InvalidCredential, and DoorLockAlarm at WrongCodeEntryLimit, where the
// count starts anew and the lockout runs for UserCodeTemporaryDisableTime. It
// counts only with both attributes served. Mirrors matter.js
// DoorLockServer.ts:1175-1190 (#refuseWrongCode).
func (s *DoorLockServer) refuseWrongCodeLocked(ctx context.Context, opType lockdef.LockOperationTypeEnum, message string) error {
	limit, okLimit := s.uint8Attr(lockdef.AttrWrongCodeEntryLimit)
	disable, okDisable := s.uint8Attr(lockdef.AttrUserCodeTemporaryDisableTime)
	if okLimit && okDisable {
		if s.attempts.wrong(int(limit), time.Duration(disable)*time.Second) {
			s.queue = append(s.queue, queuedEvent{lockdef.EventDoorLockAlarm, lockdef.DoorLockAlarmEvent{AlarmCode: lockdef.AlarmCodeWrongCodeEntryLimit}})
		}
	}
	s.emitLockOperationErrorLocked(ctx, opType, lockdef.OperationErrorInvalidCredential, anonymous)
	return spec.Errorf(contract.StatusFailure, "lock: %s", message)
}

// isLockedOutLocked mirrors matter.js DoorLockServer.ts:1192-1195:
// the lockout is measured on the monotonic clock (there Time.nowUs), so a
// step of the wall clock neither ends nor extends it.
func (s *DoorLockServer) isLockedOutLocked() bool { return s.attempts.lockedOut() }

// operatingMode returns OperatingMode.
func (s *DoorLockServer) operatingMode() lockdef.OperatingModeEnum {
	v, _ := s.uint8Attr(lockdef.AttrOperatingMode)
	return lockdef.OperatingModeEnum(v)
}

// requirePin returns RequirePINforRemoteOperation.
func (s *DoorLockServer) requirePin() bool {
	v, ok := s.Value(lockdef.AttrRequirePinForRemoteOperation)
	b, _ := v.(bool)
	return ok && b
}

// uint8Attr returns a served uint8 attribute.
func (s *DoorLockServer) uint8Attr(attrID datatype.AttributeID) (uint8, bool) {
	v, ok := s.Value(attrID)
	if !ok {
		return 0, false
	}
	n, ok := v.(uint8)
	return n, ok
}

// uint16Attr returns a served uint16 attribute.
func (s *DoorLockServer) uint16Attr(attrID datatype.AttributeID) (uint16, bool) {
	v, ok := s.Value(attrID)
	if !ok {
		return 0, false
	}
	n, ok := v.(uint16)
	return n, ok
}

// modeSupported reports whether SupportedOperatingModes supports mode: a
// set bit marks it as not supported (§ 5.2.9.25). Mirrors matter.js
// DoorLockServer.ts:1605-1608 at 2fc8945be (isOperatingModeSupported).
func modeSupported(supported lockdef.OperatingModesBitmap, mode lockdef.OperatingModeEnum) bool {
	if mode > lockdef.OperatingModePassage {
		return false
	}
	return supported&(1<<mode) == 0
}

func unsupportedOperatingMode(mode lockdef.OperatingModeEnum) string {
	return fmt.Sprintf("SupportedOperatingModes has the bit of OperatingMode %d set, which means unsupported", mode)
}

// hardwareFailureReason is the reason the error event reports for a
// failed hardware operation: the [LockOperationFailedError]'s, Unspecified
// for any other error. Mirrors matter.js DoorLockServer.ts:1610-1629.
func hardwareFailureReason(err error) lockdef.OperationErrorEnum {
	var failed *LockOperationFailedError
	if errors.As(err, &failed) {
		return failed.Reason
	}
	return lockdef.OperationErrorUnspecified
}

// ── Event emission ──────────────────────────────────────────────────────

// emitLockOperationLocked mirrors matter.js DoorLockServer.ts:1289-1301
// (#emitLockOperation): source Remote, the requester's user and
// credentials, FabricIndex and SourceNode from the session.
func (s *DoorLockServer) emitLockOperationLocked(ctx context.Context, opType lockdef.LockOperationTypeEnum, req requester) {
	fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
	nodeID := contract.SubjectOf(ctx).NodeID
	s.queue = append(s.queue, queuedEvent{
		lockdef.EventLockOperation,
		s.lockOperationPayload(opType, lockdef.OperationSourceRemote, req.userIndex(), fabricIndex, &nodeID, req.credentials, true),
	})
}

// lockOperationPayload is the LockOperation payload: Credentials
// only for a server with USR.
func (s *DoorLockServer) lockOperationPayload(opType lockdef.LockOperationTypeEnum, source lockdef.OperationSourceEnum,
	userIndex *uint16, fabricIndex datatype.FabricIndex, sourceNode *datatype.NodeID, credentials []lockdef.CredentialStruct, remote bool,
) lockdef.LockOperationEvent {
	var fabric *datatype.FabricIndex
	if remote && fabricIndex != 0 {
		fabric = &fabricIndex
	}
	var node *datatype.NodeID
	if remote && sourceNode != nil && *sourceNode != 0 {
		node = sourceNode
	}
	event := lockdef.LockOperationEvent{
		LockOperationType: opType, OperationSource: source,
		UserIndex: nullable(userIndex), FabricIndex: nullable(fabric), SourceNode: nullable(node),
	}
	if s.usr {
		event.Credentials = credentialsField(credentials)
	}
	return event
}

// emitLockOperationErrorLocked mirrors matter.js DoorLockServer.ts:1303-1320
// (#emitLockOperationError).
func (s *DoorLockServer) emitLockOperationErrorLocked(ctx context.Context, opType lockdef.LockOperationTypeEnum, operationError lockdef.OperationErrorEnum, req requester) {
	ev := lockdef.LockOperationErrorEvent{
		LockOperationType: opType,
		OperationSource:   lockdef.OperationSourceRemote,
		OperationError:    operationError,
		UserIndex:         nullable(req.userIndex()),
		FabricIndex:       spec.NullOf[datatype.FabricIndex](),
		SourceNode:        spec.NullOf[datatype.NodeID](),
	}
	if fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric(); fabricIndex != 0 {
		ev.FabricIndex = spec.ValueOf(fabricIndex)
	}
	if nodeID := contract.SubjectOf(ctx).NodeID; nodeID != 0 {
		ev.SourceNode = spec.ValueOf(nodeID)
	}
	if s.usr {
		ev.Credentials = credentialsField(req.credentials)
	}
	s.queue = append(s.queue, queuedEvent{lockdef.EventLockOperationError, ev})
}

// emitLockUserChangeLocked mirrors matter.js DoorLockServer.ts:1322-1341
// (#emitLockUserChange).
func (s *DoorLockServer) emitLockUserChangeLocked(ctx context.Context, dataType lockdef.LockDataTypeEnum, op lockdef.DataOperationTypeEnum, userIndex, dataIndex *uint16) {
	fabricIndex, _ := contract.SubjectOf(ctx).AccessingFabric()
	ev := lockdef.LockUserChangeEvent{
		LockDataType:      dataType,
		DataOperationType: op,
		OperationSource:   lockdef.OperationSourceRemote,
		UserIndex:         nullable(userIndex),
		FabricIndex:       spec.ValueOf(fabricIndex),
		SourceNode:        spec.NullOf[datatype.NodeID](),
		DataIndex:         nullable(dataIndex),
	}
	if nodeID := contract.SubjectOf(ctx).NodeID; nodeID != 0 {
		ev.SourceNode = spec.ValueOf(nodeID)
	}
	s.queue = append(s.queue, queuedEvent{lockdef.EventLockUserChange, ev})
}

// takeQueueLocked hands over the queued events.
func (s *DoorLockServer) takeQueueLocked() []queuedEvent {
	q := s.queue
	s.queue = nil
	return q
}

// emit sends events in order to the bridge, with mu released, under ctx.
func (s *DoorLockServer) emit(ctx context.Context, events []queuedEvent) {
	if len(events) == 0 {
		return
	}
	for _, e := range events {
		_ = s.EmitEvent(ctx, e.id, e.payload) // an event outside the selection's EventList is dropped
	}
}

// commit runs fn under mu as one transaction: the records it changed are
// saved, and when saving fails — or fn does — they are what they were
// before, as a matter.js transaction rolls back; the events fn queued
// leave either way, as matter.js's event observers have already run. The
// caller holds op.
//
// What a store that failed or panicked holds nobody knows: it may have taken the
// records first. So the restored ones are to be saved too, and the next commit that
// saves brings the store back to them. Until then a restart may find what the command
// was refused, a credential say: the store is the host's, and nothing else of the
// server tells it that the answer was FAILURE.
//
// Records an earlier [DoorLockServer.commitMoved] could not save are
// pending: they are not fn's, so neither fn's refusal nor a failed save
// drops them. commit saves them with its own changes, or alone when fn
// refused or changed nothing; a save that fails leaves them pending for
// the next transaction.
func (s *DoorLockServer) commit(ctx context.Context, fn func() error) error {
	s.mu.Lock()
	pending := s.dirty
	s.dirty = false
	before := cloneAuth(s.data)
	err := observe.Caught(fn)
	own := s.dirty
	s.dirty = false
	if err != nil && own || observe.Panicked(err) {
		s.data = before
		own = false
	}
	save := own || pending
	snapshot := s.data
	if save {
		snapshot = cloneAuth(s.data)
	}
	events := s.takeQueueLocked()
	s.mu.Unlock()
	if save && s.auth != nil {
		if perr := s.save(ctx, snapshot); perr != nil {
			s.mu.Lock()
			if own {
				s.data = before
			}
			s.dirty = true
			s.mu.Unlock()
			s.emit(ctx, events)
			if !own {
				// Only the pending records were not saved: fn's outcome
				// stands, as commitMoved's does.
				s.logNotSaved(ctx, perr)
				return err
			}
			return spec.Errorf(contract.StatusFailure, "lock: save records: %w", perr)
		}
		s.mu.Lock()
		s.stored = true
		s.mu.Unlock()
	}
	s.emit(ctx, events)
	return err
}

// save hands the records to the AuthStore. A panic of it is an error, after which the
// caller takes its change back, or keeps it to be saved; what the server was called for
// raises it once it is over ([observe.Raise]).
func (s *DoorLockServer) save(ctx context.Context, records store.DoorLockAuth) error {
	return observe.Caught(func() error { return s.auth.SaveDoorLockAuth(ctx, s.recordsKey, records) })
}

// logger is the server's logger: Config.Logger, the process default when
// nil.
func (s *DoorLockServer) logger() *slog.Logger {
	if s.log != nil {
		return s.log
	}
	return slog.Default()
}

// logNotSaved logs err, for which the records stay to be saved. A panic has its stack
// logged here: the command's outcome stands, so it goes no further.
func (s *DoorLockServer) logNotSaved(ctx context.Context, err error) {
	s.logger().WarnContext(ctx, "matter.doorlock.records_not_saved", slog.String("reason", err.Error()))
	observe.LogPanic(s.logger(), "matter.doorlock.panic", "save", err)
}

// commitMoved runs fn under mu after the hardware moved and saves the
// records it changed, with those an earlier commit could not save. A failed
// save keeps them — the physical outcome stands — and dirty, so the next
// commit saves them. It answers [errRecordsNotSaved] when fn changed records,
// and is logged alone when only the earlier ones were to be saved. The
// events fn queued leave either way. The caller holds op.
func (s *DoorLockServer) commitMoved(ctx context.Context, fn func()) error {
	s.mu.Lock()
	pending := s.dirty
	s.dirty = false
	// fn arms timers on the host's clock. What it changed before a panic stands, as the
	// hardware moved.
	ferr := observe.Caught(func() error { fn(); return nil })
	own := s.dirty
	dirty := own || pending
	s.dirty = false
	var snapshot store.DoorLockAuth
	if dirty {
		snapshot = cloneAuth(s.data)
	}
	events := s.takeQueueLocked()
	s.mu.Unlock()
	var err error
	if dirty && s.auth != nil {
		if perr := s.save(ctx, snapshot); perr != nil {
			if own {
				s.logger().WarnContext(ctx, "matter.doorlock.records_not_saved", slog.String("reason", perr.Error()))
				err = spec.Errorf(contract.StatusFailure, "%w: %w", errRecordsNotSaved, perr)
			} else {
				s.logNotSaved(ctx, perr)
			}
			// The records stay dirty, so the next commit saves them: a
			// restart before it would bring back what the store refused.
			s.mu.Lock()
			s.dirty = true
			s.mu.Unlock()
		} else {
			s.mu.Lock()
			s.stored = true
			s.mu.Unlock()
		}
	}
	s.emit(ctx, events)
	if ferr != nil {
		return spec.Errorf(contract.StatusFailure, "%w: %w", errNotCompleted, errors.Join(ferr, err))
	}
	return err
}

// nullable turns a pointer into a TLV nullable.
func nullable[T any](p *T) spec.Nullable[T] {
	if p == nil {
		return spec.NullOf[T]()
	}
	return spec.ValueOf(*p)
}

// nullableEnum is the stored form of a nullable enum attribute.
func nullableEnum[T ~uint8](p *T) any {
	if p == nil {
		return nil
	}
	return uint8(*p)
}

// credentialsField is the Credentials field of a USR event: the list, or
// null for none.
func credentialsField(c []lockdef.CredentialStruct) *spec.Nullable[[]lockdef.CredentialStruct] {
	if c == nil {
		return nullCredentials()
	}
	v := spec.ValueOf(c)
	return &v
}

func nullCredentials() *spec.Nullable[[]lockdef.CredentialStruct] {
	v := spec.NullOf[[]lockdef.CredentialStruct]()
	return &v
}

// OnMatterValueChanged implements [contract.ChangeNotifier] over the
// StateSource's: cb runs on each change the host reports there — the
// bridge hears a pull server's change through it. A StateSource that
// notifies nothing never calls cb. cb gets the context the StateSource
// notifies under.
func (s *DoorLockServer) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	n, ok := s.src.(contract.ChangeNotifier)
	if !ok || n == nil {
		return func() {}
	}
	return n.OnMatterValueChanged(func(ctx context.Context) {
		if cb != nil {
			cb(ctx)
		}
	})
}

// The host methods the typed server's Host returns.
var _ lockdef.Host = (*DoorLockServer)(nil)
