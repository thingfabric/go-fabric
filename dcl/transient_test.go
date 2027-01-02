// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestIsTransient: a failure to get an answer is transient, an answer is not,
// whatever wraps it.
func TestIsTransient(t *testing.T) {
	t.Parallel()
	down := &ResponseError{Code: 500, Err: io.ErrUnexpectedEOF}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":                      {nil, false},
		"not reached":              {down, true},
		"the ledger is overloaded": {&ResponseError{Code: codeUnavailable}, true},
		"a proxy's error body":     {&ResponseError{}, true},
		"not found":                {&ResponseError{Code: CodeNotFound}, false},
		"an invalid argument":      {&ResponseError{Code: 3}, false},
		"an unknown schema":        {dclErrorf("unknown"), false},
		"wrapped":                  {fmt.Errorf("check: %w", down), true},
		"one of several":           {errors.Join(errors.New("other"), &ResponseError{Code: CodeNotFound}, fmt.Errorf("x: %w", down)), true},
		"none of several":          {errors.Join(errors.New("other"), &ResponseError{Code: CodeNotFound}), false},
	} {
		if got := IsTransient(tc.err); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// TestDownloadFailureIsTransient: a download that broke off or that the server
// cannot serve now is transient; one the server refuses, or whose bytes could not
// be written, is not.
func TestDownloadFailureIsTransient(t *testing.T) {
	t.Parallel()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/busy":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/gone":
			w.WriteHeader(http.StatusGone)
		case "/short":
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write([]byte("four"))
		default:
			_, _ = w.Write([]byte("image"))
		}
	}))
	t.Cleanup(srv.Close)
	o := &OTAVersions{Client: &Client{HTTPClient: srv.Client()}}
	for path, tc := range map[string]struct {
		w    io.Writer
		want bool
	}{
		"/busy": {io.Discard, true}, "/gone": {io.Discard, false}, "/short": {io.Discard, true}, "/image": {failingWriter{}, false},
	} {
		err := o.Download(context.Background(), SoftwareVersion{OTAURL: srv.URL + path}, tc.w)
		if err == nil || IsTransient(err) != tc.want {
			t.Errorf("%s: %v, transient %v, want %v", path, err, IsTransient(err), tc.want)
		}
	}
}
