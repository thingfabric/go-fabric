// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package otbr

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// lostAfterDisable is a border router with a dataset that stops answering
// once its Thread interface was disabled, and an activation on it that failed.
func lostAfterDisable(t *testing.T) (*BorderRouter, *otbrtest.Server, *clocktest.Fake) {
	t.Helper()
	br, srv := newBR(t, otbrtest.Options{Active: fakeDataset(t)})
	clk := clocktest.New(time.Unix(1_700_000_000, 0))
	br.enable.clock = clk
	t.Cleanup(func() { _ = br.Close() })
	hc := br.Client().http
	orig := hc.Transport
	var cut atomic.Bool
	hc.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := orig.RoundTrip(r)
		if r.Method == http.MethodPut && r.URL.Path == "/node/state" && cut.CompareAndSwap(false, true) {
			srv.SetDown(true)
		}
		return resp, err
	})
	other := bytes.Clone(fakeDataset(t))
	other[len(other)-1] ^= 0xff
	if err := br.SetActiveDataset(context.Background(), other); err == nil {
		t.Fatal("the activation succeeded on a border router that is away")
	}
	if srv.State() != "disabled" {
		t.Fatalf("the interface is %q, want disabled", srv.State())
	}
	return br, srv, clk
}

// enables counts the enables that reached the border router.
func enables(srv *otbrtest.Server) int {
	n := 0
	for _, r := range srv.Requests() {
		if r.Method == http.MethodPut && r.Path == "/node/state" && r.Body == `"enable"` {
			n++
		}
	}
	return n
}

// attempt advances clk to the next attempt and waits for its end: the next one
// armed, or none owed any more.
func attempt(t *testing.T, br *BorderRouter, clk *clocktest.Fake) {
	t.Helper()
	armed := clk.Armed()
	if len(armed) != 1 {
		t.Fatalf("%d attempts armed, want 1", len(armed))
	}
	clk.Advance(armed[0])
	limit, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for {
		br.enable.mu.Lock()
		done := !br.enable.owed || br.enable.retry != nil
		br.enable.mu.Unlock()
		if done {
			return
		}
		if limit.Err() != nil {
			t.Fatal("the attempt does not end")
		}
		runtime.Gosched()
	}
}

// TestTheOwedEnableIsRepeated: a border router that went away between the
// disable and the enable of an activation is enabled once it answers again.
func TestTheOwedEnableIsRepeated(t *testing.T) {
	t.Parallel()
	br, srv, clk := lostAfterDisable(t)
	for range 3 {
		attempt(t, br, clk)
	}
	srv.SetDown(false)
	attempt(t, br, clk)
	if srv.State() == "disabled" {
		t.Error("the border router is left with its Thread interface disabled")
	}
	if got := clk.Armed(); len(got) != 0 {
		t.Errorf("attempts still armed after the answer: %v", got)
	}
}

// TestTheOwedEnableWaitsForAnActivation: an enable that comes due while an
// activation runs is not sent, which would have the border router refuse the
// activation's dataset; it comes due again after it.
func TestTheOwedEnableWaitsForAnActivation(t *testing.T) {
	t.Parallel()
	br, srv, clk := lostAfterDisable(t)
	srv.SetDown(false)
	before := enables(srv)
	end := br.enable.begin()
	attempt(t, br, clk)
	if got := enables(srv) - before; got != 0 {
		t.Errorf("%d enables sent while an activation ran", got)
	}
	end()
	attempt(t, br, clk)
	if got := enables(srv) - before; got != 1 || srv.State() == "disabled" {
		t.Errorf("%d enables after the activation, the interface %q; want one and an interface that is on", got, srv.State())
	}
}

// TestTheRevertEnablesTheInterface: the fail-safe's revert sends the owed
// enable at once, and tells when it is not answered.
func TestTheRevertEnablesTheInterface(t *testing.T) {
	t.Parallel()
	br, srv, clk := lostAfterDisable(t)
	if err := br.RevertActiveDataset(context.Background()); err == nil {
		t.Error("a revert the border router did not answer succeeded")
	}
	srv.SetDown(false)
	if err := br.RevertActiveDataset(context.Background()); err != nil {
		t.Fatal(err)
	}
	if srv.State() == "disabled" {
		t.Error("the revert left the Thread interface disabled")
	}
	if got := clk.Armed(); len(got) != 0 {
		t.Errorf("attempts still armed after the revert: %v", got)
	}
}

// TestWhatSettlesTheOwedEnable: an activation that succeeds enables the
// interface itself, a clear wants it off, a refusal is an answer, and Close
// ends the attempts.
func TestWhatSettlesTheOwedEnable(t *testing.T) {
	t.Parallel()
	for name, settle := range map[string]func(*BorderRouter, *otbrtest.Server, *clocktest.Fake) error{
		"activation": func(br *BorderRouter, _ *otbrtest.Server, _ *clocktest.Fake) error {
			other := bytes.Clone(fakeDataset(t))
			other[len(other)-1] ^= 0x0f
			return br.SetActiveDataset(context.Background(), other)
		},
		"clear": func(br *BorderRouter, _ *otbrtest.Server, _ *clocktest.Fake) error {
			return br.SetActiveDataset(context.Background(), nil)
		},
		"refusal": func(br *BorderRouter, srv *otbrtest.Server, clk *clocktest.Fake) error {
			srv.Fail(http.MethodPut, "/node/state", http.StatusForbidden)
			attempt(t, br, clk)
			return nil
		},
		"close": func(br *BorderRouter, _ *otbrtest.Server, _ *clocktest.Fake) error { return br.Close() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			br, srv, clk := lostAfterDisable(t)
			srv.SetDown(false)
			if err := settle(br, srv, clk); err != nil {
				t.Fatal(err)
			}
			if got := clk.Armed(); len(got) != 0 {
				t.Errorf("attempts still armed: %v", got)
			}
		})
	}
}

// TestALostDisableIsTakenBack: a disable the border router carried out but
// whose answer was lost leaves the interface off as well, so it is enabled
// again.
func TestALostDisableIsTakenBack(t *testing.T) {
	t.Parallel()
	br, srv := newBR(t, otbrtest.Options{Active: fakeDataset(t)})
	hc := br.Client().http
	orig := hc.Transport
	var lost atomic.Bool
	hc.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := orig.RoundTrip(r)
		if err == nil && r.Method == http.MethodPut && r.URL.Path == "/node/state" && lost.CompareAndSwap(false, true) {
			_ = resp.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return resp, err
	})
	other := bytes.Clone(fakeDataset(t))
	other[len(other)-1] ^= 0xff
	if err := br.SetActiveDataset(context.Background(), other); err == nil {
		t.Fatal("the activation succeeded although its disable was not answered")
	}
	if srv.State() == "disabled" {
		t.Errorf("the interface is left disabled after %d enables", enables(srv))
	}
}
