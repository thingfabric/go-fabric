// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/mdns"
)

// refusingAdvertiser refuses every record while err is set, and counts what it
// was asked to withdraw.
type refusingAdvertiser struct {
	*mdns.Noop

	mu        sync.Mutex
	err       error
	attempts  int
	withdrawn []string
}

func (a *refusingAdvertiser) Enabled() bool { return true }

func (a *refusingAdvertiser) refuse(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.err = err
}

func (a *refusingAdvertiser) tried() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts
}

func (a *refusingAdvertiser) Publish(ctx context.Context, svc mdns.Service, event mdns.BroadcastEvent) error {
	a.mu.Lock()
	a.attempts++
	err := a.err
	a.mu.Unlock()
	if err != nil {
		return err
	}
	return a.Noop.Publish(ctx, svc, event)
}

func (a *refusingAdvertiser) Withdraw(ctx context.Context, instance, serviceType string) error {
	a.mu.Lock()
	a.withdrawn = append(a.withdrawn, serviceType)
	a.mu.Unlock()
	return a.Noop.Withdraw(ctx, instance, serviceType)
}

// warnCount counts the Warn records of one message.
type warnCount struct {
	msg string
	mu  sync.Mutex
	n   int
}

func (h *warnCount) Enabled(context.Context, slog.Level) bool { return true }
func (h *warnCount) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h *warnCount) WithGroup(string) slog.Handler            { return h }

func (h *warnCount) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn && r.Message == h.msg {
		h.mu.Lock()
		h.n++
		h.mu.Unlock()
	}
	return nil
}

func (h *warnCount) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func hasCode(fs []controller.MDNSFinding, code string) bool {
	return slices.ContainsFunc(fs, func(f controller.MDNSFinding) bool { return f.Code == code })
}

// startupCode is the diagnosis of the newest startup report.
func startupCode(t *testing.T, c *controller.Controller) diagreport.Code {
	t.Helper()
	r, err := c.DiagnoseStartup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range r.Findings {
		f := &r.Findings[i]
		if f.Probe == diagreport.ProbePublication && !f.OK {
			return f.Diagnosis.Code
		}
	}
	return ""
}

// TestControllerStartsWithoutItsRecords: an advertiser that refuses the records
// keeps no controller from starting, whatever it serves. It is said once for each
// reason and stands in the diagnostics until the advertiser takes the records,
// which the controller offers again after growing pauses.
func TestControllerStartsWithoutItsRecords(t *testing.T) {
	t.Parallel()
	portTaken := errors.New("bind udp4 and udp6 port 5353: address already in use")
	for name, edit := range map[string]func(*controller.Config){
		"plain":         func(*controller.Config) {},
		"with a camera": func(cfg *controller.Config) { cfg.Camera = &controller.CameraConfig{} },
		"with the commissioner record": func(cfg *controller.Config) {
			cfg.Advertise = &controller.Advertise{Name: "controller"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
			adv := &refusingAdvertiser{Noop: mdns.NewNoop(), err: portTaken}
			warns := &warnCount{msg: "matter.mdns.publish"}
			cfg := config(openDB(t))
			cfg.Advertiser, cfg.Clock, cfg.Logger = adv, clk, slog.New(warns)
			edit(&cfg)
			c, err := controller.New(ctx, cfg)
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			records := 1
			if cfg.Advertise != nil {
				records = 2
			}
			advance := func(d time.Duration) {
				for range d / time.Second {
					clk.Advance(time.Second)
				}
			}
			if got := startupCode(t, c); got != diagreport.CodeMDNSPortUnavailable || !hasCode(c.DiagnoseMDNS(), mdns.CodeNotPublished) {
				t.Errorf("startup finding %q, findings %+v", got, c.DiagnoseMDNS())
			}
			started := adv.tried()
			advance(time.Hour)
			if n := adv.tried() - started; n < 4*records || n > 12*records {
				t.Errorf("%d attempts in an hour for %d records, want growing pauses", n, records)
			}
			if got := warns.count(); got != records {
				t.Errorf("%d warnings of one reason, want %d", got, records)
			}
			adv.refuse(errors.New("no permission"))
			advance(time.Hour)
			if got := warns.count(); got != 2*records {
				t.Errorf("%d warnings of two reasons, want %d", got, 2*records)
			}
			adv.refuse(nil)
			advance(time.Hour)
			if got := len(adv.Active()); got != records {
				t.Errorf("%d records published once the advertiser takes them, want %d", got, records)
			}
			if got := startupCode(t, c); got != "" || hasCode(c.DiagnoseMDNS(), mdns.CodeNotPublished) {
				t.Errorf("the finding %q stays after the publication", got)
			}
			if err := c.Close(ctx); err != nil {
				t.Fatal(err)
			}
			if got := len(adv.withdrawn); got != records || len(adv.Active()) != 0 {
				t.Errorf("withdrawn %v, %d records left", adv.withdrawn, len(adv.Active()))
			}
		})
	}
}

// TestCloseEndsTheRetries: Close of a controller whose record was never taken
// withdraws nothing and offers it no more.
func TestCloseEndsTheRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	adv := &refusingAdvertiser{Noop: mdns.NewNoop(), err: errors.New("refused")}
	cfg := config(openDB(t))
	cfg.Advertiser, cfg.Clock = adv, clk
	c, err := controller.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Close(ctx); err != nil {
		t.Fatal(err)
	}
	tried := adv.tried()
	adv.refuse(nil)
	clk.Advance(2 * time.Hour)
	if adv.tried() != tried || len(adv.withdrawn) != 0 || len(adv.Active()) != 0 {
		t.Errorf("%d attempts after Close, withdrawn %v, active %v", adv.tried()-tried, adv.withdrawn, adv.Active())
	}
}

// heldAdvertiser refuses the first record and holds the second attempt until it
// is released, whatever its context says.
type heldAdvertiser struct {
	refusingAdvertiser
	held, release chan struct{}
}

func (a *heldAdvertiser) Publish(ctx context.Context, svc mdns.Service, event mdns.BroadcastEvent) error {
	if a.tried() > 0 {
		close(a.held)
		<-a.release
		a.refuse(nil)
	}
	return a.refusingAdvertiser.Publish(ctx, svc, event)
}

// TestCloseDuringAnAttempt: Close waits for an attempt under way within its
// context, and a record published after that is taken back.
func TestCloseDuringAnAttempt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := clocktest.New(time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC))
	adv := &heldAdvertiser{
		refusingAdvertiser: refusingAdvertiser{Noop: mdns.NewNoop(), err: errors.New("refused")},
		held:               make(chan struct{}), release: make(chan struct{}),
	}
	cfg := config(openDB(t))
	cfg.Advertiser, cfg.Clock = adv, clk
	c, err := controller.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	attempted := make(chan struct{})
	go func() {
		defer close(attempted)
		clk.Advance(time.Minute)
	}()
	<-adv.held
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.Close(ended); !errors.Is(err, context.Canceled) {
		t.Errorf("Close = %v, want its context's end", err)
	}
	close(adv.release)
	<-attempted
	if got := adv.Active(); len(got) != 0 {
		t.Errorf("%d records left by an attempt that outlived Close", len(got))
	}
}
