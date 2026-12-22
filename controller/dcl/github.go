// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package dcl

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclguard"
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
	// [OpenCertificateStore], which runs the first one (review II,
	// R2-P3-net-07); a negative value is none, as matter.js's GitHub client
	// without a timeout option (packages/general/src/util/Github.ts:131-133).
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

// repo is Github.Repo (Github.ts:147-158): the tree of the branch.
func (g *githubClient) repo() *githubDir {
	return &githubDir{g: g, url: fmt.Sprintf("%s/repos/%s/%s/git/trees/%s", strings.TrimRight(g.cfg.APIURL, "/"), g.cfg.Owner, g.cfg.Repo, g.cfg.Branch)}
}

type githubEntry struct {
	Path string `json:"path"`
	URL  string `json:"url"`
	Type string `json:"type"`
}

// githubDir is Github.Directory (Github.ts:43-142).
type githubDir struct {
	g   *githubClient
	url string
	// named marks a directory whose URL an API answer named.
	named bool

	// mu guards contents.
	mu       sync.Mutex
	contents map[string]githubEntry
}

func (d *githubDir) ls(ctx context.Context) ([]string, error) {
	if err := d.load(ctx); err != nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	names := make([]string, 0, len(d.contents))
	for n := range d.contents {
		names = append(names, n)
	}
	return names, nil
}

func (d *githubDir) cd(ctx context.Context, name string) (*githubDir, error) {
	result := d
	for _, p := range strings.Split(name, "/") {
		e, err := result.find(ctx, p)
		if err != nil {
			return nil, err
		}
		if e.Type != "tree" {
			return nil, fmt.Errorf("dcl: path %q not a directory", p)
		}
		result = &githubDir{g: d.g, url: e.URL, named: true}
	}
	return result, nil
}

func (d *githubDir) getBinary(ctx context.Context, name string) ([]byte, error) {
	e, err := d.find(ctx, name)
	if err != nil {
		return nil, err
	}
	if e.Type != "blob" {
		return nil, fmt.Errorf("dcl: path %q not a regular file", name)
	}
	return d.fetch(ctx, e.URL, true)
}

func (d *githubDir) load(ctx context.Context) error {
	d.mu.Lock()
	loaded := len(d.contents) > 0
	d.mu.Unlock()
	if loaded {
		return nil
	}
	body, err := d.fetch(ctx, d.url, d.named)
	if err != nil {
		return err
	}
	var resp struct {
		Tree []githubEntry `json:"tree"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return err
	}
	if resp.Tree == nil {
		return errors.New("dcl: no tree in fetch response")
	}
	d.mu.Lock()
	d.contents = make(map[string]githubEntry, len(resp.Tree))
	for _, e := range resp.Tree {
		d.contents[e.Path] = e
	}
	d.mu.Unlock()
	return nil
}

func (d *githubDir) find(ctx context.Context, name string) (githubEntry, error) {
	if err := d.load(ctx); err != nil {
		return githubEntry{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	e, ok := d.contents[name]
	if !ok {
		return githubEntry{}, fmt.Errorf("dcl: path %q not found", name)
	}
	return e, nil
}

// fetch is Directory.doFetch (Github.ts:120-141): Accept
// application/vnd.github.raw, any status but 200 an HTTP error. A URL an
// API answer named (named) goes through the ledger-named download
// client, the configured APIURL through the HTTP client.
func (d *githubDir) fetch(ctx context.Context, url string, named bool) ([]byte, error) {
	if timeout := d.g.cfg.Timeout; timeout >= 0 {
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
	hc := d.g.http
	if named {
		hc = d.g.named
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &gitHubHTTPError{msg: fmt.Sprintf("HTTP error %s (%d) from %s", http.StatusText(resp.StatusCode), resp.StatusCode, url), status: resp.StatusCode}
	}
	// Bounded as the ledger's answers are (dclguard.MaxResponseBody, W4-ctlint-10).
	return io.ReadAll(http.MaxBytesReader(nil, resp.Body, dclguard.MaxResponseBody))
}
