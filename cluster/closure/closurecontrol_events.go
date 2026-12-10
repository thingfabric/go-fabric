// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package closure

import (
	"fmt"

	closuredef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/changetx"
	"thingfabric.dev/go-fabric/tlv"
)

// The ClosureControl events (closure-control.element.ts at the schema pin):
//
//	0x00 OperationalError   M     critical  ErrorState list<ClosureErrorEnum> 1..10
//	0x01 MovementCompleted  !IS   info      —
//	0x02 EngageStateChanged MO    info      EngageValue bool
//	0x03 SecureStateChanged M     info      SecureValue bool
//
// matter.js's ClosureControlServer is an empty default that leaves every
// behaviour to the implementer, so the triggers below are the
// specification's (Matter 1.6.1 §5.4.7): OperationalError when the closure
// enters the Error state with the errors that caused it, MovementCompleted
// when a motion the server knew about ends at its target, SecureStateChanged
// when OverallCurrentState.SecureState changes value, EngageStateChanged when
// a manually operable closure is disengaged or engaged again.

// OperationalErrorEvent is the OperationalError payload.
type OperationalErrorEvent struct{ ErrorState []closuredef.ClosureErrorEnum }

// EncodeTLV implements spec.Encodable.
func (e OperationalErrorEvent) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	enc.StartStruct(tag)
	enc.StartArray(tlv.ContextTag(0))
	for _, v := range e.ErrorState {
		enc.PutUint(tlv.AnonymousTag(), uint64(v))
	}
	_ = enc.EndContainer()
	_ = enc.EndContainer()
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (s *ControlServer) SetMatterEventEmitter(emitter contract.EventEmitter) {
	s.mu.Lock()
	s.emitter = emitter
	s.mu.Unlock()
	s.events.SetEmitter(emitter)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly.
func (s *ControlServer) SetEndpoint(endpoint datatype.EndpointNumber) {
	s.mu.Lock()
	s.endpoint = endpoint
	s.mu.Unlock()
	s.events.SetEndpoint(endpoint) // EmitEvent, the typed Record<Event>
}

// pendingEvent is an event decided under the lock and emitted after it.
type pendingEvent struct {
	id       datatype.EventID
	data     any
	priority contract.EventPriority
}

// emit sends events outside the server lock.
func (s *ControlServer) emit(events []pendingEvent) {
	if len(events) == 0 {
		return
	}
	s.mu.RLock()
	emitter, endpoint := s.emitter, s.endpoint
	s.mu.RUnlock()
	if emitter == nil {
		return
	}
	for _, ev := range events {
		emitter.MatterEmitEvent(endpoint, closuredef.ClusterID, ev.id, ev.data, ev.priority)
	}
}

// ReportError puts the closure into the Error state with the errors that
// caused it (CurrentErrorList) and emits OperationalError. An empty list —
// the event carries at least one error — and a list past "max 10" or with
// an error the definition refuses change nothing and are
// [specserver.ErrInvalidValue], as [ControlServer.SetErrorList] refuses
// them.
func (s *ControlServer) ReportError(errs []closuredef.ClosureErrorEnum) error {
	if len(errs) == 0 {
		return fmt.Errorf("%w: closure: ReportError without an error", specserver.ErrInvalidValue)
	}
	if err := s.checkErrorList(errs); err != nil {
		return err
	}
	s.reportError(nil, errs)
	return nil
}

// reportError is [ControlServer.ReportError] as a part of the host set tx
// collects (internal/changetx); nil outside one. The caller checked errs,
// a non-empty list.
func (s *ControlServer) reportError(tx *changetx.Tx, errs []closuredef.ClosureErrorEnum) {
	list := make([]closuredef.ClosureErrorEnum, len(errs))
	copy(list, errs)
	s.mu.Lock()
	s.errorList = list
	s.reportMainStateLocked(closuredef.MainStateError)
	s.mu.Unlock()
	changetx.Or(tx, &s.AttributeChanges).NotifyFrom(contract.OriginHostSet, closuredef.AttrMainState, closuredef.AttrCurrentErrorList)
	s.emit([]pendingEvent{{closuredef.EventOperationalError, OperationalErrorEvent{ErrorState: list}, s.inst.EventPriority(closuredef.EventOperationalError)}})
}

// SetEngaged records whether a manually operable closure is engaged
// (MainState leaves or enters Disengaged) and emits EngageStateChanged on a
// change. Without the ManuallyOperable feature it does nothing.
func (s *ControlServer) SetEngaged(engaged bool) {
	s.setEngaged(nil, engaged)
}

// setEngaged is [ControlServer.SetEngaged] as a part of the host set tx
// collects (internal/changetx); nil outside one.
func (s *ControlServer) setEngaged(tx *changetx.Tx, engaged bool) {
	if !s.inst.Emits(closuredef.EventEngageStateChanged) {
		return
	}
	s.mu.Lock()
	was := s.mainState != closuredef.MainStateDisengaged
	switch {
	case !engaged:
		s.reportMainStateLocked(closuredef.MainStateDisengaged)
	case s.mainState == closuredef.MainStateDisengaged:
		s.reportMainStateLocked(closuredef.MainStateStopped)
	}
	s.mu.Unlock()
	changetx.Or(tx, &s.AttributeChanges).NotifyFrom(contract.OriginHostSet, closuredef.AttrMainState)
	if was != engaged {
		s.emit([]pendingEvent{{closuredef.EventEngageStateChanged, closuredef.EngageStateChangedEvent{EngageValue: engaged}, s.inst.EventPriority(closuredef.EventEngageStateChanged)}})
	}
}
