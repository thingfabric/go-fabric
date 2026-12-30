// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/general/src/util/Github.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclseam"
)

// GitHubConfig names the development-certificate repository — matter.js
// DclGithubConfig (DclConfig.ts:34-53).
type GitHubConfig struct {
	// APIURL is the GitHub API; empty is https://api.github.com. It is
	// the host's choice, so its request and the redirects it answers go
	// through the ledger client's HTTP client ([dcl.Client].HTTPClient or
	// http.DefaultClient), not through the guarded client of the URLs its
	// answers name.
	APIURL string
	// Owner, Repo and Branch name the repository.
	Owner, Repo, Branch string
	// CertPath is the directory of the PAA .der files, CDSignerCertPath
	// that of the CD signers.
	CertPath, CDSignerCertPath string
	// Timeout bounds each request; 0 is [DefaultTimeout], the ledger's
	// bound, so a server that never answers cannot hold an update — or
	// [OpenCertificateStore], which runs the first one; a negative value is
	// none, as matter.js's GitHub client without a timeout option
	// (packages/general/src/util/Github.ts:131-133).
	Timeout time.Duration
}

// defaultGitHubConfig is DclGithubConfig.defaults (DclConfig.ts:46-52):
// connectedhomeip's development certificates on master.
var defaultGitHubConfig = GitHubConfig{
	APIURL: "https://api.github.com",
	Owner:  "project-chip", Repo: "connectedhomeip", Branch: "master",
	CertPath:         "credentials/development/paa-root-certs",
	CDSignerCertPath: "credentials/development/cd-certs",
}

// githubClient is matter.js's minimal GitHub client
// (packages/general/src/util/Github.ts:19-159) over the git trees API.
type githubClient struct {
	cfg GitHubConfig
	// http asks the repository's tree at the configured APIURL; named
	// fetches every URL an API answer names (a subtree, a file), foreign
	// data as a URL a ledger record names is, so through the download
	// client of a ledger-named URL ([dcl.Client].AllowPrivateDestinations).
	http, named *http.Client
}

// newGitHubClient is the GitHub client of the store whose ledger client
// is c: c's HTTP client for the configured APIURL, c's ledger-named
// download client for the URLs the API's answers name.
func newGitHubClient(cfg GitHubConfig, c *dcl.Client) *githubClient {
	d := defaultGitHubConfig
	if cfg.APIURL == "" {
		cfg.APIURL = d.APIURL
	}
	if cfg.Owner == "" {
		cfg.Owner, cfg.Repo, cfg.Branch = d.Owner, d.Repo, d.Branch
	}
	if cfg.CertPath == "" {
		cfg.CertPath = d.CertPath
	}
	if cfg.CDSignerCertPath == "" {
		cfg.CDSignerCertPath = d.CDSignerCertPath
	}
	return &githubClient{cfg: cfg, http: httpClient(c), named: ledgerURLClient(c)}
}

// gitHubHTTPError is Github.HttpError (Github.ts:29-41).
type gitHubHTTPError struct {
	msg    string
	status int
}

func (e *gitHubHTTPError) Error() string { return e.msg }

// isRateLimit: the statuses GitHub signals rate limiting with.
func (e *gitHubHTTPError) isRateLimit() bool { return e.status == 403 || e.status == 429 }

// githubEntry is one entry of a tree, as the API lists it: a subtree or a
// file, and the URL it is read from.
type githubEntry struct {
	Path string `json:"path"`
	URL  string `json:"url"`
	Type string `json:"type"`
}

// list reads the directory path of the branch, from the root down: one request
// for each directory on the way, and one for its own entries.
func (g *githubClient) list(ctx context.Context, path string) ([]githubEntry, error) {
	root := fmt.Sprintf("%s/repos/%s/%s/git/trees/%s", strings.TrimRight(g.cfg.APIURL, "/"), g.cfg.Owner, g.cfg.Repo, g.cfg.Branch)
	entries, err := g.tree(ctx, root, false)
	for name := range strings.SplitSeq(path, "/") {
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(entries, func(e githubEntry) bool { return e.Path == name })
		switch {
		case i < 0:
			return nil, fmt.Errorf("dcl: path %q not found", name)
		case entries[i].Type != "tree":
			return nil, fmt.Errorf("dcl: path %q not a directory", name)
		}
		entries, err = g.tree(ctx, entries[i].URL, true)
	}
	return entries, err
}

// tree reads the entries of the tree at url.
func (g *githubClient) tree(ctx context.Context, url string, named bool) ([]githubEntry, error) {
	body, err := g.fetch(ctx, url, named)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Tree []githubEntry `json:"tree"`
	}
	if !dclseam.ItemsWithin(body, dclseam.MaxAnswerItems) {
		return nil, fmt.Errorf("dcl: the tree at %s passes %d items", url, dclseam.MaxAnswerItems)
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, err
	}
	if resp.Tree == nil {
		return nil, errors.New("dcl: no tree in fetch response")
	}
	return resp.Tree, nil
}

// read is the content of a file of the repository.
func (g *githubClient) read(ctx context.Context, file githubEntry) ([]byte, error) {
	if file.Type != "blob" {
		return nil, fmt.Errorf("dcl: path %q not a regular file", file.Path)
	}
	return g.fetch(ctx, file.URL, true)
}

// fetch asks for the raw form; any status but 200 is a [gitHubHTTPError]. A
// URL an API answer named (named) goes through the ledger-named download
// client, the configured APIURL through the HTTP client.
func (g *githubClient) fetch(ctx context.Context, url string, named bool) ([]byte, error) {
	if timeout := g.cfg.Timeout; timeout >= 0 {
		if timeout == 0 {
			timeout = dcl.DefaultTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.raw")
	hc := g.http
	if named {
		hc = g.named
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &gitHubHTTPError{msg: fmt.Sprintf("HTTP error %s (%d) from %s", http.StatusText(resp.StatusCode), resp.StatusCode, url), status: resp.StatusCode}
	}
	// Bounded as the ledger's answers are (dclseam.MaxResponseBody).
	return io.ReadAll(http.MaxBytesReader(nil, resp.Body, dclseam.MaxResponseBody))
}
