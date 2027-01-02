// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package contract

import "context"

// KeptStateKeeper is the optional capability of a [ClusterServer] whose work does not
// end with it: the relock a lock still owes, the lockout after wrong codes, the
// charge a command allowed until the morning, the pause an appliance is in. Such a
// state is the device's, and would be lost, or never be ended, with the object that
// happens to hold it: a host replaces the server when it declares a device anew, and
// every server ends with the process.
//
// Two things keep it. The bridge has a server that leaves the topology hand each of its
// states to the one that serves the same cluster of the same endpoint from then on
// ([KeptState.HandOver]). The node stores the value of each while there is one
// (docs/guides/persistence.md) and gives it to the server of a later start
// ([KeptState.Restore]). Both know an endpoint by its stable key, whatever its number.
// Of one without a key nothing is stored, and its states leave with their server: the
// number may be another device's the next time. Only a [KeptLockout] goes on by the
// number until the bridge stops. It refuses commands, so held against the wrong device it
// does no harm that lasts.
//
// A server that wraps another one forwards MatterKeptStates, or the states end with the
// one it wraps.
type KeptStateKeeper interface {
	// MatterKeptStates are the server's states, the same ones at every call and one of
	// a kind at most.
	MatterKeptStates() []KeptState
}

// KeptStateKind says what a [KeptState] is about: how the node names it in its store,
// and what a restored snapshot does with it.
type KeptStateKind string

// The kinds of kept states. A server with two of a cluster's concerns has one state of
// each kind, since they end at different times.
const (
	// KeptTimed is a state of the device that a command limited in time, which the
	// server ends: a lock open until its relock, a light on until its timed off. A
	// restored snapshot leaves it out: the device is not in the state it was in then.
	KeptTimed KeptStateKind = "timed"
	// KeptLockout is a time in which the server refuses commands. One of a restored
	// snapshot runs once more.
	KeptLockout KeptStateKind = "lockout"
	// KeptSession is what commands began or allowed and the server answers for, in the
	// server's own form. A restore keeps the one of the database it replaces: the
	// device is where the commands since the snapshot left it. It takes the snapshot's if
	// that database does not know the device or cannot be read.
	KeptSession KeptStateKind = "session"
)

// KeptStateKinds are the kinds the node stores; of another it says so at level Debug.
func KeptStateKinds() []KeptStateKind {
	return []KeptStateKind{KeptTimed, KeptLockout, KeptSession}
}

// KeptState is one state of a [KeptStateKeeper]. Its methods are called from any
// goroutine, and with no lock of the bridge held.
type KeptState interface {
	// Kind is the state's kind.
	Kind() KeptStateKind
	// Value is the state in the form [KeptState.Restore] reads; empty for none, which
	// is not stored.
	Value() string
	// OnChange calls cb after each change of Value that is not the server's close. cb
	// reads the value itself, so the server holds no lock Value takes. The returned
	// closure ends the subscription.
	OnChange(cb func(ctx context.Context)) (unsubscribe func())
	// Restore takes back a value stored by an earlier run, before the server is
	// started. A server that knows better, by a command it carried out, ignores it.
	// What the error says is logged, and the state is none.
	Restore(ctx context.Context, value string) error
	// Precede tells the state of the one about to take its place, for what must not wait
	// until the swap; the server may be served still, or have been taken out of the
	// topology before. Most have nothing to do until HandOver.
	Precede(ctx context.Context, next KeptState)
	// HandOver gives the state of a closed server to the one in its place, and keeps
	// nothing of it. successor answers at once and again later, for a command that
	// outlasted the close: what such a command leaves goes the same way until the
	// server is started again. A successor whose state is of another implementation
	// gets the value as a start would ([KeptState.Restore]).
	HandOver(ctx context.Context, successor KeptStateSuccessor)
	// Leave tells the state of a closed server that its device was taken out of the
	// topology. A state that needs the server goes: it ends what it can end. One the
	// device is to come back with stays: the bridge holds it, and gives it to the server
	// in its place once the device returns (Precede, HandOver), until Drop.
	Leave(ctx context.Context)
	// Drop has a closed server keep nothing: the device was forgotten or the node reset.
	// It is called after Leave, or without it.
	Drop(ctx context.Context)
}

// KeptStateSuccessor is the state of the same kind of the server that has the place of
// a closed one now, which may be that server again; nil for none, once the device was
// taken out of the topology meanwhile. running is false once
// the bridge stopped: the one named will only go on at the next start. It is called
// with no lock held.
type KeptStateSuccessor func() (next KeptState, running bool)
