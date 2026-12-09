// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package closecheck guards the part of ADR 0026 principle 5 a syntax
// tree can see beyond script/quiescecheck: a type that starts goroutines
// and has a Close takes a context in it, so its owner bounds the wait for
// that work (ADR 0036 decision 4, amended into ADR 0026 on 2026-12-07).
//
// The decision's full sentence — every type with a Close takes a context
// — does not hold for the tree: measured on 2026-12-09 with this walk, of
// the 80 types with a Close, 10 take a context, 48 take none and start no
// goroutine in a method, 22 take none and start one. The guard holds the
// narrower rule over the last group instead, per named type
// and syntactic (go/parser): a type one of whose methods contains a go
// statement (in a function literal included) and that declares a Close
// without a context.Context parameter is an entry of [exceptions]. The
// list may only shrink: a new type fails, and so does an entry that no
// longer starts a goroutine or whose Close took a context. A goroutine
// started by a constructor without a receiver is not seen.
//
// The walk covers the module's non-test files outside examples/, script/,
// notes/, docs/ and hidden directories, the nested modules included;
// package main is exempt.
package closecheck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// repoRoot is the module root, two levels above this package.
const repoRoot = "../.."

// skippedTop are the top-level directories the guard does not judge.
var skippedTop = map[string]bool{"examples": true, "script": true, "notes": true, "docs": true}

// exceptions are the types, keyed "dir.Type", that start goroutines and
// have a Close without a context, with the reason each may. Each reason
// was read on 2026-12-09 (follow-up fu-closecheck) and names the
// mechanism; one that says "not fixed" records a Close that does not wait
// for every goroutine, kept until its fix is decided.
var exceptions = map[string]string{
	"binding.Manager":                      "waits for the worker, the Connect calls and the releases on wg (binding/manager.go:643); the Connects end on the life Close cancels (:635), the releases run p.Disconnect; a blocking OnEstablished/OnRemoved handler is the host's (documented: not to be called from a handler)",
	"ble/bluez.peripheral":                 "waits for the dispatcher (<-p.dispatched, ble/bluez/peripheral_linux.go:328) and every readvertise/followAdapter (p.readvertising.Wait, :325); its bus calls run under peripheralTimeout; Close() error is the io.Closer a host asserts on the returned contract.GATTPeripheral",
	"ble/esphome.Central":                  "cancels the life and waits for the discovery loop and every proxy run on wg (ble/esphome/central.go:278-279)",
	"ble/esphome/esphometest.Proxy":        "test double: closes the listener and the clients and waits for accept, serve, advertise and the slot watchers on wg (ble/esphome/esphometest/esphometest.go:216)",
	"bridge/bridgetest.Commissioner":       "test double: stops the serve and waits for it (<-c.served, bridge/bridgetest/commissioner.go:304); every inner close is bounded by closeTimeout (:285)",
	"client/discovery.Service":             "waits for its resolution (client/discovery/service.go:289) and its AddressChanges streams, which end on the close (s.streams.Wait, :293); a Changes watcher and a connection attempt's settle (status.go:107, :240) belong to the caller's ctx and the cache's loop, which Names.Close ends",
	"client/exchange.Manager":              "Close is Shutdown without a bound (client/exchange/manager.go:750-753); the bounded form is Shutdown(ctx) (:761); Close stays for the exchange.Channel port's Close() error (controller/ble/channel.go), which has no context",
	"client/interaction.Interaction":       "waits for every exchange (c.inflight.Wait, client/interaction/interaction.go:245) but not for the sustained subscriptions' loops it closes (sustained.go:324), as matter.js, whose ClientInteraction.close awaits its interactions, not the sustained loops (ClientInteraction.ts:286-316, :297-299)",
	"client/interaction.Subscription":      "Close signals and returns; a sustained subscription's end runs on a goroutine (client/interaction/subscriptions.go:490) that waits for its loop, then calls the request's Closed; Done (:393) is the wait. As matter.js, whose ClientSubscription.close returns without awaiting the end (ClientSubscription.ts:65-97, :81-87); waiting would deadlock a close from the loop's own goroutine (ActiveChanged, sustained.go:343-345) or from a Closed callback (subscriptions.go:483-486)",
	"cluster/core.Identify":                "waits for the countdown's goroutine (endRun, cluster/core/identify.go:248); the stop it reports to the host runs on a goroutine it does not wait for, by design (:232-234) — MatterClose(ctx) (:293) is the lifecycle form",
	"controller/ble.Channel":               "waits for its session's watcher (<-c.watched, controller/ble/channel.go:713), which ends with the channel's life, and a renegotiation in flight (:715), whose handshake runs under that life; Close() error is the exchange.Channel port",
	"controller/commissioner.Commissioner": "starts no goroutine Close owns: establishOverChannel waits for its channel watcher (<-watched, controller/commissioner/commissioner.go:523), and the session watcher it leaves (:546-551) ends with the session it returned (s.Closing) or its channel",
	"controller/dcl.CertificateStore":      "its only go statement is a fan-out joined within the call (controller/dcl/revocation.go:315); Close cancels the periodic update and awaits it (certstore.go:246-249)",
	"controller/internal/updates.Manager":  "waits for the announcements, the timer work and the saves (controller/internal/updates/manager.go:648-649); the event delivery goroutine (observe.go:69) is not waited for by design — an observer may close the manager from its callback (:91-93)",
	"controller/topology.Service":          "cancels the reads (life) and waits for every refresh, timer rebuild and read worker on work (controller/topology/service.go:664), the workers counted when they start (:516)",
	"fabrictest.Controller":                "test harness: the close runs under Site.Run bounded by closeTimeout (fabrictest/controller.go:362, :370) and waits for the serve (<-st.served, :439)",
	"fabrictest.Site":                      "test harness: runs every host's close in turn (fabrictest/site.go:272), each bounded by closeTimeout; Run's goroutine (:710) is Run's, which cancels fn's context when it gives up",
	"im/subscription.Manager":              "Close(id) ends one subscription, not the manager (im/subscription/manager.go:536); the lifecycle is Start/Stop, and Stop waits for the run and the ticks on wg (:342)",
	"transport/tcp.Conn":                   "Close only signals because a handler may close its own connection (transport/tcp/conn.go:284-287); the bounded wait is Wait(ctx) (:297), which the Listener runs for the connections it accepted; Close() error is the exchange.Channel port",
	"transport/tcp.Listener":               "Close only signals because it runs on Serve's cancel and from handlers (transport/tcp/listener.go:405-410); the bounded wait is WaitIdle(ctx) (:411)",
	"transport/udp.Listener":               "Close only shuts the socket (transport/udp/listener.go:415) and runs on Serve's cancel; the bounded wait for the dispatch goroutines is WaitIdle(ctx) (:359)",
}

// facts is what the walk finds about one named type.
type facts struct {
	starts     bool // a method contains a go statement
	closeNoCtx bool // declares Close without a context.Context parameter
}

// analyze walks root and returns the facts per "dir.Type".
func analyze(root string, skip map[string]bool) (map[string]*facts, error) {
	out := map[string]*facts{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel != "." && (skip[strings.SplitN(rel, "/", 2)[0]] || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if f.Name.Name == "main" {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			recv := receiver(fd)
			if recv == "" {
				continue
			}
			key := dir + "." + recv
			fa := out[key]
			if fa == nil {
				fa = &facts{}
				out[key] = fa
			}
			if fd.Name.Name == "Close" && !takesContext(fd) {
				fa.closeNoCtx = true
			}
			if fd.Body != nil {
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if _, ok := n.(*ast.GoStmt); ok {
						fa.starts = true
					}
					return true
				})
			}
		}
		return nil
	})
	return out, err
}

// receiver is the name of fd's receiver type, "" for a function.
func receiver(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return ""
	}
	t := fd.Recv.List[0].Type
	if s, ok := t.(*ast.StarExpr); ok {
		t = s.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	if id, ok := t.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// takesContext reports whether a parameter of fd is a context.Context.
func takesContext(fd *ast.FuncDecl) bool {
	for _, p := range fd.Type.Params.List {
		if sel, ok := p.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Context" {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "context" {
				return true
			}
		}
	}
	return false
}

// violations returns the types that break the rule without an entry, and
// the entries that no longer apply.
func violations(types map[string]*facts, exc map[string]string) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(types)) {
		f := types[k]
		if f.starts && f.closeNoCtx {
			if _, ok := exc[k]; !ok {
				out = append(out, k+" starts goroutines and its Close takes no context: take one and wait for the work until it ends (ADR 0036 decision 4)")
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(exc)) {
		if f := types[k]; f == nil || !f.starts || !f.closeNoCtx {
			out = append(out, k+" is an exception but no longer needs one: delete the entry")
		}
	}
	return out
}

// TestCloseTakesAContext holds the module to the rule and the exceptions
// to the tree.
func TestCloseTakesAContext(t *testing.T) {
	t.Parallel()
	types, err := analyze(repoRoot, skippedTop)
	if err != nil {
		t.Fatal(err)
	}
	closers := 0
	for _, f := range types {
		if f.closeNoCtx {
			closers++
		}
	}
	if len(types) < 500 || closers < 30 {
		t.Fatalf("%d types, %d with a Close without a context: the walk broke", len(types), closers)
	}
	for _, v := range violations(types, exceptions) {
		t.Error(v)
	}
}

// TestTheGuardSeesAnUnboundedClose holds the rule to the fixture under
// testdata/fixture: a type that starts a goroutine in a function literal
// and closes without a context is flagged; one whose Close takes a
// context, one that starts no goroutine and a function's goroutine are
// not; a stale entry is reported.
func TestTheGuardSeesAnUnboundedClose(t *testing.T) {
	t.Parallel()
	types, err := analyze("testdata", nil)
	if err != nil {
		t.Fatal(err)
	}
	got := violations(types, map[string]string{"fixture.Bounded": "stale"})
	want := []string{
		"fixture.Unbounded starts goroutines and its Close takes no context: take one and wait for the work until it ends (ADR 0036 decision 4)",
		"fixture.Bounded is an exception but no longer needs one: delete the entry",
	}
	if !slices.Equal(got, want) {
		t.Errorf("violations %q, want %q", got, want)
	}
}
