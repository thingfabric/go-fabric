// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/dcl"
)

// TestGitHubFilesOfADirectory: an update asks once for each directory on the
// way to the certificates, and takes the .der files in the order of the tree;
// a tree without the directory, or with a file in its place, is a failure that
// names it.
func TestGitHubFilesOfADirectory(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		path  string
		asked []string
		files []string
		fails string
	}{
		"nested":              {"a/b", []string{"/root", "/a", "/b"}, []string{"y.der", "x.der"}, ""},
		"not there":           {"a/c/d", []string{"/root", "/a"}, nil, `path "c" not found`},
		"a file in its place": {"a/f/d", []string{"/root", "/a"}, nil, `path "f" not a directory`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			trees := map[string]string{
				"/root": `{"path":"a","type":"tree","url":"https://api.example/a"}`,
				"/a":    `{"path":"b","type":"tree","url":"https://api.example/b"},{"path":"f","type":"blob","url":"https://api.example/f"}`,
				"/b":    `{"path":"y.der","type":"blob","url":"https://api.example/y"},{"path":"x.der","type":"blob","url":"https://api.example/x"}`,
			}
			var asked []string
			hc := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				path := strings.Replace(r.URL.Path, "/repos/o/r/git/trees/m", "/root", 1)
				asked = append(asked, path)
				return answer(r, fmt.Sprintf(`{"tree":[%s]}`, trees[path])), nil
			})}
			g := newGitHubClient(GitHubConfig{APIURL: "https://api.example", Owner: "o", Repo: "r", Branch: "m"}, &dcl.Client{HTTPClient: hc})
			got, err := g.list(t.Context(), c.path)
			if (err == nil) != (c.fails == "") || err != nil && !strings.Contains(err.Error(), c.fails) {
				t.Fatalf("list = %v, want %q", err, c.fails)
			}
			var files []string
			for _, e := range got {
				files = append(files, e.Path)
			}
			if !slices.Equal(files, c.files) || !slices.Equal(asked, c.asked) {
				t.Fatalf("files %v after asking for %v; want %v after %v", files, asked, c.files, c.asked)
			}
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answer(r *http.Request, body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: r}
}
