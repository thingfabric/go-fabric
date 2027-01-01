// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package closecheck guards the part of ADR 0026 principle 5 a syntax
// tree can see beyond script/quiescecheck: a type that starts goroutines
// and has a Close takes a context in it, so its owner bounds the wait for
// that work (ADR 0036 decision 4).
//
// The decision's full sentence — every type with a Close takes a context
// — does not hold for the tree: many types whose methods start no
// goroutine have a Close without one. The guard holds the
// narrower rule over the types that start one, per named type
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
// names the mechanism.
var exceptions = map[string]string{
	"binding.Manager":                      "waits for the worker, the Connect calls and the releases on wg (binding/manager.go); the Connects end on the life Close cancels, the releases run p.Disconnect; a blocking OnEstablished/OnRemoved handler is the host's (documented: not to be called from a handler)",
	"ble/bluez.lastingBus":                 "ends the life and closes the connection (ble/bluez/lasting_linux.go); run, which follows the connections, ends by the life and then closes the signal channel, and the radios, whose bus this is, wait in their Close for the dispatcher that reads it. A query for the adapter under way on a new connection is cancelled and not waited for",
	"ble/bluez.peripheral":                 "waits for the dispatcher (<-p.dispatched, ble/bluez/peripheral_linux.go) and every readvertise/followAdapter (p.readvertising.Wait); its bus calls run under peripheralTimeout; Close() error is the io.Closer a host asserts on the returned contract.GATTPeripheral",
	"ble/esphome.Central":                  "cancels the life and waits for the discovery loop and every proxy run on wg (ble/esphome/central.go)",
	"ble/esphome/esphometest.Proxy":        "test double: closes the listener and the clients and waits for accept, serve, advertise and the slot watchers on wg (ble/esphome/esphometest/esphometest.go)",
	"bridge/bridgetest.Commissioner":       "test double: stops the serve and waits for it (<-c.served, bridge/bridgetest/commissioner.go); every inner close is bounded by closeTimeout",
	"client/discovery.Service":             "waits for its resolution (client/discovery/service.go) and its AddressChanges streams, which end on the close (s.streams.Wait, service.go); a Changes watcher (status.go) belongs to the caller's ctx and ends with the cache too",
	"client/exchange.Session":              "waits for its exchanges for farewellSendTimeout at most (bounded, client/exchange/session.go); one held in a send on a TCP connection ends with that send, at the latest when the connection closes",
	"client/interaction.Interaction":       "waits for every exchange (c.inflight.Wait, client/interaction/interaction.go) but not for the sustained subscriptions' loops it closes (sustained.go), as matter.js, whose ClientInteraction.close awaits its interactions, not the sustained loops (ClientInteraction.ts:286-316, :297-299)",
	"client/interaction.Subscription":      "Close signals and returns; a sustained subscription's end runs on a goroutine (client/interaction/subscriptions.go) that waits for its loop, then calls the request's Closed; Done (subscriptions.go) is the wait. As matter.js, whose ClientSubscription.close returns without awaiting the end (ClientSubscription.ts:65-97, :81-87); waiting would deadlock a close from the loop's own goroutine (ActiveChanged, sustained.go) or from a Closed callback (subscriptions.go)",
	"cluster/core.Identify":                "waits for the countdown's goroutine (endRun, cluster/core/identify.go); the stop it reports to the host runs on a goroutine it does not wait for, by design (identify.go) — MatterClose(ctx) (identify.go) is the lifecycle form",
	"controller/commissioner.Commissioner": "starts no goroutine Close owns: establishOverChannel waits for its channel watcher (<-watched, controller/commissioner/commissioner.go), and the session watcher it leaves ends with the session it returned (s.Closing) or its channel",
	"controller/topology.Service":          "cancels the reads (life) and waits for every refresh, timer rebuild and read worker on work (controller/topology/service.go), the workers counted when they start",
	"fabrictest.Site":                      "test harness: runs every host's close in turn (fabrictest/site.go), each bounded by closeTimeout; Run's goroutine is Run's, which cancels fn's context when it gives up",
	"im/subscription.Manager":              "Close(id) ends one subscription, not the manager (im/subscription/manager.go); the lifecycle is Start/Stop, and Stop waits for the run and the ticks on wg",
	"internal/outbox.Lane":                 "Close is the stop function of a listener, which the listener may call itself: it drops what waits and does not wait for the callback that runs; the goroutine Tell starts ends with that callback (internal/outbox/lane.go)",
	"internal/outbox.Queue":                "Close runs under its owner's lock, where it may not wait: it returns a channel that closes when the call in progress has returned, and the owner bounds that wait. The goroutine it starts tells beside a host's port that runs and ends with the queue empty, or at the port's end while the hold runs (deliverLocked, internal/outbox/outbox.go); the server whose changes it tells does not wait for it when it closes, so a listener may return after the close",
	"transport/tcp.Listener":               "Close only signals because it runs on Serve's cancel and from handlers (transport/tcp/listener.go); the bounded wait is WaitIdle(ctx)",
	"transport/udp.Listener":               "Close only shuts the socket (transport/udp/listener.go) and runs on Serve's cancel; the bounded wait for the dispatch goroutines is WaitIdle(ctx)",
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
