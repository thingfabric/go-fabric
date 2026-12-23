// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package updates

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
)

// The Go-only UpdateTransferProgress (issue #714). matter.js has no such
// event, so there is no case to port: the cases drive the manager's
// progress hook (transferProgress) on the rig's fake clock with a
// fakeTransfer as the session, and one case runs a whole transfer through
// the provider and a real BDX responder.

// progressOf is the Transferred of each UpdateTransferProgress of evs.
func progressOf(evs []softwareupdate.UpdateEvent) []uint64 {
	var out []uint64
	for i := range evs {
		if evs[i].Kind == softwareupdate.UpdateTransferProgress {
			out = append(out, evs[i].Transferred)
		}
	}
	return out
}

// transferring queues the update to version 2 of testPeer and reports its
// attempt Downloading, which reports queued and transfer_started.
func transferring(t *testing.T, r *managerRig) *mattercore.OTAUpdateAttempt {
	t.Helper()
	consentTo(t, r.m, testTarget(2))
	return reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
}

// settled waits until the bubble is idle and returns the events, which
// must number n.
func settled(t *testing.T, l *eventLog, n int) []softwareupdate.UpdateEvent {
	t.Helper()
	synctest.Wait()
	return l.await(t, n)
}

// TestTransferProgressThrottle: one event per second on the manager's
// clock, each with the newest value at the time it passes; the reports in
// between are dropped, and the transfer's final value is reported though
// it falls inside the second.
func TestTransferProgressThrottle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
		transferring(t, r)
		f := &fakeTransfer{}
		r.withTransfer(f)
		step := func(d time.Duration, v uint64) {
			r.clock.Advance(d)
			r.m.transferProgress(testPeer, f, v, false)
		}
		step(0, 0)                      // the first report passes
		step(400*time.Millisecond, 100) // inside the second
		step(400*time.Millisecond, 200) // inside the second
		step(200*time.Millisecond, 300) // a second after the first: passes
		step(999*time.Millisecond, 400) // inside the second
		step(time.Millisecond, 500)     // passes
		step(10*time.Millisecond, 600)  // inside the second
		r.m.transferProgress(testPeer, f, 600, true)
		evs := settled(t, l, 6)
		if got, want := progressOf(evs), []uint64{0, 300, 500, 600}; !slices.Equal(got, want) {
			t.Fatalf("progress %v, want %v", got, want)
		}
		for i := range evs[2:] {
			e := &evs[2+i]
			if e.Peer != testPeer || e.Target != testTarget(2) || e.Length != nil {
				t.Errorf("event %+v, want testPeer's update to v2 without a length", e)
			}
		}
	})
}

// TestTransferProgressFinalOnce: a final progress report that passed the
// throttle is not reported a second time when the transfer finishes with
// the same value.
func TestTransferProgressFinalOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
		transferring(t, r)
		f := &fakeTransfer{}
		r.withTransfer(f)
		r.m.transferProgress(testPeer, f, 0, false)
		r.clock.Advance(2 * time.Second)
		r.m.transferProgress(testPeer, f, 900, false)
		r.m.transferProgress(testPeer, f, 900, true)
		evs := settled(t, l, 4)
		if got, want := progressOf(evs), []uint64{0, 900}; !slices.Equal(got, want) {
			t.Fatalf("progress %v, want %v", got, want)
		}
	})
}

// TestTransferProgressLength: Length is the length the session reports
// (Negotiated), as QueuedUpdates reports it in BDXDataLength, nil when the
// transfer has none.
func TestTransferProgressLength(t *testing.T) {
	t.Parallel()
	for name, length := range map[string]*uint64{"negotiated": new(uint64(4096)), "none": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newManagerRig(t, nil)
				l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
				transferring(t, r)
				f := &fakeTransfer{transferred: 1024, length: length}
				r.withTransfer(f)
				r.m.transferProgress(testPeer, f, 1024, false)
				ev := settled(t, l, 3)[2]
				if ev.Kind != softwareupdate.UpdateTransferProgress || ev.Transferred != 1024 {
					t.Fatalf("event %+v, want transfer_progress at 1024", ev)
				}
				u := r.only(t)
				switch {
				case length == nil && ev.Length != nil:
					t.Fatalf("Length %d, want nil", *ev.Length)
				case length != nil && (ev.Length == nil || *ev.Length != *length):
					t.Fatalf("Length %v, want %d", ev.Length, *length)
				case (u.BDXDataLength == nil) != (ev.Length == nil) || (u.BDXDataLength != nil && *u.BDXDataLength != *ev.Length):
					t.Fatalf("Length %v, QueuedUpdates BDXDataLength %v: not the same", ev.Length, u.BDXDataLength)
				case u.BDXTransferred == nil || *u.BDXTransferred != ev.Transferred:
					t.Fatalf("Transferred %d, QueuedUpdates BDXTransferred %v: not the same", ev.Transferred, u.BDXTransferred)
				}
			})
		})
	}
}

// TestTransferProgressOrder: queued, transfer_started, transfer_progress…,
// applying, done. Progress before the update's TransferStarted — the entry
// not in progress yet — and after its Applying is dropped.
func TestTransferProgressOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
		f := &fakeTransfer{}
		r.withTransfer(f)
		consentTo(t, r.m, testTarget(2))
		r.m.transferProgress(testPeer, f, 10, false) // queued, not transferring
		a := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		r.m.transferProgress(testPeer, f, 0, false)
		r.clock.Advance(time.Second)
		r.m.transferProgress(testPeer, f, 512, false)
		r.m.transferProgress(testPeer, f, 1024, true)
		pp := providerPorts{r.m}
		pp.ReportAttemptStatus(context.Background(), a, mattercore.OTAUpdateWaitForApply)
		if !pp.ApplyUpdate(context.Background(), testOTAPeer, a.Token(), 2, 0) {
			t.Fatal("the apply was refused")
		}
		r.clock.Advance(time.Minute)
		r.m.transferProgress(testPeer, f, 2048, false) // after applying
		r.m.transferProgress(testPeer, f, 2048, true)
		pp.UpdateApplied(context.Background(), testOTAPeer, a.Token(), 2)
		r.m.transferProgress(testPeer, f, 4096, true) // after done
		evs := settled(t, l, 7)
		want := []string{"queued", "transfer_started", "transfer_progress", "transfer_progress", "transfer_progress", "applying", "done"}
		if got := kinds(evs); !slices.Equal(got, want) {
			t.Fatalf("events %v, want %v", got, want)
		}
		if got := progressOf(evs); !slices.Equal(got, []uint64{0, 512, 1024}) {
			t.Fatalf("progress %v, want [0 512 1024]", got)
		}
	})
}

// TestTransferProgressRetry: a retry's new session reports from its own
// counter, below the value last reported, without a second
// transfer_started; a late report of the cancelled session is dropped,
// before the retry's Downloading and after it.
func TestTransferProgressRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
		first := transferring(t, r)
		f, retry := &fakeTransfer{}, &fakeTransfer{}
		r.withTransfer(f)
		r.m.transferProgress(testPeer, f, 0, false)
		r.clock.Advance(time.Second)
		r.m.transferProgress(testPeer, f, 2048, false)
		providerPorts{r.m}.ReportAttemptStatus(context.Background(), first, mattercore.OTAUpdateCancelled)
		r.clock.Advance(time.Second)
		r.m.transferProgress(testPeer, f, 3072, false) // the cancelled session's late report
		r.withTransfer(retry)
		reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		r.clock.Advance(time.Second)
		r.m.transferProgress(testPeer, f, 4096, false) // late again, the retry in progress
		r.m.transferProgress(testPeer, f, 4096, true)
		r.m.transferProgress(testPeer, retry, 1024, false)
		evs := settled(t, l, 5)
		want := []string{"queued", "transfer_started", "transfer_progress", "transfer_progress", "transfer_progress"}
		if got := kinds(evs); !slices.Equal(got, want) {
			t.Fatalf("events %v, want %v", got, want)
		}
		if got := progressOf(evs); !slices.Equal(got, []uint64{0, 2048, 1024}) {
			t.Fatalf("progress %v, want [0 2048 1024]", got)
		}
	})
}

// TestTransferProgressAfterTheEnd: nothing is reported after the update
// failed, was cancelled with RemoveConsent, or failed while applying and
// is retried by the node on its own.
func TestTransferProgressAfterTheEnd(t *testing.T) {
	t.Parallel()
	t.Run("RemoveConsent", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newManagerRig(t, nil)
			l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
			r.withTransfer(&fakeTransfer{})
			transferring(t, r)
			if err := r.m.RemoveConsent(testPeer, 0); err != nil {
				t.Fatal(err)
			}
			r.m.transferProgress(testPeer, &fakeTransfer{}, 100, false)
			r.m.transferProgress(testPeer, &fakeTransfer{}, 200, true)
			if got, want := kinds(settled(t, l, 3)), []string{"queued", "transfer_started", "failed"}; !slices.Equal(got, want) {
				t.Fatalf("events %v, want %v", got, want)
			}
		})
	})
	t.Run("failed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			r := newManagerRig(t, nil)
			l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged)
			f := &fakeTransfer{}
			r.withTransfer(f)
			transferring(t, r)
			r.m.mu.Lock()
			r.m.failUpdateLocked(r.m.entryOfLocked(testPeer))
			r.m.unlock()
			// The node retries the failed update on its own: its attempt
			// links the entry again, and still nothing is reported.
			reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
			r.m.transferProgress(testPeer, f, 100, false)
			r.m.transferProgress(testPeer, f, 200, true)
			if got, want := kinds(settled(t, l, 3)), []string{"queued", "transfer_started", "failed"}; !slices.Equal(got, want) {
				t.Fatalf("events %v, want %v", got, want)
			}
		})
	})
}

// TestTransferProgressNoObserver: without an observer the hook emits
// nothing and queues nothing.
func TestTransferProgressNoObserver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		var progress int
		r.onEvent(func(ev softwareupdate.UpdateEvent) {
			if ev.Kind == softwareupdate.UpdateTransferProgress {
				progress++
			}
		})
		transferring(t, r)
		for i := range 10 {
			r.clock.Advance(time.Second)
			r.m.transferProgress(testPeer, &fakeTransfer{}, uint64(i)*100, i == 9)
		}
		synctest.Wait()
		r.m.untapped().mu.Lock()
		queued := len(r.m.untapped().queue)
		r.m.untapped().mu.Unlock()
		if progress != 0 || queued != 0 {
			t.Fatalf("%d progress events emitted, %d events queued, want none", progress, queued)
		}
	})
}

// TestTransferProgressThroughTheProvider runs a whole download through the
// provider and a real BDX responder: the manager follows the responder's
// "ota" session itself, reports its first progress and — the clock never
// moving, so every report in between falls inside the second — the
// transfer's final value, the image's size. The requestor asked no
// length, so Length is the size the responder serves (bdx serve.go,
// Result.Length), as QueuedUpdates reports it.
func TestTransferProgressThroughTheProvider(t *testing.T) {
	t.Parallel()
	r := newAttemptRig(t)
	l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged, softwareupdate.UpdateStatus)
	r.queue(2, nil)
	q := r.query(t, 7, 1)
	if q.ImageUri == nil {
		t.Fatalf("no offer: %+v", q)
	}
	fd, _, err := bdx.ParseBdxURI(*q.ImageUri)
	if err != nil {
		t.Fatal(err)
	}
	download(t, r.bdx, 7, fd)
	evs := l.await(t, 3)
	if got, want := kinds(evs), []string{"transfer_started", "transfer_progress", "transfer_progress"}; !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
	if got := progressOf(evs); !slices.Equal(got, []uint64{0, 3000}) {
		t.Fatalf("progress %v, want [0 3000]", got)
	}
	for i := range evs[1:] {
		e := &evs[1+i]
		if e.Length == nil || *e.Length != 3000 || e.Peer != testPeer || e.Target != testTarget(2) {
			t.Errorf("event %+v", e)
		}
	}
}

// download runs the requestor's receiver-driven download of fd from
// responder on sessionID to its BlockAckEof and waits for the responder
// to end it.
func download(t *testing.T, responder *bdx.Responder, sessionID datatype.SessionID, fd bdx.FileDesignator) {
	t.Helper()
	a, b := make(chan bdx.Message, 64), make(chan bdx.Message, 64)
	req, resp := &attemptPipe{in: a, out: b}, &attemptPipe{in: b, out: a}
	init, _ := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: fd}.Encode()
	done := make(chan struct{})
	go func() {
		defer close(done)
		responder.HandleExchange(context.Background(), bdx.Peer{FabricIndex: testPeer.FabricIndex, NodeID: testPeer.NodeID, SessionID: sessionID},
			bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: init}, resp)
	}()
	ctx := context.Background()
	m := bdx.NewMessenger(req, nil, 5*time.Second)
	if _, _, err := m.Next(ctx, bdx.MessageReceiveAccept); err != nil {
		t.Fatalf("ReceiveAccept: %v", err)
	}
	for counter := uint32(0); ; counter++ {
		if err := m.SendBlockQuery(ctx, counter); err != nil {
			t.Fatal(err)
		}
		typ, blk, err := m.ReadBlock(ctx)
		if err != nil {
			t.Fatalf("block %d: %v", counter, err)
		}
		if typ == bdx.MessageBlockEOF {
			if err := m.SendBlockAckEOF(ctx, blk.BlockCounter); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the responder did not end the transfer")
	}
}

// TestTransferProgressNewUpdateAfterFail: a consent given after the update
// failed begins a new update, which reports queued, transfer_started and
// its progress again — to a new version (#retarget) and to the failed version
// itself (the consent carries no failedAt, SoftwareUpdateManager.ts:1604-1611 at
// effbe2151, so its failure is reported again).
func TestTransferProgressNewUpdateAfterFail(t *testing.T) {
	t.Parallel()
	for name, version := range map[string]uint32{"new version": 3, "same version": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newManagerRig(t, nil)
				l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged, softwareupdate.UpdateStatus)
				f := &fakeTransfer{}
				r.withTransfer(f)
				transferring(t, r)
				r.m.transferProgress(testPeer, f, 100, false)
				r.m.mu.Lock()
				r.m.failUpdateLocked(r.m.entryOfLocked(testPeer))
				r.m.unlock()
				consentTo(t, r.m, testTarget(version))
				r.m.transferProgress(testPeer, f, 150, false) // queued again, not transferring
				reportStatus(t, r, version, mattercore.OTAUpdateDownloading)
				r.clock.Advance(time.Second)
				r.m.transferProgress(testPeer, f, 200, false)
				r.m.mu.Lock()
				r.m.failUpdateLocked(r.m.entryOfLocked(testPeer))
				r.m.unlock()
				r.m.transferProgress(testPeer, f, 300, true) // after the failure
				evs := settled(t, l, 8)
				want := []string{"queued", "transfer_started", "transfer_progress", "failed", "queued", "transfer_started", "transfer_progress", "failed"}
				if got := kinds(evs); !slices.Equal(got, want) {
					t.Fatalf("events %v, want %v", got, want)
				}
				if got := progressOf(evs); !slices.Equal(got, []uint64{100, 200}) {
					t.Fatalf("progress %v, want [100 200]", got)
				}
				for _, e := range evs[4:] {
					if e.Target != testTarget(version) {
						t.Errorf("%s with target %+v, want version %d", e.Kind, e.Target, version)
					}
				}
			})
		})
	}
}

// TestTransferProgressConsentWhileTheNodeRetries: a consent to the failed
// version that comes while the node retries the update on its own
// (phaseProgress) reports no queued — the update is not waiting — and the
// running transfer stays silent; the node's next transfer reports
// transfer_started and its progress.
func TestTransferProgressConsentWhileTheNodeRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newManagerRig(t, nil)
		l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged, softwareupdate.UpdateStatus)
		f, next := &fakeTransfer{}, &fakeTransfer{}
		r.withTransfer(f)
		transferring(t, r)
		r.m.mu.Lock()
		r.m.failUpdateLocked(r.m.entryOfLocked(testPeer))
		r.m.unlock()
		retry := reportStatus(t, r, 2, mattercore.OTAUpdateDownloading) // the node retries on its own
		r.m.transferProgress(testPeer, f, 100, false)
		consentTo(t, r.m, testTarget(2))
		r.clock.Advance(time.Second)
		r.m.transferProgress(testPeer, f, 200, false) // the running transfer
		providerPorts{r.m}.ReportAttemptStatus(context.Background(), retry, mattercore.OTAUpdateCancelled)
		r.withTransfer(next)
		reportStatus(t, r, 2, mattercore.OTAUpdateDownloading)
		r.clock.Advance(time.Second)
		r.m.transferProgress(testPeer, next, 300, false)
		evs := settled(t, l, 5)
		want := []string{"queued", "transfer_started", "failed", "transfer_started", "transfer_progress"}
		if got := kinds(evs); !slices.Equal(got, want) {
			t.Fatalf("events %v, want %v", got, want)
		}
		if got := progressOf(evs); !slices.Equal(got, []uint64{300}) {
			t.Fatalf("progress %v, want [300]", got)
		}
	})
}

// imageStorage serves one image under every name.
type imageStorage []byte

func (s imageStorage) Open(context.Context, string) (bdx.Blob, error) {
	return bytes.NewReader(s), nil
}

// TestTransferProgressFollowerLetsGo: Close and a SetBDX with another
// responder take the manager's listener off the responder it followed, so
// a later session there is not followed. The listener is a counting one
// in the follower's place, the one SetBDX installs.
func TestTransferProgressFollowerLetsGo(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(*Manager){
		"Close":  (*Manager).Close,
		"SetBDX": func(m *Manager) { m.SetBDX(bdx.NewResponder(nil)) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newManagerRig(t, nil)
			responder := bdx.NewResponder(nil)
			peer := bdx.Peer{FabricIndex: testPeer.FabricIndex, NodeID: testPeer.NodeID}
			if responder.EnablePeerForScope(peer, otaScope, imageStorage(bytes.Repeat([]byte{0x42}, 1500)), bdx.ScopeConfig{}) == nil {
				t.Fatal("the scope was not enabled")
			}
			var followed atomic.Int32
			r.m.progress.follow(responder, func(context.Context, *bdx.ServerSession, string) { followed.Add(1) }, nil)
			fd := bdx.FileDesignator(otaScope + "/image")
			download(t, responder, 7, fd)
			if n := followed.Load(); n != 1 {
				t.Fatalf("followed %d sessions, want 1", n)
			}
			leave(r.m)
			download(t, responder, 8, fd)
			if n := followed.Load(); n != 1 {
				t.Fatalf("followed %d sessions after %s, want 1", n, name)
			}
		})
	}
}

// TestTransferProgressQueuedUnderTheLock: the progress is queued for the
// observers under m.mu, so a failure that runs while it is queued comes
// after it. The hook runs inside emit: it finds m.mu held and starts the
// failure, which waits for the lock; were the progress emitted after m.mu
// is released, the failure would run inside the hook's wait and report
// failed before the progress.
func TestTransferProgressQueuedUnderTheLock(t *testing.T) {
	t.Parallel()
	r := newManagerRig(t, nil)
	l := observeExcept(t, r.m, softwareupdate.UpdateConsentChanged, softwareupdate.UpdateStatus)
	f := &fakeTransfer{}
	r.withTransfer(f)
	failed := make(chan struct{})
	var once sync.Once
	r.onEvent(func(ev softwareupdate.UpdateEvent) {
		if ev.Kind != softwareupdate.UpdateTransferProgress {
			return
		}
		once.Do(func() {
			if r.m.mu.TryLock() {
				r.m.mu.Unlock()
				t.Error("transfer_progress emitted without m.mu held")
			}
			go func() {
				defer close(failed)
				r.m.mu.Lock()
				r.m.failUpdateLocked(r.m.entryOfLocked(testPeer))
				r.m.unlock()
			}()
			select {
			case <-failed:
			case <-time.After(20 * time.Millisecond):
			}
		})
	})
	transferring(t, r)
	r.m.transferProgress(testPeer, f, 100, false)
	<-failed
	r.m.transferProgress(testPeer, f, 200, true) // after the failure
	want := []string{"queued", "transfer_started", "transfer_progress", "failed"}
	if got := kinds(l.await(t, 4)); !slices.Equal(got, want) {
		t.Fatalf("events %v, want %v", got, want)
	}
}
