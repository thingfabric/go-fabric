// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclOtaUpdateService.ts (matter.js) — pin lifts are followed function by function.

package dcl

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/datatype"
)

// DefaultDownloadTimeout bounds an image download — OTA_DOWNLOAD_TIMEOUT,
// Minutes(5) (DclOtaUpdateService.ts:53).
const DefaultDownloadTimeout = 5 * time.Minute

// OTAError is an update check or download that failed — OtaUpdateError
// (DclOtaUpdateService.ts:33-37).
type OTAError struct {
	Message string
	Err     error
}

func (e *OTAError) Error() string {
	if e.Err != nil {
		return e.Message + ": " + e.Err.Error()
	}
	return e.Message
}

func (e *OTAError) Unwrap() error { return e.Err }

// DefaultMaxImageSize bounds an image download when
// [OTAVersions.MaxImageSize] sets none: 256 MiB. The number is this
// module's — a judgement, not a measured image size; matter.js has no bound
// (see [OTAVersions.Download]).
const DefaultMaxImageSize = 256 << 20

// ErrOTAImageTooLarge is the cause of the [OTAError] of a download the
// size bound refused or cut ([OTAVersions.MaxImageSize]).
var ErrOTAImageTooLarge = errors.New("dcl: OTA image exceeds the size bound")

// ErrNotFound is a lookup that completed and found nothing: no applicable
// update ([OTAVersions.CheckForUpdate]). A lookup that failed returns its
// own error instead, so "nothing" and "failed" stay apart.
var ErrNotFound = errors.New("dcl: not found")

// ErrNoApplicableVersion is a check whose ledger lists versions above the
// current one of which none applies — outside its applicable range, not
// valid, or without an https URL: a vendor's matter, where [ErrNotFound]
// alone is nothing published. It matches ErrNotFound with errors.Is.
var ErrNoApplicableVersion = fmt.Errorf("dcl: versions published, none applicable: %w", ErrNotFound)

// Source is where an update comes from — OtaUpdateSource
// (DclOtaUpdateService.ts:39 at effbe2151), the whole set in one place as
// matter.js declares it: an update this package finds is of
// SourceProduction or SourceTest; SourceLocal is an image a host stored
// itself (controller/softwareupdate), which no ledger lookup returns
// (#722).
type Source string

// The sources.
const (
	SourceLocal      Source = "local"
	SourceProduction Source = "dcl-prod"
	SourceTest       Source = "dcl-test"
)

// OTAUpdate is an applicable software version and the ledger it came from
// — OtaUpdateInfo (DclOtaUpdateService.ts:43-51).
type OTAUpdate struct {
	SoftwareVersion
	Source Source
}

// OTAVersions answers an OTA provider's ledger questions — the parts of
// matter.js DclOtaUpdateService (packages/protocol/src/dcl/
// DclOtaUpdateService.ts at 0ceb202d) that do not store images: which
// software version of a vendor and product the ledger offers over the
// current one, whether one version is applicable, its image download and
// the image's verification against the record. The provider's image
// catalogue stays the host's (cluster/core.OTAImageSource): a host's
// QueryImage calls [OTAVersions.CheckForUpdate], downloads with
// [OTAVersions.Download] and checks with [VerifyImage].
type OTAVersions struct {
	// Client asks the production ledger; nil asks none.
	Client *Client
	// TestClient asks the test-net ledger; nil asks none.
	// softwareupdate.Images downloads a test-net record through it.
	TestClient *Client
	// Logger receives the lookups' log; nil discards it.
	Logger *slog.Logger
	// MaxImageSize bounds [OTAVersions.Download] in bytes; 0 (or less) is
	// [DefaultMaxImageSize]. A host that knows its products' images sets
	// it lower; one that serves larger images sets it higher.
	MaxImageSize int64
}

func (o *OTAVersions) log() *slog.Logger {
	if o.Logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return o.Logger
}

// ledger is one of the ledgers asked, and the source of what it answers.
type ledger struct {
	*Client
	source Source
}

// CheckForUpdate returns the ledger's applicable update of vid/pid over
// current — checkForUpdate (DclOtaUpdateService.ts:299-383) without the
// stored images: the production ledger, then the test-net ledger, the
// highest version of the two. A ledger that fails is logged and the other
// one's answer stands; when neither found an update, [ErrNotFound] says
// there is none ([ErrNoApplicableVersion] when versions are listed, none
// applicable) and any other error that a lookup failed.
func (o *OTAVersions) CheckForUpdate(ctx context.Context, vid datatype.VendorID, pid uint16, current uint32) (OTAUpdate, error) {
	var best OTAUpdate
	var none error
	found := false
	for u, err := range o.answers(func(l ledger) (SoftwareVersion, error) { return o.newest(ctx, l, vid, pid, current) }) {
		switch {
		case err != nil:
			none = err
		case !found || u.SoftwareVersion.SoftwareVersion > best.SoftwareVersion.SoftwareVersion:
			best, found = u, true
		}
	}
	if !found {
		return OTAUpdate{}, none
	}
	return best, nil
}

// CheckForVersion is CheckForUpdate for one software version, whatever
// else the ledgers list: the production ledger's record when it is
// applicable, else the test-net one's (targetSoftwareVersion of
// checkForUpdate).
func (o *OTAVersions) CheckForVersion(ctx context.Context, vid datatype.VendorID, pid uint16, current, version uint32) (OTAUpdate, error) {
	var none error
	for u, err := range o.answers(func(l ledger) (SoftwareVersion, error) { return o.oneVersion(ctx, l, vid, pid, version, current) }) {
		if err == nil {
			return u, nil
		}
		none = err
	}
	return OTAUpdate{}, none
}

// answers asks the ledgers in turn and yields what each found. Once all
// were asked it yields, with no update, why one found nothing: the failed
// lookups, else [ErrNoApplicableVersion] when a ledger said so, else
// [ErrNotFound].
func (o *OTAVersions) answers(lookup func(ledger) (SoftwareVersion, error)) iter.Seq2[OTAUpdate, error] {
	return func(yield func(OTAUpdate, error) bool) {
		var failed error
		none := ErrNotFound
		for _, l := range []ledger{{o.Client, SourceProduction}, {o.TestClient, SourceTest}} {
			if l.Client == nil {
				continue
			}
			v, err := lookup(l)
			switch {
			case err == nil:
				if !yield(OTAUpdate{SoftwareVersion: v, Source: l.source}, nil) {
					return
				}
			case errors.Is(err, ErrNoApplicableVersion):
				none = ErrNoApplicableVersion
			case !errors.Is(err, ErrNotFound):
				failed = errors.Join(failed, err)
			}
		}
		if failed == nil {
			failed = none
		}
		yield(OTAUpdate{}, failed)
	}
}

// maxOTAVersionsPerCheck bounds the software versions one check looks up
// of those a ledger lists above the current one. A ledger's answer admits
// about 2·10⁶ versions within its body bound, and each costs one sequential
// version lookup (and a compliance lookup when applicable) while the
// update checks of every other product wait; past this number only the
// highest are looked up and the cut is logged. The value 64 is this
// module's judgement, not a measured figure, the same as
// maxCRLPointsPerIssuer's.
const maxOTAVersionsPerCheck = 64

// lookupAttrs are the attributes of a lookup's log lines.
func lookupAttrs(source Source, vid datatype.VendorID, pid uint16, current uint32) []any {
	return []any{slog.String("source", string(source)), slog.Int("vendor_id", int(vid)), slog.Int("product_id", int(pid)), slog.Uint64("current", uint64(current))}
}

// oneVersion is matter.js's lookup with a targeted version
// (DclOtaUpdateService.ts:215-232 at effbe2151): its record when it is applicable, else [ErrNotFound].
func (o *OTAVersions) oneVersion(ctx context.Context, l ledger, vid datatype.VendorID, pid uint16, version, current uint32) (SoftwareVersion, error) {
	v, ok, err := o.checkVersion(ctx, l.Client, vid, pid, version, current)
	if err != nil {
		return SoftwareVersion{}, o.lookupFailure(err, vid, pid, lookupAttrs(l.source, vid, pid, current))
	}
	if !ok {
		return SoftwareVersion{}, ErrNotFound
	}
	return v, nil
}

// newest is matter.js's lookup without one (DclOtaUpdateService.ts:234-287
// at effbe2151): the listed versions above current, highest first, until one is
// applicable — at most maxOTAVersionsPerCheck of them. Nothing applicable, or
// the ledger's NOT_FOUND, is [ErrNotFound]; a failed lookup is its error, and
// so is a list whose version checks failed — other than with NOT_FOUND —
// without one being applicable.
func (o *OTAVersions) newest(ctx context.Context, l ledger, vid datatype.VendorID, pid uint16, current uint32) (SoftwareVersion, error) {
	attrs := lookupAttrs(l.source, vid, pid, current)
	versions, err := l.ModelVersions(ctx, vid, pid)
	if err != nil {
		return SoftwareVersion{}, o.lookupFailure(err, vid, pid, attrs)
	}
	var newer []uint32
	for _, v := range versions {
		if v > current {
			newer = append(newer, v)
		}
	}
	slices.Sort(newer)
	slices.Reverse(newer)
	if len(newer) > maxOTAVersionsPerCheck {
		o.log().Warn("dcl.ota.too_many_versions", append(attrs, slog.Int("count", len(newer)), slog.Int("max", maxOTAVersionsPerCheck),
			slog.String("message", fmt.Sprintf("DCL lists %d versions above %d for VID: %d, PID: %d; the highest %d are checked", len(newer), current, vid, pid, maxOTAVersionsPerCheck)))...)
		newer = newer[:maxOTAVersionsPerCheck]
	}
	var failed error
	for _, version := range newer {
		v, ok, err := o.checkVersion(ctx, l.Client, vid, pid, version, current)
		if err != nil {
			o.log().Info("dcl.ota.check_failed", append(attrs, slog.Any("err", err))...)
			if !IsNotFound(err) {
				failed = errors.Join(failed, err)
			}
			continue
		}
		if ok {
			o.log().Info("dcl.ota.update_available", append(attrs, slog.Uint64("new", uint64(version)))...)
			return v, nil
		}
	}
	if failed != nil {
		return SoftwareVersion{}, failed
	}
	o.log().Debug("dcl.ota.no_applicable_update", attrs...)
	if len(newer) > 0 {
		return SoftwareVersion{}, ErrNoApplicableVersion
	}
	return SoftwareVersion{}, ErrNotFound
}

// lookupFailure is DclOtaUpdateService.ts:279-286 at effbe2151: NOT_FOUND is no update ([ErrNotFound]),
// anything else a failed check, logged and returned.
func (o *OTAVersions) lookupFailure(err error, vid datatype.VendorID, pid uint16, attrs []any) error {
	if IsNotFound(err) {
		o.log().Debug("dcl.ota.no_applicable_update", attrs...)
		return ErrNotFound
	}
	o.log().Info("dcl.ota.check_failed", append(attrs, slog.Any("err", err),
		slog.String("message", fmt.Sprintf("The update check for vendor %d, product %d failed", vid, pid)))...)
	return err
}

// checkVersion fetches the record of one software version and reports
// whether it is applicable over current — #checkSpecificVersion
// (DclOtaUpdateService.ts:743-785). An applicable version carries the specification version of
// its compliance record, else the version record's.
func (o *OTAVersions) checkVersion(ctx context.Context, c *Client, vid datatype.VendorID, pid uint16, version, current uint32) (SoftwareVersion, bool, error) {
	v, err := c.ModelVersion(ctx, vid, pid, version)
	if err != nil {
		return SoftwareVersion{}, false, err
	}
	if v.SoftwareVersion != version {
		return SoftwareVersion{}, false, &OTAError{Message: fmt.Sprintf("the ledger was asked for version %d and answered with %d", version, v.SoftwareVersion)}
	}
	if !isApplicable(v, current, o.log()) {
		o.log().Debug("dcl.ota.not_applicable", slog.Uint64("version", uint64(version)), slog.Bool("valid", v.SoftwareVersionValid),
			slog.Bool("url", v.OTAURL != ""), slog.Uint64("min", uint64(v.MinApplicableSoftwareVersion)), slog.Uint64("max", uint64(v.MaxApplicableSoftwareVersion)))
		return v, false, nil
	}
	// Mirrors matter.js packages/protocol/src/dcl/DclOtaUpdateService.ts:770-772:
	// the compliance record's specification version, the version record's
	// when it has none.
	if spec := o.specificationVersionOf(ctx, c, vid, pid, version); spec != 0 {
		v.SpecificationVersion = spec
	}
	return v, true, nil
}

// specificationVersionOf asks for the "matter" compliance record, the ledger's
// place for the specification version. 0 is unknown, also after an error: an
// update can be offered without it.
//
// Mirrors matter.js packages/protocol/src/dcl/DclOtaUpdateService.ts:792-802
// (#specificationVersionOf) with DclClient.fetchComplianceInfo
// (packages/protocol/src/dcl/DclClient.ts:229-257): the record must answer
// that vid, pid, version and certification type in schema version 0 or 1.
func (o *OTAVersions) specificationVersionOf(ctx context.Context, c *Client, vid datatype.VendorID, pid uint16, version uint32) uint32 {
	info, err := c.ComplianceInfo(ctx, vid, pid, version, "matter")
	if err == nil {
		return info.SpecificationVersion
	}
	o.log().Debug("dcl.ota.no_specification_version", slog.String("message",
		fmt.Sprintf("The compliance record for vendor %d, product %d, version %d gives no specification version: %s", vid, pid, version, err.Error())))
	return 0
}

// isApplicable is #isVersionApplicable (DclOtaUpdateService.ts:807-840): a valid version with an
// https OTA URL whose applicable range holds current. A record without a
// maximum maps to math.MaxUint32 (rawSoftwareVersion.mapped), unbounded as
// in matter.js (:832-837); a stated maximum of 0 applies to version 0
// only.
func isApplicable(v SoftwareVersion, current uint32, log *slog.Logger) bool {
	if !v.SoftwareVersionValid || strings.TrimSpace(v.OTAURL) == "" {
		return false
	}
	if !strings.HasPrefix(strings.ToLower(v.OTAURL), "https://") {
		log.Warn("dcl.ota.invalid_url", slog.String("url", v.OTAURL),
			slog.String("message", fmt.Sprintf("The ledger's OTA URL %q is not https", v.OTAURL)))
		return false
	}
	return current >= v.MinApplicableSoftwareVersion && current <= v.MaxApplicableSoftwareVersion
}

// Download writes the image of the ledger record u to w — the network half
// of matter.js's downloadUpdate (DclOtaUpdateService.ts:636, :688-714), with an
// https OTA URL only (matter.js admits http too, :700-705), the GET
// bounded by [DefaultDownloadTimeout] and sent through the download
// client of o.Client: the host's [Client].HTTPClient, else the guarded
// client, which connects to public addresses only
// ([Client].AllowPrivateDestinations). For a test-net record the caller
// passes an OTAVersions whose Client is the test-net client, as
// softwareupdate.Images does. An OTA URL the host supplies
// itself is [OTAVersions.DownloadHostURL]'s. The caller verifies the
// image ([VerifyImage]) before it serves it. When the record states the image's size
// (OTAFileSize), at most that many bytes are copied: a longer answer is an
// OTAError, not an image held in full. matter.js streams the answer to
// storage without a bound (DclOtaUpdateService.ts:711-724, :592) and checks
// the size on verification (:429, OtaImageReader.file with otaFileSize);
// the bound keeps that verdict without
// buffering what an OTA host sends past the announced size.
//
// The announced size is the vendor's statement and does not raise the
// bound: no download passes [OTAVersions.MaxImageSize]
// ([DefaultMaxImageSize] when unset). A record that announces more is
// refused before the request; an answer without an announced size is cut
// at the bound, and one longer than its announced size at that size. All
// three are an OTAError that names the bound and wraps
// [ErrOTAImageTooLarge]. The bound is this module's, as the CRL
// download's is (maxCRLSize): matter.js at effbe2151 has none —
// packages/protocol/src/dcl/DclOtaUpdateService.ts:711-714 fetches with a
// timeout only, :724 hands the body to store, :592 writes the stream to
// storage — where a caller of this module may hold the image in memory
// (controller/softwareupdate, Images.DownloadUpdate without a BlobStreamer).
func (o *OTAVersions) Download(ctx context.Context, u SoftwareVersion, w io.Writer) error {
	return o.download(ctx, u, w, false)
}

// DownloadHostURL writes the image at the OTA URL of u, a URL the host
// supplied (as softwareupdate.Images.UpdateInfoFromURL does), to w: an
// http or https URL, through the production client's [Client].HTTPClient
// or http.DefaultClient, with no destination guard —
// the host is the source of the URL, so a test server on the local
// network is reachable. Otherwise it is [OTAVersions.Download]: the same
// timeout, size bound and redirect rule.
func (o *OTAVersions) DownloadHostURL(ctx context.Context, u SoftwareVersion, w io.Writer) error {
	return o.download(ctx, u, w, true)
}

// download is Download (hostURL false) and DownloadHostURL (true).
func (o *OTAVersions) download(ctx context.Context, u SoftwareVersion, w io.Writer, hostURL bool) error {
	if strings.TrimSpace(u.OTAURL) == "" {
		return &OTAError{Message: "the update has no OTA URL"}
	}
	parsed, err := url.Parse(u.OTAURL)
	if err != nil || parsed.Scheme == "" {
		return &OTAError{Message: "Invalid OTA URL: " + u.OTAURL}
	}
	switch scheme := strings.ToLower(parsed.Scheme); {
	case hostURL && scheme != "https" && scheme != "http":
		return &OTAError{Message: fmt.Sprintf(`the OTA URL has the scheme %q, neither https nor http`, scheme)}
	case !hostURL && scheme != "https":
		return &OTAError{Message: fmt.Sprintf(`the OTA URL has the scheme %q, and one of a ledger record must be https`, scheme)}
	}
	bound := o.maxImageSize()
	if u.OTAFileSize > uint64(bound) { //nolint:gosec // bound is positive
		return &OTAError{
			Message: fmt.Sprintf("OTA image from %s announces %d bytes, more than the bound of %d bytes (MaxImageSize)", u.OTAURL, u.OTAFileSize, bound),
			Err:     ErrOTAImageTooLarge,
		}
	}
	o.log().Info("dcl.ota.download", slog.String("url", u.OTAURL), slog.Int("vendor_id", int(u.VID)), slog.Int("product_id", int(u.PID)),
		slog.String("version", fmt.Sprintf("%d (%s)", u.SoftwareVersion, u.SoftwareVersionString)))
	ctx, cancel := context.WithTimeout(ctx, DefaultDownloadTimeout)
	defer cancel()
	fail := func(err error) error {
		return &OTAError{Message: "no download from " + u.OTAURL, Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.OTAURL, http.NoBody)
	if err != nil {
		return fail(err)
	}
	hc := o.Client.ledgerURLClient()
	if hostURL {
		hc = o.Client.hostURLClient()
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &OTAError{Message: fmt.Sprintf("no download from the OTA URL: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))}
	}
	// One byte past the limit tells an answer of exactly the limit from a
	// longer one. A limit of math.MaxInt64 has no byte past it an int64
	// can count, and one more would wrap the reader's limit negative — a
	// copy of nothing.
	limit := bound
	if u.OTAFileSize != 0 {
		// At most bound, checked above; said again against the type's own
		// limit, where the conversion stands, so that it is bounded in the
		// place it is made.
		if u.OTAFileSize > math.MaxInt64 {
			return &OTAError{
				Message: fmt.Sprintf("OTA image from %s announces %d bytes, more than the bound of %d bytes (MaxImageSize)", u.OTAURL, u.OTAFileSize, bound),
				Err:     ErrOTAImageTooLarge,
			}
		}
		limit = int64(u.OTAFileSize)
	}
	probe := limit
	if probe < math.MaxInt64 {
		probe++
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, probe))
	if err != nil {
		return fail(err)
	}
	if n > limit {
		if u.OTAFileSize == 0 {
			return &OTAError{
				Message: fmt.Sprintf("OTA image from %s announces no size and exceeds the bound of %d bytes (MaxImageSize)", u.OTAURL, bound),
				Err:     ErrOTAImageTooLarge,
			}
		}
		return &OTAError{
			Message: fmt.Sprintf("OTA image from %s exceeds its announced size of %d bytes (bound of %d bytes, MaxImageSize)", u.OTAURL, u.OTAFileSize, bound),
			Err:     ErrOTAImageTooLarge,
		}
	}
	return nil
}

// maxImageSize is MaxImageSize, or the default.
func (o *OTAVersions) maxImageSize() int64 {
	if o.MaxImageSize > 0 {
		return o.MaxImageSize
	}
	return DefaultMaxImageSize
}

// prefixCapture keeps the first 16 bytes of an image, its fixed prefix.
type prefixCapture struct{ b []byte }

func (p *prefixCapture) Write(b []byte) (int, error) {
	if n := 16 - len(p.b); n > 0 {
		p.b = append(p.b, b[:min(n, len(b))]...)
	}
	return len(b), nil
}

// VerifyImage reads the whole image r and checks it against the ledger's
// record u — #verifyUpdate (DclOtaUpdateService.ts:409-445) with
// OtaImageReader.file (ota/OtaImageReader.ts:65-110): the image parses
// and carries its payload, the whole-file checksum matches when the
// ledger states one (its type defaulting to SHA-256, an unsupported type
// an error), the total size matches the ledger's file size unless the
// checksum matched, and the header names u's vendor, product and version.
func VerifyImage(r io.Reader, u SoftwareVersion, log *slog.Logger) (otaimage.Header, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	checksumType := u.OTAChecksumType
	if checksumType == 0 {
		checksumType = otaimage.DigestSHA256
	}
	sum := otaimage.NewDigest(checksumType)
	if u.OTAChecksum != "" && sum == nil {
		return otaimage.Header{}, &OTAError{Message: fmt.Sprintf("Unsupported OTA checksum type: %d", u.OTAChecksumType)}
	}
	if sum == nil {
		sum = otaimage.NewDigest(otaimage.DigestSHA256)
	}
	prefix := &prefixCapture{}
	h, err := otaimage.ValidateFile(io.TeeReader(r, io.MultiWriter(sum, prefix)), otaimage.FileOptions{})
	if err != nil {
		return otaimage.Header{}, err
	}
	matched := false
	if u.OTAChecksum != "" {
		if got := base64.StdEncoding.EncodeToString(sum.Sum(nil)); got != u.OTAChecksum {
			return otaimage.Header{}, fmt.Errorf("%w: the file's checksum is to be %q and is %q", otaimage.ErrInvalid, u.OTAChecksum, got)
		}
		matched = true
	}
	if u.OTAFileSize > 0 && len(prefix.b) >= 12 {
		if total := binary.LittleEndian.Uint64(prefix.b[4:12]); total != u.OTAFileSize {
			if !matched {
				return otaimage.Header{}, fmt.Errorf("%w: the file is to have %d bytes and has %d", otaimage.ErrInvalid, u.OTAFileSize, total)
			}
			log.Warn("dcl.ota.size_mismatch", slog.String("message",
				fmt.Sprintf("The file is to have %d bytes and has %d; its checksum is right, so it is used", u.OTAFileSize, total)))
		}
	}
	switch {
	case h.VendorID != u.VID:
		return otaimage.Header{}, &OTAError{Message: fmt.Sprintf("the update is of vendor %d, its image of vendor %d", u.VID, h.VendorID)}
	case h.ProductID != u.PID:
		return otaimage.Header{}, &OTAError{Message: fmt.Sprintf("the update is for product %d, its image for product %d", u.PID, h.ProductID)}
	case h.SoftwareVersion != u.SoftwareVersion:
		return otaimage.Header{}, &OTAError{Message: fmt.Sprintf("the update is to software version %d, its image has version %d", u.SoftwareVersion, h.SoftwareVersion)}
	}
	return h, nil
}

// errNoClient: a lookup without a ledger.
var errNoClient = errors.New("dcl: no client")

// Lookup returns the production ledger's record of one software version —
// "is this version in the ledger, with which checksum": false when the
// ledger has none (NOT_FOUND, or an answer for another version).
func (o *OTAVersions) Lookup(ctx context.Context, vid datatype.VendorID, pid uint16, version uint32) (SoftwareVersion, bool, error) {
	if o.Client == nil {
		return SoftwareVersion{}, false, errNoClient
	}
	v, err := o.Client.ModelVersion(ctx, vid, pid, version)
	var de *Error
	switch {
	case IsNotFound(err), errors.As(err, &de):
		return SoftwareVersion{}, false, nil
	case err != nil:
		return SoftwareVersion{}, false, err
	}
	return v, true, nil
}
