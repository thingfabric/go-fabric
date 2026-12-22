// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package wrapseam carries the one-way seam through which a typed server —
// the generated <cluster>def.Server — is bound to the cluster server it
// types: by the device's typed accessors (device.ServerOf and the accessor
// of each declared cluster), by a generated declaration's hooks, and by
// this module's tests. A host reaches a typed server through its device
// only (review finding #102): no exported function wraps an arbitrary
// server, and the binding checks that the server serves the typed
// server's cluster.
//
// Direction of the edge: package specserver installs [Bind] from its init
// (specserver.Wrapper's fields are its own); the generated cluster
// packages, package device and the tests call it through [Of].
//
// Form R: this package must not import specserver — specserver imports
// this one to install [Bind] — so the typed server and the queue pass as
// any, and [Bind] asserts them once.
package wrapseam

import (
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// Bind binds typed — a generated typed server, a specserver.Typed — to
// srv, its asynchronous callbacks to queue (a specserver.Queue, nil for
// none). It returns specserver.ErrWrongCluster, and binds nothing, when
// srv serves another cluster than typed's. A typed of another type is a
// build defect and panics. Installed by package specserver's init.
var Bind func(typed any, srv contract.ClusterServer, queue any) error

// typed is a generated typed server: the cluster it types.
type typed interface {
	ClusterID() datatype.ClusterID
}

// Of returns srv as the typed server *T, its asynchronous callbacks on
// queue (a specserver.Queue; nil for none): nil and no error for a nil
// srv, specserver.ErrWrongCluster for a server of another cluster.
func Of[T any, P interface {
	*T
	typed
}](srv contract.ClusterServer, queue any) (P, error) {
	if srv == nil {
		return nil, nil
	}
	p := P(new(T))
	if err := Bind(p, srv, queue); err != nil {
		return nil, err
	}
	return p, nil
}

// Wrap is [Of] without a queue for a test that holds a server of the
// typed server's cluster: it panics on a server of another cluster.
func Wrap[T any, P interface {
	*T
	typed
}](srv contract.ClusterServer) P {
	p, err := Of[T, P](srv, nil)
	if err != nil {
		panic(fmt.Sprintf("wrapseam.Wrap: %v", err))
	}
	return p
}
