// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/destguard"
	"thingfabric.dev/go-fabric/internal/versiontest"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
)

// The HTTPS download of the requestor: matter.js #handleDownload and
// #handleHttpsDownload (OtaSoftwareUpdateRequestorServer.ts:1032-1159 at
// 2fc8945be). matter.js tests its size cap alone (OtaTest.ts:2713-2745,
// ported by TestOTARequestorHTTPS_SizeCap and
// TestOTARequestorHTTPS_ImageOfExactlyMaxDownloadSize), so the others hold
// the Go branch to its code, plus the timeout BD-Matter-OTARequestor-HTTPS
// records.

// otaHTTPSServer serves the harness image over TLS. handler, when set,
// replaces the plain answer; hits counts the requests.
type otaHTTPSServer struct {
	srv         *httptest.Server
	hits, conns atomic.Int32
}

func newOtaHTTPSServer(t *testing.T, handler http.HandlerFunc) *otaHTTPSServer {
	t.Helper()
	s := &otaHTTPSServer{}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		handler(w, r)
	}))
	s.srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.conns.Add(1)
		}
	}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

// imageHandler answers with img, stating its Content-Length or, without
// it, flushing the body in two chunks so the answer is chunked.
func imageHandler(img []byte, contentLength bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if contentLength {
			w.Header().Set("Content-Length", strconv.Itoa(len(img)))
			_, _ = w.Write(img)
			return
		}
		half := len(img) / 2
		_, _ = w.Write(img[:half])
		w.(http.Flusher).Flush() //nolint:forcetypeassert // httptest's writer flushes
		_, _ = w.Write(img[half:])
	}
}

// newHTTPSHarness is a harness announcing BDX and HTTPS, its provider
// offering srv's /image.ota.
func newHTTPSHarness(t *testing.T, s *otaHTTPSServer, mutate func(*OTARequestorConfig)) *otaHTTPSHarness {
	t.Helper()
	h := newOtaHarness(t, func(c *OTARequestorConfig) {
		c.TransferProtocols = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps}
		c.HTTPClient = s.srv.Client()
		if mutate != nil {
			mutate(c)
		}
	})
	h.provider.answer = func(int) (provdef.QueryImageResponse, error) { return h.offering(s.srv.URL+"/image.ota", 2), nil }
	h.addActive(t)
	return &otaHTTPSHarness{otaHarness: h}
}

type otaHTTPSHarness struct{ *otaHarness }

// offering is an UpdateAvailable answer naming uri.
func (h *otaHarness) offering(uri string, version uint32) provdef.QueryImageResponse {
	resp := h.available(version)
	resp.ImageUri = &uri
	return resp
}

func (h *otaHarness) downloadErrors() []otadef.DownloadErrorEvent {
	events := h.events.of(uint32(otadef.EventDownloadError))
	out := make([]otadef.DownloadErrorEvent, 0, len(events))
	for _, e := range events {
		out = append(out, e.(otadef.DownloadErrorEvent)) //nolint:forcetypeassert // test
	}
	return out
}

func (h *otaHarness) progressValue() (uint8, bool) {
	v, _ := h.r.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), otadef.AttrUpdateStateProgress)
	p, ok := v.(uint8)
	return p, ok
}

// noPlatformCode is the code argument of failedDownload for a DownloadError
// whose platform code is null.
const noPlatformCode = -1

// failedDownload asserts the one DownloadError of a failed HTTPS download,
// its platform code (noPlatformCode: null) and bytes, the Downloading →
// Idle/Failure transition and that neither the file nor its temporary
// remained.
func (h *otaHarness) failedDownload(t *testing.T, code int64, bytes uint64) {
	t.Helper()
	errs := h.downloadErrors()
	if len(errs) != 1 {
		t.Fatalf("DownloadError %+v, want one", errs)
	}
	codeOK := func(c spec.Nullable[int64]) bool {
		if code == noPlatformCode {
			return c.Null
		}
		return !c.Null && c.Value == code
	}
	if de := errs[0]; de.SoftwareVersion != 2 || !codeOK(de.PlatformCode) || de.BytesDownloaded != bytes {
		t.Fatalf("DownloadError %+v, want code %d after %d bytes", de, code, bytes)
	}
	tr := h.events.transitions()
	if l := tr[len(tr)-1]; l.PreviousState != otadef.UpdateStateDownloading || l.NewState != otadef.UpdateStateIdle || l.Reason != otadef.ChangeReasonFailure {
		t.Fatalf("last transition %+v", l)
	}
	if len(h.applier.applied) != 0 {
		t.Fatal("failed download applied")
	}
	h.noDownloadLeft(t)
}

func (h *otaHarness) noDownloadLeft(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(h.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("download directory keeps %v", entries)
	}
}

// TestOTARequestorHTTPS_Download: with HTTPS announced (OtaSoftwareUpdateRequestorServer.ts:861, OtaSoftwareUpdateRequestorServer.ts:1416), an
// https:// offer moves to Downloading (OtaSoftwareUpdateRequestorServer.ts:1142-1146), the GET's body becomes
// the download location (OtaSoftwareUpdateRequestorServer.ts:1090), validated (OtaSoftwareUpdateRequestorServer.ts:1153) and applied — with and
// without Content-Length, the progress from it or from the approximation
// (OtaSoftwareUpdateRequestorServer.ts:1039-1042, #updateProgress OtaSoftwareUpdateRequestorServer.ts:1108-1114).
func TestOTARequestorHTTPS_Download(t *testing.T) {
	t.Parallel()
	for _, contentLength := range []bool{true, false} {
		t.Run("Content-Length="+strconv.FormatBool(contentLength), func(t *testing.T) {
			t.Parallel()
			var img []byte
			s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) { imageHandler(img, contentLength)(w, r) })
			h := newHTTPSHarness(t, s, nil)
			img = h.image(2)

			h.r.performUpdateQuery(context.Background())

			q := h.provider.queries[0]
			if want := []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps}; !slices.Equal(q.ProtocolsSupported, want) {
				t.Fatalf("ProtocolsSupported %v, want %v", q.ProtocolsSupported, want)
			}
			if want, got := []string{"1>2/1", "2>4/1", "4>5/1", "5>1/1"}, states(h.events.transitions()); !slices.Equal(got, want) {
				t.Fatalf("transitions %v, want %v", got, want)
			}
			if s.hits.Load() != 1 || h.provider.transfers != 0 {
				t.Fatalf("%d GETs, %d BDX transfers", s.hits.Load(), h.provider.transfers)
			}
			if len(h.applier.applied) != 1 || h.applier.applied[0] != 2 {
				t.Fatalf("applied %v", h.applier.applied)
			}
			if got, err := os.ReadFile(h.applier.files[0]); err != nil || !slices.Equal(got, img) {
				t.Fatalf("downloaded file differs (%v)", err)
			}
		})
	}

	// The progress the body leaves behind, before handleDownload sets 100:
	// 99 % of a stated size; the approximation, 0 for 2.6 kB, without one.
	for contentLength, want := range map[bool]uint8{true: 99, false: 0} {
		var img []byte
		s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) { imageHandler(img, contentLength)(w, r) })
		h := newHTTPSHarness(t, s, nil)
		img = h.image(2)
		if err := h.r.handleHTTPSDownload(context.Background(), s.srv.URL+"/image.ota"); err != nil {
			t.Fatal(err)
		}
		if p, ok := h.progressValue(); !ok || p != want {
			t.Fatalf("Content-Length=%v: progress %d (%v), want %d", contentLength, p, ok, want)
		}
	}
}

// TestOTARequestorHTTPS_Redirect: the module's client (HTTPClient nil)
// follows a redirect to an https:// target as fetch does, and refuses one
// to http://, which fetch would follow: an otaDownloadError carrying the
// redirect's status (BD-Matter-OTARequestor-HTTPS). A host's client keeps
// its own policy and follows it.
func TestOTARequestorHTTPS_Redirect(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		toPlain, hostClient bool
	}{
		"https":             {},
		"http-refused":      {toPlain: true},
		"http-host-follows": {toPlain: true, hostClient: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var img []byte
			var plainHits atomic.Int32
			plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				plainHits.Add(1)
				imageHandler(img, true)(w, r)
			}))
			t.Cleanup(plain.Close)
			s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path != "/image.ota":
					imageHandler(img, true)(w, r)
				case tc.toPlain:
					http.Redirect(w, r, plain.URL+"/image.ota", http.StatusFound)
				default:
					http.Redirect(w, r, "/moved.ota", http.StatusFound)
				}
			})
			h := newHTTPSHarness(t, s, func(c *OTARequestorConfig) {
				if !tc.hostClient {
					// The module's client, which trusts the test server's
					// certificate and admits its loopback address.
					c.HTTPClient = otaDefaultHTTPClient(destguard.New(destguard.Config{TLS: trustingOf(s.srv), Admit: admitting(s.srv)}))
				}
			})
			img = h.image(2)
			h.r.performUpdateQuery(context.Background())
			if tc.toPlain && !tc.hostClient {
				h.failedDownload(t, http.StatusFound, 0)
				if plainHits.Load() != 0 {
					t.Fatal("the http:// target was requested")
				}
				return
			}
			if len(h.applier.applied) != 1 || s.hits.Load()+plainHits.Load() != 2 {
				t.Fatalf("%d+%d requests, applied %v", s.hits.Load(), plainHits.Load(), h.applier.applied)
			}
		})
	}
}

// trustingOf is a TLS configuration that trusts srv, and admitting the guard's
// exception for its address.
func trustingOf(srv *httptest.Server) *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

func admitting(srv *httptest.Server) func(netip.AddrPort) bool {
	own := netip.MustParseAddrPort(srv.Listener.Addr().String())
	return func(ap netip.AddrPort) bool { return ap == own }
}

// TestOTARequestorHTTPS_PublicDestinationsOnly: without a client of the host
// the image is fetched from public addresses only. A URI on loopback, and a
// redirect to another loopback server, end the update without a connection
// there; a host's client reaches the server.
func TestOTARequestorHTTPS_PublicDestinationsOnly(t *testing.T) {
	t.Parallel()
	var img []byte
	image := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) { imageHandler(img, true)(w, r) })
	redirecting := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, image.srv.URL+"/image.ota", http.StatusFound)
	})
	for _, tc := range []struct {
		name   string
		asked  *otaHTTPSServer
		client OTAHTTPClient
	}{
		{"the URI", image, nil},
		{"a redirect", redirecting, otaDefaultHTTPClient(destguard.New(destguard.Config{TLS: trustingOf(redirecting.srv), Admit: admitting(redirecting.srv)}))},
	} {
		h := newHTTPSHarness(t, tc.asked, func(c *OTARequestorConfig) { c.HTTPClient = tc.client })
		img = h.image(2)
		h.r.performUpdateQuery(context.Background())
		if image.hits.Load() != 0 || image.conns.Load() != 0 || len(h.applier.applied) != 0 {
			t.Errorf("%s: %d connections and %d requests to the loopback server, applied %v", tc.name, image.conns.Load(), image.hits.Load(), h.applier.applied)
		}
	}
	if redirecting.hits.Load() != 1 {
		t.Errorf("the redirecting server had %d requests, want 1", redirecting.hits.Load())
	}
	h := newHTTPSHarness(t, image, nil)
	img = h.image(2)
	h.r.performUpdateQuery(context.Background())
	if len(h.applier.applied) != 1 {
		t.Error("a client of the host does not reach the loopback server")
	}
}

// TestOTARequestorHTTPS_StatusNotOK: a status outside 2xx is an
// OtaDownloadError carrying it (OtaSoftwareUpdateRequestorServer.ts:1034-1035) — DownloadError with the status
// as platform code and no bytes (#emitDownloadErrorEvent, OtaSoftwareUpdateRequestorServer.ts:936-938), Idle
// with Failure (OtaSoftwareUpdateRequestorServer.ts:939).
func TestOTARequestorHTTPS_StatusNotOK(t *testing.T) {
	t.Parallel()
	s := newOtaHTTPSServer(t, http.NotFound)
	h := newHTTPSHarness(t, s, nil)
	h.r.performUpdateQuery(context.Background())
	h.failedDownload(t, http.StatusNotFound, 0)
}

// TestOTARequestorHTTPS_TruncatedBody: a body that ends before its
// Content-Length fails while streaming — an OtaDownloadError with the
// status and the bytes received (OtaSoftwareUpdateRequestorServer.ts:1093-1105) — and leaves no file.
func TestOTARequestorHTTPS_TruncatedBody(t *testing.T) {
	t.Parallel()
	var img []byte
	s := newOtaHTTPSServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(img)))
		_, _ = w.Write(img[:1000])
	})
	h := newHTTPSHarness(t, s, nil)
	img = h.image(2)
	h.r.performUpdateQuery(context.Background())
	h.failedDownload(t, http.StatusOK, 1000)
}

// TestOTARequestorHTTPS_SizeCap: a download past MaxDownloadSize fails
// without a platform code — before the body is read when Content-Length
// states more, at the read that would pass it when the answer is chunked,
// that read not written. Ports matter.js
// packages/node/test/behaviors/ota/OtaTest.ts "ends an HTTPS download whose
// Content-Length exceeds maxDownloadSize before reading it" and "ends an
// HTTPS download without Content-Length once its chunks exceed
// maxDownloadSize" by meaning (at 2fc8945be).
func TestOTARequestorHTTPS_SizeCap(t *testing.T) {
	t.Parallel()
	const limit = 2000
	for _, contentLength := range []bool{true, false} {
		t.Run("Content-Length="+strconv.FormatBool(contentLength), func(t *testing.T) {
			t.Parallel()
			var img []byte
			s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) { imageHandler(img, contentLength)(w, r) })
			h := newHTTPSHarness(t, s, func(c *OTARequestorConfig) { c.MaxDownloadSize = limit })
			img = h.image(2)
			h.r.performUpdateQuery(context.Background())
			errs := h.downloadErrors()
			if len(errs) != 1 || !errs[0].PlatformCode.Null || errs[0].BytesDownloaded > limit {
				t.Fatalf("DownloadError %+v, want one without a platform code after at most %d bytes", errs, limit)
			}
			if contentLength && errs[0].BytesDownloaded != 0 {
				t.Fatalf("read %d bytes of an answer whose Content-Length passes the limit", errs[0].BytesDownloaded)
			}
			if _, err := os.Stat(h.r.downloadPath()); !os.IsNotExist(err) {
				t.Fatal("partial file left")
			}
		})
	}
}

// TestOTARequestorHTTPS_Stall: a download that receives nothing for
// HTTPSIdleTimeout on the requestor's clock fails — with the status and the
// bytes received once the answer began, without a platform code
// while it waits for the response (BD-Matter-OTARequestor-HTTPS).
func TestOTARequestorHTTPS_Stall(t *testing.T) {
	t.Parallel()
	const timeout = 45 * time.Second
	// The answer states 100 bytes and sends 99: progress reads 98 % only
	// once all 99 arrived (OtaSoftwareUpdateRequestorServer.ts:1110).
	const part = 99
	for _, began := range []bool{true, false} {
		t.Run("began="+strconv.FormatBool(began), func(t *testing.T) {
			t.Parallel()
			release := make(chan struct{})
			s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) {
				if began {
					w.Header().Set("Content-Length", strconv.Itoa(part+1))
					_, _ = w.Write(make([]byte, part))
					w.(http.Flusher).Flush() //nolint:forcetypeassert // httptest's writer flushes
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			})
			t.Cleanup(func() { close(release) }) // before the server's Close, which waits for the handler
			h := newHTTPSHarness(t, s, func(c *OTARequestorConfig) { c.HTTPSIdleTimeout = timeout })

			done := make(chan struct{})
			go func() {
				defer close(done)
				h.r.performUpdateQuery(context.Background())
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ready := func() bool {
				if !slices.Contains(h.clock.pending(), timeout) {
					return false
				}
				if !began {
					return s.hits.Load() == 1
				}
				p, ok := h.progressValue()
				return ok && p == 98
			}
			for !ready() {
				if ctx.Err() != nil {
					t.Fatal("the download never reached the stalled point")
				}
				h.clock.Yield()
			}
			h.clock.advance(timeout)
			select {
			case <-done:
			case <-ctx.Done():
				t.Fatal("the stall did not end the download")
			}
			if began {
				h.failedDownload(t, http.StatusOK, part)
			} else {
				h.failedDownload(t, noPlatformCode, 0)
			}
		})
	}
}

// TestOTARequestorHTTPS_SlowButSteady: the idle timeout bounds no total
// time — a download that waits just under it for the response and again
// inside the body finishes after more than the timeout in all.
func TestOTARequestorHTTPS_SlowButSteady(t *testing.T) {
	t.Parallel()
	const idle = 45 * time.Second
	var img []byte
	first, next := make(chan struct{}), make(chan struct{})
	s := newOtaHTTPSServer(t, func(w http.ResponseWriter, r *http.Request) {
		for _, gate := range []chan struct{}{first, next} {
			select {
			case <-gate:
			case <-r.Context().Done():
				return
			}
			if gate == first {
				w.Header().Set("Content-Length", strconv.Itoa(len(img)))
				_, _ = w.Write(img[:len(img)/2])
				w.(http.Flusher).Flush() //nolint:forcetypeassert // httptest's writer flushes
			}
		}
		_, _ = w.Write(img[len(img)/2:])
	})
	h := newHTTPSHarness(t, s, func(c *OTARequestorConfig) { c.HTTPSIdleTimeout = idle })
	img = h.image(2)
	start := h.clock.Now()

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.r.performUpdateQuery(context.Background())
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for !ok() || !slices.Contains(h.clock.pending(), idle) {
			if ctx.Err() != nil {
				t.Fatalf("never %s", what)
			}
			h.clock.Yield()
		}
	}
	waitFor("requested", func() bool { return s.hits.Load() == 1 })
	h.clock.advance(idle - time.Second)
	close(first)
	waitFor("half received", func() bool { p, ok := h.progressValue(); return ok && p == 49 })
	h.clock.advance(idle - time.Second)
	close(next)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("the download did not finish")
	}
	if len(h.applier.applied) != 1 || len(h.downloadErrors()) != 0 {
		t.Fatalf("applied %v, DownloadError %+v", h.applier.applied, h.downloadErrors())
	}
	if took := h.clock.Now().Sub(start); took <= idle {
		t.Fatalf("took %v, not past the idle timeout", took)
	}
}

// TestOTARequestorHTTPS_Refused: an http:// URI is refused whatever is
// announced (OtaSoftwareUpdateRequestorServer.ts:1149-1150), an https:// URI while HTTPS is not announced
// (transferProtocolsSupported, OtaSoftwareUpdateRequestorServer.ts:1139-1140): no request, no DownloadError (neither is an
// OtaDownloadError, OtaSoftwareUpdateRequestorServer.ts:936), Idle with Failure (OtaSoftwareUpdateRequestorServer.ts:939).
func TestOTARequestorHTTPS_Refused(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		scheme    string
		protocols []provdef.DownloadProtocolEnum
	}{
		"http":              {"http", []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps}},
		"https-unannounced": {"https", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newOtaHTTPSServer(t, http.NotFound)
			h := newOtaHarness(t, func(c *OTARequestorConfig) {
				c.TransferProtocols = tc.protocols
				c.HTTPClient = s.srv.Client()
			})
			uri := tc.scheme + "://" + s.srv.Listener.Addr().String() + "/image.ota"
			h.provider.answer = func(int) (provdef.QueryImageResponse, error) { return h.offering(uri, 2), nil }
			h.addActive(t)
			h.r.performUpdateQuery(context.Background())
			if want, got := []string{"1>2/1", "2>1/2"}, states(h.events.transitions()); !slices.Equal(got, want) {
				t.Fatalf("transitions %v, want %v", got, want)
			}
			if s.hits.Load() != 0 || len(h.downloadErrors()) != 0 {
				t.Fatalf("%d requests, DownloadError %+v", s.hits.Load(), h.downloadErrors())
			}
		})
	}
}

// TestOTARequestorHTTPS_FetchRejected: a GET that gets no response is no
// OtaDownloadError — fetch rejects, MatterError.accept rethrows (OtaSoftwareUpdateRequestorServer.ts:934) to
// #queryForUpdate, which treats the provider as without update and returns
// to Idle, for reason Failure where matter.js reports Success
// (BD-Spec-OTARequestor-QueryFailureReason); no DownloadError.
func TestOTARequestorHTTPS_FetchRejected(t *testing.T) {
	t.Parallel()
	s := newOtaHTTPSServer(t, http.NotFound)
	h := newHTTPSHarness(t, s, nil)
	s.srv.Close()
	h.r.performUpdateQuery(context.Background())
	if want, got := []string{"1>2/1", "2>4/1", "4>1/2"}, states(h.events.transitions()); !slices.Equal(got, want) {
		t.Fatalf("transitions %v, want %v", got, want)
	}
	if len(h.downloadErrors()) != 0 {
		t.Fatalf("DownloadError %+v", h.downloadErrors())
	}
	if a := h.r.active[0]; a.PreviousQueryTimestamp == nil {
		t.Fatal("provider not marked as without update")
	}
	h.noDownloadLeft(t)
}

// TestOTARequestorHTTPS_BDXOfferStillWorks: HTTPS announced or not, a
// bdx:// offer downloads over BDX (OtaSoftwareUpdateRequestorServer.ts:1121-1137); the default announces BDX
// alone (OtaSoftwareUpdateRequestorServer.ts:1416).
func TestOTARequestorHTTPS_BDXOfferStillWorks(t *testing.T) {
	t.Parallel()
	for name, protocols := range map[string][]provdef.DownloadProtocolEnum{
		"default":    nil,
		"with-https": {provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newOtaHarness(t, func(c *OTARequestorConfig) { c.TransferProtocols = protocols })
			h.addActive(t)
			h.r.performUpdateQuery(context.Background())
			want := protocols
			if want == nil {
				want = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous}
			}
			if got := h.provider.queries[0].ProtocolsSupported; !slices.Equal(got, want) {
				t.Fatalf("ProtocolsSupported %v, want %v", got, want)
			}
			if h.provider.transfers != 1 || len(h.applier.applied) != 1 {
				t.Fatalf("%d transfers, applied %v", h.provider.transfers, h.applier.applied)
			}
		})
	}

	// BDX not announced: a bdx:// offer is refused (OtaSoftwareUpdateRequestorServer.ts:1122-1128). The
	// config refuses such a list, so the branch is reached by setting the
	// requestor's own copy.
	s := newOtaHTTPSServer(t, http.NotFound)
	h := newHTTPSHarness(t, s, nil)
	h.r.cfg.TransferProtocols = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolHttps}
	h.provider.answer = func(int) (provdef.QueryImageResponse, error) { return h.available(2), nil }
	h.r.performUpdateQuery(context.Background())
	if h.provider.transfers != 0 || len(h.applier.applied) != 0 {
		t.Fatalf("%d transfers, applied %v", h.provider.transfers, h.applier.applied)
	}
}

// TestOTARequestorHTTPS_Config: a protocol the requestor cannot download
// over is refused, as is a list without BDX synchronous, which matter.js's
// query always carries by default (OtaSoftwareUpdateRequestorServer.ts:1411-1416); the list is the
// requestor's own copy.
func TestOTARequestorHTTPS_Config(t *testing.T) {
	t.Parallel()
	base := OTARequestorConfig{Version: versiontest.Profile(), NodeInformation: func() OTANodeInformation { return OTANodeInformation{} }, DownloadDir: t.TempDir()}
	for _, p := range []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxAsynchronous, provdef.DownloadProtocolVendorSpecific} {
		cfg := base
		cfg.TransferProtocols = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous, p}
		if _, err := NewOTASoftwareUpdateRequestor(cfg); err == nil {
			t.Fatalf("protocol %d accepted", p)
		}
	}
	noBDX := base
	noBDX.TransferProtocols = []provdef.DownloadProtocolEnum{provdef.DownloadProtocolHttps}
	if _, err := NewOTASoftwareUpdateRequestor(noBDX); err == nil {
		t.Fatal("a list without BDX synchronous accepted")
	}
	cfg := base
	list := []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps}
	cfg.TransferProtocols = list
	r, err := NewOTASoftwareUpdateRequestor(cfg)
	if err != nil {
		t.Fatal(err)
	}
	list[1] = provdef.DownloadProtocolBdxSynchronous
	hc, ok := r.cfg.HTTPClient.(*http.Client)
	if r.cfg.TransferProtocols[1] != provdef.DownloadProtocolHttps || !ok || hc.Transport != destguard.Default().Transport || hc.CheckRedirect == nil ||
		r.cfg.MaxDownloadSize != defaultOtaMaxDownloadSize || r.cfg.HTTPSIdleTimeout != defaultOtaHTTPSIdleTimeout {
		t.Fatalf("config %+v", r.cfg)
	}
	if !errors.Is(&otaFetchRejected{cause: errOtaHTTPSStalled}, errOtaHTTPSStalled) {
		t.Fatal("otaFetchRejected does not unwrap")
	}

	// The module's redirect policy: https:// targets, ten at most.
	req := func(raw string) *http.Request {
		q, err := http.NewRequest(http.MethodGet, raw, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		return q
	}
	if err := hc.CheckRedirect(req("https://a.example/x"), make([]*http.Request, 9)); err != nil {
		t.Fatal(err)
	}
	if err := hc.CheckRedirect(req("https://a.example/x"), make([]*http.Request, 10)); err == nil {
		t.Fatal("an eleventh redirect followed")
	}
	if err := hc.CheckRedirect(req("http://a.example/x"), nil); !errors.Is(err, errOtaHTTPSRedirectScheme) {
		t.Fatalf("http:// target: %v", err)
	}
}
