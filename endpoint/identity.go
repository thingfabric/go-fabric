// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"errors"
	"fmt"

	"thingfabric.dev/go-fabric/datatype"
)

// SourceKey is the identity of one bridged endpoint's source, as whoever
// owns the model renders it. This package treats it as an opaque token:
// it compares two keys, uses one as a map key, hands it back to the
// [Store] and hashes its String form into the endpoint's UniqueID — and
// never reads anything out of it.
//
// Opaque because the shape of a source identity is the owner's, not
// Matter's. A Homematic host addresses a data point by central, device,
// channel and parameter; another host has no channels at all. Encoding
// one host's coordinates in this package would make every other host
// fake them.
//
// It is an interface rather than a string so the owner can hand its own
// concrete key type straight through and get it back — from [Store] and
// from [Endpoint.SourceKey] — by type assertion. Parsing a rendered key
// back into its parts would be guesswork the moment any component can
// contain the separator, and the owner would be the one guessing about
// its own data.
//
// Two requirements on the implementation:
//
//   - It must be COMPARABLE. The assembler keys maps on it, so a
//     dynamic type containing a slice or map panics at run time. A
//     struct of scalars, or a defined string type, is what fits.
//   - Its String form must be STABLE BYTE-FOR-BYTE across releases. It
//     is the sole input to the UniqueID hash, so a changed rendering
//     re-fingerprints every bridged endpoint and desynchronises each
//     commissioned controller's cached accessory list until every
//     bridged device is removed and re-added by hand.
//
// [StringKey] is the ready-made implementation for an owner whose source
// identity is already one string.
type SourceKey interface {
	fmt.Stringer
}

// StringKey is the trivial [SourceKey] for an owner whose source
// identity is already a single string. Owners with a composite identity
// implement [SourceKey] on their own key type instead, so they can
// recover the parts by type assertion rather than by parsing.
type StringKey string

// String implements [SourceKey].
func (k StringKey) String() string { return string(k) }

// Record is one persisted (source → endpoint id) mapping. EndpointID is
// in [2, 65534]; endpoint 0 (the root) and endpoint 1 (the Aggregator) are
// never stored.
type Record struct {
	Key SourceKey
	// Scope is the [Snapshot.Scope] the source belongs to. Carried
	// because an owner lists (and erases) one scope at a time and the
	// key is opaque here, so a store has no other way to answer
	// ListEndpoints. A store whose own key type already names the scope
	// should read it from there and reject a Scope that disagrees,
	// rather than keep two unchecked sources for one column.
	Scope      string
	EndpointID datatype.EndpointNumber
	DeviceType datatype.DeviceTypeID
}

// ErrNotFound is what a [Store] returns when a key lookup misses. The
// assembler reads it as "this source has no endpoint id yet" and
// allocates one, so an implementation that returns a different error for
// an absent row makes every assembly fail instead.
var ErrNotFound = errors.New("endpoint: no persisted identity for this source")

// Store persists endpoint identity on the owner's side.
//
// Endpoint numbers are the one piece of bridge state a commissioner
// caches and cannot be told to re-read: a controller keys its accessory
// list on the number, and the Aggregator's Descriptor.PartsList set is
// unchanged by a remove-then-add pair. An implementation must therefore
// allocate from a persisted counter that never rewinds, so a number a
// removed source once held is not reissued until the range wraps at
// 0xFFFE; after the wrap a number still held is skipped. Mirrors matter.js
// packages/node/src/storage/server/ServerEndpointStores.ts assignNumber
// (:101-103, :156-158, :170-183): the next number is persisted and lifted
// past every assigned one, wraps to the first part number after 0xFFFE
// and skips the holders. [AllocateNumber] is that rule for an
// implementation to call with its counter, its highest number and its
// lookup of the first free one; a full range is [ErrEndpointsExhausted],
// and endpointtest.RunStore checks an implementation against the whole
// contract.
//
// The one case the counter restarts is a factory reset: [Store.EraseEndpoints]
// drops every record and puts the counter back to the first bridged number,
// so the node that comes back numbers as a fresh install does. Mirrors
// matter.js ServerEndpointStores.ts erase (:63-80): storage.clearAll(), a
// fresh holder map, #nextNumber = 1, then load. A removal never rewinds it.
type Store interface {
	// GetEndpoint returns the record for key, or [ErrNotFound].
	GetEndpoint(ctx context.Context, key SourceKey) (Record, error)
	// UpsertEndpointAssigning writes rec, allocating a fresh endpoint id
	// when rec.EndpointID is 0, and returns the effective id.
	UpsertEndpointAssigning(ctx context.Context, rec Record) (datatype.EndpointNumber, error)
	// ListEndpoints returns every record in scope, ascending by endpoint
	// id. An empty scope means "every scope".
	ListEndpoints(ctx context.Context, scope string) ([]Record, error)
	// RemoveEndpoint deletes the record for key. Idempotent: a missing
	// row is not an error, because an owner's removals do not
	// coordinate with each other.
	RemoveEndpoint(ctx context.Context, key SourceKey) error
	// EraseEndpoints deletes every record in every scope and restarts the
	// allocation counter at the first bridged number (2), atomically: the
	// factory reset's erase (node.Node.FactoryReset), never a removal.
	EraseEndpoints(ctx context.Context) error
}

// DeviceKey names the physical device a bridged endpoint belongs to: the
// endpoints whose [Spec.DeviceKey] is equal are one device's, and a
// device-level operation — raising its ConfigurationVersion
// (bridge.Bridge.IncreaseConfigurationVersion), its reachability
// ([Topology.Device]) — reaches all of them at once.
//
// It is opaque and never rendered: two keys are compared with ==, and
// nothing of a key reaches the wire, a log line or the store — the host's
// device vocabulary stays the host's (review E17, findings 128 and 60).
// matter.js has no counterpart: it addresses a bridged device by its
// endpoint. The zero DeviceKey names no device; the [Assembler] gives an
// endpoint without one a key of its own, its [Spec.StableKey], so it is a
// device by itself. Build one with [DeviceKeyOf].
type DeviceKey struct{ k any }

// DeviceKeyOf is the DeviceKey of the host's comparable value k — a
// string, a struct of scalars, the host's own key type. Two keys are equal
// when their values are of one dynamic type and equal, so
// DeviceKeyOf(StringKey("a")) equals the key the assembler gives an
// endpoint whose StableKey is StringKey("a"). A value of an interface type
// whose dynamic value cannot be compared panics on the first comparison,
// as a map key does.
func DeviceKeyOf[K comparable](k K) DeviceKey { return DeviceKey{k: k} }

// IsZero reports whether d names no device.
func (d DeviceKey) IsZero() bool { return d.k == nil }

// deviceKeyFor is the key of an endpoint built from spec: its own, else
// one of its StableKey.
func deviceKeyFor(spec *Spec) DeviceKey {
	if !spec.DeviceKey.IsZero() {
		return spec.DeviceKey
	}
	if spec.StableKey == nil {
		return DeviceKey{}
	}
	return DeviceKeyOf(spec.StableKey)
}
