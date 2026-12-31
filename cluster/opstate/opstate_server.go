// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Package opstate contains the Matter OperationalState cluster server
// (0x0060) and its derivations RvcOperationalState (0x0061) and
// OvenCavityOperationalState (0x0048): the state machine of a laundry
// washer, laundry dryer, dishwasher or microwave oven, of a robotic vacuum
// cleaner, and of an oven's heating cabinet.
//
// One [Server] serves all three. [NewOperationalState] builds OperationalState,
// [NewRvcOperationalState] RvcOperationalState, [NewOvenCavityOperationalState]
// OvenCavityOperationalState. The RVC derivation only widens the state and
// error enums, swaps Start / Stop for GoHome and tightens which state
// Pause and Resume accept — exactly the parts matter.js's
// OperationalStateUtils parameterises (assertPause / assertRvcPause,
// assertResume / assertRvcResume, assertRvcGoHome). The oven derivation
// disallows Pause and Resume ("X") and adds one reactor of its own:
// matter.js's OvenCavityOperationalStateServer
// (packages/node/src/behaviors/oven-cavity-operational-state/
// OvenCavityOperationalStateServer.ts) is OperationalStateServer plus
// #assertPhaseList (:35-46) — at initialization (:24) every PhaseList
// entry must be "pre-heating", "pre-heated" or "cooling down".
//
// The server holds the cluster's state, as matter.js's
// OperationalStateServer does (packages/node/src/behaviors/
// operational-state/OperationalStateServer.ts); the host moves it through
// the setters, which enforce what that server's reactors enforce:
//
//   - OperationalStateList must contain Error (#assertOperationalStateList);
//   - OperationalState must be a listed state (#assertOperationalState);
//     leaving Error clears OperationalError to NoError;
//   - an OperationalError other than NoError moves OperationalState to
//     Error and is announced by the OperationalError event (#handleOperationalError);
//   - CurrentPhase is null exactly when PhaseList is null or empty, and
//     otherwise an index into it (#syncCurrentPhaseWithPhaseList,
//     #assertCurrentPhase).
//
// A setter that breaks one of these returns an error and changes nothing,
// where matter.js throws an ImplementationError.
//
// Commands reach the host through [CommandHandler] after the server has
// applied matter.js's state checks (OperationalStateUtils) and the
// specification's "already in that state" rule; the host performs the
// command on the device, moves OperationalState itself through
// [Server.SetOperationalState], and answers with the ErrorState the
// response carries. matter.js leaves the commands to the device the same
// way: OperationalStateServer implements none of them.
//
// CountdownTime has quality Q. Its changes are reported as matter.js
// reports a quieter attribute (see [cluster.Quieter]); every other
// attribute change is reported at once, through
// [contract.AttributeChangeNotifier].
//
// The clusters' identity is their generated definitions
// (cluster/spec/operationalstate, cluster/spec/rvcoperationalstate, ADR
// 0013): ids, revisions, the state and error enums each derivation
// defines, the attribute, command and event lists, the event priorities
// and the write statuses. The reactors, the command checks and the
// cluster/wire payloads the bridge encodes stay here.
package opstate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"unicode/utf8"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	rvcdef "thingfabric.dev/go-fabric/cluster/spec/rvcoperationalstate"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Device types built on these clusters (laundry-washer.element.ts,
// robotic-vacuum-cleaner.element.ts, dishwasher.element.ts,
// laundry-dryer.element.ts, microwave-oven.element.ts,
// temperature-controlled-cabinet.element.ts). Each mandates its
// OperationalState cluster with the OperationCompletion event; the
// MicrowaveOven also mandates CountdownTime, and the
// TemperatureControlledCabinet's OvenCavityOperationalState is "[Heater]"
// (parity/schema.json, the device types' effective requirements).
const (
	DeviceTypeLaundryWasher                datatype.DeviceTypeID = 0x0073
	DeviceTypeRoboticVacuumCleaner         datatype.DeviceTypeID = 0x0074
	DeviceTypeDishwasher                   datatype.DeviceTypeID = 0x0075
	DeviceTypeLaundryDryer                 datatype.DeviceTypeID = 0x007C
	DeviceTypeMicrowaveOven                datatype.DeviceTypeID = 0x0079
	DeviceTypeTemperatureControlledCabinet datatype.DeviceTypeID = 0x0071
)

// OvenCavityPhases are the PhaseList entries OvenCavityOperationalState
// allows (OvenCavityOperationalStateServer.ts:36 allowedPhases).
var OvenCavityPhases = []string{"pre-heating", "pre-heated", "cooling down"}

// Limits from the element's constraints. They stay as named constants
// beside the definition: the server checks against them on every set, and
// TestLimitsMatchTheDefinition holds each to the generated constraint.
const (
	// PhaseListMaxEntries / PhaseMaxBytes: PhaseList "max 32[max 64]".
	PhaseListMaxEntries = 32
	PhaseMaxBytes       = 64
	// LabelMaxBytes: OperationalStateLabel, ErrorStateLabel and
	// ErrorStateDetails "max 64".
	LabelMaxBytes = 64
	// CountdownTimeMax: CountdownTime "max 259200".
	CountdownTimeMax uint32 = 259200
)

// State is an OperationalStateEnum value. RvcOperationalState adds the
// 0x40 range; 0x80-0xBF are manufacturer-specific states, which carry a
// label.
type State uint8

// OperationalStateEnum (operational-state.element.ts:82-88,
// rvc-operational-state.element.ts:31-44).
const (
	StateStopped          = State(opdef.OperationalStateStopped)
	StateRunning          = State(opdef.OperationalStateRunning)
	StatePaused           = State(opdef.OperationalStatePaused)
	StateError            = State(opdef.OperationalStateError)
	StateSeekingCharger   = State(rvcdef.OperationalStateSeekingCharger)   // RVC
	StateCharging         = State(rvcdef.OperationalStateCharging)         // RVC
	StateDocked           = State(rvcdef.OperationalStateDocked)           // RVC
	StateEmptyingDustBin  = State(rvcdef.OperationalStateEmptyingDustBin)  // RVC, O
	StateCleaningMop      = State(rvcdef.OperationalStateCleaningMop)      // RVC, O
	StateFillingWaterTank = State(rvcdef.OperationalStateFillingWaterTank) // RVC, O
	StateUpdatingMaps     = State(rvcdef.OperationalStateUpdatingMaps)     // RVC, O
)

// ErrorID is an ErrorStateEnum value. RvcOperationalState adds the 0x40
// range; 0x80-0xBF are manufacturer-specific errors, which carry a label.
type ErrorID uint8

// ErrorStateEnum (operational-state.element.ts:100-107,
// rvc-operational-state.element.ts:46-66).
const (
	ErrorNoError                   = ErrorID(opdef.ErrorStateNoError)
	ErrorUnableToStartOrResume     = ErrorID(opdef.ErrorStateUnableToStartOrResume)
	ErrorUnableToCompleteOperation = ErrorID(opdef.ErrorStateUnableToCompleteOperation)
	ErrorCommandInvalidInState     = ErrorID(opdef.ErrorStateCommandInvalidInState)
	ErrorFailedToFindChargingDock  = ErrorID(rvcdef.ErrorStateFailedToFindChargingDock) // RVC
	ErrorStuck                     = ErrorID(rvcdef.ErrorStateStuck)                    // RVC
	ErrorDustBinMissing            = ErrorID(rvcdef.ErrorStateDustBinMissing)           // RVC
	ErrorDustBinFull               = ErrorID(rvcdef.ErrorStateDustBinFull)              // RVC
	ErrorWaterTankEmpty            = ErrorID(rvcdef.ErrorStateWaterTankEmpty)           // RVC
	ErrorWaterTankMissing          = ErrorID(rvcdef.ErrorStateWaterTankMissing)         // RVC
	ErrorWaterTankLidOpen          = ErrorID(rvcdef.ErrorStateWaterTankLidOpen)         // RVC
	ErrorMopCleaningPadMissing     = ErrorID(rvcdef.ErrorStateMopCleaningPadMissing)    // RVC
	ErrorLowBattery                = ErrorID(rvcdef.ErrorStateLowBattery)               // RVC
	ErrorCannotReachTargetArea     = ErrorID(rvcdef.ErrorStateCannotReachTargetArea)    // RVC
	ErrorDirtyWaterTankFull        = ErrorID(rvcdef.ErrorStateDirtyWaterTankFull)       // RVC
	ErrorDirtyWaterTankMissing     = ErrorID(rvcdef.ErrorStateDirtyWaterTankMissing)    // RVC
	ErrorWheelsJammed              = ErrorID(rvcdef.ErrorStateWheelsJammed)             // RVC
	ErrorBrushJammed               = ErrorID(rvcdef.ErrorStateBrushJammed)              // RVC
	ErrorNavigationSensorObscured  = ErrorID(rvcdef.ErrorStateNavigationSensorObscured) // RVC
)

// StateEntry is one OperationalStateList entry. Label belongs to a
// manufacturer-specific id (0x80-0xBF): it is sent for one, an empty one
// as an empty string, and refused for any other id at construction with
// [specserver.ErrInvalidValue] — the OperationalStateLabel conformance
// "OperationalStateID >= 128 & OperationalStateID <= 191" (matter.js
// operational-state.element.ts:94-97 at 2fc8945be), where it was dropped
// silently.
type StateEntry struct {
	ID    State
	Label string
}

// ErrorState is the ErrorStateStruct: the OperationalError attribute and
// the state a command response reports. Label is sent for a
// manufacturer-specific id only; Details is optional and sent when set.
type ErrorState struct {
	ID      ErrorID
	Label   string
	Details string
}

// OperationCompletion is the OperationCompletion event the host raises
// when an operation ends: Code is the ErrorStateEnum result (NoError for
// success); the two times are optional, nil leaves them out.
type OperationCompletion struct {
	Code                 ErrorID
	TotalOperationalTime *spec.Nullable[uint32]
	PausedTime           *spec.Nullable[uint32]
}

// Command names the cluster's request commands, as a set.
type Command uint8

// Commands. GoHome exists on RvcOperationalState only; Start and Stop on
// OperationalState only (conformance "X" in the derivation).
const (
	CommandPause Command = 1 << iota
	CommandStop
	CommandStart
	CommandResume
	CommandGoHome
)

// CommandHandler is the host port: it performs an accepted command on the
// device. The server has already refused what matter.js refuses
// (CommandInvalidInState) and answered a command that finds the device
// in its target state already; what reaches the handler is a command the
// device has to act on. On success the handler moves OperationalState
// through [Server.SetOperationalState] — Paused, Stopped, Running, the
// state before the pause, or SeekingCharger — and returns NoError; a
// device that cannot comply returns the ErrorState the response reports
// (CommandInvalidInState, UnableToStartOrResume, …). A Go error answers
// the invoke with FAILURE.
type CommandHandler interface {
	HandleOperationalCommand(ctx context.Context, cmd Command) (ErrorState, error)
}

// Config carries the construction parameters for [NewOperationalState],
// [NewRvcOperationalState] and [NewOvenCavityOperationalState].
type Config struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Handler takes the commands in Commands; required when Commands is
	// not empty.
	Handler CommandHandler
	// Commands are the optional commands the device accepts: Pause,
	// Stop, Start, Resume and, on RvcOperationalState, GoHome. Pause and
	// Resume come together ("Resume, O" / "Pause, O"), Start needs Stop
	// ("Start, O"); a command the cluster does not define is refused
	// ([ErrCommandNotAllowed]).
	Commands []datatype.CommandID
	// States is OperationalStateList. It must contain Error, and the
	// states the commands lead to: Paused for Pause, Running for Resume
	// and Start, Stopped for Stop, SeekingCharger for GoHome.
	States []StateEntry
	// State is the initial OperationalState, a listed state.
	State State
	// Phases is the initial PhaseList; nil is null. CurrentPhase is the
	// initial index into it, nil (null) when Phases is null or empty.
	Phases       []string
	CurrentPhase *uint8
	// Attributes lists the optional attributes the server serves:
	// CountdownTime, null until [Server.SetCountdownTime]. The
	// MicrowaveOven device type mandates it, and a server built with it
	// as DeviceType serves it anyway. Every other id is ignored.
	Attributes []datatype.AttributeID
	// Events lists the optional events the server declares:
	// OperationCompletion. The four appliance device types make it
	// mandatory, and a server built with one of them as DeviceType
	// declares it anyway. Every other id is ignored.
	Events []datatype.EventID
	// DeviceType is the endpoint's device type, when the host wants it
	// checked against the cluster; zero skips the check.
	DeviceType datatype.DeviceTypeID
	// Clock paces the CountdownTime quieter; nil is [clock.System].
	Clock clock.Clock
}

// Configuration and setter errors. A setter error leaves the state as it
// was, as a matter.js ImplementationError rolls the transaction back.
var (
	ErrNoHandler           = errors.New("opstate: commands need a CommandHandler")
	ErrCommandNotAllowed   = errors.New("opstate: command not defined for this cluster")
	ErrPauseResume         = errors.New("opstate: Pause and Resume are supported together")
	ErrStartNeedsStop      = errors.New("opstate: Start needs Stop")
	ErrNoErrorState        = errors.New("opstate: OperationalStateList has no Error entry")
	ErrStateMissing        = errors.New("opstate: OperationalStateList lacks the target state of a supported command")
	ErrDuplicateState      = errors.New("opstate: operational state listed twice")
	ErrUnknownState        = errors.New("opstate: not an operational state of this cluster")
	ErrStateNotListed      = errors.New("opstate: an operational state OperationalStateList lacks")
	ErrUnknownError        = errors.New("opstate: not an error state of this cluster")
	ErrTooLong             = errors.New("opstate: string exceeds 64 bytes")
	ErrPhaseList           = errors.New("opstate: phase list exceeds 32 entries")
	ErrCurrentPhase        = errors.New("opstate: current phase does not fit the phase list")
	ErrCountdownTime       = errors.New("opstate: countdown time is not served or exceeds 259200")
	ErrDeviceType          = errors.New("opstate: device type does not use this cluster")
	ErrEventNotDeclared    = errors.New("opstate: OperationCompletion is not declared")
	ErrInvalidHandlerReply = errors.New("opstate: the command handler answered an undefined error state")
	ErrPhaseNotAllowed     = errors.New("opstate: phase is not allowed by this cluster")
)

// variant is what distinguishes OperationalState from its RVC derivation.
type variant struct {
	define   func(*schema.VersionProfile) *spec.Cluster
	commands Command
	// defineStates and defineErrors are the derivation's
	// OperationalStateEnum and ErrorStateEnum.
	defineStates, defineErrors func(*schema.VersionProfile) *spec.Enum
	deviceTypes                []datatype.DeviceTypeID
	// phases, when set, are the only PhaseList entries the derivation
	// allows at construction.
	phases []string
	// pause / resume / goHome return CommandInvalidInState for a state
	// the command is not valid in, NoError otherwise — matter.js
	// OperationalStateUtils.
	pause, resume, goHome func(State) ErrorID
	gen                   generated
	// def, states and errors are the three at the server's version ([variant.at]).
	def            *spec.Cluster
	states, errors *spec.Enum
}

// at is v with its definitions in p's version.
func (v variant) at(p *schema.VersionProfile) (variant, error) {
	if v.def = v.define(p); v.def == nil {
		return v, specserver.ErrNoDefinition
	}
	v.states, v.errors = v.defineStates(p), v.defineErrors(p)
	return v, nil
}

var (
	baseVariant = variant{
		define:       opdef.Definition,
		commands:     CommandPause | CommandStop | CommandStart | CommandResume,
		defineStates: opdef.OperationalStateEnumDef,
		defineErrors: opdef.ErrorStateEnumDef,
		deviceTypes:  []datatype.DeviceTypeID{DeviceTypeLaundryWasher, DeviceTypeDishwasher, DeviceTypeLaundryDryer, DeviceTypeMicrowaveOven},
		pause:        assertPause,
		resume:       assertResume,
		gen:          opGenerated,
	}
	rvcVariant = variant{
		define:       rvcdef.Definition,
		commands:     CommandPause | CommandResume | CommandGoHome,
		defineStates: rvcdef.OperationalStateEnumDef,
		defineErrors: rvcdef.ErrorStateEnumDef,
		deviceTypes:  []datatype.DeviceTypeID{DeviceTypeRoboticVacuumCleaner},
		pause:        assertRvcPause,
		resume:       assertRvcResume,
		goHome:       assertRvcGoHome,
		gen:          rvcGenerated,
	}
	// ovenVariant: Pause and Resume are "X"; Start and Stop keep their
	// base conformance (ovencavityoperationalstate.CmdStart "O", CmdStop
	// "Start, O").
	ovenVariant = variant{
		define:       ovendef.Definition,
		commands:     CommandStop | CommandStart,
		defineStates: opdef.OperationalStateEnumDef,
		defineErrors: opdef.ErrorStateEnumDef,
		deviceTypes:  []datatype.DeviceTypeID{DeviceTypeTemperatureControlledCabinet},
		phases:       OvenCavityPhases,
		gen:          ovenGenerated,
	}
)

// generated builds a derivation's values in its own generated types, so a
// value is the definition's and a response names its own cluster's
// response command ([spec.ResponsePayload]).
type generated struct {
	errorState func(ErrorState) any
	stateList  func([]StateEntry) any
	response   func(ErrorState) any
	errorEvent func(ErrorState) any
	completion func(OperationCompletion) any
}

// labelOf is the OperationalStateLabel / ErrorStateLabel of id: sent for
// a manufacturer-specific id (0x80-0xBF), absent for any other — the
// label's conformance, as [StateEntry] states it.
func labelOf(id uint8, label string) *string {
	if id < 0x80 || id > 0xBF {
		return nil
	}
	return &label
}

// detailsOf is the optional ErrorStateDetails: absent when empty.
func detailsOf(details string) *string {
	if details == "" {
		return nil
	}
	return &details
}

// opGenerated builds the OperationalState values from its generated definition
// (cluster/spec/operationalstate).
var opGenerated = generated{
	errorState: func(e ErrorState) any { return opdefErrorState(e) },
	stateList: func(entries []StateEntry) any {
		out := make([]opdef.OperationalStateStruct, len(entries))
		for i, e := range entries {
			out[i] = opdef.OperationalStateStruct{OperationalStateId: opdef.OperationalStateEnum(e.ID), OperationalStateLabel: labelOf(uint8(e.ID), e.Label)}
		}
		return out
	},
	response: func(e ErrorState) any {
		return opdef.OperationalCommandResponse{CommandResponseState: opdefErrorState(e)}
	},
	errorEvent: func(e ErrorState) any { return opdef.OperationalErrorEvent{ErrorState: opdefErrorState(e)} },
	completion: func(ev OperationCompletion) any {
		return opdef.OperationCompletionEvent{
			CompletionErrorCode: uint8(ev.Code), TotalOperationalTime: ev.TotalOperationalTime, PausedTime: ev.PausedTime,
		}
	},
}

// opdefErrorState is e as the OperationalState ErrorStateStruct.
func opdefErrorState(e ErrorState) opdef.ErrorStateStruct {
	return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateEnum(e.ID), ErrorStateLabel: labelOf(uint8(e.ID), e.Label), ErrorStateDetails: detailsOf(e.Details)}
}

// rvcGenerated builds the RvcOperationalState values from its generated definition
// (cluster/spec/rvcoperationalstate).
var rvcGenerated = generated{
	errorState: func(e ErrorState) any { return rvcdefErrorState(e) },
	stateList: func(entries []StateEntry) any {
		out := make([]rvcdef.OperationalStateStruct, len(entries))
		for i, e := range entries {
			out[i] = rvcdef.OperationalStateStruct{OperationalStateId: rvcdef.OperationalStateEnum(e.ID), OperationalStateLabel: labelOf(uint8(e.ID), e.Label)}
		}
		return out
	},
	response: func(e ErrorState) any {
		return rvcdef.OperationalCommandResponse{CommandResponseState: rvcdefErrorState(e)}
	},
	errorEvent: func(e ErrorState) any { return rvcdef.OperationalErrorEvent{ErrorState: rvcdefErrorState(e)} },
	completion: func(ev OperationCompletion) any {
		return rvcdef.OperationCompletionEvent{
			CompletionErrorCode: uint8(ev.Code), TotalOperationalTime: ev.TotalOperationalTime, PausedTime: ev.PausedTime,
		}
	},
}

// rvcdefErrorState is e as the RvcOperationalState ErrorStateStruct.
func rvcdefErrorState(e ErrorState) rvcdef.ErrorStateStruct {
	return rvcdef.ErrorStateStruct{ErrorStateId: rvcdef.ErrorStateEnum(e.ID), ErrorStateLabel: labelOf(uint8(e.ID), e.Label), ErrorStateDetails: detailsOf(e.Details)}
}

// ovenGenerated builds the OvenCavityOperationalState values from its generated definition
// (cluster/spec/ovencavityoperationalstate): the state list and the error
// state are OperationalState's types, which the derivation does not change; the response
// and the events are its own.
var ovenGenerated = generated{
	errorState: opGenerated.errorState,
	stateList:  opGenerated.stateList,
	response: func(e ErrorState) any {
		return ovendef.OperationalCommandResponse{CommandResponseState: opdefErrorState(e)}
	},
	errorEvent: func(e ErrorState) any { return ovendef.OperationalErrorEvent{ErrorState: opdefErrorState(e)} },
	completion: func(ev OperationCompletion) any {
		return ovendef.OperationCompletionEvent{
			CompletionErrorCode: uint8(ev.Code), TotalOperationalTime: ev.TotalOperationalTime, PausedTime: ev.PausedTime,
		}
	},
}

// assertPause mirrors OperationalStateUtils.assertPause: Pause is invalid
// in Stopped and Error.
func assertPause(st State) ErrorID {
	if st == StateStopped || st == StateError {
		return ErrorCommandInvalidInState
	}
	return ErrorNoError
}

// assertRvcPause mirrors OperationalStateUtils.assertRvcPause: also
// invalid in Charging and Docked.
func assertRvcPause(st State) ErrorID {
	if r := assertPause(st); r != ErrorNoError {
		return r
	}
	if st == StateCharging || st == StateDocked {
		return ErrorCommandInvalidInState
	}
	return ErrorNoError
}

// assertResume mirrors OperationalStateUtils.assertResume: Resume is
// invalid in Stopped and Error.
func assertResume(st State) ErrorID {
	if st == StateStopped || st == StateError {
		return ErrorCommandInvalidInState
	}
	return ErrorNoError
}

// assertRvcResume mirrors OperationalStateUtils.assertRvcResume: also
// invalid in SeekingCharger.
func assertRvcResume(st State) ErrorID {
	if r := assertResume(st); r != ErrorNoError {
		return r
	}
	if st == StateSeekingCharger {
		return ErrorCommandInvalidInState
	}
	return ErrorNoError
}

// assertRvcGoHome mirrors OperationalStateUtils.assertRvcGoHome: GoHome is
// invalid in Docked and Charging.
func assertRvcGoHome(st State) ErrorID {
	if st == StateDocked || st == StateCharging {
		return ErrorCommandInvalidInState
	}
	return ErrorNoError
}

// validState reports whether s is a state of the derivation: a value of
// its OperationalStateEnum, or one in the enum's ManufacturerStates range
// (128..191), which the generated definition carries as a range member
// (operational-state.element.ts, matter.js 2fc8945be). No enum value
// carries a feature conformance, so an empty context decides them.
func (v variant) validState(s State) bool {
	return spec.EnumSupported(v.states, uint64(s), spec.Context(v.def, 0))
}

// validError is validState for the ErrorStateEnum and its
// ManufacturerError range.
func (v variant) validError(e ErrorID) bool {
	return spec.EnumSupported(v.errors, uint64(e), spec.Context(v.def, 0))
}

// Server implements [contract.ClusterServer] for OperationalState or
// RvcOperationalState.
type Server struct {
	changes cluster.AttributeChanges

	v        variant
	inst     *specserver.Elements
	embedded contract.DataVersionTracker
	handler  CommandHandler
	commands Command
	states   []StateEntry
	countOn  bool
	quiet    *cluster.Quieter
	hooks    specserver.HostHandlers
	veto     specserver.WriteVeto
	// mu guards countOrigin, emitter, endpoint, mounted and st.
	mu sync.Mutex
	st opState
	// countOrigin is the origin of the last CountdownTime.
	countOrigin contract.Origin
	emitter     contract.EventEmitter
	endpoint    datatype.EndpointNumber
	mounted     bool // the endpoint is known ([Server.SetEndpoint])
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// (cluster.AttributeChanges.OnAttributeChange).
func (s *Server) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeChange(cb)
}

// OnAttributeReport implements [contract.AttributeReportNotifier].
func (s *Server) OnAttributeReport(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.changes.OnAttributeReport(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *Server) SettleChanges(ctx context.Context) { s.changes.SettleChanges(ctx) }

// opState is the state the host moves (state.go). It is a value: a change
// replaces the slice and the pointers, never what they point to.
type opState struct {
	state        State
	opError      ErrorState
	phases       []string
	currentPhase *uint8
	countdown    *uint32
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Server)(nil)
	_ contract.ClusterDataVersion      = (*Server)(nil)
	_ contract.EventReceiver           = (*Server)(nil)
	_ contract.AttributeChangeNotifier = (*Server)(nil)
	_ contract.Lifecycle               = (*Server)(nil)
)

// MatterClose implements [contract.Lifecycle]: it disarms the
// CountdownTime throttle's deferred report ([cluster.Quieter.Stop]), the
// one timer the server runs, so it does not report after the bridge let
// the server go.
func (s *Server) MatterClose(ctx context.Context) error {
	s.quiet.Stop()
	return nil
}

// MatterStart implements [contract.Lifecycle]: Server arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*Server) MatterStart(context.Context) error { return nil }

// NewOperationalState builds an OperationalState (0x0060) server.
func NewOperationalState(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "opstate.Config"); err != nil {
		return nil, err
	}
	return newServer(baseVariant, cfg)
}

// NewRvcOperationalState builds an RvcOperationalState (0x0061) server.
func NewRvcOperationalState(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "opstate.Config"); err != nil {
		return nil, err
	}
	return newServer(rvcVariant, cfg)
}

// NewOvenCavityOperationalState builds an OvenCavityOperationalState
// (0x0048) server. Its PhaseList may hold only [OvenCavityPhases].
func NewOvenCavityOperationalState(cfg Config) (*Server, error) {
	if err := versiondef.Check(cfg.Version, "opstate.Config"); err != nil {
		return nil, err
	}
	return newServer(ovenVariant, cfg)
}

func newServer(v variant, cfg Config) (*Server, error) {
	v, err := v.at(cfg.Version)
	if err != nil {
		return nil, fmt.Errorf("opstate: %w", err)
	}
	cmds, err := commandSet(cfg.Commands)
	if err != nil {
		return nil, err
	}
	if err := checkCommands(v, cmds, cfg.Handler); err != nil {
		return nil, err
	}
	if err := checkStates(v, cfg, cmds); err != nil {
		return nil, err
	}
	countdown := slices.Contains(cfg.Attributes, opdef.AttrCountdownTime)
	completion := slices.Contains(cfg.Events, opdef.EventOperationCompletion)
	initial := opState{state: cfg.State}
	if err := initial.setPhases(v, cfg.Phases, cfg.CurrentPhase); err != nil {
		return nil, err
	}
	required := false
	if cfg.DeviceType != 0 {
		if !slices.Contains(v.deviceTypes, cfg.DeviceType) {
			return nil, fmt.Errorf("%w: 0x%04X", ErrDeviceType, cfg.DeviceType)
		}
		// <device>.element.ts: Requirement OperationCompletion, "M".
		required = true
		// microwave-oven.element.ts: Requirement CountdownTime, "M".
		if cfg.DeviceType == DeviceTypeMicrowaveOven {
			countdown = true
		}
	}
	opts := specserver.Selection{}
	if completion || required {
		opts.Events = []datatype.EventID{opdef.EventOperationCompletion}
	}
	if countdown {
		opts.Attributes = []datatype.AttributeID{opdef.AttrCountdownTime}
	}
	for _, c := range commandIDs {
		if cmds&c.cmd != 0 {
			opts.Commands = append(opts.Commands, c.id)
		}
	}
	// checkCommands has refused every command the derivation disallows
	// (Start and Stop are "X" on RvcOperationalState, Pause and Resume on
	// OvenCavityOperationalState); nothing else is left to refuse.
	inst, err := specserver.NewElements(v.def, opts)
	if err != nil {
		return nil, fmt.Errorf("opstate: %w", err)
	}
	s := &Server{
		v: v, inst: inst, handler: cfg.Handler, commands: cmds,
		states: slices.Clone(cfg.States), countOn: countdown,
		st: initial,
	}
	s.quiet = &cluster.Quieter{Report: s.reportCountdown, Clock: cfg.Clock}
	return s, nil
}

// commandSet is the [Command] set of ids; an id the cluster family does
// not define is refused with [ErrCommandNotAllowed].
func commandSet(ids []datatype.CommandID) (Command, error) {
	var set Command
	for _, id := range ids {
		cmd, ok := commandFor(id)
		if !ok {
			return 0, fmt.Errorf("%w: command 0x%02X", ErrCommandNotAllowed, id)
		}
		set |= cmd
	}
	return set, nil
}

// checkCommands enforces the command conformance of the element.
func checkCommands(v variant, cmds Command, handler CommandHandler) error {
	if cmds&^v.commands != 0 {
		return fmt.Errorf("%w: 0x%02X", ErrCommandNotAllowed, uint8(cmds&^v.commands))
	}
	if cmds != 0 && handler == nil {
		return ErrNoHandler
	}
	// Pause "Resume, O", Resume "Pause, O"
	// (operational-state.element.ts:57-72).
	if (cmds&CommandPause != 0) != (cmds&CommandResume != 0) {
		return ErrPauseResume
	}
	// Stop "Start, O" (operational-state.element.ts:61-64).
	if cmds&CommandStart != 0 && cmds&CommandStop == 0 {
		return ErrStartNeedsStop
	}
	return nil
}

// checkStates validates OperationalStateList and the initial state.
func checkStates(v variant, cfg Config, cmds Command) error {
	seen := map[State]bool{}
	for _, e := range cfg.States {
		if !v.validState(e.ID) {
			return fmt.Errorf("%w: 0x%02X", ErrUnknownState, uint8(e.ID))
		}
		if seen[e.ID] {
			return fmt.Errorf("%w: 0x%02X", ErrDuplicateState, uint8(e.ID))
		}
		if len(e.Label) > LabelMaxBytes || !utf8.ValidString(e.Label) {
			return fmt.Errorf("%w: label of state 0x%02X", ErrTooLong, uint8(e.ID))
		}
		if e.Label != "" && (e.ID < 0x80 || e.ID > 0xBF) {
			return fmt.Errorf("%w: opstate: a label for the standard state 0x%02X", specserver.ErrInvalidValue, uint8(e.ID))
		}
		seen[e.ID] = true
	}
	// OperationalStateServer #assertOperationalStateList.
	if !seen[StateError] {
		return ErrNoErrorState
	}
	// Beside Error, the list holds the state each supported command leads
	// to (operational-state.resource.ts:98-99).
	for _, need := range []struct {
		cmd Command
		st  State
	}{
		{CommandPause, StatePaused},
		{CommandResume, StateRunning},
		{CommandStart, StateRunning},
		{CommandStop, StateStopped},
		{CommandGoHome, StateSeekingCharger},
	} {
		if cmds&need.cmd != 0 && !seen[need.st] {
			return fmt.Errorf("%w: 0x%02X", ErrStateMissing, uint8(need.st))
		}
	}
	// The current state is one the list names
	// (operational-state.resource.ts:106-107).
	if !seen[cfg.State] {
		return fmt.Errorf("%w: 0x%02X", ErrStateNotListed, uint8(cfg.State))
	}
	return nil
}

// checkPhases validates a PhaseList and a CurrentPhase together: the
// list's constraint "max 32[max 64]", and #assertCurrentPhase — for a
// non-empty list CurrentPhase is an index into it. For a null or empty
// list any CurrentPhase is accepted and becomes null
// (#syncCurrentPhaseWithPhaseList).
func checkPhases(phases []string, current *uint8) error {
	if len(phases) > PhaseListMaxEntries {
		return fmt.Errorf("%w: %d", ErrPhaseList, len(phases))
	}
	for i, p := range phases {
		if len(p) > PhaseMaxBytes || !utf8.ValidString(p) {
			return fmt.Errorf("%w: phase %d", ErrTooLong, i)
		}
	}
	if len(phases) == 0 {
		return nil
	}
	if current == nil || int(*current) >= len(phases) {
		return fmt.Errorf("%w: %v for %d phases", ErrCurrentPhase, current, len(phases))
	}
	return nil
}

// syncedPhase is CurrentPhase after #syncCurrentPhaseWithPhaseList.
func syncedPhase(phases []string, current *uint8) *uint8 {
	if len(phases) == 0 {
		return nil
	}
	return clonePtr(current)
}

func (s *Server) tracker() *contract.DataVersionTracker {
	return &s.embedded
}

// reportCountdown is the wire report of CountdownTime when its throttle
// emits: the report listeners are told, with the origin of the value's last
// change. The DataVersion advanced, and the change listeners were told, when
// the change happened ([Server.SetCountdownTime]): CountdownTime is ordinary
// state in matter.js, whose commit advances the version
// (packages/node/src/behavior/state/managed/Datasource.ts:1672-1673 at
// 2fc8945be), and the quiet emit adds an advance only for a dynamic property
// (packages/node/src/behavior/internal/ServerBehaviorBacking.ts:261-264 calls
// advanceVersionFor, Datasource.ts:845-854), which OperationalStateServer
// declares none of. ctx is the reported change's ([cluster.Quieter.Report]).
func (s *Server) reportCountdown(ctx context.Context) {
	s.mu.Lock()
	origin := s.countOrigin
	s.mu.Unlock()
	s.changes.ReportFrom(ctx, origin, opdef.AttrCountdownTime)
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *Server) MatterDataVersion() datatype.DataVersion { return s.tracker().Current() }

// commandIDs pairs each Command with its id.
var commandIDs = []struct {
	cmd Command
	id  datatype.CommandID
}{{CommandPause, opdef.CmdPause}, {CommandStop, opdef.CmdStop}, {CommandStart, opdef.CmdStart}, {CommandResume, opdef.CmdResume}, {CommandGoHome, rvcdef.CmdGoHome}}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Reportable lists the attributes whose change is reported at once.
// CountdownTime is not among them: its quality is Q, and it is reported
// only when its quiet throttle lets a change through, as matter.js
// ServerBehaviorBacking keeps a quieter attribute out of bulk change
// reporting. OperationalStateList is fixed at construction.
func (s *Server) MatterDescribe() contract.ClusterDescription {
	d := s.inst.MatterDescribe()
	d.Reportable = []datatype.AttributeID{opdef.AttrPhaseList, opdef.AttrCurrentPhase, opdef.AttrOperationalState, opdef.AttrOperationalError}
	return d
}

// MatterRead resolves an attribute.
func (s *Server) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := s.inst.ReadGlobal(attrID); ok {
		return v, true
	}
	if attrID == opdef.AttrOperationalStateList {
		return s.v.gen.stateList(s.states), true
	}
	if attrID == opdef.AttrCountdownTime && !s.countOn {
		return nil, false
	}
	if !slices.Contains(stateAttributes, attrID) {
		return nil, false
	}
	return s.v.value(s.held(), attrID), true
}

// stateAttributes are the attributes of [opState].
var stateAttributes = []datatype.AttributeID{
	opdef.AttrPhaseList, opdef.AttrCurrentPhase, opdef.AttrCountdownTime, opdef.AttrOperationalState, opdef.AttrOperationalError,
}

// value is what a read answers for attrID, one of [stateAttributes], in state st.
func (v variant) value(st opState, attrID datatype.AttributeID) any {
	switch attrID {
	case opdef.AttrPhaseList:
		if st.phases != nil {
			return slices.Clone(st.phases)
		}
	case opdef.AttrCurrentPhase:
		if st.currentPhase != nil {
			return *st.currentPhase
		}
	case opdef.AttrCountdownTime:
		if st.countdown != nil {
			return *st.countdown
		}
	case opdef.AttrOperationalState:
		return uint8(st.state)
	case opdef.AttrOperationalError:
		return v.gen.errorState(st.opError)
	}
	return nil
}

// MatterWrite refuses every write: each attribute is "R V"
// (UNSUPPORTED_WRITE), and one not served is UNSUPPORTED_ATTRIBUTE.
func (s *Server) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := s.inst.ValidateWrite(attrID, value, nil)
	if err != nil {
		return nil, err
	}
	return nil, nil
}

// MatterInvoke answers Pause, Stop, Start, Resume and GoHome with an
// OperationalCommandResponse. Each command is first checked against the
// current state as matter.js OperationalStateUtils checks it; a command
// that finds the device in its target state already answers NoError and
// does nothing (operational-state.resource.ts: Pause :176,
// Stop :213, Start :241, Resume :266; rvc-operational-state.resource.ts
// GoHome); every other one is the handler's. A host handler registered
// with [Server.Handle] takes the command instead.
func (s *Server) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	cmd, ok := commandFor(cmdID)
	if !ok || s.commands&cmd == 0 {
		return nil, im.UnsupportedCommandf("opstate: command 0x%02X is not supported", cmdID)
	}
	ctx, end := hostcall.ForCommand(ctx, s)
	defer end()
	if resp, handled, err := s.hooks.Invoke(ctx, cmdID, fields); handled {
		return resp, err
	}
	st := s.held().state
	var verdict ErrorID
	target := st
	switch cmd {
	case CommandPause:
		verdict, target = s.v.pause(st), StatePaused
	case CommandResume:
		verdict, target = s.v.resume(st), StateRunning
	case CommandStop:
		target = StateStopped
	case CommandStart:
		target = StateRunning
	case CommandGoHome:
		verdict, target = s.v.goHome(st), StateSeekingCharger
	}
	if verdict != ErrorNoError || st == target {
		return s.v.gen.response(ErrorState{ID: verdict}), nil
	}
	reply, err := s.handler.HandleOperationalCommand(ctx, cmd)
	if err != nil {
		return nil, fmt.Errorf("opstate: command 0x%02X: %w", cmdID, err)
	}
	if err := s.v.checkErrorState(reply); err != nil {
		return nil, spec.Errorf(contract.StatusFailure, "%w: %w", ErrInvalidHandlerReply, err)
	}
	return s.v.gen.response(reply), nil
}

// commandFor is the [Command] of a command id of the cluster family.
func commandFor(id datatype.CommandID) (Command, bool) {
	for _, c := range commandIDs {
		if c.id == id {
			return c.cmd, true
		}
	}
	return 0, false
}

// checkErrorState validates an ErrorStateStruct against the cluster's
// enum and the "max 64" string constraints.
func (v variant) checkErrorState(e ErrorState) error {
	if !v.validError(e.ID) {
		return fmt.Errorf("%w: 0x%02X", ErrUnknownError, uint8(e.ID))
	}
	if len(e.Label) > LabelMaxBytes || len(e.Details) > LabelMaxBytes || !utf8.ValidString(e.Label) || !utf8.ValidString(e.Details) {
		return ErrTooLong
	}
	return nil
}

// EmitOperationCompletion raises the OperationCompletion event (info). Its
// Code must be one of the cluster's error states (NoError for success).
// It is [Server.EmitEvent]'s one emit path: while the server is not in
// the topology it is [specserver.ErrNotMounted]. ctx is the host's,
// entered as [Server.EmitEvent] enters it.
func (s *Server) EmitOperationCompletion(ctx context.Context, ev OperationCompletion) error {
	if !s.inst.Emits(opdef.EventOperationCompletion) {
		return ErrEventNotDeclared
	}
	if !s.v.validError(ev.Code) {
		return fmt.Errorf("%w: 0x%02X", ErrUnknownError, uint8(ev.Code))
	}
	return s.EmitEvent(ctx, opdef.EventOperationCompletion, s.v.gen.completion(ev))
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *Server) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.mu.Lock()
	s.emitter = emitter
	s.mu.Unlock()
}

// SetEndpoint stamps the endpoint the events are addressed to; the
// bridge calls it at reassembly.
func (s *Server) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint, s.mounted = endpoint, true
	s.mu.Unlock()
}

// EmitEvent emits eventID on the endpoint the server is mounted on — the
// call the typed Record<Event> makes — with the checks of the host's own
// event (an event outside the EventList is [specserver.ErrNotEmitted], an
// OperationCompletion's CompletionErrorCode must be one of the cluster's
// error states); one
// while the server is not in the topology (no endpoint or no emitter) is
// [specserver.ErrNotMounted]. It is the one emit path:
// [Server.EmitOperationCompletion] and [Server.SetOperationalError] go
// through it, the setter dropping the event it cannot emit yet.
//
// ctx is the host's: the call enters it (internal/hostcall.Enter) and the
// event emitter gets the entered context. The call is not abortable.
func (s *Server) EmitEvent(ctx context.Context, eventID datatype.EventID, data any) error {
	ctx = hostcall.Enter(ctx)
	s.mu.Lock()
	endpoint, mounted := s.endpoint, s.mounted && s.emitter != nil
	s.mu.Unlock()
	if s.inst.Emits(eventID) && !mounted {
		return fmt.Errorf("%w: %s event 0x%02X", specserver.ErrNotMounted, s.v.def.Name, eventID)
	}
	return s.emit(ctx, endpoint, eventID, data)
}
