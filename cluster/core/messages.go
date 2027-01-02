// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
)

// MessagePresenter is the host port of a Messages server: the display
// that shows a queued message and takes it down again.
type MessagePresenter interface {
	// PresentMessage queues msg for display — at once, or at its
	// StartTime. msg carries the accessing fabric's index. An error
	// refuses the command (a [im.StatusCodeError] with its status, any
	// other with FAILURE) and nothing is queued. The host reports what
	// becomes of the message with [Messages.Presented] and
	// [Messages.Complete], from inside PresentMessage as well: a report
	// before the message is queued is applied once it is.
	PresentMessage(ctx context.Context, msg messagesdef.MessageStruct) error
	// CancelMessage takes a queued or presented message down: at a
	// CancelMessagesRequest, and for every queued message of a fabric
	// after the fabric was removed ([Messages.MatterDropFabric]). The
	// removal's calls run after the removal, one after the other on a
	// goroutine of the server's, so the fabric's teardown and the
	// command's answer do not wait for them; until a call returned, no
	// other fabric can present a message with that id. A refusal there
	// is logged. Such a call must return: while it blocks, the ids of every
	// later removal stay held too. It can reach the host after the node's
	// Stop returned, under the removing command's context without its
	// cancellation.
	CancelMessage(ctx context.Context, messageID []byte) error
}

// MessagesConfig carries the construction parameters of a Messages server.
type MessagesConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Presenter shows the messages; required.
	Presenter MessagePresenter
	// Features is the FeatureMap (CONF, RESP, RPLY, PROT).
	Features messagesdef.Feature
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
}

// ErrNilPresenter is the error of a Messages server built without its
// presenter.
var ErrNilPresenter = errors.New("core: Messages: a presenter is required")

// messagesMax is the capacity of the Messages list and of
// ActiveMessageIds: the constraint "max 8" (matter.js
// messages.element.ts:32, :36).
const messagesMax = 8

// Messages is a Messages (0x0097) server: the fabric-scoped queue of
// messages controllers present to the user, held by this package because
// the generated server refuses a fabric-scoped attribute
// ([specserver.ErrFabricScoped]; Messages is "R F V", messages.element.ts:31-34)
// — Binding's shape, with per-fabric read filtering.
//
// Mirrors matter.js packages/node/src/behaviors/messages/MessagesServer.ts,
// the generated behaviour with no logic of its own. What the model does not
// say is connectedhomeip's at the harness pin 043d5633, read for the
// elements of revision 3:
//
//   - PresentMessagesRequest with Responses but without
//     ConfirmationResponse is INVALID_COMMAND
//     (src/app/clusters/messages-server/MessagesCluster.cpp:359-363); the
//     host's refusal is FAILURE (MessagesCluster.cpp:392-400).
//   - A message whose MessageID the accessing fabric has queued already
//     replaces it: a presented one completes first
//     (examples/tv-app/tv-common/clusters/messages/MessagesManager.cpp:74-88,
//     HandlePresentMessagesRequest), and the new one is queued and
//     MessageQueued emitted (MessagesManager.cpp:90-92).
//   - CancelMessagesRequest completes a presented message and drops a
//     queued one; an unknown id is skipped (MessagesManager.cpp:100-124,
//     HandleCancelMessagesRequest).
//   - ActiveMessageIds lists the presented messages
//     (MessagesManager.cpp:138-150, HandleGetActiveMessageIds).
//
// Beyond both: a queue holding its eight messages (the list's "max 8")
// answers a ninth RESOURCE_EXHAUSTED, and a cancel touches only the
// accessing fabric's messages, as only they are visible to it. A present
// whose MessageID another fabric's message holds — queued, or being
// presented — is refused ALREADY_EXISTS (the module's status; neither
// reference answers one here) and that message stays as it is:
// chip's example looks the id up across fabrics and replaces it
// (MessagesManager.cpp:74-88, FindCachedMessage(messageId)), so one
// fabric could take down another's presented message.
type Messages struct {
	*specserver.Elements
	changes cluster.AttributeChanges

	presenter MessagePresenter
	embedded  contract.DataVersionTracker
	// log is [MessagesConfig].Logger; nil is slog.Default().
	log atomic.Pointer[slog.Logger]

	// mu guards the fields below; it is released before a presenter call
	// (present, cancel).
	mu       sync.Mutex
	messages []messagesdef.MessageStruct
	active   [][]byte
	emitter  contract.EventEmitter
	endpoint datatype.EndpointNumber
	// presenting counts the new messages whose PresentMessage runs, held
	// against the queue's eight so two presents cannot both take its last
	// slot while the presenter has them.
	presenting int
	// inFlight holds the id and fabric of every present whose
	// PresentMessage runs and every cancel whose CancelMessage runs, so
	// another fabric's present of the same id is refused while the
	// presenter has it.
	inFlight []*messagesInFlight
	// before is what the queue read as before the first change of it in the
	// present critical section, nil while there is none, and pendingEvents
	// the events the section emits (unlock).
	before        []contract.AttributeValue
	pendingEvents []messagesEvent
	// takeDowns are the removals whose cancels wait for the presenter,
	// in removal order; takingDown is set while takeDownRemoved runs
	// them (removeFabric).
	takeDowns  []messagesTakeDown
	takingDown bool

	// profile is the Matter version the server is built at.
	profile *schema.VersionProfile
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]
// (cluster.AttributeChanges.OnAttributeChange).
func (m *Messages) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return m.changes.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (m *Messages) SettleChanges(ctx context.Context) { m.changes.SettleChanges(ctx) }

// messagesTakeDown is one removal's take-down at the presenter: the
// flights that hold its ids until each cancel returned.
type messagesTakeDown struct {
	ctx     context.Context // the removing call's, entered (hostcall.Enter)
	fabric  datatype.FabricIndex
	flights []*messagesInFlight
}

// messagesInFlight is one present or cancel at the presenter; removed
// marks a present whose fabric was removed meanwhile, cancelled a present
// whose id the same fabric cancelled meanwhile. takingDown is set, and
// closed once the presenter's cancel returned, while a present that
// queues nothing takes its message down.
type messagesInFlight struct {
	id        []byte
	fabric    datatype.FabricIndex
	present   bool
	removed   bool
	cancelled bool
	// inherits: a take-down of the id under this fabric index was
	// skipped in favour of this present, so its refusal takes the
	// display down in that take-down's place.
	inherits   bool
	takingDown chan struct{}
	// notPresented, presented and complete are what the host reported of the message
	// while its present was still at the presenter — [Messages.NotPresented]
	// with its removed, [Messages.Presented] and [Messages.Complete] from inside PresentMessage, or from a timer
	// it armed — applied once the message is queued. A present the
	// presenter refuses applies them to the message of its id still
	// queued, which the display keeps showing; any other present that
	// queues nothing drops them.
	notPresented *bool
	presented    bool
	complete     *MessageOutcome
}

// beginFlightLocked records an id at the presenter; endFlightLocked takes
// it back. Caller holds mu.
func (m *Messages) beginFlightLocked(id []byte, fabric datatype.FabricIndex) *messagesInFlight {
	f := &messagesInFlight{id: id, fabric: fabric}
	m.inFlight = append(m.inFlight, f)
	return f
}

func (m *Messages) endFlightLocked(f *messagesInFlight) {
	m.inFlight = slices.DeleteFunc(m.inFlight, func(e *messagesInFlight) bool { return e == f })
}

// messagesEvent is an event a change emits behind it.
type messagesEvent struct {
	id   datatype.EventID
	data any
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*Messages)(nil)
	_ contract.ClusterDataVersion      = (*Messages)(nil)
	_ contract.AttributeChangeNotifier = (*Messages)(nil)
	_ contract.EventReceiver           = (*Messages)(nil)
	_ contract.FabricScopedState       = (*Messages)(nil)
)

// NewMessages builds a Messages server over cfg.Presenter with an empty
// queue.
func NewMessages(cfg MessagesConfig) (*Messages, error) {
	if err := versiondef.Check(cfg.Version, "core.MessagesConfig"); err != nil {
		return nil, err
	}
	if cfg.Presenter == nil {
		return nil, ErrNilPresenter
	}
	inst, err := specserver.NewElements(messagesdef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)})
	if err != nil {
		return nil, fmt.Errorf("core: Messages: %w", err)
	}
	m := &Messages{profile: cfg.Version, Elements: inst, presenter: cfg.Presenter}
	m.log.Store(cfg.Logger)
	return m, nil
}

func (m *Messages) tracker() *contract.DataVersionTracker {
	return &m.embedded
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (m *Messages) MatterDataVersion() datatype.DataVersion { return m.tracker().Current() }

// readPlain is MatterRead's read with no request behind it: every
// fabric's messages.
func (m *Messages) readPlain(attrID datatype.AttributeID) (any, bool) {
	if v, ok := m.ReadGlobal(attrID); ok {
		return v, true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	v := m.valueLocked(attrID)
	return v, v != nil
}

// messagesAttrs are the attributes a change of the queue moves.
var messagesAttrs = []datatype.AttributeID{messagesdef.AttrMessages, messagesdef.AttrActiveMessageIds}

// valueLocked is one of messagesAttrs as a read without a request answers it,
// a copy; nil for any other. Caller holds mu.
func (m *Messages) valueLocked(attrID datatype.AttributeID) any {
	switch attrID {
	case messagesdef.AttrMessages:
		return spec.List[messagesdef.MessageStruct](deepcopy.Each(m.messages))
	case messagesdef.AttrActiveMessageIds:
		return activeIDs(m.active)
	}
	return nil
}

// activeIDs copies the presented messages' ids; never nil, so an empty
// list encodes as one.
func activeIDs(active [][]byte) [][]byte {
	out := make([][]byte, 0, len(active))
	for _, id := range active {
		out = append(out, slices.Clone(id))
	}
	return out
}

// readScoped is MatterRead's read by its reader: a
// fabric-filtered read of Messages lists the accessing fabric's messages
// only — matter.js's fabric-filtered list view (ListManager.ts
// FabricFilteredListProxyHandler), as [Binding.MatterRead] reads;
// a read without a request every fabric's whole. An unfiltered read lists
// every fabric's, whole: the dispatcher withholds another fabric's
// fabric-sensitive fields from the request, as it scopes every
// fabric-scoped attribute of the model.
func (m *Messages) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, filtered, request := subject.FabricView()
	if attrID != messagesdef.AttrMessages || !request {
		return m.readPlain(attrID) //nolint:contextcheck // MatterRead is the cluster-interface read without a request; it takes no ctx by contract
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := spec.List[messagesdef.MessageStruct]{}
	for _, msg := range m.messages {
		if !filtered || msg.FabricIndex == fabric {
			out = append(out, msg.Clone())
		}
	}
	return out, true
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (m *Messages) MatterDescribe() contract.ClusterDescription {
	d := m.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [Messages.readScoped] for a reader its value depends on, and
// [Messages.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (m *Messages) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := m.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, m.profile, m.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return m.readPlain(attrID)
}

// MatterWrite implements [contract.ClusterServer]: both attributes are
// read-only, refused with the status the definition gives.
func (m *Messages) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := m.ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: Messages has no writable attribute 0x%04X", attrID), err)
}

// MatterInvoke implements [contract.ClusterServer].
func (m *Messages) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if !m.Accepts(cmdID) {
		return nil, im.UnsupportedCommandf("core: Messages: command 0x%02X is not supported", cmdID)
	}
	// The accessing fabric is a peer's only: a subject that is neither a
	// peer nor the node itself has none (contract.Subject.FabricView).
	fabric, _, request := contract.SubjectOf(ctx).FabricView()
	if request && fabric == 0 {
		// The commands are fabric-scoped ("F O", messages.element.ts:67,
		// :84), as Binding refuses a write without a fabric.
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "core: Messages: the session has no fabric")
	}
	switch cmdID {
	case messagesdef.CmdPresentMessagesRequest:
		req, ok := messagesRequest[messagesdef.PresentMessagesRequestRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Messages: fields %T", fields)
		}
		err := m.present(ctx, fabric, req)
		observe.Raise(err)
		return nil, err
	case messagesdef.CmdCancelMessagesRequest:
		req, ok := messagesRequest[messagesdef.CancelMessagesRequestRequest](fields)
		if !ok {
			return nil, spec.Errorf(contract.StatusInvalidCommand, "core: Messages: fields %T", fields)
		}
		err := m.cancel(ctx, fabric, req.MessageIds)
		observe.Raise(err)
		return nil, err
	}
	return nil, im.UnsupportedCommandf("core: Messages: command 0x%02X is not supported", cmdID)
}

// messagesRequest takes the decoded payload as a value or a pointer.
func messagesRequest[T any](fields any) (T, bool) {
	switch v := fields.(type) {
	case *T:
		if v != nil {
			return *v, true
		}
	case T:
		return v, true
	}
	var zero T
	return zero, false
}

// present queues a message for the accessing fabric.
func (m *Messages) present(ctx context.Context, fabric datatype.FabricIndex, req messagesdef.PresentMessagesRequestRequest) error {
	if req.Responses != nil && !m.HasFeature(messagesdef.FeatureConfirmationResponse) {
		// MessagesCluster.cpp:359-363 at 043d5633.
		return spec.Errorf(contract.StatusInvalidCommand, "core: Messages: Responses without ConfirmationResponse")
	}
	req = req.Clone() // the queue keeps its own copy
	msg := messagesdef.MessageStruct{
		MessageId: req.MessageId, Priority: req.Priority, MessageControl: req.MessageControl,
		StartTime: req.StartTime, Duration: req.Duration, MessageText: req.MessageText,
		Responses: req.Responses, FabricIndex: fabric,
	}
	// The presenter is host code: the queue is checked and a slot held
	// under mu, the presenter called without it, the result applied under
	// it again (ADR 0026 P6).
	m.mu.Lock()
	for {
		if m.heldByAnotherLocked(msg.MessageId, fabric) {
			m.unlock(ctx)
			return spec.Errorf(contract.StatusAlreadyExists, "core: Messages: another fabric's message holds the MessageID")
		}
		// A take-down of the id under this fabric index runs at the
		// presenter: this present waits for it, so the presenter sees the
		// cancel before the present and never takes the new message down.
		done := m.takeDownOfLocked(msg.MessageId, fabric)
		if done == nil {
			break
		}
		m.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return messagesStatus(ctx.Err())
		}
		m.mu.Lock()
	}
	reserved := m.indexLocked(msg.MessageId) < 0
	if reserved && len(m.messages)+m.presenting >= messagesMax {
		m.unlock(ctx)
		return spec.Errorf(contract.StatusResourceExhausted, "core: Messages: the queue holds its eight messages")
	}
	if reserved {
		m.presenting++
	}
	flight := m.beginFlightLocked(msg.MessageId, fabric)
	flight.present = true
	m.mu.Unlock()
	err := observe.Caught(func() error { return m.presenter.PresentMessage(ctx, msg.Clone()) })
	m.mu.Lock()
	if reserved {
		m.presenting--
	}
	if err != nil {
		if flight.inherits || observe.Panicked(err) {
			// A skipped take-down passed the display to this present: the
			// presenter refused it, so the earlier message it shows is
			// taken down here, unless a newer present owns the id by now.
			// Likewise where it panicked: it may show the message, which nobody
			// would take down otherwise.
			return m.takeDown(ctx, flight, messagesStatus(err))
		}
		m.endFlightLocked(flight)
		m.applyRefusedMarksLocked(flight)
		m.unlock(ctx)
		return messagesStatus(err)
	}
	switch {
	case flight.removed:
		// The fabric was removed while the presenter had the message: it
		// is not queued under the removed index, and the presenter takes
		// down what it showed. The id stays held until that cancel
		// returned, so another fabric's present of it is refused meanwhile
		// and not taken down by it.
		return m.takeDown(ctx, flight, spec.Errorf(contract.StatusUnsupportedAccess, "core: Messages: fabric %d was removed while its message was presented", fabric))
	case flight.cancelled:
		// The same fabric cancelled the id while the presenter had it: the
		// present came first, the cancel after it, so the message is not
		// queued and the presenter takes down what it showed — a cancel
		// answered SUCCESS is not undone by the present it overtook.
		return m.takeDown(ctx, flight, nil)
	case !reserved && m.indexLocked(msg.MessageId) < 0 && len(m.messages)+m.presenting >= messagesMax:
		// A re-present took no slot: its message left the queue while the
		// presenter had it and the slot went to another present. The
		// bound is checked again, not exceeded.
		return m.takeDown(ctx, flight, spec.Errorf(contract.StatusResourceExhausted, "core: Messages: the queue holds its eight messages"))
	}
	m.endFlightLocked(flight)
	defer m.unlock(ctx)
	m.changingLocked()
	// A message with the same id replaces the queued one, looked up again:
	// it may have gone or come while the presenter ran. Only the accessing
	// fabric's can be there: another fabric's present of the id was
	// refused while this one was in flight.
	if i := m.indexLocked(msg.MessageId); i >= 0 {
		m.removeLocked(i)
	}
	m.messages = append(m.messages, msg)
	m.emitLocked(messagesdef.EventMessageQueued, messagesdef.MessageQueuedEvent{MessageId: slices.Clone(msg.MessageId), FabricIndex: fabric})
	// What the host reported while the presenter had the message applies
	// now, in the order a display reports it.
	m.applyMarksLocked(msg.MessageId, flight)
	return nil
}

// applyMarksLocked applies what the host reported of a message while its
// present was at the presenter to the queued message id: not presented, then
// presented, then complete. Caller holds mu.
func (m *Messages) applyMarksLocked(id []byte, flight *messagesInFlight) {
	if flight.notPresented != nil {
		m.notPresentedLocked(id, *flight.notPresented)
	}
	if flight.presented {
		m.presentedLocked(id)
	}
	if flight.complete != nil {
		m.completeLocked(id, *flight.complete)
	}
}

// applyRefusedMarksLocked applies what the host reported while a refused
// present was at the presenter to the message of its id still queued under
// its fabric index: the presenter kept showing that message, so the report
// was of it. A refused present of an id nothing queues drops its marks,
// and so does one whose id another present still at the presenter may
// queue: that present carries the same marks and owns the report. Called
// after endFlightLocked, with mu held.
func (m *Messages) applyRefusedMarksLocked(flight *messagesInFlight) {
	if flight.notPresented == nil && !flight.presented && flight.complete == nil {
		return
	}
	if i := m.indexLocked(flight.id); i < 0 || m.messages[i].FabricIndex != flight.fabric {
		return
	}
	if m.markFlightsLocked(flight.id, func(*messagesInFlight) {}) {
		return
	}
	m.applyMarksLocked(flight.id, flight)
}

// takeDown answers a present whose message is not queued: the presenter
// takes down what it showed, the flight ending only once that cancel
// returned, and answer is the command's result unless the cancel failed.
// When the id is queued again under the flight's fabric index, or another
// present of it under that index runs at the presenter, the presenter's
// display of the id is that newer present's, and the take-down skips the
// cancel: the queue and the display stay one. A running present so
// preferred inherits the take-down: should the presenter refuse it, its
// own take-down runs in this one's place (present). A present that begins
// while the cancel runs waits for it (present). Called with mu held;
// returns with it released.
func (m *Messages) takeDown(ctx context.Context, flight *messagesInFlight, answer error) error {
	if m.supersededLocked(flight) {
		m.endFlightLocked(flight)
		m.unlock(ctx)
		return answer
	}
	done := make(chan struct{})
	flight.takingDown = done
	m.unlock(ctx)
	cancelErr := m.cancelAtPresenter(ctx, flight.id)
	m.mu.Lock()
	m.endFlightLocked(flight)
	close(done)
	m.unlock(ctx)
	if cancelErr != nil && !observe.Panicked(answer) {
		return messagesStatus(cancelErr)
	}
	return answer
}

// supersededLocked reports whether a newer present owns the presenter's
// display of flight's id: the id is queued under flight's fabric index, or
// another present of it under that index runs that is neither cancelled
// nor removed. Each such running present is marked to inherit the skipped
// take-down (takeDown). Caller holds mu.
func (m *Messages) supersededLocked(flight *messagesInFlight) bool {
	if i := m.indexLocked(flight.id); i >= 0 && m.messages[i].FabricIndex == flight.fabric {
		return true
	}
	superseded := false
	for _, e := range m.inFlight {
		if e != flight && e.present && !e.cancelled && !e.removed && e.takingDown == nil &&
			e.fabric == flight.fabric && bytes.Equal(e.id, flight.id) {
			e.inherits = true
			superseded = true
		}
	}
	return superseded
}

// takeDownOfLocked is the done channel of a take-down of id under fabric
// that runs at the presenter, nil when none does. Caller holds mu.
func (m *Messages) takeDownOfLocked(id []byte, fabric datatype.FabricIndex) chan struct{} {
	for _, e := range m.inFlight {
		if e.takingDown != nil && e.fabric == fabric && bytes.Equal(e.id, id) {
			return e.takingDown
		}
	}
	return nil
}

// cancelPresentsLocked marks the accessing fabric's presents of id at the
// presenter as cancelled: each then queues nothing. Caller holds mu.
func (m *Messages) cancelPresentsLocked(id []byte, fabric datatype.FabricIndex) {
	for _, f := range m.inFlight {
		if f.present && f.fabric == fabric && bytes.Equal(f.id, id) {
			f.cancelled = true
		}
	}
}

// cancel takes the accessing fabric's messages with the given ids down.
func (m *Messages) cancel(ctx context.Context, fabric datatype.FabricIndex, ids [][]byte) error {
	// Each id is looked up under mu, cancelled at the presenter without it,
	// and removed under it again if it is still queued (ADR 0026 P6). Each
	// removal is a change of its own: the queue is free while the presenter
	// takes the next one down, and another change may come between.
	for _, id := range ids {
		m.mu.Lock()
		i := m.indexLocked(id)
		visible := i >= 0 && m.messages[i].FabricIndex == fabric
		var flight *messagesInFlight
		var done chan struct{}
		if visible {
			// The id stays the accessing fabric's while the presenter
			// cancels it: another fabric's present of it is refused even
			// if the host completes the message meanwhile, so the cancel
			// never takes that fabric's display down. The flight is a take-down:
			// the same fabric's present of the id waits for it (present), so the
			// presenter shows that present after the cancel, and the cancel's
			// removal from the queue never undoes it.
			flight = m.beginFlightLocked(id, fabric)
			done = make(chan struct{})
			flight.takingDown = done
		}
		if !visible {
			// Not queued: a present of it at the presenter is the one
			// the cancel takes down, once that present returns.
			m.cancelPresentsLocked(id, fabric)
		}
		m.mu.Unlock()
		if !visible {
			continue
		}
		err := m.cancelAtPresenter(ctx, id)
		// The flight ends, the cancel applies and the waiting presents are
		// released in one critical section.
		m.mu.Lock()
		m.endFlightLocked(flight)
		if err == nil {
			// A re-present of the id that runs now must not queue it
			// again once it returns; marked only after the presenter's cancel
			// succeeded, so a refused cancel leaves both as they were.
			m.cancelPresentsLocked(id, fabric)
			if i := m.indexLocked(id); i >= 0 && m.messages[i].FabricIndex == fabric {
				m.removeLocked(i)
			}
		}
		close(done)
		m.unlock(ctx)
		if err != nil {
			return messagesStatus(err)
		}
	}
	return nil
}

// messagesStatus is the answer to the presenter's refusal: the status a
// host's contract.StatusError or an im.StatusCodeError names, FAILURE for
// any other error (docs/guides/ports.md). A panic stays one, which the command raises
// again once it has undone what it began.
func messagesStatus(err error) error {
	if specserver.CarriesStatus(err) || observe.Panicked(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "%s", "core: Messages: "+err.Error())
}

// heldByAnotherLocked reports whether a message of a fabric other than
// fabric holds id: queued, or at the presenter.
func (m *Messages) heldByAnotherLocked(id []byte, fabric datatype.FabricIndex) bool {
	if i := m.indexLocked(id); i >= 0 && m.messages[i].FabricIndex != fabric {
		return true
	}
	return slices.ContainsFunc(m.inFlight, func(e *messagesInFlight) bool {
		return e.fabric != fabric && bytes.Equal(e.id, id)
	})
}

// indexLocked is the queue position of id, -1 when it is not queued.
func (m *Messages) indexLocked(id []byte) int {
	return slices.IndexFunc(m.messages, func(msg messagesdef.MessageStruct) bool { return bytes.Equal(msg.MessageId, id) })
}

// removeLocked drops the message at i; a presented one completes with
// every response field null.
func (m *Messages) removeLocked(i int) {
	m.changingLocked()
	msg := m.messages[i]
	m.messages = slices.Delete(m.messages, i, i+1)
	if a := slices.IndexFunc(m.active, func(id []byte) bool { return bytes.Equal(id, msg.MessageId) }); a >= 0 {
		m.active = slices.Delete(m.active, a, a+1)
		m.emitLocked(messagesdef.EventMessageComplete, messagesdef.MessageCompleteEvent{
			MessageId:                slices.Clone(msg.MessageId),
			ResponseId:               m.nullResponseID(),
			Reply:                    m.nullReply(),
			FutureMessagesPreference: spec.Nullable[messagesdef.FutureMessagePreferenceEnum]{Null: true},
			FabricIndex:              msg.FabricIndex,
		})
	}
}

// nullResponseID is the MessageComplete ResponseId of a message completed
// without a response: null with ConfirmationResponse (its conformance
// "RESP", messages.element.ts:53), absent without.
func (m *Messages) nullResponseID() *spec.Nullable[uint32] {
	if !m.HasFeature(messagesdef.FeatureConfirmationResponse) {
		return nil
	}
	return &spec.Nullable[uint32]{Null: true}
}

// nullReply is the MessageComplete Reply of a message completed without a
// reply: null with ConfirmationReply ("RPLY", messages.element.ts:54-57), absent without.
func (m *Messages) nullReply() *spec.Nullable[string] {
	if !m.HasFeature(messagesdef.FeatureConfirmationReply) {
		return nil
	}
	return &spec.Nullable[string]{Null: true}
}

// changingLocked is called before the queue changes: unlock tells what
// differs from now. Caller holds mu.
func (m *Messages) changingLocked() {
	if m.before == nil {
		m.before = changetx.Snapshot(messagesAttrs, m.valueLocked)
	}
}

// emitLocked queues eventID; it is emitted, with the definition's
// priority, behind the change of the critical section (unlock).
func (m *Messages) emitLocked(eventID datatype.EventID, data any) {
	m.pendingEvents = append(m.pendingEvents, messagesEvent{id: eventID, data: data})
}

// unlock releases mu, then tells what the critical section changed, as one
// change with one advance of the data version, and emits its events behind
// it, under ctx — the command's, the fabric removal's or the host's entered
// call. A queue put back as it was is no change.
func (m *Messages) unlock(ctx context.Context) {
	before, evs := m.before, m.pendingEvents
	m.before, m.pendingEvents = nil, nil
	st := m.changes.Locked(&m.mu)
	if changed := changetx.Changed(before, m.valueLocked); len(changed) > 0 {
		m.tracker().Bump()
		st.NotifyValues(ctx, contract.OriginUnknown, changed)
	}
	if emitter, endpoint := m.emitter, m.endpoint; emitter != nil && len(evs) > 0 {
		st.Then(func() {
			for _, ev := range evs {
				emitter.MatterEmitEvent(ctx, endpoint, messagesdef.ClusterID, ev.id, ev.data, m.EventPriority(ev.id))
			}
		})
	}
	m.mu.Unlock()
	st.Unlock()
}

// Presented records that the display shows the message id now: it joins
// ActiveMessageIds and MessagePresented is emitted. A message whose
// present is still at the presenter — the host reports it from inside
// PresentMessage, or from a timer PresentMessage armed — is marked
// presented once it is queued, also when it re-presents a queued id. A
// re-present the presenter refuses marks the queued message instead — the
// display keeps showing it — unless another present of the id is still at
// the presenter; any other present that queues nothing drops the mark. An
// id neither queued nor at the presenter, or presented already, changes
// nothing and answers false.
//
// ctx is the host's, entered as every host call that changes module state
// is (internal/hostcall.Enter): not abortable, no module request value;
// the listeners and the event emitter see it.
func (m *Messages) Presented(ctx context.Context, id []byte) bool {
	ctx = hostcall.Enter(ctx)
	m.mu.Lock()
	defer m.unlock(ctx)
	// A present of the id still at the presenter owns the report, the
	// re-present of a queued id included: its message replaces the queued
	// one once it is queued.
	if m.markFlightsLocked(id, func(f *messagesInFlight) { f.presented = true }) {
		return true
	}
	return m.presentedLocked(id)
}

// presentedLocked is [Messages.Presented] of a queued id. Caller holds mu.
func (m *Messages) presentedLocked(id []byte) bool {
	i := m.indexLocked(id)
	if i < 0 || slices.ContainsFunc(m.active, func(a []byte) bool { return bytes.Equal(a, id) }) {
		return false
	}
	m.changingLocked()
	m.active = append(m.active, slices.Clone(id))
	m.emitLocked(messagesdef.EventMessagePresented, messagesdef.MessagePresentedEvent{MessageId: slices.Clone(id), FabricIndex: m.messages[i].FabricIndex})
	return true
}

// NotPresented records that the message id was not shown when it was due: a
// display that is muted, say. From Matter 1.7 on MessageNotPresented is
// emitted, to the fabric the message is of. With removed the message leaves
// the queue; without, it stays and the host may still report it presented.
// Which message a muted display drops, holds back or shows anyway is the
// host's to decide. At a version without the event only the queue changes.
//
// A message whose present is still at the presenter is reported once it is
// queued, as [Messages.Presented] is. An id neither queued nor at the
// presenter, or presented already, changes nothing and answers false.
//
// connectedhomeip leaves the report to the application too
// (src/app/clusters/messages-server/MessagesCluster.cpp:90-106
// LogMessageNotPresentedEvent, called by PresentOrSuppressMessage,
// examples/tv-app/tv-common/clusters/messages/MessagesManager.cpp:291-317 at
// 043d5633).
//
// ctx is the host's, entered as [Messages.Presented] enters it.
func (m *Messages) NotPresented(ctx context.Context, id []byte, removed bool) bool {
	ctx = hostcall.Enter(ctx)
	m.mu.Lock()
	defer m.unlock(ctx)
	taken := false
	if m.markFlightsLocked(id, func(f *messagesInFlight) {
		if !f.presented && f.complete == nil {
			f.notPresented, taken = &removed, true
		}
	}) {
		return taken
	}
	return m.notPresentedLocked(id, removed)
}

// notPresentedLocked is [Messages.NotPresented] of a queued id. Caller holds mu.
func (m *Messages) notPresentedLocked(id []byte, removed bool) bool {
	i := m.indexLocked(id)
	if i < 0 || slices.ContainsFunc(m.active, func(a []byte) bool { return bytes.Equal(a, id) }) {
		return false
	}
	if m.Emits(messagesdef.EventMessageNotPresented) {
		m.emitLocked(messagesdef.EventMessageNotPresented, messagesdef.MessageNotPresentedEvent{
			MessageId: slices.Clone(id), RemovedFromQueue: removed, FabricIndex: m.messages[i].FabricIndex,
		})
	}
	if removed {
		m.changingLocked()
		m.messages = slices.Delete(m.messages, i, i+1)
	}
	return true
}

// MessageOutcome is how a presented message ended: the user's response,
// reply and preference for future messages, each nil when not given.
type MessageOutcome struct {
	ResponseID               *uint32
	Reply                    *string
	FutureMessagesPreference *messagesdef.FutureMessagePreferenceEnum
}

// Complete records that the message id is done — confirmed, answered, or
// its Duration over: it leaves the queue and, when presented,
// MessageComplete is emitted with outcome. A message whose present is
// still at the presenter completes once it is queued, as [Messages.Presented]
// is applied then. A re-present the presenter refuses completes the queued
// message instead — the display kept showing it — unless another present
// of the id is still at the presenter; any other present that queues
// nothing drops the completion. An id neither queued nor at the presenter
// answers false.
//
// ctx is the host's, entered as [Messages.Presented] enters it.
func (m *Messages) Complete(ctx context.Context, id []byte, outcome MessageOutcome) bool {
	ctx = hostcall.Enter(ctx)
	m.mu.Lock()
	defer m.unlock(ctx)
	if m.markFlightsLocked(id, func(f *messagesInFlight) { f.complete = &outcome }) {
		return true
	}
	return m.completeLocked(id, outcome)
}

// markFlightsLocked applies mark to every present of id still at the
// presenter that may queue it — neither cancelled, removed nor taking its
// message down — and reports whether there was one. Caller holds mu.
func (m *Messages) markFlightsLocked(id []byte, mark func(*messagesInFlight)) bool {
	marked := false
	for _, f := range m.inFlight {
		if f.present && !f.cancelled && !f.removed && f.takingDown == nil && bytes.Equal(f.id, id) {
			mark(f)
			marked = true
		}
	}
	return marked
}

// completeLocked is [Messages.Complete] of a queued id. Caller holds mu.
func (m *Messages) completeLocked(id []byte, outcome MessageOutcome) bool {
	i := m.indexLocked(id)
	if i < 0 {
		return false
	}
	m.changingLocked()
	msg := m.messages[i]
	m.messages = slices.Delete(m.messages, i, i+1)
	if a := slices.IndexFunc(m.active, func(x []byte) bool { return bytes.Equal(x, id) }); a >= 0 {
		m.active = slices.Delete(m.active, a, a+1)
		ev := messagesdef.MessageCompleteEvent{
			MessageId: slices.Clone(id), ResponseId: m.nullResponseID(), Reply: m.nullReply(),
			FutureMessagesPreference: spec.Nullable[messagesdef.FutureMessagePreferenceEnum]{Null: true},
			FabricIndex:              msg.FabricIndex,
		}
		if outcome.ResponseID != nil && ev.ResponseId != nil {
			ev.ResponseId = &spec.Nullable[uint32]{Value: *outcome.ResponseID}
		}
		if outcome.Reply != nil && ev.Reply != nil {
			ev.Reply = &spec.Nullable[string]{Value: *outcome.Reply}
		}
		if outcome.FutureMessagesPreference != nil {
			ev.FutureMessagesPreference = spec.Nullable[messagesdef.FutureMessagePreferenceEnum]{Value: *outcome.FutureMessagesPreference}
		}
		m.emitLocked(messagesdef.EventMessageComplete, ev)
	}
	return true
}

// MatterDropFabric implements [contract.FabricScopedState]: it drops a
// removed fabric's messages, as matter.js strips a
// departed fabric's fabric-scoped attribute entries
// (packages/node/src/behavior/cluster/FabricScopedDataHandler.ts:41-73,
// the filter at :62-68, and :113-117, at 2fc8945be;
// [Binding.MatterDropFabric]). No event is emitted: the fabric that would
// read it is gone.
//
// The presenter takes each dropped message down ([MessagePresenter]
// CancelMessage, once per message by the removal), so the display and the
// queue agree as they do for a removed fabric's present still at the
// presenter. The cancels run after the drop, off the removal path:
// MatterDropFabric returns once the queue dropped the messages, and a
// goroutine of the server's runs the removals' cancels one after the
// other, so a presenter that blocks stalls neither the fabric's teardown
// nor the command's answer. Until a cancel returned its id stays held: another fabric's
// present of it is refused meanwhile, so the cancel never takes that fabric's display down.
// The queue is memory only, so the drop always lands and answers nil.
func (m *Messages) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	m.removeFabric(ctx, fabricIndex)
	return nil
}

// removeFabric is MatterDropFabric's drop, with ctx without its
// cancellation for the presenter's cancels (takeDownRemoved).
func (m *Messages) removeFabric(ctx context.Context, fabricIndex datatype.FabricIndex) {
	m.mu.Lock()
	for _, f := range m.inFlight {
		if f.fabric == fabricIndex {
			f.removed = true
		}
	}
	m.changingLocked()
	before := len(m.messages)
	var gone [][]byte
	m.messages = slices.DeleteFunc(m.messages, func(msg messagesdef.MessageStruct) bool {
		if msg.FabricIndex == fabricIndex {
			gone = append(gone, msg.MessageId)
			return true
		}
		return false
	})
	if len(m.messages) == before {
		m.unlock(ctx)
		return
	}
	m.active = slices.DeleteFunc(m.active, func(id []byte) bool {
		return slices.ContainsFunc(gone, func(g []byte) bool { return bytes.Equal(g, id) })
	})
	td := messagesTakeDown{ctx: hostcall.Enter(ctx), fabric: fabricIndex, flights: make([]*messagesInFlight, len(gone))}
	for i, id := range gone {
		td.flights[i] = m.beginFlightLocked(id, fabricIndex)
		td.flights[i].takingDown = make(chan struct{})
	}
	m.takeDowns = append(m.takeDowns, td)
	start := !m.takingDown
	m.takingDown = true
	m.unlock(ctx)
	if start {
		go m.takeDownRemoved()
	}
}

// takeDownRemoved runs the queued removals' cancels at the presenter, one
// after the other, and ends each id's flight once its cancel returned; it
// returns when no removal waits. A refusal or a panic of the presenter is
// logged and ends the flight all the same: the queue's drop stands and
// nothing is held for a retry.
func (m *Messages) takeDownRemoved() {
	for {
		m.mu.Lock()
		if len(m.takeDowns) == 0 {
			m.takingDown = false
			m.mu.Unlock()
			return
		}
		td := m.takeDowns[0]
		m.takeDowns = slices.Delete(m.takeDowns, 0, 1)
		m.mu.Unlock()
		for _, f := range td.flights {
			observe.Contain(m.logger(), "matter.messages.panic", "take_down", func() { m.takeDownOne(td, f) })
		}
	}
}

// takeDownOne is the cancel of f's message, of the removal td.
func (m *Messages) takeDownOne(td messagesTakeDown, f *messagesInFlight) {
	defer func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.endFlightLocked(f)
		close(f.takingDown)
	}()
	if err := m.presenter.CancelMessage(td.ctx, slices.Clone(f.id)); err != nil {
		m.logger().Warn("matter.messages.take_down_refused",
			slog.Int("fabric_index", int(td.fabric)), slog.String("cluster_message_id", hex.EncodeToString(f.id)), slog.Any("err", err))
	}
}

// logger is the server's logger ([MessagesConfig].Logger); a server
// without one logs through slog.Default().
func (m *Messages) logger() *slog.Logger {
	if l := m.log.Load(); l != nil {
		return l
	}
	return slog.Default()
}

// cancelAtPresenter is the presenter's CancelMessage of id. A panic of it is a refusal
// for what the server holds for the message, and goes on with the command's end
// ([observe.Caught]).
func (m *Messages) cancelAtPresenter(ctx context.Context, id []byte) error {
	return observe.Caught(func() error { return m.presenter.CancelMessage(ctx, slices.Clone(id)) })
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of the queued messages.
func (m *Messages) MatterHeldFabrics() []datatype.FabricIndex {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fabricsOf(m.messages, func(msg messagesdef.MessageStruct) datatype.FabricIndex { return msg.FabricIndex })
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (m *Messages) SetMatterEventEmitter(emitter contract.EventEmitter) {
	m.mu.Lock()
	m.emitter = emitter
	m.mu.Unlock()
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it when it mounts the server.
func (m *Messages) SetEndpoint(endpoint datatype.EndpointNumber) {
	m.mu.Lock()
	m.endpoint = endpoint
	m.mu.Unlock()
}
