// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/dcl"
)

// newBubbleCRLs is newDclCrlDates in a synctest bubble: the ledger answers
// without a socket, and the store runs on the bubble's time.
func newBubbleCRLs(t *testing.T, store dcl.CRLStore) *dclCrlDates {
	t.Helper()
	d := &dclCrlDates{f: newMemoryDCL(t), clock: &manualClock{clocktest.New(time.Now())}, log: &logRecorder{}, unsaved: true}
	d.paa = dclCrlIssue(t, "Test PAA", dclCrlIssueOptions{ca: true})
	d.opts = CertificateOptions{Logger: slog.New(d.log), CRLStore: store}
	return d
}

// hangingPoints serves points whose lists never arrive, enough of them that a
// lookup runs to its bound. The list of the first, which revokes, is in store.
func (d *dclCrlDates) hangingPoints(t *testing.T, store dcl.CRLStore) {
	t.Helper()
	points := make([]dclCrlPoint, 4*maxConcurrentCRLDownloads)
	for i := range points {
		points[i] = d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)
		points[i].vid = u16(uint16(0xFFF1 + i)) //nolint:gosec // a handful
	}
	d.serve(t, points...)
	for i := range points {
		d.f.route(dclCrlPath(points[i], i), func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	}
	if err := store.Set(t.Context(), dcl.CRLRecords, hexUpper(d.paa.skid), crlJSON(t, d.f.url("/0.crl"), points[0].crl)); err != nil {
		t.Fatal(err)
	}
}

// slowSetCRLStore writes nothing before the context ends.
type slowSetCRLStore struct{ dcl.MemoryCRLStore }

func (s *slowSetCRLStore) Set(ctx context.Context, _ dcl.CRLNamespace, _ string, _ []byte) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestJoinedLookupAnswersBeforeItIsStored: a check that waits for the lookup of
// another gets its answer, however long the lookup's lists take to store.
func TestJoinedLookupAnswersBeforeItIsStored(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &slowSetCRLStore{}
		d := newBubbleCRLs(t, store)
		d.hangingPoints(t, &store.MemoryCRLStore)
		answers := make(chan bool, 2)
		for range 2 {
			go func() { answers <- d.revoked(t) }()
			time.Sleep(time.Second)
		}
		for range 2 {
			if !<-answers {
				t.Error("a check answered not revoked beside a stored list that revokes")
			}
		}
	})
}

// deadCRLStore does not return from the calls of op, and ignores their context,
// before release is closed.
type deadCRLStore struct {
	dcl.MemoryCRLStore

	op      string
	release chan struct{}
	calls   atomic.Int64
}

func (s *deadCRLStore) call(op string) {
	s.calls.Add(1)
	if op == s.op {
		<-s.release
	}
}

func (s *deadCRLStore) Get(ctx context.Context, ns dcl.CRLNamespace, key string) ([]byte, error) {
	s.call("Get")
	return s.MemoryCRLStore.Get(ctx, ns, key)
}

func (s *deadCRLStore) Set(ctx context.Context, ns dcl.CRLNamespace, key string, value []byte) error {
	s.call("Set")
	return s.MemoryCRLStore.Set(ctx, ns, key, value)
}

func (s *deadCRLStore) Keys(ctx context.Context, ns dcl.CRLNamespace) ([]string, error) {
	s.call("Keys")
	return s.MemoryCRLStore.Keys(ctx, ns)
}

// TestDeadCRLStoreIsGivenUp: a store call that does not return costs the check,
// the update or Close that waits for it the bound of one request, stops no
// later check, and leads to no other call once the store closed.
func TestDeadCRLStoreIsGivenUp(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"Get", "Set", "Keys"} {
		t.Run(op, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				store := &deadCRLStore{op: op, release: make(chan struct{})}
				d := newBubbleCRLs(t, store)
				within := func(what string, bound time.Duration, do func()) {
					t.Helper()
					done, began := make(chan struct{}), time.Now()
					go func() { defer close(done); do() }()
					select {
					case <-done:
						if took := time.Since(began); took > bound {
							t.Errorf("%s took %v, want at most %v", what, took, bound)
						}
					case <-time.After(time.Hour):
						t.Errorf("%s did not return", what)
						close(store.release)
						<-done
						t.FailNow()
					}
				}
				within("opening", revocationTimeout, func() { d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial)) })
				for range 3 {
					// A read of the records at most; they are written beside it.
					within("a check", revocationTimeout, func() { d.want(t, true) })
					time.Sleep(revocationLifetime)
				}
				within("Close", revocationTimeout, d.s.Close)
				before := store.calls.Load()
				close(store.release)
				synctest.Wait()
				if n := store.calls.Load() - before; n != 0 {
					t.Errorf("%d calls after Close", n)
				}
			})
		})
	}
}

// TestCRLsWaitingToBeStoredCount: what one lookup accepted holds for the next
// although it is not stored yet, and is not overtaken by it.
func TestCRLsWaitingToBeStoredCount(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &deadCRLStore{op: "Set", release: make(chan struct{})}
		d := newBubbleCRLs(t, store)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
		d.want(t, true)
		d.f.bytes("/0.crl", d.crl(t, dclCrlOptions{thisUpdate: d.daysAgo(30)}))
		time.Sleep(revocationLifetime)
		d.want(t, true)
		close(store.release)
		time.Sleep(revocationLifetime)
		d.want(t, true) // and is stored with the next lookup
		// After a restart the store answers.
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(30)}))
		d.want(t, true)
	})
}

// TestJoinedUpdateOfAClosedStore: a call that joined an update cut short by its
// caller, in a store that closed, says that the store is closed.
func TestJoinedUpdateOfAClosedStore(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newBubbleCRLs(t, &dcl.MemoryCRLStore{})
		d.serve(t)
		run := &updateRun{done: make(chan struct{}), err: context.Canceled, cut: true}
		d.s.mu.Lock()
		d.s.updating = run
		d.s.mu.Unlock()
		joined := make(chan error, 1)
		go func() { joined <- d.s.Update(t.Context(), false) }()
		synctest.Wait()
		close(run.done)
		d.s.end()
		if err := <-joined; !errors.Is(err, ErrStoreClosed) {
			t.Errorf("Update = %v, want ErrStoreClosed", err)
		}
	})
}

// TestPanicLeavesNothingRunning: after a ledger client that panicked under an
// update or a check, the next one runs.
func TestPanicLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newBubbleCRLs(t, &dcl.MemoryCRLStore{})
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
		for path, do := range map[string]func(ctx context.Context) error{
			"/dcl/pki/root-certificates": func(ctx context.Context) error { return d.s.Update(ctx, true) },
			d.pointsPath(): func(ctx context.Context) error {
				_, err := d.s.IsRevoked(ctx, d.paa.skid, []byte{1}, nil)
				return err
			},
		} {
			d.f.mu.Lock()
			serve := d.f.routes[path]
			d.f.mu.Unlock()
			d.f.route(path, func(http.ResponseWriter, *http.Request) { panic("ledger client") })
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("%s: no panic", path)
					}
				}()
				_ = do(t.Context())
			}()
			d.f.route(path, serve)
			ended := make(chan error, 1)
			go func() { ended <- do(t.Context()) }()
			select {
			case err := <-ended:
				if err != nil {
					t.Errorf("%s: %v", path, err)
				}
			case <-time.After(time.Hour):
				t.Fatalf("%s: the next call did not return", path)
			}
		}
	})
}

// TestOpenNeedsACRLStore: a store that asks a ledger is told where to keep the
// revocation lists, memory included; one that asks none needs no such place.
func TestOpenNeedsACRLStore(t *testing.T) {
	t.Parallel()
	client := &dcl.Client{HTTPClient: &http.Client{Transport: noLedger{}}}
	for name, c := range map[string]struct {
		opts CertificateOptions
		want error
	}{
		"a client and no CRL store":      {CertificateOptions{Client: client}, ErrCRLStoreRequired},
		"a client and a store in memory": {CertificateOptions{Client: client, CRLStore: &dcl.MemoryCRLStore{}}, nil},
		"no client":                      {CertificateOptions{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c.opts.UpdateInterval = -1
			s, err := OpenCertificateStore(t.Context(), c.opts)
			if s != nil {
				s.Close()
			}
			if !errors.Is(err, c.want) || (s == nil) != (c.want != nil) {
				t.Fatalf("OpenCertificateStore = %v, %v; want the error %v", s, err, c.want)
			}
		})
	}
}

// TestCheckDoesNotWaitForItsWrite: the check that began a lookup answers with it
// at once, its context as short as it may be, while the lists are still being
// stored; Close waits for that write.
func TestCheckDoesNotWaitForItsWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &laggingSetCRLStore{}
		d := newBubbleCRLs(t, store)
		d.serve(t, d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second/2)
		defer cancel()
		began := time.Now()
		if revoked, err := d.s.IsRevoked(ctx, d.paa.skid, []byte{0x01, 0xAB}, nil); err != nil || !revoked {
			t.Errorf("IsRevoked = %v, %v; want revoked", revoked, err)
		}
		if took := time.Since(began); took != 0 {
			t.Errorf("the check took %v, want it not to wait for the store", took)
		}
		d.s.Close()
		if b, err := store.Get(t.Context(), dcl.CRLRecords, hexUpper(d.paa.skid)); err != nil || len(b) == 0 {
			t.Errorf("after Close %q is stored (%v), want the list", b, err)
		}
	})
}

// laggingSetCRLStore takes a second for each write.
type laggingSetCRLStore struct{ dcl.MemoryCRLStore }

func (s *laggingSetCRLStore) Set(ctx context.Context, ns dcl.CRLNamespace, key string, value []byte) error {
	time.Sleep(time.Second)
	return s.MemoryCRLStore.Set(ctx, ns, key, value)
}

// TestDeletedIssuerIsNotKeptByARunningLookup: a lookup that runs while its
// issuer's certificate is deleted answers with what it found and leaves nothing
// of the issuer behind, neither stored nor remembered.
func TestDeletedIssuerIsNotKeptByARunningLookup(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &dcl.MemoryCRLStore{}
		d := newBubbleCRLs(t, store)
		points := []dclCrlPoint{
			d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}, dclCrlRevokedSerial),
			d.point(t, dclCrlOptions{thisUpdate: d.daysAgo(1)}),
		}
		points[1].vid = u16(0xFFF2)
		d.serve(t, points...)
		late := make(chan struct{})
		d.f.route(dclCrlPath(points[1], 1), func(w http.ResponseWriter, _ *http.Request) {
			<-late
			_, _ = w.Write(points[1].crl)
		})
		answer := make(chan bool, 1)
		go func() { answer <- d.revoked(t) }()
		synctest.Wait() // the first list is accepted, the second on its way
		d.s.DeleteCertificate(t.Context(), hexUpper(d.paa.skid))
		close(late)
		if !<-answer {
			t.Error("the lookup lost the list that revokes")
		}
		d.s.revocations.records.awaitSaved(t.Context())
		for _, ns := range []dcl.CRLNamespace{dcl.CRLRecords, dcl.CRLLookupRecords} {
			if keys, err := store.Keys(t.Context(), ns); err != nil || len(keys) != 0 {
				t.Errorf("stored in namespace %v: %v (%v), want nothing", ns, keys, err)
			}
		}
		d.unavailable(d.pointsPath())
		if d.revoked(t) {
			t.Error("a lookup made before the deletion answers after it")
		}
	})
}

// TestJoinedCheckEndsWithItsContext: a check that waits for the lookup of another
// ends with its own context, with that error and no answer; the lookup goes on,
// and the others have its answer.
func TestJoinedCheckEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		store := &dcl.MemoryCRLStore{}
		d := newBubbleCRLs(t, store)
		d.hangingPoints(t, store)
		answers := make(chan bool, 2)
		for range 2 {
			go func() { answers <- d.revoked(t) }()
			synctest.Wait()
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(100*time.Millisecond, cancel)
		began := time.Now()
		revoked, err := d.s.IsRevoked(ctx, d.paa.skid, []byte{0x01, 0xAB}, nil)
		if !errors.Is(err, context.Canceled) || revoked {
			t.Errorf("IsRevoked = %v, %v; want the context's error", revoked, err)
		}
		if took := time.Since(began); took != 100*time.Millisecond {
			t.Errorf("the check ended after %v, want at its cancel", took)
		}
		for range 2 {
			if !<-answers {
				t.Error("a check that did not end lost the lookup's answer")
			}
		}
		if took := time.Since(began); took != revocationLookupTimeout {
			t.Errorf("the lookup ended after %v, want its own bound", took)
		}
	})
}
