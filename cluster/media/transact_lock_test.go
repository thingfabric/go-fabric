// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"context"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/media"
	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// reportingTransport reports the device's state through SetAttributes from
// inside Play, as a player that answers at once would.
type reportingTransport struct {
	basicTransport
	srv *media.PlaybackServer
}

func (r *reportingTransport) Play(ctx context.Context, st *mpdef.State) (mpdef.PlaybackResponse, error) {
	if err := r.srv.SetAttributes(context.Background(), mpdef.Patch{CurrentState: new(mpdef.PlaybackStateBuffering)}); err != nil {
		return mpdef.PlaybackResponse{}, err
	}
	st.CurrentState = mpdef.PlaybackStatePlaying
	return mpdef.PlaybackResponse{Status: mpdef.StatusSuccess}, nil
}

// TestPortMayCallSetAttributes (ADR 0026 principle 6): a command's port runs with the
// state lock released, so a port that calls SetAttributes does not deadlock,
// and of an attribute both change the command's value is the one committed.
func TestPortMayCallSetAttributes(t *testing.T) {
	t.Parallel()
	port := &reportingTransport{}
	srv, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: port, Initial: mpdef.State{CurrentState: mpdef.PlaybackStatePaused}})
	if err != nil {
		t.Fatal(err)
	}
	port.srv = srv
	done := make(chan error, 1)
	go func() {
		_, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdPlay, mpdef.PlayRequest{})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second): // a held lock never releases: this bound only names the failure
		t.Fatal("the server holds its state lock across the port call")
	}
	if got := srv.State(context.Background()).CurrentState; got != mpdef.PlaybackStatePlaying {
		t.Fatalf("CurrentState %d after Play, want Playing (the command wins)", got)
	}
}

// TestACommandKeepsAHostSetItDoesNotTouch: a host set made while the port
// runs stays when the command changes another attribute only.
func TestACommandKeepsAHostSetItDoesNotTouch(t *testing.T) {
	t.Parallel()
	port := &sleepingTransport{}
	srv, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: port, Initial: mpdef.State{CurrentState: mpdef.PlaybackStatePaused}})
	if err != nil {
		t.Fatal(err)
	}
	port.srv = srv
	if _, err := invoke(t, srv, mpdef.Definition(versiontest.Profile()), mpdef.CmdPlay, mpdef.PlayRequest{}); err != nil {
		t.Fatal(err)
	}
	if got := srv.State(context.Background()).CurrentState; got != mpdef.PlaybackStateBuffering {
		t.Fatalf("CurrentState %d, want the host's Buffering: Play left it alone", got)
	}
}

// sleepingTransport answers Play without a change of the state it is
// handed; the device reports its own meanwhile.
type sleepingTransport struct {
	basicTransport
	srv *media.PlaybackServer
}

func (r *sleepingTransport) Play(ctx context.Context, _ *mpdef.State) (mpdef.PlaybackResponse, error) {
	err := r.srv.SetAttributes(ctx, mpdef.Patch{CurrentState: new(mpdef.PlaybackStateBuffering)})
	return mpdef.PlaybackResponse{Status: mpdef.StatusSuccess}, err
}
