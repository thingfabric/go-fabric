// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package otbr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

// inProcess answers a request with the handler, without a socket, so a
// synctest bubble's time runs while an action is polled.
type inProcess struct{ handler http.Handler }

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	if r.Body == nil { // a server's request always has one
		r = r.Clone(r.Context())
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

// collecting is a border router of the collection flavour and its client.
func collecting(t *testing.T, opts otbrtest.Options) (*otbrtest.Server, *Client) {
	t.Helper()
	opts.Diagnostics = "collection"
	srv := otbrtest.New(opts)
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{Host: "br.example", HTTPClient: &http.Client{Transport: inProcess{srv.Config.Handler}}})
	if err != nil {
		t.Fatal(err)
	}
	return srv, c
}

func device(extAddress, record string) otbrtest.Device {
	return otbrtest.Device{ExtAddress: extAddress, Record: record}
}

// count is how often the server answered method path; a path ending in "*"
// is a prefix.
func count(srv *otbrtest.Server, method, path string) int {
	n := 0
	for _, r := range srv.Requests() {
		prefix, isPrefix := strings.CutSuffix(path, "*")
		if r.Method == method && (r.Path == path || isPrefix && strings.HasPrefix(r.Path, prefix)) {
			n++
		}
	}
	return n
}

func rloc16s(nodes []thread.DiagnosticResponse) []uint16 {
	var out []uint16
	for i := range nodes {
		if nodes[i].Rloc16 != nil {
			out = append(out, *nodes[i].Rloc16)
		}
	}
	slices.Sort(out)
	return out
}

// TestCollectDiagnosticsParityMatterJS ports matter.js
// packages/thread-br-client/test/OtbrRestCollectionDiagnosticsTest.ts:164-259
// at 2fc8945be: every device collected, one that never completes left out,
// one that stops once queried again, one record per RLOC16, records without
// one kept, a malformed member dropped alone.
func TestCollectDiagnosticsParityMatterJS(t *testing.T) {
	t.Parallel()
	const one, two = "12ac0f37d73aa693", "dae92dad730ecfd2"
	record := `{"extAddress":"` + one + `","rloc16":"0x4800"}`
	for name, tc := range map[string]struct {
		devices []otbrtest.Device
		nodes   int
		rloc16s []uint16
		check   func(thread.DiagnosticResponse) bool
	}{
		"all":            {devices: []otbrtest.Device{device(one, record), device(two, `{"extAddress":"`+two+`","rloc16":"0xe000"}`)}, nodes: 2, rloc16s: []uint16{0x4800, 0xE000}},
		"one stops":      {devices: []otbrtest.Device{device(one, record), device("deadbeefdeadbeef", "")}, nodes: 1, rloc16s: []uint16{0x4800}},
		"stops once":     {devices: []otbrtest.Device{{ExtAddress: one, Record: record, Stops: 1}}, nodes: 1, rloc16s: []uint16{0x4800}},
		"same rloc16":    {devices: []otbrtest.Device{device("aaaaaaaaaaaaaaaa", `{"rloc16":"0x4800"}`), device("bbbbbbbbbbbbbbbb", `{"rloc16":"0x4800"}`)}, nodes: 1, rloc16s: []uint16{0x4800}},
		"without rloc16": {devices: []otbrtest.Device{device("aaaaaaaaaaaaaaaa", `{"extAddress":"aaaaaaaaaaaaaaaa"}`), device("bbbbbbbbbbbbbbbb", `{"extAddress":"bbbbbbbbbbbbbbbb"}`)}, nodes: 2},
		"malformed ipv6 address": {
			devices: []otbrtest.Device{device(one, `{"extAddress":"`+one+`","rloc16":"0x4800","ipv6Addresses":["fe80::1%wpan0"]}`)}, nodes: 1, rloc16s: []uint16{0x4800},
			check: func(d thread.DiagnosticResponse) bool { return d.IPv6Addresses == nil },
		},
		"malformed extAddress": {
			devices: []otbrtest.Device{device(one, `{"extAddress":"12ac0f37d73aa6","rloc16":"0x4800"}`)}, nodes: 1, rloc16s: []uint16{0x4800},
			check: func(d thread.DiagnosticResponse) bool { return d.ExtMACAddress == nil },
		},
		// Own: a directory without devices, and one no device of which answers.
		"no devices":  {devices: []otbrtest.Device{}},
		"none answer": {devices: []otbrtest.Device{device(one, "")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, c := collecting(t, otbrtest.Options{Devices: tc.devices, ActionPolls: 2})
			synctest.Test(t, func(t *testing.T) {
				nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection)
				if err != nil {
					t.Fatal(err)
				}
				if len(nodes) != tc.nodes || !reflect.DeepEqual(rloc16s(nodes), tc.rloc16s) || tc.check != nil && !tc.check(nodes[0]) {
					t.Errorf("nodes %+v", nodes)
				}
			})
		})
	}
}

// TestCollectDiagnosticsLegacyParityMatterJS ports matter.js
// packages/thread-br-client/test/OtbrRestDiagnosticSourceTest.ts at
// 2fc8945be: the five records of the snapshot, and a border
// router without diagnostics refused before a request.
func TestCollectDiagnosticsLegacyParityMatterJS(t *testing.T) {
	t.Parallel()
	s := newStub().on("GET", "/diagnostics", 200, otbrtest.Diagnostics)
	nodes, err := s.client(t).CollectDiagnostics(t.Context(), DiagnosticsAPILegacy)
	if err != nil || len(nodes) != 5 || len(rloc16s(nodes)) != 5 || nodes[0].ExtMACAddress == nil {
		t.Errorf("%d nodes, %v", len(nodes), err)
	}
	s = newStub()
	_, err = s.client(t).CollectDiagnostics(t.Context(), DiagnosticsAPINone)
	expectCode(t, err, CodeUnsupported)
	if len(s.requests) != 0 {
		t.Errorf("requests %+v", s.requests)
	}
}

// TestCollectDiagnosticsShared ports OtbrRestCollectionDiagnosticsTest.ts:
// 261-291: two callers, one collection. A caller that gives up leaves the
// other its result; the next call collects anew.
func TestCollectDiagnosticsShared(t *testing.T) {
	t.Parallel()
	srv, c := collecting(t, otbrtest.Options{ActionPolls: 3})
	synctest.Test(t, func(t *testing.T) {
		gone, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				if nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection); err != nil || len(nodes) != 5 {
					t.Errorf("%d nodes, %v", len(nodes), err)
				}
			})
		}
		wg.Go(func() {
			if _, err := c.CollectDiagnostics(gone, DiagnosticsAPICollection); !errors.Is(err, context.Canceled) {
				t.Errorf("the caller that left: %v", err)
			}
		})
		synctest.Wait()
		leave()
		wg.Wait()
		if n := count(srv, "DELETE", "/api/diagnostics"); n != 1 {
			t.Errorf("%d collections for three callers", n)
		}
		if _, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection); err != nil {
			t.Error(err)
		}
		if n := count(srv, "DELETE", "/api/diagnostics"); n != 2 {
			t.Errorf("%d collections, want a second one after the first ended", n)
		}
	})
}

// TestCollectDiagnosticsAbandoned: the last caller to leave ends the
// collection before it returns; a call that comes while it ends waits and
// starts its own.
func TestCollectDiagnosticsAbandoned(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var s sweeps
		release := make(chan struct{})
		var running, most, abandoned atomic.Int32
		collect := func(ctx context.Context) ([]thread.DiagnosticResponse, error) {
			most.Store(max(most.Load(), running.Add(1)))
			defer running.Add(-1)
			select {
			case <-ctx.Done():
				<-release // a slow end
				abandoned.Add(1)
				return nil, ctx.Err()
			case <-time.After(time.Second):
				return []thread.DiagnosticResponse{{}}, nil
			}
		}
		first, leave := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := s.share(first, collect); !errors.Is(err, context.Canceled) {
				t.Errorf("abandoned: %v", err)
			}
			// Its own collection, not running: the caller that waits for this
			// end may have started the next one by now.
			if abandoned.Load() != 1 {
				t.Error("the last caller left before its collection ended")
			}
		})
		synctest.Wait()
		leave()
		synctest.Wait()
		wg.Go(func() {
			if nodes, err := s.share(t.Context(), collect); err != nil || len(nodes) != 1 {
				t.Errorf("%v, %v", nodes, err)
			}
		})
		impatient, give := context.WithTimeout(t.Context(), time.Millisecond)
		defer give()
		if _, err := s.share(impatient, collect); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiting for the end of another: %v", err)
		}
		close(release)
		wg.Wait()
		if most.Load() != 1 {
			t.Errorf("%d collections at once", most.Load())
		}
	})
}

// TestCollectDiagnosticsSendsOnlyItsRequests: the requests of a collection
// are the three it may change something with and reads; the client starts no
// other task.
func TestCollectDiagnosticsSendsOnlyItsRequests(t *testing.T) {
	t.Parallel()
	srv, c := collecting(t, otbrtest.Options{ActionPolls: 1})
	synctest.Test(t, func(t *testing.T) {
		if _, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection); err != nil {
			t.Fatal(err)
		}
	})
	changing := map[string]int{}
	for _, r := range srv.Requests() {
		if r.Method == http.MethodGet {
			continue
		}
		key := r.Method + " " + r.Path
		var task struct {
			Data []struct{ Type string }
		}
		if r.Body != "" {
			if err := json.Unmarshal([]byte(r.Body), &task); err != nil || len(task.Data) != 1 || r.ContentType != jsonAPI {
				t.Fatalf("request %+v, %v", r, err)
			}
			key += " " + task.Data[0].Type
		}
		changing[key]++
	}
	if want := map[string]int{
		"DELETE /api/diagnostics":                      1,
		"POST /api/actions updateDeviceCollectionTask": 1,
		"POST /api/actions getNetworkDiagnosticTask":   5,
	}; !reflect.DeepEqual(changing, want) {
		t.Errorf("changing requests %v, want %v", changing, want)
	}
	before := len(srv.Requests())
	for _, kind := range []actionKind{"", "resetNetworkDiagCounterTask", "getEnergyScanTask", "addThreadDeviceTask"} {
		if _, err := c.startAction(t.Context(), kind, nil); err == nil {
			t.Errorf("the task %q was started", kind)
		}
	}
	if n := len(srv.Requests()); n != before {
		t.Errorf("%d requests for tasks that are refused", n-before)
	}
}

// TestCollectDiagnosticsFailures: a refused DELETE is passed over; a
// discovery that cannot be started, does not end or answers nonsense ends the
// collection (OtbrRestDiagnosticSource.ts:252-278).
func TestCollectDiagnosticsFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opts   otbrtest.Options
		fail   string
		want   Code
		within time.Duration
	}{
		"clear refused":         {fail: "DELETE /api/diagnostics"},
		"discovery refused":     {fail: "POST /api/actions", want: CodeProtocol},
		"discovery not ending":  {opts: otbrtest.Options{ActionPolls: 1 << 30}, want: CodeProtocol, within: discoverTimeout + time.Second},
		"action status refused": {fail: "GET /api/actions/act-0", want: CodeProtocol},
		"no directory":          {fail: "GET /api/devices", want: CodeProtocol},
		"no results":            {fail: "GET /api/diagnostics", want: CodeProtocol},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, c := collecting(t, tc.opts)
			if method, path, ok := strings.Cut(tc.fail, " "); ok {
				srv.Fail(method, path, http.StatusInternalServerError)
			}
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection)
				if tc.want == "" {
					if err != nil || len(nodes) != 5 {
						t.Errorf("%d nodes, %v", len(nodes), err)
					}
					return
				}
				expectCode(t, err, tc.want)
				if took := time.Since(start); tc.within != 0 && (took < discoverTimeout || took > tc.within) {
					t.Errorf("ended after %s", took)
				}
			})
		})
	}
}

// TestCollectDiagnosticsBounds: at most [maxDevices] devices are queried,
// [maxConcurrent] at once, and none after [maxSweep], when the results so far
// are read.
func TestCollectDiagnosticsBounds(t *testing.T) {
	t.Parallel()
	many := make([]otbrtest.Device, 0, maxDevices+50)
	for i := range cap(many) {
		many = append(many, device(fmt.Sprintf("%016x", i), fmt.Sprintf(`{"rloc16":%d}`, i)))
	}
	silent := make([]otbrtest.Device, 1, 201)
	silent[0] = many[0]
	for i := range 200 {
		silent = append(silent, device(fmt.Sprintf("%016x", 1000+i), ""))
	}
	t.Run("devices", func(t *testing.T) {
		t.Parallel()
		srv, c := collecting(t, otbrtest.Options{Devices: many})
		synctest.Test(t, func(t *testing.T) {
			nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection)
			if err != nil || len(nodes) != maxDevices {
				t.Errorf("%d nodes, %v", len(nodes), err)
			}
		})
		if n := count(srv, "POST", "/api/actions"); n != maxDevices+1 {
			t.Errorf("%d actions", n)
		}
	})
	t.Run("time", func(t *testing.T) {
		t.Parallel()
		srv, c := collecting(t, otbrtest.Options{Devices: silent, ActionPolls: 10})
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			nodes, err := c.CollectDiagnostics(t.Context(), DiagnosticsAPICollection)
			if err != nil || len(nodes) != 1 {
				t.Errorf("%d nodes, %v", len(nodes), err)
			}
			if took := time.Since(start); took != maxSweep {
				t.Errorf("took %s, want %s", took, maxSweep)
			}
		})
		// 3 min in rounds of 5 s, each of four devices.
		if n := count(srv, "POST", "/api/actions"); n > maxConcurrent*int(maxSweep/(5*time.Second))+1 {
			t.Errorf("%d actions", n)
		}
	})
}

// TestRunActionParityMatterJS ports matter.js
// packages/thread-br-client/test/OtbrRestActionRunnerTest.ts:24-61 at
// 2fc8945be: polled until it completed, a stopped one returned at once, one
// that never ends an error of [CodeProtocol]. The id of a result is not read;
// a collection reads all results together.
func TestRunActionParityMatterJS(t *testing.T) {
	t.Parallel()
	started := `{"data":[{"id":"act-1"}]}`
	for name, tc := range map[string]struct {
		statuses []string
		status   string
		polls    int
		code     Code
	}{
		"completed": {statuses: []string{"pending", "active", "completed"}, status: "completed", polls: 3},
		"stopped":   {statuses: []string{"stopped"}, status: "stopped", polls: 1},
		"failed":    {statuses: []string{"failed"}, status: "failed", polls: 1},
		// Polls at 0, 0.5, 1 and 1.5 s: the first after the limit is the last.
		"never":              {statuses: []string{"pending"}, polls: 4, code: CodeProtocol},
		"ended at the limit": {statuses: []string{"pending", "pending", "pending", "completed"}, status: "completed", polls: 4},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			polls := 0
			c, err := NewClient(Config{Host: "br", HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPost {
					return respond(200, started), nil
				}
				if r.URL.Path != "/api/actions/act-1" || r.Header.Get("Accept") != jsonAPI {
					t.Errorf("%s with %v", r.URL.Path, r.Header)
				}
				polls++
				return respond(200, `{"data":{"id":"act-1","attributes":{"status":"`+tc.statuses[min(polls, len(tc.statuses))-1]+`"}}}`), nil
			})}})
			if err != nil {
				t.Fatal(err)
			}
			synctest.Test(t, func(t *testing.T) {
				status, err := c.runAction(t.Context(), 1250*time.Millisecond, actionGetNetworkDiagnostic, nil)
				if tc.code != "" {
					expectCode(t, err, tc.code)
				} else if err != nil || status != tc.status {
					t.Errorf("%q, %v", status, err)
				}
				if polls != tc.polls {
					t.Errorf("%d polls, want %d", polls, tc.polls)
				}
			})
		})
	}
}

// TestStartActionID: an action id becomes a part of a path, so one that would
// lead elsewhere is refused, as is an answer without one
// (OtbrRestClient.ts:586-589).
func TestStartActionID(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{}`, `{"data":[]}`, `{"data":[{}]}`, `{"data":[{"id":7}]}`, `{"data":[{"id":""}]}`, `nonsense`,
		`{"data":[{"id":"../../node/dataset/active"}]}`, `{"data":[{"id":"a?b"}]}`, `{"data":[{"id":"a#b"}]}`, `{"data":[{"id":"a%2fb"}]}`,
		`{"data":[{"id":"."}]}`, `{"data":[{"id":".."}]}`, `{"data":[{"id":"a b"}]}`, `{"data":[{"id":"a\\nb"}]}`, `{"data":[{"id":"ä"}]}`, `{"data":[{"id":"a;b"}]}`,
		`{"data":[{"id":"` + strings.Repeat("a", maxActionID+1) + `"}]}`,
	} {
		_, err := newStub().on("POST", "/api/actions", 200, body).client(t).startAction(t.Context(), actionGetNetworkDiagnostic, nil)
		if err == nil {
			t.Errorf("%s: taken", body)
			continue
		}
		expectCode(t, err, CodeProtocol)
	}
	for _, id := range []string{"7", "a.b", "...", "3F2504E0-4f89_~", strings.Repeat("a", maxActionID)} {
		if got, err := newStub().on("POST", "/api/actions", 200, `{"data":[{"id":"`+id+`"}]}`).client(t).startAction(t.Context(), actionGetNetworkDiagnostic, nil); err != nil || got != id {
			t.Errorf("%s: %q, %v", id, got, err)
		}
	}
	for _, body := range []string{`nonsense`, `{}`, `{"data":{}}`, `{"data":{"attributes":{"status":1}}}`} {
		_, err := newStub().on("GET", "/api/actions/a", 200, body).client(t).actionStatus(t.Context(), "a")
		expectCode(t, err, CodeProtocol)
	}
}

// TestOtbrRestClientActions ports the action cases of matter.js
// packages/thread-br-client/test/OtbrRestClientTest.ts at 2fc8945be: the
// envelope a task is posted in, its id, its status, and the DELETE of the
// results. The id of an action's result is not read.
func TestOtbrRestClientActions(t *testing.T) {
	t.Parallel()
	s := newStub().on("POST", "/api/actions", 200, `{"data":[{"id":"act-7","type":"getNetworkDiagnosticTask"}]}`)
	id, err := s.client(t).startAction(t.Context(), actionGetNetworkDiagnostic, map[string]int{"timeout": 10})
	if err != nil || id != "act-7" {
		t.Errorf("id %q, %v", id, err)
	}
	if sent := s.last(t); sent.body != `{"data":[{"type":"getNetworkDiagnosticTask","attributes":{"timeout":10}}]}` || sent.contentType != jsonAPI {
		t.Errorf("sent %+v", sent)
	}
	for _, want := range []string{"pending", "completed"} {
		s := newStub().on("GET", "/api/actions/act-7", 200, `{"data":{"id":"act-7","attributes":{"status":"`+want+`"},"relationships":{"result":{"data":{"id":"diag-1"}}}}}`)
		if status, err := s.client(t).actionStatus(t.Context(), "act-7"); err != nil || status != want {
			t.Errorf("status %q, %v", status, err)
		}
	}
	s = newStub().on("DELETE", "/api/diagnostics", 200, "")
	if err := s.client(t).clearDiagnostics(t.Context()); err != nil {
		t.Error(err)
	}
	if sent := s.last(t); sent.method != http.MethodDelete || sent.path != "/api/diagnostics" {
		t.Errorf("sent %+v", sent)
	}
}
