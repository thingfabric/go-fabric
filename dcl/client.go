// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclClient.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/dclseam"
	"thingfabric.dev/go-fabric/internal/destguard"
)

// The ledger's REST endpoints — matter.js DclConfig.production and
// DclConfig.test (packages/protocol/src/dcl/DclConfig.ts:17-25 at
// 2fc8945be).
const (
	ProductionURL = "https://on.dcl.csa-iot.org"
	TestNetURL    = "https://on.test-net.dcl.csa-iot.org"
)

// DefaultTimeout bounds one ledger request — DclClient.ts:39
// (DEFAULT_DCL_TIMEOUT = Seconds(5)).
const DefaultTimeout = 5 * time.Second

// CodeNotFound is the gRPC NOT_FOUND code the ledger answers an absent
// record with (DclRestApiTypes.ts:20-38, DclErrorCodes.NotFound).
const CodeNotFound = 5

// Error is a ledger answer the client cannot use — matter.js MatterDclError
// (DclClient.ts:42).
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func dclErrorf(format string, args ...any) error {
	return &Error{Message: fmt.Sprintf(format, args...)}
}

// ResponseError is a request that failed — matter.js MatterDclResponseError
// (DclClient.ts:45-52): the ledger's error body when it answered one, code
// 500 with the cause's message when the request itself failed
// (DclClient.ts:109-119).
type ResponseError struct {
	// Path is the requested path.
	Path string
	// Code, Message and Details are DclApiErrorResponse
	// (DclRestApiTypes.ts:40-44).
	Code    int
	Message string
	Details []string
	// Err is the cause of a failed request, nil for a ledger error body.
	Err error
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("Error fetching %s from DCL: %d - %s", e.Path, e.Code, e.Message)
}

func (e *ResponseError) Unwrap() error { return e.Err }

// IsNotFound reports whether err is the ledger's NOT_FOUND answer.
func IsNotFound(err error) bool {
	var re *ResponseError
	return errors.As(err, &re) && re.Code == CodeNotFound
}

// Client reads the ledger's REST API — matter.js DclClient
// (DclClient.ts:55-299). The zero value asks the production ledger with
// the default HTTP client and timeout.
type Client struct {
	// BaseURL is the ledger; empty is [ProductionURL].
	BaseURL string
	// HTTPClient sends the requests; nil is http.DefaultClient for the
	// ledger's own requests and, for the download of a URL a ledger
	// record names (an OTA image, a CRL distribution point) or the GitHub
	// API's answer names (the development-certificate mirror), the module's
	// guarded client: it connects to public addresses only (see
	// AllowPrivateDestinations). A host's HTTPClient is the host's policy
	// for those downloads too: the destination guard does not apply to
	// it. The refusal of a redirect away from https applies to it, and
	// to every request of the client.
	HTTPClient *http.Client
	// AllowPrivateDestinations lets the download of a URL a ledger
	// record names connect to any address. Without it, when HTTPClient
	// is nil, the connection to a loopback, private, link-local,
	// unspecified or multicast address (IPv4 and IPv6, an IPv4-mapped
	// IPv6 address as its IPv4 address) is refused when it is dialled —
	// for the URL itself and for every redirect hop, after the name is
	// resolved. Only those five classes are refused: other special-use
	// ranges — shared address space 100.64.0.0/10, the NAT64 prefix
	// 64:ff9b::/96, 6to4 2002::/16, Teredo 2001::/32 and the like — are
	// not. A lab whose ledger names hosts on the local network sets
	// it. The switch that counts is the one of the client whose download
	// it is: softwareupdate.Images downloads a test-net record through
	// [OTAVersions].TestClient, every other ledger-named URL through the
	// client it was asked with.
	//
	// The environment's proxy (HTTPS_PROXY, HTTP_PROXY, NO_PROXY, as
	// net/http reads them) stays in use. A URL — the first one or a
	// redirect hop — whose host is localhost or an IP address of the
	// refused classes is refused before it is handed to the proxy or
	// dialled: the host as net/http sends it (mapped to ASCII for a
	// CONNECT), lower-cased, leading and trailing dots dropped, an IPv4
	// address in any inet_aton-style spelling (decimal, octal,
	// hexadecimal, short forms) included. No proxy is handed a host
	// outside ASCII.
	// A host name sent through the proxy is the proxy's to resolve and
	// connect to; the guard dials only the proxy.
	AllowPrivateDestinations bool
	// Timeout bounds each request; 0 is [DefaultTimeout].
	Timeout time.Duration
	// Logger receives the client's debug and warning lines; nil discards
	// them.
	Logger *slog.Logger

	// guard is the guarded client of the ledger-named downloads; nil is
	// the module's (destguard.Default). A test seam.
	guard *http.Client
}

// NewClient returns a client of the ledger at baseURL.
func NewClient(baseURL string) *Client { return &Client{BaseURL: baseURL} }

func (c *Client) log() *slog.Logger {
	if c == nil || c.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Logger
}

// httpClient is the client of a request to a URL the host configured or
// supplied — the ledger's base URL, an image of [OTAVersions.DownloadHostURL]:
// the host's HTTPClient or http.DefaultClient, with the redirect rule of
// downloadClient and no destination guard.
func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTPClient != nil {
		return downloadClient(c.HTTPClient)
	}
	return downloadClient(http.DefaultClient)
}

// ledgerURLClient is the client of the download of a URL a ledger
// record names: the host's HTTPClient, else the guarded client unless
// AllowPrivateDestinations; each with the redirect rule of
// downloadClient.
func (c *Client) ledgerURLClient() *http.Client {
	switch {
	case c != nil && c.HTTPClient != nil:
		return downloadClient(c.HTTPClient)
	case c != nil && c.AllowPrivateDestinations:
		return downloadClient(http.DefaultClient)
	case c != nil && c.guard != nil:
		return downloadClient(c.guard)
	}
	return downloadClient(destguard.Default())
}

// downloadClient is hc with the rule every request of this module's ledger
// clients keeps — the ledger's own, the GitHub mirror's, the download of an
// OTA image or a CRL: a redirect away from https is refused, so what is asked
// for over https, the trust anchors first, comes over https. hc's own redirect
// policy applies besides; without one, net/http's default (ten redirects,
// src/net/http/client.go:845-850 at go1.27.4). matter.js passes its fetch
// no redirect option
// (packages/protocol/src/dcl/DclOtaUpdateService.ts:711-714 at 2fc8945be),
// so redirects are the platform fetch's default.
func downloadClient(hc *http.Client) *http.Client {
	c := *hc
	own := hc.CheckRedirect
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if first := via[0].URL; strings.EqualFold(first.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
			return fmt.Errorf("dcl: redirect from %s to %s refused: it leaves https", first.Redacted(), req.URL.Redacted())
		}
		if own != nil {
			return own(req, via)
		}
		if len(via) >= 10 {
			return errors.New("dcl: stopped after 10 redirects")
		}
		return nil
	}
	return &c
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

// baseURL is the ledger URL the client asks.
func (c *Client) baseURL() string {
	if c.BaseURL == "" {
		return ProductionURL
	}
	return c.BaseURL
}

// fetchJSON is DclClient.#fetchJson (DclClient.ts:91-121): a GET of path
// resolved against the base URL, with a JSON Content-Type header and the
// timeout; a non-OK answer is the ledger's error body, any other failure
// a ResponseError of code 500.
func (c *Client) fetchJSON(ctx context.Context, path string, out any) error {
	wrap := func(err error) error {
		var re *ResponseError
		if errors.As(err, &re) {
			return err
		}
		return &ResponseError{Path: path, Code: 500, Message: err.Error(), Details: []string{}, Err: err}
	}
	base, err := url.Parse(c.baseURL())
	if err != nil {
		return wrap(err)
	}
	ref, err := url.Parse(path)
	if err != nil {
		return wrap(err)
	}
	u := base.ResolveReference(ref).String()
	c.log().Debug("dcl.fetch", slog.String("url", u))
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, http.NoBody)
	if err != nil {
		return wrap(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return wrap(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(http.MaxBytesReader(nil, resp.Body, maxResponseBody))
	if err != nil {
		return wrap(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var apiErr struct {
			Code    int      `json:"code"`
			Message string   `json:"message"`
			Details []string `json:"details"`
		}
		if err := json.Unmarshal(body, &apiErr); err != nil {
			return wrap(err)
		}
		return &ResponseError{Path: path, Code: apiErr.Code, Message: apiErr.Message, Details: apiErr.Details}
	}
	if !dclseam.ItemsWithin(body, maxListingItems) {
		return wrap(fmt.Errorf("dcl: %s: the answer passes %d items", path, maxListingItems))
	}
	if err := json.Unmarshal(body, out); err != nil {
		return wrap(err)
	}
	return nil
}

// maxResponseBody bounds a ledger or GitHub answer the client reads,
// maxPages the pages of one paginated listing, maxListingBytes the wire
// bytes of the items those pages hold together (the first two alone
// multiply to 16 GiB) and maxListingItems their count (an item of three
// wire bytes, "{},", decodes to a whole struct, so the bytes alone let a
// listing decode to gigabytes). An answer that is not paginated keeps the same
// count, over all its arrays together (dclseam.ItemsWithin). Decoded, a listing holds at most
// maxListingItems structs and the strings of at most maxListingBytes: a
// misbehaving endpoint costs bounded memory. matter.js reads the whole
// answer (DclClient.ts:91-121, Github.ts:120-141) and follows next_key
// without a bound (DclClient.ts:62-89); the bounds sit far above the
// production ledger's answers.
const (
	maxResponseBody = dclseam.MaxResponseBody
	maxPages        = 1000
	maxListingBytes = 64 << 20
	maxListingItems = dclseam.MaxAnswerItems
)

// fetchPaginated is DclClient.#fetchPaginatedJson (DclClient.ts:62-89):
// the items of field, page after page while the answer names a
// pagination.next_key, which the next request carries as pagination.key —
// at most maxPages pages holding at most maxListingBytes of items and at
// most maxListingItems of them.
func fetchPaginated[T any](ctx context.Context, c *Client, path, field string) ([]T, error) {
	var all []T
	listed := 0
	nextKey := ""
	for page := 0; page == 0 || nextKey != ""; page++ {
		if page == maxPages {
			return nil, fmt.Errorf("dcl: %s: more than %d pages", path, maxPages)
		}
		current := path
		if nextKey != "" {
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			current = path + sep + "pagination.key=" + encodeURIComponent(nextKey)
		}
		var answer map[string]json.RawMessage
		if err := c.fetchJSON(ctx, current, &answer); err != nil {
			return nil, err
		}
		// Items that are not an array are skipped (DclClient.ts:79-82).
		if raw, ok := answer[field]; ok {
			if listed += len(raw); listed > maxListingBytes {
				return nil, fmt.Errorf("dcl: %s: the listing's items pass %d bytes", path, maxListingBytes)
			}
			var over bool
			if all, over = appendItems(all, raw); over {
				return nil, fmt.Errorf("dcl: %s: the listing passes %d items", path, maxListingItems)
			}
		}
		nextKey = ""
		if raw, ok := answer["pagination"]; ok {
			var p struct {
				NextKey *string `json:"next_key"`
			}
			if json.Unmarshal(raw, &p) == nil && p.NextKey != nil {
				nextKey = *p.NextKey
			}
		}
	}
	return all, nil
}

// appendItems appends the items of the JSON array raw to all, one item
// decoded at a time; over is true, and nothing returned, before it would
// decode an item past maxListingItems. Items that are not an array of T
// append nothing, as json.Unmarshal's error skipped them before.
func appendItems[T any](all []T, raw json.RawMessage) (_ []T, over bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, _ := dec.Token(); tok != json.Delim('[') { // an unreadable token is none
		return all, false
	}
	start := len(all)
	for dec.More() {
		if len(all) == maxListingItems {
			return nil, true
		}
		var item T
		if dec.Decode(&item) != nil {
			return all[:start], false
		}
		all = append(all, item)
	}
	return all, false
}

// encodeURIComponent is JavaScript's: every byte but A-Z a-z 0-9 and
// - _ . ! ~ * ' ( ) percent-encoded.
func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := range len(s) {
		ch := s[i]
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.IndexByte("-_.!~*'()", ch) >= 0 {
			b.WriteByte(ch)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", ch)
	}
	return b.String()
}

// RootCertificates lists the approved root certificates (PAAs) by subject
// and key identifier — DclClient.fetchRootCertificateList
// (DclClient.ts:123-131): GET /dcl/pki/root-certificates, schema version 0.
func (c *Client) RootCertificates(ctx context.Context) ([]SubjectReference, error) {
	var resp struct {
		ApprovedRootCertificates *rootCertificateList `json:"approvedRootCertificates"`
	}
	if err := c.fetchJSON(ctx, "/dcl/pki/root-certificates", &resp); err != nil {
		return nil, err
	}
	if resp.ApprovedRootCertificates == nil || resp.ApprovedRootCertificates.SchemaVersion == nil || *resp.ApprovedRootCertificates.SchemaVersion != 0 {
		return nil, dclErrorf("root certificate list of an unknown schema version: %s", schemaVersionText(resp.ApprovedRootCertificates))
	}
	return resp.ApprovedRootCertificates.Certs, nil
}

// rootCertificateList is DclPkiRootCertificatesResponse's record
// (DclRestApiTypes.ts:52-57).
type rootCertificateList struct {
	Certs         []SubjectReference `json:"certs"`
	SchemaVersion *int               `json:"schemaVersion"`
}

func schemaVersionText(v *rootCertificateList) string {
	if v == nil {
		return versionText(nil)
	}
	return versionText(v.SchemaVersion)
}

func versionText(v *int) string {
	if v == nil {
		return "undefined"
	}
	return strconv.Itoa(*v)
}

// versioned is a ledger record with the schema version it states, nil for a
// record without one: the record's own field would read an absent version as
// 0, which matter.js does not.
type versioned[T any] struct {
	record  T
	version *int
}

// UnmarshalJSON implements json.Unmarshaler.
func (v *versioned[T]) UnmarshalJSON(raw []byte) error {
	var stated struct {
		SchemaVersion *int `json:"schemaVersion"`
	}
	if err := json.Unmarshal(raw, &stated); err != nil {
		return err
	}
	v.version = stated.SchemaVersion
	return json.Unmarshal(raw, &v.record)
}

// is reports whether the record states schema version n.
func (v versioned[T]) is(n int) bool { return v.version != nil && *v.version == n }

// hexPairs splits a key identifier into the pairs of the ledger's form,
// colon-separated uppercase hex (DclClient.ts:141-143).
var hexPairs = regexp.MustCompile(`.{1,2}`)

// CertificatesBySubjectKeyID returns every certificate the ledger holds
// with the key identifier skid (hex, colons allowed) — DclClient.
// fetchCertificatesBySubjectKeyId (DclClient.ts:140-152): GET
// /dcl/pki/all-certificates?subjectKeyId=<AA:BB:…>, the groups and
// certificates of schema version 0. None is an empty list.
func (c *Client) CertificatesBySubjectKeyID(ctx context.Context, skid string) ([]Certificate, error) {
	normalized := strings.ToUpper(strings.ReplaceAll(skid, ":", ""))
	withColons := normalized
	if pairs := hexPairs.FindAllString(normalized, -1); pairs != nil {
		withColons = strings.Join(pairs, ":")
	}
	var resp struct {
		Certificates []versioned[certificateGroup] `json:"certificates"`
	}
	if err := c.fetchJSON(ctx, "/dcl/pki/all-certificates?subjectKeyId="+encodeURIComponent(withColons), &resp); err != nil {
		return nil, err
	}
	var out []Certificate
	for _, g := range supported(c, resp.Certificates, "certificate group") {
		out = append(out, supported(c, g.Certs, "certificate")...)
	}
	return out, nil
}

// certificateGroup is one subject's certificates in
// DclPkiAllCertificatesBySkidResponse (DclRestApiTypes.ts:60-67).
type certificateGroup struct {
	Certs []versioned[Certificate] `json:"certs"`
}

// RootCertificateBySubject returns the approved certificates of one root —
// DclClient.fetchRootCertificateBySubject (DclClient.ts:154-169): GET
// /dcl/pki/certificates/{subject}/{subjectKeyId}, which must answer the
// subject and key identifier asked for, schema version 0.
func (c *Client) RootCertificateBySubject(ctx context.Context, ref SubjectReference) ([]Certificate, error) {
	path := "/dcl/pki/certificates/" + encodeURIComponent(ref.Subject) + "/" + encodeURIComponent(ref.SubjectKeyID)
	var resp struct {
		ApprovedCertificates *struct {
			Subject       string                   `json:"subject"`
			SubjectKeyID  string                   `json:"subjectKeyId"`
			Certs         []versioned[Certificate] `json:"certs"`
			SchemaVersion *int                     `json:"schemaVersion"`
		} `json:"approvedCertificates"`
	}
	if err := c.fetchJSON(ctx, path, &resp); err != nil {
		return nil, err
	}
	a := resp.ApprovedCertificates
	if a == nil || a.Subject != ref.Subject || a.SubjectKeyID != ref.SubjectKeyID || a.SchemaVersion == nil || *a.SchemaVersion != 0 {
		return nil, dclErrorf("no root certificate for subject %s with key identifier %s", ref.Subject, ref.SubjectKeyID)
	}
	return supported(c, a.Certs, "certificate"), nil
}

// Model returns the device model of vid/pid — DclClient.fetchModelByVidPid
// (DclClient.ts:171-184): GET /dcl/model/models/{vid}/{pid}, which must
// answer that vid and pid, schema version 0.
func (c *Client) Model(ctx context.Context, vid datatype.VendorID, pid uint16) (DeviceModel, error) {
	var resp struct {
		Model *versioned[DeviceModel] `json:"model"`
	}
	if err := c.fetchJSON(ctx, fmt.Sprintf("/dcl/model/models/%d/%d", vid, pid), &resp); err != nil {
		return DeviceModel{}, err
	}
	m := resp.Model
	if m == nil || m.record.VID != vid || m.record.PID != pid || !m.is(0) {
		return DeviceModel{}, dclErrorf("no model of vendor %d, product %d", vid, pid)
	}
	return m.record.mapped(), nil
}

// ModelVersions lists the software versions of vid/pid — DclClient.
// fetchModelVersionsByVidPid (DclClient.ts:186-199): GET
// /dcl/model/versions/{vid}/{pid}, which must answer that vid and pid,
// schema version 0.
func (c *Client) ModelVersions(ctx context.Context, vid datatype.VendorID, pid uint16) ([]uint32, error) {
	var resp struct {
		ModelVersions *struct {
			VID              datatype.VendorID `json:"vid"`
			PID              uint16            `json:"pid"`
			SoftwareVersions []uint32          `json:"softwareVersions"`
			SchemaVersion    *int              `json:"schemaVersion"`
		} `json:"modelVersions"`
	}
	if err := c.fetchJSON(ctx, fmt.Sprintf("/dcl/model/versions/%d/%d", vid, pid), &resp); err != nil {
		return nil, err
	}
	m := resp.ModelVersions
	if m == nil || m.VID != vid || m.PID != pid || m.SchemaVersion == nil || *m.SchemaVersion != 0 {
		return nil, dclErrorf("no software versions of vendor %d, product %d", vid, pid)
	}
	return m.SoftwareVersions, nil
}

// ModelVersion returns the record of one software version — DclClient.
// fetchModelVersionByVidPidSoftwareVersion (DclClient.ts:201-222): GET
// /dcl/model/versions/{vid}/{pid}/{softwareVersion}, which must answer that
// vid, pid and version, schema version 0.
func (c *Client) ModelVersion(ctx context.Context, vid datatype.VendorID, pid uint16, softwareVersion uint32) (SoftwareVersion, error) {
	var resp struct {
		ModelVersion *versioned[rawSoftwareVersion] `json:"modelVersion"`
	}
	if err := c.fetchJSON(ctx, fmt.Sprintf("/dcl/model/versions/%d/%d/%d", vid, pid, softwareVersion), &resp); err != nil {
		return SoftwareVersion{}, err
	}
	m := resp.ModelVersion
	if m == nil || m.record.VID != vid || m.record.PID != pid || m.record.SoftwareVersion != softwareVersion || !m.is(0) {
		return SoftwareVersion{}, dclErrorf("no record for vendor %d, product %d, software version %d", vid, pid, softwareVersion)
	}
	return m.record.mapped(), nil
}

// ComplianceInfo returns what the ledger states of a software version for one
// certification program — DclClient.fetchComplianceInfo
// (DclClient.ts:229-257): GET below /dcl/compliance/compliance-info/ with vid,
// pid, software version and certification type; the answer must be for that
// vid, pid, version and program, in schema version 0 or 1.
func (c *Client) ComplianceInfo(ctx context.Context, vid datatype.VendorID, pid uint16, softwareVersion uint32, certificationType string) (ComplianceInfo, error) {
	var resp struct {
		ComplianceInfo *versioned[ComplianceInfo] `json:"complianceInfo"`
	}
	path := fmt.Sprintf("/dcl/compliance/compliance-info/%d/%d/%d/%s", vid, pid, softwareVersion, encodeURIComponent(certificationType))
	if err := c.fetchJSON(ctx, path, &resp); err != nil {
		return ComplianceInfo{}, err
	}
	answer := resp.ComplianceInfo
	if answer == nil {
		answer = &versioned[ComplianceInfo]{}
	}
	info := answer.record
	if resp.ComplianceInfo == nil || info.VID != vid || info.PID != pid || info.SoftwareVersion != softwareVersion || info.CertificationType != certificationType {
		return ComplianceInfo{}, dclErrorf("no compliance record for vendor %d, product %d, software version %d, program %s", vid, pid, softwareVersion, certificationType)
	}
	// Schema versions 0 and 1 are the ones Core §11.23.10.15 defines.
	if !answer.is(0) && !answer.is(1) {
		return ComplianceInfo{}, dclErrorf("unknown schema version %s of the compliance record for vendor %d, product %d, software version %d", versionText(answer.version), vid, pid, softwareVersion)
	}
	return info, nil
}

// Vendors lists every vendor record — DclClient.fetchAllVendors
// (DclClient.ts:262-265): GET /dcl/vendorinfo/vendors, paginated under
// vendorInfo, the records of schema version 0.
func (c *Client) Vendors(ctx context.Context) ([]Vendor, error) {
	raw, err := fetchPaginated[versioned[Vendor]](ctx, c, "/dcl/vendorinfo/vendors", "vendorInfo")
	if err != nil {
		return nil, err
	}
	return supported(c, raw, "vendor"), nil
}

// RevocationPoints lists every revocation distribution point — DclClient.
// fetchRevocationDistributionPoints (DclClient.ts:271-280): GET
// /dcl/pki/revocation-points, paginated under PkiRevocationDistributionPoint,
// the records of schema version 0.
func (c *Client) RevocationPoints(ctx context.Context) ([]RevocationPoint, error) {
	raw, err := fetchPaginated[versioned[rawRevocationPoint]](ctx, c, "/dcl/pki/revocation-points", "PkiRevocationDistributionPoint")
	if err != nil {
		return nil, err
	}
	return c.supportedPoints(raw), nil
}

// IssuerRevocationPoints is the ledger's answer on the revocation distribution
// points of one issuer.
type IssuerRevocationPoints struct {
	// Points are the points this client can read.
	Points []RevocationPoint
	// Unsupported is the number of points the answer has beside them, in a
	// schema version this client does not know. With any the answer is
	// incomplete: a revocation behind such a point is not known from it, and
	// that a point is missing from Points does not say that the ledger has it no
	// more.
	Unsupported int
}

// RevocationPointsByIssuer lists the revocation distribution points of the
// issuer with key identifier issuerSKID — DclClient.
// fetchRevocationDistributionPointsByIssuer (DclClient.ts:285-298): GET
// /dcl/pki/revocation-points/{issuerSubjectKeyId}. An issuer without points is
// the ledger's NOT_FOUND ([IsNotFound]) or an empty list; an answer without the
// list, or whose record has another schema version, is an error
// (BD-Matter-DCL-StoredCRLsWithoutLedger).
func (c *Client) RevocationPointsByIssuer(ctx context.Context, issuerSKID string) (IssuerRevocationPoints, error) {
	var resp struct {
		ByIssuer *struct {
			Points        []versioned[rawRevocationPoint] `json:"points"`
			SchemaVersion *int                            `json:"schemaVersion"`
		} `json:"pkiRevocationDistributionPointsByIssuerSubjectKeyID"`
	}
	if err := c.fetchJSON(ctx, "/dcl/pki/revocation-points/"+encodeURIComponent(issuerSKID), &resp); err != nil {
		return IssuerRevocationPoints{}, err
	}
	answer := resp.ByIssuer
	if answer == nil {
		return IssuerRevocationPoints{}, dclErrorf("the answer on the revocation points of %s does not have their record", issuerSKID)
	}
	if v := answer.SchemaVersion; v == nil || *v != 0 {
		return IssuerRevocationPoints{}, dclErrorf("unknown schema version %s of the revocation points of %s", versionText(v), issuerSKID)
	}
	if answer.Points == nil {
		return IssuerRevocationPoints{}, dclErrorf("the answer on the revocation points of %s does not have their list", issuerSKID)
	}
	points := c.supportedPoints(answer.Points)
	return IssuerRevocationPoints{Points: points, Unsupported: len(answer.Points) - len(points)}, nil
}

// warnDropped is supportedRecords' warning (DclClient.ts:305-313).
func (c *Client) warnDropped(n int, kind string) {
	if n > 0 {
		c.log().Warn("dcl.unsupported_schema_version", slog.String("kind", kind), slog.Int("ignored", n),
			slog.String("message", fmt.Sprintf("%d %s records left out, their schema version is unknown", n, kind)))
	}
}

// supported filters by the schema version, of which this client knows 0 alone;
// a record of another would be read wrongly (supportedRecords,
// DclClient.ts:305-313).
func supported[T any](c *Client, in []versioned[T], kind string) []T {
	out := make([]T, 0, len(in))
	for i := range in {
		if in[i].is(0) {
			out = append(out, in[i].record)
		}
	}
	c.warnDropped(len(in)-len(out), kind)
	return out
}

func (c *Client) supportedPoints(in []versioned[rawRevocationPoint]) []RevocationPoint {
	raw := supported(c, in, "revocation point")
	out := make([]RevocationPoint, len(raw))
	for i := range raw {
		out[i] = raw[i].mapped()
	}
	return out
}
