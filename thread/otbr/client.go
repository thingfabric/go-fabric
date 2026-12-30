// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/thread-br-client/src/otbr-rest/OtbrRestClient.ts (matter.js) — pin lifts are followed function by function.

package otbr

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/thread"
)

// DefaultPort is the OTBR REST listener's port (OtbrRestClient.ts:59).
const DefaultPort = 8081

// DefaultTimeout bounds every request, its body included
// (OtbrRestClient.ts:60, :790-812).
const DefaultTimeout = 5 * time.Second

// Config is a [Client]'s connection: OtbrRestClientOptions
// (OtbrRestClient.ts:53-57).
type Config struct {
	// Host is the border router's host name or address; an IPv6 literal
	// is bracketed (OtbrRestClient.ts:166), a zone written as in
	// "fe80::1%eth0". Required.
	Host string
	// Port is the REST port; 0 is [DefaultPort].
	Port int
	// Timeout bounds each request; 0 is [DefaultTimeout].
	Timeout time.Duration
	// HTTPClient sends the requests. Nil is a client on its own clone of
	// http.DefaultTransport — so no process-wide
	// http.DefaultTransport.CloseIdleConnections (httptest.Server.Close
	// calls one) can break a dataset PUT in flight on a reused
	// connection — that follows no redirect: a 3xx
	// answer is a status error, so neither a GET nor the dataset PUT —
	// the network key in its body — is sent where the border router's
	// answer points. It uses no proxy, whatever the environment names: the
	// requests are plain HTTP to a border router, and the dataset among them
	// is not a third machine's to read. A host that needs redirects followed
	// or a proxy passes its own client, which is used as given.
	HTTPClient *http.Client
	// Clock measures Timeout and stamps a [Probe]'s Capability.ProbedAt;
	// the system clock when nil.
	Clock clock.Clock
	// Logger takes the debug lines of [Client.Diagnostics] (an entry or a
	// field skipped for its shape); slog.Default when nil.
	Logger *slog.Logger
}

// Client is a thin HTTP client for the OTBR REST API, matter.js's
// OtbrRestClient (OtbrRestClient.ts:143-847). Every method fails with an
// [*Error]: [CodeUnreachable] on a network failure or a timeout,
// [CodeProtocol] on a response of the wrong shape, the status's code
// (codeForStatus) on a non-2xx status. A Client is safe for concurrent
// use.
type Client struct {
	baseURL string
	timeout time.Duration
	http    *http.Client
	clock   clock.Clock
	logger  *slog.Logger
	sweeps  sweeps
}

// NewClient returns a client of the border router cfg names.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Host == "" {
		return nil, errors.New("otbr: no host")
	}
	port := cfg.Port
	if port == 0 {
		port = DefaultPort
	}
	// A zone's "%" is escaped in a URL (RFC 6874).
	host := strings.ReplaceAll(cfg.Host, "%", "%25")
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	c := &Client{baseURL: "http://" + host + ":" + strconv.Itoa(port), timeout: cfg.Timeout, http: cfg.HTTPClient, clock: cfg.Clock, logger: cfg.Logger}
	if c.timeout == 0 {
		c.timeout = DefaultTimeout
	}
	if c.logger == nil {
		c.logger = slog.Default()
	}
	if c.http == nil {
		c.http = &http.Client{Transport: ownTransport(), CheckRedirect: refuseRedirect}
	}
	return c, nil
}

// ownTransport is a clone of http.DefaultTransport, so the default
// client keeps its own connection pool, and without the environment's proxy;
// a host that replaced http.DefaultTransport with another RoundTripper keeps
// it (nil).
func ownTransport() http.RoundTripper {
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		own := t.Clone()
		own.Proxy = nil
		return own
	}
	return nil
}

// refuseRedirect is the default client's CheckRedirect: the redirect's
// own answer is returned, not followed.
func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// BaseURL is "http://host:port" (OtbrRestClient.ts:171-173).
func (c *Client) BaseURL() string { return c.baseURL }

// NodeInfo is the /node summary (OtbrRestClient.ts:21-32), binary fields
// as bytes. NumOfRouter is -1 on builds that send neither numOfRouter nor
// its post-2024 alias routerCount.
type NodeInfo struct {
	BaID        []byte
	State       string
	NumOfRouter int
	RlocAddress string
	ExtAddress  []byte
	NetworkName string
	Rloc16      uint16
	LeaderData  thread.LeaderData
	ExtPANID    []byte
}

// response is a fetched body.
type response struct {
	status int
	body   []byte
}

func (r response) ok() bool { return r.status >= 200 && r.status < 300 }

// do sends one request inside the timeout, its body read inside it too —
// a border router that sends the headers and then stalls the body is a
// timeout (OtbrRestClient.ts:790-812, :814-846). A transport failure is
// [CodeUnreachable].
func (c *Client) do(ctx context.Context, method, path, accept, contentType string, body []byte) (response, error) {
	ctx, cancel := clock.WithTimeout(ctx, c.clock, c.timeout)
	defer cancel()
	resp, err := c.send(ctx, method, path, accept, contentType, body)
	if err != nil {
		return response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	// A misbehaving border router costs bounded memory; matter.js reads the
	// whole answer (OtbrRestClient.ts:757-788).
	text, err := io.ReadAll(http.MaxBytesReader(nil, resp.Body, bodyLimit(path)))
	if err != nil {
		return response{}, &Error{Code: CodeUnreachable, Message: fmt.Sprintf("%s %s failed", method, path), Cause: err}
	}
	return response{status: resp.StatusCode, body: text}, nil
}

// send sends one request and returns the answer with its body unread.
func (c *Client) send(ctx context.Context, method, path, accept, contentType string, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return nil, &Error{Code: CodeUnreachable, Message: fmt.Sprintf("%s %s failed", method, path), Cause: err}
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, &Error{Code: CodeUnreachable, Message: fmt.Sprintf("%s %s failed", method, path), Cause: err}
	}
	return resp, nil
}

// The bounds of a border router's answer: maxCollectionBody that of the
// endpoints with one entry per device of the network, maxResponseBody that of
// the others. Both are chosen; the sizes a border router of a large network
// sends have not been measured.
const (
	maxResponseBody   = 1 << 20
	maxCollectionBody = 8 << 20
)

func bodyLimit(path string) int64 {
	switch path {
	case pathDevices, pathDiagnosticsCollection, pathDiagnostics:
		return maxCollectionBody
	}
	return maxResponseBody
}

// maxEntries is how many entries of an answer with one per device are read.
// An entry of a few bytes costs hundreds decoded, so the bound of the body
// does not bound the memory. The number is the module's own, four times the
// devices a collection queries: a border router that kept the results of
// earlier collections sends them as well.
const maxEntries = 4 * maxDevices

// The endpoints with one entry per device.
const (
	pathDevices               = "/api/devices"
	pathDiagnosticsCollection = "/api/diagnostics"
	pathDiagnostics           = "/diagnostics"
)

// statusError is a non-2xx answer (OtbrRestClient.ts:762-766).
func statusError(method, path string, status int) *Error {
	return &Error{Code: codeForStatus(status), Message: fmt.Sprintf("%s %s returned %d", method, path, status), HTTPStatus: status}
}

// fetchJSON is #fetchJson (OtbrRestClient.ts:757-777): the JSON body, nil
// for 204. Its caller reads the shape it expects from it.
func (c *Client) fetchJSON(ctx context.Context, path string) (json.RawMessage, error) {
	r, err := c.do(ctx, http.MethodGet, path, "application/json", "", nil)
	if err != nil {
		return nil, err
	}
	if r.status == http.StatusNoContent {
		return nil, nil
	}
	if !r.ok() {
		return nil, statusError(http.MethodGet, path, r.status)
	}
	var body json.RawMessage
	if err := json.Unmarshal(r.body, &body); err != nil {
		return nil, &Error{Code: CodeProtocol, Message: fmt.Sprintf("GET %s returned non-JSON body", path), Cause: err}
	}
	return body, nil
}

// fetchText is #fetchText (OtbrRestClient.ts:779-788): false on 204.
func (c *Client) fetchText(ctx context.Context, path string) (text string, ok bool, err error) {
	r, err := c.do(ctx, http.MethodGet, path, "text/plain", "", nil)
	if err != nil {
		return "", false, err
	}
	if r.status == http.StatusNoContent {
		return "", false, nil
	}
	if !r.ok() {
		return "", false, statusError(http.MethodGet, path, r.status)
	}
	return string(r.body), true, nil
}

// mutate is #mutate (OtbrRestClient.ts:814-846): the body drained inside
// the timeout, a non-2xx status its code.
func (c *Client) mutate(ctx context.Context, method, path, contentType string, body []byte) error {
	r, err := c.do(ctx, method, path, "", contentType, body)
	if err != nil {
		return err
	}
	if !r.ok() {
		return statusError(method, path, r.status)
	}
	return nil
}

// fetch reads the JSON at path as what as reads, [CodeProtocol] for another
// shape.
func fetch[T any](ctx context.Context, c *Client, path, what string, as func(json.RawMessage) (T, bool)) (T, error) {
	var none T
	body, err := c.fetchJSON(ctx, path)
	if err != nil {
		return none, err
	}
	v, ok := as(body)
	if !ok {
		return none, protocolError("GET %s did not return %s", path, what)
	}
	return v, nil
}

// Node fetches /node (getNode, OtbrRestClient.ts:183-208): every field
// typed, the binary ones decoded from hex in their sizes, rloc16 a JSON
// number or a hex string.
func (c *Client) Node(ctx context.Context) (NodeInfo, error) {
	w, err := fetchRecord[wireNode](ctx, c, "/node")
	if err != nil {
		return NodeInfo{}, err
	}
	routers, err := w.routers()
	if err != nil {
		return NodeInfo{}, err
	}
	baID, err := parseHexBytes(w.BaID.value, "/node.baId", 16)
	if err != nil {
		return NodeInfo{}, err
	}
	extAddress, err := parseHexBytes(w.ExtAddress.value, "/node.extAddress", 8)
	if err != nil {
		return NodeInfo{}, err
	}
	extPANID, err := parseHexBytes(w.ExtPANID.value, "/node.extPanId", 8)
	if err != nil {
		return NodeInfo{}, err
	}
	return NodeInfo{
		BaID: baID, State: w.State.value, NumOfRouter: routers, RlocAddress: w.RlocAddress.value, ExtAddress: extAddress,
		NetworkName: w.NetworkName.value, Rloc16: w.Rloc16.value, LeaderData: w.LeaderData.value.leaderData(), ExtPANID: extPANID,
	}, nil
}

// wireNode is the /node record. The router count has another name since 2024
// and is missing on some builds.
type wireNode struct {
	BaID        text                   `json:"baId"`
	State       text                   `json:"state"`
	NumOfRouter json.RawMessage        `json:"numOfRouter"`
	RouterCount json.RawMessage        `json:"routerCount"`
	RlocAddress text                   `json:"rlocAddress"`
	ExtAddress  text                   `json:"extAddress"`
	NetworkName text                   `json:"networkName"`
	Rloc16      shortAddress           `json:"rloc16"`
	LeaderData  record[wireLeaderData] `json:"leaderData"`
	ExtPANID    text                   `json:"extPanId"`
}

// wireNodeProbe is what a probe reads of the /node record.
type wireNodeProbe struct {
	NetworkName text `json:"networkName"`
	ExtPANID    text `json:"extPanId"`
}

// fetchRecord reads the object at path into the wire struct W, every
// required field there.
func fetchRecord[W any](ctx context.Context, c *Client, path string) (W, error) {
	w, err := fetch(ctx, c, path, "an object", asRecord[W])
	if err == nil {
		err = checkFields(path, w)
	}
	return w, err
}

// routers is the node's router count under the name its build gives it
// (OtbrRestClient.ts:200), -1 without one: an integer within a byte, as
// Rloc16 is checked for its range.
func (w wireNode) routers() (int, error) {
	count, name := w.NumOfRouter, "numOfRouter"
	if _, ok := asNumber(count); !ok {
		count, name = w.RouterCount, "routerCount"
	}
	if _, ok := asNumber(count); !ok {
		return -1, nil
	}
	var n integer[uint8]
	_ = n.UnmarshalJSON(count) // check says what is wrong
	return int(n.value), n.check("/node", name)
}

// ProbeNode is the light probe of /node (probeNode, OtbrRestClient.ts:
// 210-232): the observed key casing, the network name and the Extended
// PAN ID, without validating the rest of the node.
func (c *Client) ProbeNode(ctx context.Context) (format KeyFormat, networkName string, extPANID []byte, err error) {
	body, err := c.fetchJSON(ctx, "/node")
	if err != nil {
		return "", "", nil, err
	}
	w, ok := asRecord[wireNodeProbe](body)
	if format = keyFormat(body); !ok || format == "" {
		return "", "", nil, protocolError("/node answered with something else than a node")
	}
	if err := checkFields("/node", w); err != nil {
		return "", "", nil, err
	}
	extPANID, err = parseHexBytes(w.ExtPANID.value, "/node.extPanId", 8)
	if err != nil {
		return "", "", nil, err
	}
	return format, w.NetworkName.value, extPANID, nil
}

// Diagnostics fetches the records of /diagnostics (getDiagnostics,
// OtbrRestClient.ts:234-251, with translation.ts:264-377). A field a record
// does not carry, or carries in an unexpected shape, stays nil, the latter
// logged at debug level on the [Config]'s Logger (a [BorderRouter] logs on
// its [BorderRouterConfig].Logger). An entry that is not an object is left
// out; past 1024 entries the rest is, with a warning.
func (c *Client) Diagnostics(ctx context.Context) ([]thread.DiagnosticResponse, error) {
	return c.diagnostics(ctx, c.logger)
}

func (c *Client) diagnostics(ctx context.Context, log *slog.Logger) ([]thread.DiagnosticResponse, error) {
	entries, err := c.entries(ctx, log, pathDiagnostics, firstEntries)
	if err != nil {
		return nil, err
	}
	return translateEntries(entries, log), nil
}

func translateEntries(entries []json.RawMessage, log *slog.Logger) []thread.DiagnosticResponse {
	var out []thread.DiagnosticResponse
	for _, e := range entries {
		if r, ok := translateEntry(e, log); ok {
			out = append(out, r)
		}
	}
	return out
}

// DatasetHex is the active and pending dataset as the border router
// serves them, "" for none (OtbrDatasetHex, OtbrRestClient.ts:34-37).
type DatasetHex struct {
	Active, Pending string
}

// Datasets fetches both datasets' hex (getDataset, OtbrRestClient.ts:
// 253-272); 204 is none.
func (c *Client) Datasets(ctx context.Context) (DatasetHex, error) {
	active, _, err := c.fetchText(ctx, "/node/dataset/active")
	if err != nil {
		return DatasetHex{}, err
	}
	pending, _, err := c.fetchText(ctx, "/node/dataset/pending")
	if err != nil {
		return DatasetHex{}, err
	}
	return DatasetHex{Active: active, Pending: pending}, nil
}

// jsonString is #getJsonString (OtbrRestClient.ts:526-532).
func (c *Client) jsonString(ctx context.Context, path string) (string, error) {
	return fetch(ctx, c, path, "a string", asString)
}

// State fetches the node role from /node/state ("router", "leader",
// "child", "detached", "disabled"; getState, OtbrRestClient.ts:274-282).
func (c *Client) State(ctx context.Context) (thread.DeviceRole, error) {
	s, err := c.jsonString(ctx, "/node/state")
	return thread.DeviceRole(s), err
}

// NetworkName fetches /node/network-name (OtbrRestClient.ts:284-289).
func (c *Client) NetworkName(ctx context.Context) (string, error) {
	return c.jsonString(ctx, "/node/network-name")
}

// Rloc fetches the RLOC IPv6 address from /node/rloc
// (OtbrRestClient.ts:291-296).
func (c *Client) Rloc(ctx context.Context) (string, error) {
	return c.jsonString(ctx, "/node/rloc")
}

// Rloc16 fetches /node/rloc16 (OtbrRestClient.ts:298-303).
func (c *Client) Rloc16(ctx context.Context) (uint16, error) {
	n, err := c.jsonUint(ctx, "/node/rloc16", math.MaxUint16)
	return uint16(n), err //nolint:gosec // G115: bounded by jsonUint
}

// NumOfRouter fetches /node/num-of-router (OtbrRestClient.ts:305-310): an
// integer within a byte, else [CodeProtocol].
func (c *Client) NumOfRouter(ctx context.Context) (int, error) {
	n, err := c.jsonUint(ctx, "/node/num-of-router", maxNumOfRouter)
	return int(n), err //nolint:gosec // G115: bounded by jsonUint
}

// jsonUint is #getJsonNumber (OtbrRestClient.ts:534-540) for an integer
// within [0, max].
func (c *Client) jsonUint(ctx context.Context, path string, maxValue uint64) (uint64, error) {
	return fetch(ctx, c, path, "an integer in its range", func(raw json.RawMessage) (uint64, bool) { return asUint(raw, maxValue) })
}

// maxNumOfRouter bounds a router count the border router reports. The
// bound is the module's own: a count of a Thread network's routers that is
// not an integer within a byte is a border router's error, as an
// out-of-range RLOC16 is. matter.js takes any finite number
// (notes/parity/by_design.md BD-Matter-OTBR-RouterCountRangeChecked).
const maxNumOfRouter = math.MaxUint8

// hexEndpoint is a JSON string of n hex bytes at path.
func (c *Client) hexEndpoint(ctx context.Context, path string, n int) ([]byte, error) {
	s, err := c.jsonString(ctx, path)
	if err != nil {
		return nil, err
	}
	return parseHexBytes(s, path, n)
}

// ExtAddress fetches the 8-byte extended address from /node/ext-address
// (OtbrRestClient.ts:312-317).
func (c *Client) ExtAddress(ctx context.Context) ([]byte, error) {
	return c.hexEndpoint(ctx, "/node/ext-address", 8)
}

// ExtPANID reads /node/ext-panid, 8 bytes (OtbrRestClient.ts:319-324).
func (c *Client) ExtPANID(ctx context.Context) ([]byte, error) {
	return c.hexEndpoint(ctx, "/node/ext-panid", 8)
}

// BorderAgentID reads /node/ba-id, 16 bytes (OtbrRestClient.ts:326-333);
// [CodeUnsupported] on older firmware.
func (c *Client) BorderAgentID(ctx context.Context) ([]byte, error) {
	return c.hexEndpoint(ctx, "/node/ba-id", 16)
}

// LeaderData fetches /node/leader-data (OtbrRestClient.ts:335-351).
func (c *Client) LeaderData(ctx context.Context) (thread.LeaderData, error) {
	w, err := fetchRecord[wireLeaderData](ctx, c, "/node/leader-data")
	if err != nil {
		return thread.LeaderData{}, err
	}
	return w.leaderData(), nil
}

// dataset is #getDataset (OtbrRestClient.ts:509-519): nil on 204 or an
// empty body; the TLVs of the hex, which must decode as an operational
// dataset (matter.js decodes it with OperationalDataset.decode; a dataset
// that does not is [CodeProtocol]).
func (c *Client) dataset(ctx context.Context, path string) ([]byte, error) {
	text, ok, err := c.fetchText(ctx, path)
	if err != nil || !ok || text == "" {
		return nil, err
	}
	ds, err := thread.DecodeDatasetHex(text)
	if err != nil {
		return nil, &Error{Code: CodeProtocol, Message: fmt.Sprintf("GET %s returned an undecodable dataset", path), Cause: err}
	}
	return ds.Raw, nil
}

// ActiveDataset fetches the active dataset's TLVs, nil when the border
// router has none (getActiveDataset, OtbrRestClient.ts:353-360).
func (c *Client) ActiveDataset(ctx context.Context) ([]byte, error) {
	return c.dataset(ctx, "/node/dataset/active")
}

// PendingDataset fetches the pending dataset's TLVs, nil when there is
// none (getPendingDataset, OtbrRestClient.ts:362-369).
func (c *Client) PendingDataset(ctx context.Context) ([]byte, error) {
	return c.dataset(ctx, "/node/dataset/pending")
}

// CoprocessorVersion fetches the RCP's version string
// (OtbrRestClient.ts:371-378); [CodeUnsupported] on older firmware.
func (c *Client) CoprocessorVersion(ctx context.Context) (string, error) {
	return c.jsonString(ctx, "/node/coprocessor/version")
}

// CommissionerState fetches the on-border-router commissioner's state
// (OtbrRestClient.ts:380-387); [CodeUnsupported] without one. Its setter
// is not wrapped (package doc).
func (c *Client) CommissionerState(ctx context.Context) (string, error) {
	return c.jsonString(ctx, "/node/commissioner/state")
}

// Joiners fetches the commissioner's pending joiners, each as the border
// router sent it (getJoiners, OtbrRestClient.ts:389-403).
func (c *Client) Joiners(ctx context.Context) ([]json.RawMessage, error) {
	return fetch(ctx, c, "/node/commissioner/joiner", "an array", asList)
}

// collection reads a collection response as an array, the bare form or
// the JSON:API envelope {data: [...]} (asCollectionArray,
// OtbrRestClient.ts:92-100).
func collection(body json.RawMessage) (entryList, bool) {
	if envelope, ok := asRecord[struct {
		Data json.RawMessage `json:"data"`
	}](body); ok {
		body = envelope.Data
	}
	return firstEntries(body)
}

// entries fetches an answer with one entry per device, at most [maxEntries]
// of them.
func (c *Client) entries(ctx context.Context, log *slog.Logger, path string, read func(json.RawMessage) (entryList, bool)) ([]json.RawMessage, error) {
	answer, err := fetch(ctx, c, path, "an array", read)
	if answer.more {
		log.Warn("otbr.diagnostics.entries_left_out", slog.String("path", path), slog.Int("max", maxEntries))
	}
	return answer.list, err
}

// DiagnosticsCollection fetches the post-2024 diagnostics collection
// /api/diagnostics, each entry as the border router sent it
// (getDiagnosticsCollection, OtbrRestClient.ts:627-634). It holds what the
// border router's actions last collected; [Client.CollectDiagnostics] has it
// collect them anew. Past 1024 entries the rest is left out, with a warning.
func (c *Client) DiagnosticsCollection(ctx context.Context) ([]json.RawMessage, error) {
	return c.entries(ctx, c.logger, pathDiagnosticsCollection, collection)
}

// Devices fetches the discovered-device directory /api/devices, each entry
// as the border router sent it (listDevices, OtbrRestClient.ts:636-640). Past
// 1024 entries the rest is left out, with a warning.
func (c *Client) Devices(ctx context.Context) ([]json.RawMessage, error) {
	return c.entries(ctx, c.logger, pathDevices, collection)
}

// DiagnosticsAPI is the diagnostics flavour a border router serves
// (OtbrRestCapability.ts:23-28).
type DiagnosticsAPI string

// The diagnostics flavours.
const (
	// DiagnosticsAPICollection is /api/diagnostics, where a request is an
	// action (builds since 2024).
	DiagnosticsAPICollection DiagnosticsAPI = "collection"
	// DiagnosticsAPILegacy is the GET /diagnostics snapshot.
	DiagnosticsAPILegacy DiagnosticsAPI = "legacy"
	// DiagnosticsAPINone is neither.
	DiagnosticsAPINone DiagnosticsAPI = "none"
)

// DetectDiagnosticsAPI tells the flavour by the endpoints' statuses alone
// (detectDiagnosticsApi, OtbrRestClient.ts:647-686): a 404 is a negative
// answer, only a network failure an error.
func (c *Client) DetectDiagnosticsAPI(ctx context.Context) (DiagnosticsAPI, error) {
	for _, probe := range []struct {
		path string
		api  DiagnosticsAPI
	}{{pathDiagnosticsCollection, DiagnosticsAPICollection}, {pathDiagnostics, DiagnosticsAPILegacy}} {
		served, err := c.serves(ctx, probe.path)
		if err != nil {
			return "", err
		}
		if served {
			return probe.api, nil
		}
	}
	return DiagnosticsAPINone, nil
}

// serves reports whether path answers 2xx, without reading the answer, which
// may be large (#probeOk, OtbrRestClient.ts:666-686).
func (c *Client) serves(ctx context.Context, path string) (bool, error) {
	ctx, cancel := clock.WithTimeout(ctx, c.clock, c.timeout)
	defer cancel()
	resp, err := c.send(ctx, http.MethodGet, path, "application/json", "", nil)
	if err != nil {
		return false, err
	}
	_ = resp.Body.Close()
	return response{status: resp.StatusCode}.ok(), nil
}

// The mutating requests of a collection, reached only through
// [Client.CollectDiagnostics].

// clearDiagnostics drops the results the border router keeps: DELETE
// /api/diagnostics (clearDiagnostics, OtbrRestClient.ts:642-645).
func (c *Client) clearDiagnostics(ctx context.Context) error {
	return c.mutate(ctx, http.MethodDelete, pathDiagnosticsCollection, "", nil)
}

// actionKind is a task the client may have a border router run. The two
// below are all there are; startAction posts no other.
type actionKind string

const (
	// actionUpdateDeviceCollection has the border router look for the
	// network's devices.
	actionUpdateDeviceCollection actionKind = "updateDeviceCollectionTask"
	// actionGetNetworkDiagnostic has it query one device.
	actionGetNetworkDiagnostic actionKind = "getNetworkDiagnosticTask"
)

// jsonAPI is the media type of the action endpoints.
const jsonAPI = "application/vnd.api+json"

// startAction starts a task and returns its id: POST /api/actions (postAction,
// OtbrRestClient.ts:570-590).
func (c *Client) startAction(ctx context.Context, kind actionKind, attributes any) (id string, err error) {
	if kind != actionUpdateDeviceCollection && kind != actionGetNetworkDiagnostic {
		return "", fmt.Errorf("otbr: the task %q is not a diagnostic one", kind)
	}
	const path = "/api/actions"
	type task struct {
		Type       actionKind `json:"type"`
		Attributes any        `json:"attributes"`
	}
	body, err := json.Marshal(map[string][]task{"data": {{Type: kind, Attributes: attributes}}})
	if err != nil {
		return "", err
	}
	r, err := c.do(ctx, http.MethodPost, path, jsonAPI, jsonAPI, body)
	if err != nil {
		return "", err
	}
	if !r.ok() {
		return "", statusError(http.MethodPost, path, r.status)
	}
	started, _ := collection(r.body)
	if len(started.list) > 0 {
		w, _ := asRecord[struct {
			ID text `json:"id"`
		}](started.list[0])
		id = w.ID.value
	}
	if !usableActionID(id) {
		return "", protocolError("POST %s returned no usable action id", path)
	}
	return id, nil
}

// maxActionID is the longest action id taken.
const maxActionID = 128

// usableActionID reports whether id can stand as one part of a path as it is:
// the characters a URL leaves unescaped, and neither of the dot segments.
func usableActionID(id string) bool {
	if id == "" || len(id) > maxActionID || id == "." || id == ".." {
		return false
	}
	return !strings.ContainsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("._~-", r)
	})
}

// actionStatus is the status of a started task (getAction,
// OtbrRestClient.ts:598-625).
func (c *Client) actionStatus(ctx context.Context, id string) (string, error) {
	path := "/api/actions/" + id
	r, err := c.do(ctx, http.MethodGet, path, jsonAPI, "", nil)
	if err != nil {
		return "", err
	}
	if !r.ok() {
		return "", statusError(http.MethodGet, path, r.status)
	}
	type attributes struct {
		Status text `json:"status"`
	}
	type action struct {
		Attributes record[attributes] `json:"attributes"`
	}
	w, _ := asRecord[struct {
		Data record[action] `json:"data"`
	}](r.body)
	if err := checkFields(path, w); err != nil {
		return "", err
	}
	return w.Data.value.Attributes.value.Status.value, nil
}

// The mutating operations on the border router itself, reached only through
// [BorderRouter].

// setState enables or disables the Thread interface: PUT /node/state with
// "enable" or "disable" as JSON (setState, OtbrRestClient.ts:405-415).
func (c *Client) setState(ctx context.Context, enable bool) error {
	body := `"disable"`
	if enable {
		body = `"enable"`
	}
	return c.mutate(ctx, http.MethodPut, "/node/state", "application/json", []byte(body))
}

// setDataset PUTs the TLVs in hex, as text/plain, to one of the two dataset
// endpoints (setActiveDataset, setPendingDataset, #putDataset,
// OtbrRestClient.ts:417-442, :521-524). The border router refuses a new active
// dataset while its Thread interface is up: [CodeConflict].
func (c *Client) setDataset(ctx context.Context, pending bool, tlvs []byte) error {
	path := "/node/dataset/active"
	if pending {
		path = "/node/dataset/pending"
	}
	return c.mutate(ctx, http.MethodPut, path, "text/plain", []byte(hex.EncodeToString(tlvs)))
}

// deleteActiveDataset clears the active dataset: DELETE
// /node/dataset/active (OtbrRestClient.ts:428-433).
func (c *Client) deleteActiveDataset(ctx context.Context) error {
	return c.mutate(ctx, http.MethodDelete, "/node/dataset/active", "", nil)
}
