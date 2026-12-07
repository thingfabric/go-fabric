// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package specserver_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
)

// TestHostHandlersBehindInvokeHeldAdmitOnce (decision 177, superseded by
// decision 339): a server that runs a second set of host handlers from its
// own logic, behind [specserver.InvokeHeld], lets a handler registered there
// answer. The request is held once, by the gate in front of the server
// ([specserver.CheckRequest], endpoint.TopologyDispatcher): a misfit of a command
// that states no refusal is logged once, a stated refusal is answered
// there; InvokeHeld, HostHandlers.Invoke and MatterInvoke themselves are
// local calls and neither log nor refuse.
func TestHostHandlersBehindInvokeHeldAdmitOnce(t *testing.T) {
	var hooks specserver.HostHandlers
	own := 0
	srv, err := specserver.New(handCluster(), specserver.Selection{}, specserver.Config{Handlers: map[datatype.CommandID]specserver.CommandHandler{
		0: func(context.Context, any) (any, error) { return nil, nil },
		1: func(ctx context.Context, fields any) (any, error) {
			if resp, handled, err := hooks.Invoke(ctx, 1, fields); handled {
				return resp, err
			}
			own++
			return nil, nil
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	field := 0
	if err := hooks.Register(srv.Elements, 1, func(context.Context, any) (any, error) { field++; return nil, nil }); err != nil {
		t.Fatal(err)
	}
	held := specserver.NewSelfHeld(srv)

	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(prev)

	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	misfit := handReq{Level: 101}
	if _, err := wireInvokeHeld(ctx, srv, &held, 1, misfit); err != nil || field != 1 || own != 0 {
		t.Errorf("behind InvokeHeld: %v, field handler %d, own logic %d; want the field's handler alone", err, field, own)
	}
	if n := strings.Count(logged.String(), "command=Logged"); n != 1 {
		t.Errorf("the misfit was logged %d times over the wire, want once:\n%s", n, logged.String())
	}
	// Local calls: nothing is held, nothing logged.
	if _, err := specserver.InvokeHeld(ctx, &held, 1, misfit); err != nil || field != 2 {
		t.Errorf("InvokeHeld, local: %v, field handler %d", err, field)
	}
	if _, handled, err := hooks.Invoke(ctx, 1, misfit); !handled || err != nil || field != 3 {
		t.Errorf("HostHandlers.Invoke, local: handled %t, %v, field handler %d", handled, err, field)
	}
	if _, err := srv.MatterInvoke(ctx, 0, misfit); err != nil {
		t.Errorf("MatterInvoke of a stated refusal, local: %v; want the handler", err)
	}
	if n := strings.Count(logged.String(), "command=Logged"); n != 1 {
		t.Errorf("local calls logged the misfit: %d in all, want 1", n)
	}
	// Over the wire, the stated refusal is answered before the server.
	if _, err := wireInvokeHeld(ctx, srv, &held, 0, misfit); statusOf(err) != im.StatusConstraintError {
		t.Errorf("a stated refusal over the wire: %v, want CONSTRAINT_ERROR", err)
	}
}
