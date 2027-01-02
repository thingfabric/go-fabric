// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"context"
	"fmt"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// Wrapper holds the server of a generated typed server (<cluster>def.Server
// embeds it): any [contract.ClusterServer] of the cluster, the generated
// [Server] or a self-held one, and the queue its asynchronous callbacks
// run on. It exposes the server and nothing else — the typed server is not
// a contract.ClusterServer and cannot be mounted by mistake. Mount the
// underlying server, not the typed one. A typed server is bound to its
// server by the device that serves it (device.ServerOf and the accessor
// of each declared cluster), never by the host: the binding checks that
// the server serves the typed server's cluster ([ErrWrongCluster]).
type Wrapper struct {
	srv   contract.ClusterServer
	queue Queue
}

// Queue runs the callbacks handed to it one after the other, in the order
// they were handed, on a goroutine its owner starts and stops: a device's
// (device.Device), for the `…Async` variants of the typed server's
// callbacks. fn takes a context with the values of ctx, which ends when the owner
// gives up waiting for it. Enqueue never blocks and never runs fn on the caller's
// goroutine; a queue that is not running drops fn.
type Queue interface {
	Enqueue(ctx context.Context, fn func(ctx context.Context))
}

// Typed is a generated typed server (*<cluster>def.Server): the cluster it
// types, and the [Wrapper] it embeds. Its unexported method keeps a type
// that does not embed a Wrapper out; it is meant for the generated
// servers, which device.ServerOf takes as the type of the server it
// returns.
type Typed interface {
	// ClusterID is the cluster the typed server types.
	ClusterID() datatype.ClusterID
	wrapper() *Wrapper
}

// wrapper implements [Typed] for the generated server that embeds w.
//
//nolint:unused // called through Typed by bind; the linter does not follow the promotion into the generated servers
func (w *Wrapper) wrapper() *Wrapper { return w }

func init() { wrapseam.Bind = bind }

// bind binds typed to srv and its asynchronous callbacks to queue (a
// [Queue], nil for none): [ErrWrongCluster], and nothing bound, for a
// server of another cluster (internal/wrapseam.Bind).
func bind(typed any, srv contract.ClusterServer, queue any) error {
	t, ok := typed.(Typed)
	if !ok {
		panic(fmt.Sprintf("specserver: %T is no generated typed server", typed))
	}
	if got := srv.MatterDescribe().ID; got != t.ClusterID() {
		return fmt.Errorf("%w: a server of cluster 0x%04X for the typed server of cluster 0x%04X", ErrWrongCluster, got, t.ClusterID())
	}
	q, _ := queue.(Queue)
	w := t.wrapper()
	w.srv, w.queue = srv, q
	return nil
}

// Underlying returns the server the wrapper holds.
func (w Wrapper) Underlying() contract.ClusterServer { return w.srv }
