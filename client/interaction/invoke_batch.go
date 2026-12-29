// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/tracing"
)

// ErrNoCommands is an [Interaction.InvokeBatch] of no command — matter.js
// Invoke's MalformedRequestError "Invocation requires at least one
// command" (packages/protocol/src/action/request/Invoke.ts:120-122 at
// 2fc8945be).
var ErrNoCommands = errors.New("interaction: an invoke needs at least one command")

// CommandRequest is one command of an [Interaction.InvokeBatch]: the
// endpoint it goes to and its request — a generated <Command>Request, or a
// [spec.CustomRequest] — which names the cluster and the command, so the
// path is derived ([CommandRequest.Path]) and cannot name another command
// than the payload's.
type CommandRequest struct {
	Endpoint datatype.EndpointNumber
	Request  spec.RequestPayload
}

// Path is the command path r is invoked on: its endpoint, and the cluster
// and command its request names; without a request, the endpoint alone.
func (r CommandRequest) Path() im.ConcreteCommandPath {
	if r.Request == nil {
		return im.ConcreteCommandPath{Endpoint: r.Endpoint}
	}
	cluster, command := r.Request.RequestCommand()
	return im.ConcreteCommandPath{Endpoint: r.Endpoint, Cluster: cluster, Command: command}
}

// InvokeBatch invokes cmds on the peer and returns one [Result] per
// command, in the order of cmds. A command's own status — a
// CommandStatusIB other than Success, or NoCommandResponse for a command
// the peer answered nothing for — is its Result's Status, no error; the
// error is the exchange layer's, of every batch that failed, and every
// command of a failed batch has that batch's error as its Result's Err —
// a Result is read only when its Err is nil. With opts.SuppressResponse
// no answer comes back: the Results are nil.
//
// The commands go in batches of at most maxPaths (the peer's
// MaxPathsPerInvoke; at least 1), each on an exchange of its own, the
// batches in parallel — matter.js ClientInteraction.invoke and
// #invokeWithSplitting (packages/protocol/src/action/client/ClientInteraction.ts:676-747
// at 2fc8945be; a batch size below one is an error, :684-686). A batch of
// several commands numbers them with a CommandRef and matches the
// responses by it; a batch of one sends no CommandRef and takes the
// responses by position (:529-536, :557); a response for no command of the batch
// is dropped, and a command without a response is NoCommandResponse
// (:638-667). The batching of single commands across one batch window
// (#invokeWithBatching) is [Interaction.Invoke]'s, no part of it: the
// caller's batch is the batch.
//
// With a tracer the call is one matter.im.invoke client span over every
// batch; the exchange's attributes only when the commands go as one
// batch.
func (c *Interaction) InvokeBatch(ctx context.Context, cmds []CommandRequest, maxPaths int, opts InvokeOptions) (_ []Result, err error) {
	ctx, sp := c.trace().Start(ctx, contract.SpanIMInvoke, contract.SpanClient)
	defer func() { endClient(sp, err) }()
	if sp.Recording() {
		sp.SetAttributes(
			slog.Int(contract.TracePaths, len(cmds)),
			slog.Bool(contract.TraceSuppressResponse, opts.SuppressResponse),
		)
		if len(cmds) == 1 {
			traceCommandPath(sp, cmds[0].Path())
		}
	}
	if len(cmds) == 0 {
		return nil, ErrNoCommands
	}
	if maxPaths < 1 {
		return nil, fmt.Errorf("interaction: a limit of %d paths leaves no room for a command", maxPaths)
	}
	// The inference covers the whole request before it is split, so every
	// part carries it (ClientInteraction.ts:726-745).
	paths := make([]im.ConcreteCommandPath, len(cmds))
	for i, cmd := range cmds {
		if cmd.Request == nil {
			return nil, fmt.Errorf("%w: command %d has no request", ErrNoCommands, i)
		}
		if err := spec.CheckRequest(cmd.Request); err != nil {
			return nil, fmt.Errorf("command %d: %w", i, err)
		}
		paths[i] = cmd.Path()
	}
	opts = opts.inferLargeMessage(PeerVersion(c.Session()), paths...)
	// One batch is one exchange, whose attributes the span takes; several
	// run in parallel and leave them off.
	batchSpan := sp
	if len(cmds) > maxPaths {
		batchSpan = tracing.Span{}
	}
	results := make([]Result, len(cmds))
	var wg sync.WaitGroup
	var mu sync.Mutex
	var errs []error
	for start := 0; start < len(cmds); start += maxPaths {
		end := min(start+maxPaths, len(cmds))
		wg.Go(func() {
			refs := make([]uint16, end-start)
			for i := range refs {
				refs[i] = uint16(start + i) //nolint:gosec // a batch holds at most MaxPathsPerInvoke commands
			}
			answered := make([]bool, end-start)
			err := c.invokeBatch(ctx, batchSpan, cmds[start:end], refs, results[start:end], answered, opts)
			for i, ok := range answered {
				switch {
				case ok || opts.SuppressResponse:
				case err != nil:
					results[start+i] = Result{Err: err}
				default:
					results[start+i] = Result{Status: contract.StatusNoCommandResponse}
				}
			}
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if opts.SuppressResponse {
		results = nil
	}
	if len(errs) > 0 {
		return results, fmt.Errorf("interaction: not every part of the invoke succeeded: %w", errors.Join(errs...))
	}
	return results, nil
}

// invokeBatch sends one batch — cmds, numbered by refs when it holds
// several — and fills out with the Result of every command the peer
// answered, marking it in answered; a batch of one goes without its
// CommandRef and takes the answer by position (ClientInteraction.ts:529-536, :557).
//
// sp is the span the batch's exchange attributes go on ([Interaction.exchangeInvoke]).
func (c *Interaction) invokeBatch(ctx context.Context, sp tracing.Span, cmds []CommandRequest, refs []uint16, out []Result, answered []bool, opts InvokeOptions) error {
	multiple := len(cmds) > 1
	invokes := make([]im.CommandInvocation, len(cmds))
	index := make(map[uint16]int, len(cmds))
	for i, cmd := range cmds {
		invokes[i] = im.CommandInvocation{Path: cmd.Path(), Fields: cmd.Request}
		if multiple {
			invokes[i].CommandRef, invokes[i].HasCommandRef = refs[i], true
			index[refs[i]] = i
		}
	}
	entries, err := c.exchangeInvoke(ctx, sp, invokes, opts)
	if err != nil || opts.SuppressResponse {
		return err
	}
	for _, e := range entries {
		i := 0
		if multiple {
			var ok bool
			i, ok = index[e.CommandRef]
			if !e.HasCommandRef || !ok {
				c.log.WarnContext(ctx, "matter.controller.interaction.invoke_response_discarded",
					slog.Uint64("endpoint", uint64(e.Path.Endpoint)), slog.Uint64("cluster", uint64(e.Path.Cluster)), slog.Uint64("command", uint64(e.Path.Command)))
				continue
			}
		}
		if answered[i] {
			continue
		}
		out[i], answered[i] = resultOf(e), true
	}
	return nil
}
