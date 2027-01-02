// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/dcl/DclOtaUpdateService.ts (matter.js) — pin lifts are followed function by function.

package softwareupdate

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/bdx/otaimage"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclseam"
)

// The image store: the storage half of matter.js's DclOtaUpdateService
// (packages/protocol/src/dcl/DclOtaUpdateService.ts at 2fc8945be) over the
// ledger lookups of package dcl (dcl.OTAVersions) — stored images by
// vendor, product, mode and version, the update check over stored images
// and the ledgers, and the download of a ledger's image into the store.

// ErrOTA is an update check, store or download that failed — matter.js
// OtaUpdateError (DclOtaUpdateService.ts:33-37 at 2fc8945be).
var ErrOTA = errors.New("softwareupdate: OTA update failed")

// StoredImage is a stored image's entry — DclOtaUpdateService.OtaUpdateListEntry
// (DclOtaUpdateService.ts:1319-1331 at 2fc8945be).
type StoredImage struct {
	// Filename is "<vendor hex>.<product hex>.<mode>.<version>"
	// (DclOtaUpdateService.ts:555-557 at 2fc8945be).
	Filename              string
	VendorID              datatype.VendorID
	ProductID             uint16
	SoftwareVersion       uint32
	SoftwareVersionString string
	// MinApplicable and MaxApplicable are the header's range; nil when it
	// states none.
	MinApplicable, MaxApplicable *uint32
	Mode                         Mode
	Size                         int
	// SpecificationVersion is the one recorded at store time, 0 when
	// unknown.
	SpecificationVersion uint32
}

// AppliesTo reports whether a node at version current is inside the
// image's applicable range (#checkEntry, DclOtaUpdateService.ts:1147-1163
// at 2fc8945be); a bound the header left out holds every version.
func (s StoredImage) AppliesTo(current uint32) bool {
	return (s.MinApplicable == nil || current >= *s.MinApplicable) && (s.MaxApplicable == nil || current <= *s.MaxApplicable)
}

// FindOptions select what [Images.Find] lists; the zero value selects
// every stored image. DclOtaUpdateService.FindOptions
// (DclOtaUpdateService.ts:1333-1339 at 2fc8945be) says the same with
// optional fields; its currentVersion is [StoredImage.AppliesTo].
type FindOptions struct {
	Products Products
	// Modes are the storage modes; the zero value is every mode.
	Modes ModeSet
}

// UpdateInfo is an applicable update — matter.js
// DeviceSoftwareVersionModelDclSchemaWithSource (DclOtaUpdateService.ts:43-45
// at 2fc8945be): a ledger record or a stored image, with the source it came
// from.
type UpdateInfo struct {
	VendorID                     datatype.VendorID
	ProductID                    uint16
	SoftwareVersion              uint32
	SoftwareVersionString        string
	MinApplicable, MaxApplicable uint32
	// ReleaseNotesURL is an http:// or https:// URL or "": any other the
	// record or the image's header states is cleared.
	ReleaseNotesURL      string
	SpecificationVersion uint32
	Source               dcl.Source
	// origin is where the image comes from. The rules it is under follow
	// from it alone; Source, which a host may change, names the ledger or
	// the mode.
	origin origin
	// record is what the image is downloaded by: the ledger's, or for
	// originHostURL the one [Images.UpdateInfoFromURL] made. The others have
	// none.
	record dcl.SoftwareVersion
}

// origin is where the image of an update comes from.
type origin uint8

const (
	// originStore: the store has it, for a ledger; or the host put the
	// UpdateInfo together itself.
	originStore origin = iota
	// originHost: the host supplied it, and holds it or the store does.
	originHost
	// originHostURL: at a URL the host named.
	originHostURL
	// originLedger and originTestLedger: at the URL of the ledger's record.
	originLedger
	originTestLedger
)

// hostSupplied reports whether the host supplied the image itself. Every other
// one, one of an unknown origin included, takes the ledger's rules.
func (o origin) hostSupplied() bool { return o == originHost || o == originHostURL }

// byLedger reports whether a ledger's record names the image.
func (o origin) byLedger() bool { return o == originLedger || o == originTestLedger }

// downloadable reports whether the update has a record to download by.
func (o origin) downloadable() bool { return o == originHostURL || o.byLedger() }

// imageName is the name the update's image is stored under.
func (u *UpdateInfo) imageName() imageName {
	return imageName{vendor: uint64(u.VendorID), product: uint64(u.ProductID), mode: modeOf(u.Source), version: uint64(u.SoftwareVersion)}
}

// Blobs keeps the image files. [MemoryBlobs] is the default. A store that
// cannot answer returns an error, never an empty list or fs.ErrNotExist: those
// say that nothing is stored, and the update check acts on it.
type Blobs interface {
	Put(ctx context.Context, name string, data []byte) error
	// Get returns fs.ErrNotExist for a missing file.
	Get(ctx context.Context, name string) ([]byte, error)
	Delete(ctx context.Context, name string) error
	List(ctx context.Context) ([]string, error)
}

// BlobStreamer is the optional streaming side of a [Blobs]. When the
// store's Blobs implements it, [Images.DownloadUpdate] writes a ledger
// image into it as the image arrives, verifies it on the way and commits it,
// and every other read of an image ([Images.Find], [Images.Open], the
// check of a stored image) reads the file in place; without it each image
// passes through memory whole (Put, Get). An image's small records — its
// .meta and its provenance (.origin) — go through Put and Get either way.
//
// A backend opts in by implementing it on its own type; [MemoryBlobs]
// does not. Embedding a type that implements it promotes the capability:
// the embedding type's own Put and Get are then no longer used for image
// files.
type BlobStreamer interface {
	// CreateBlob starts writing the file name. Nothing of it is visible
	// under name before the writer's Commit, which replaces a file of the
	// same name; Abort discards what was written.
	CreateBlob(ctx context.Context, name string) (BlobWriter, error)
	// OpenBlob opens the file name for reading at any offset; a missing
	// file wraps fs.ErrNotExist. A blob that implements io.Closer is
	// closed after the store's own reads, and one [Images.Open] hands to a
	// BDX transfer is closed by the server when that transfer ends
	// ([bdx.ServeOptions].Open).
	OpenBlob(ctx context.Context, name string) (bdx.Blob, error)
}

// BlobWriter writes one file of a [BlobStreamer]. It is used by one
// goroutine.
type BlobWriter interface {
	io.Writer
	// Commit makes the written bytes the file's content. ctx is the
	// storing operation's, with its cancellation: a Commit that ends with
	// it leaves the file as it was.
	Commit(ctx context.Context) error
	// Abort discards the written bytes and leaves the file as it was; it
	// does nothing after Commit. ctx is the storing operation's without
	// its cancellation: the cleanup runs although the operation ended.
	Abort(ctx context.Context) error
}

// MemoryBlobs keeps the files in memory. Safe for concurrent use.
type MemoryBlobs struct {
	mu    sync.Mutex
	files map[string][]byte
}

// Put implements [Blobs].
func (m *MemoryBlobs) Put(_ context.Context, name string, data []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.files == nil {
		m.files = map[string][]byte{}
	}
	m.files[name] = slices.Clone(data)
	return nil
}

// Get implements [Blobs]. The slice it returns is the stored file, not a
// copy (an image is not doubled per read): the caller only reads it — a
// write into it would change the file under every other reader.
func (m *MemoryBlobs) Get(_ context.Context, name string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return b, nil
}

// Delete implements [Blobs].
func (m *MemoryBlobs) Delete(_ context.Context, name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.files, name)
	return nil
}

// List implements [Blobs].
func (m *MemoryBlobs) List(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.files))
	for k := range m.files {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

// metaSuffix names an image's recorded specification version (the
// "meta" context of DclOtaUpdateService.ts:63-67 at 2fc8945be).
const metaSuffix = ".meta"

// originSuffix names a stored image's provenance record, written when the
// image is stored: "host" for an image the host supplied (Store without a
// ledger record, an image by URL), "ledger <type> <base64>" for a ledger
// image checked against the record's whole-file checksum, "ledger" for one
// stored without a checksum. A stored prod or test image whose record is
// "ledger", or that has none (stored before the store kept the record), is
// not offered, reused or opened unless
// [ImagesConfig].AllowUnverifiedLedgerImages is set; a local image needs
// no record.
const originSuffix = ".origin"

// Images is the image store over Blobs and the ledgers. Safe for
// concurrent use.
type Images struct {
	blobs Blobs
	// ledger is nil on an offline store.
	ledger *dcl.OTAVersions
	log    *slog.Logger
	// allowUnverified is ImagesConfig.AllowUnverifiedLedgerImages.
	allowUnverified bool
	// maxTotal is ImagesConfig.MaxTotalSize, its default applied.
	maxTotal int64
	// fetch downloads the image of an update with a record into w
	// (fetchFrom).
	fetch func(ctx context.Context, info UpdateInfo, w io.Writer) error

	// names serialises the writers of one file name: DownloadUpdate and
	// Store hold a name's lock from their first look at the stored file to
	// their last write, so a second writer of that name neither reads a
	// file the first is replacing nor removes the one the first verified.
	names nameLocks
}

// nameLocks is a lock per file name; an unused name holds no entry.
type nameLocks struct {
	mu    sync.Mutex
	locks map[string]*nameLock
}

type nameLock struct {
	held  chan struct{} // a slot of one
	users int
}

// lock takes name's lock and returns its release, or an error wrapping
// ErrOTA and ctx's error when ctx ends while another writer of the name
// holds it.
func (n *nameLocks) lock(ctx context.Context, name string) (func(), error) {
	n.mu.Lock()
	if n.locks == nil {
		n.locks = map[string]*nameLock{}
	}
	l := n.locks[name]
	if l == nil {
		l = &nameLock{held: make(chan struct{}, 1)}
		n.locks[name] = l
	}
	l.users++
	n.mu.Unlock()
	leave := func() {
		n.mu.Lock()
		l.users--
		if l.users == 0 {
			delete(n.locks, name)
		}
		n.mu.Unlock()
	}
	select {
	case l.held <- struct{}{}: // free, whatever ctx says
	default:
		select {
		case l.held <- struct{}{}:
		case <-ctx.Done():
			leave()
			return nil, fmt.Errorf("%w: waiting for another writer of %s: %w", ErrOTA, name, ctx.Err())
		}
	}
	return func() {
		<-l.held
		leave()
	}, nil
}

// ImagesConfig configures [NewImages].
type ImagesConfig struct {
	// Blobs keeps the files; nil is a [MemoryBlobs]. One that also
	// implements [BlobStreamer] receives a ledger image as it downloads.
	Blobs Blobs
	// Ledger asks the production and test-net ledgers; nil asks none, as
	// the service's offline option (DclOtaUpdateService.ts:1305-1316 at
	// 2fc8945be): only stored images are found, and nothing is downloaded. Its MaxImageSize bounds every
	// download of the store ([Images.DownloadUpdate],
	// [Images.UpdateInfoFromURL]) at [dcl.DefaultMaxImageSize] when it
	// sets none. DownloadUpdate holds the image in memory until it is
	// verified unless Blobs is a [BlobStreamer]; UpdateInfoFromURL reads
	// the header only.
	Ledger *dcl.OTAVersions
	// Logger receives the store's lines; nil is slog.Default().
	Logger *slog.Logger
	// AllowUnverifiedLedgerImages admits a ledger image (of the
	// production or the test-net ledger) that is not bound to the
	// ledger's whole-file checksum (OTAChecksum): an update whose record
	// states none, and a stored prod or test image the store does not
	// record as checked against one or as supplied by the host (one stored
	// from a record without a checksum, or by a release before the store
	// kept provenance records). Without it
	// [Images.DownloadUpdate] refuses such an update before it downloads
	// anything or reuses a stored image, with [ErrOTA] and a warning line
	// (dcl.ota.no_checksum), [Images.CheckForUpdate] does not offer such a
	// stored image and [Images.Open] does not open it; the file is kept.
	// With it each update so made available is logged
	// (dcl.ota.no_checksum_admitted). An image the host supplies itself
	// ([UpdateInfoFromImage], [Images.UpdateInfoFromURL], a stored local
	// image, [Images.Store] without a ledger record) needs no checksum
	// either way.
	AllowUnverifiedLedgerImages bool
	// MaxTotalSize is how many bytes the stored images may hold together
	// before [Images.Trim] removes ledger images of products no known node
	// needs; the controller's update manager calls it after every download
	// and every check. 0 is [DefaultMaxTotalSize]; a negative value sets no
	// bound. It never costs a node its update: the images of known nodes'
	// products and those the host stored itself stay, also beyond it.
	MaxTotalSize int64
}

// DefaultMaxTotalSize is the default of [ImagesConfig].MaxTotalSize, 1 GiB:
// this module's judgement, four images of the largest size a download may have
// ([dcl.DefaultMaxImageSize]).
const DefaultMaxTotalSize = 1 << 30

// NewImages returns the image store.
func NewImages(cfg ImagesConfig) *Images {
	b := cfg.Blobs
	if b == nil {
		b = &MemoryBlobs{}
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	maxTotal := cfg.MaxTotalSize
	if maxTotal == 0 {
		maxTotal = DefaultMaxTotalSize
	}
	return &Images{
		blobs: b, ledger: cfg.Ledger, log: log, allowUnverified: cfg.AllowUnverifiedLedgerImages, maxTotal: maxTotal,
		fetch: fetchFrom(cfg.Ledger),
	}
}

// offline: the store asks no ledger and downloads nothing.
func (i *Images) offline() bool { return i.ledger == nil }

// openBlob opens the stored file name: in place through the backend's
// [BlobStreamer], else its whole bytes. A missing file wraps
// fs.ErrNotExist.
func (i *Images) openBlob(ctx context.Context, name string) (bdx.Blob, error) {
	if s, ok := i.blobs.(BlobStreamer); ok {
		return s.OpenBlob(ctx, name)
	}
	b, err := i.blobs.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return bytes.NewReader(b), nil
}

// closeBlob closes a blob the store opened for its own reads.
func closeBlob(b bdx.Blob) {
	if c, ok := b.(io.Closer); ok {
		_ = c.Close()
	}
}

// blobReader reads a stored image from its start and keeps the error a read
// of the store failed with, so that an image that could not be read and one
// whose content is wrong stay apart: the parser reports both as an invalid
// image.
type blobReader struct {
	r   io.Reader
	err error
}

func newBlobReader(b bdx.Blob) *blobReader {
	return &blobReader{r: io.NewSectionReader(b, 0, b.Size())}
}

func (r *blobReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.err = err
	}
	return n, err
}

// fetchFrom downloads the image of an update by its record: one the host
// named by URL ([Images.UpdateInfoFromURL]) through
// [dcl.OTAVersions.DownloadHostURL], which admits http and any address;
// every other through [dcl.OTAVersions.Download], whose URL must be https
// and, without a host client, public — a test-net update with the
// ledger's TestClient as its client, so that the test-net client's
// HTTPClient and AllowPrivateDestinations apply, every other with Client.
func fetchFrom(ledger *dcl.OTAVersions) func(ctx context.Context, info UpdateInfo, w io.Writer) error {
	return func(ctx context.Context, info UpdateInfo, w io.Writer) error {
		from := ledger
		switch info.origin {
		case originHostURL:
			return ledger.DownloadHostURL(ctx, info.record, w)
		case originTestLedger:
			test := *ledger
			test.Client = ledger.TestClient
			from = &test
		case originStore, originHost, originLedger:
		}
		return from.Download(ctx, info.record, w)
	}
}

// hostProvenance is the provenance record of an image the host supplied.
const hostProvenance = "host"

// origin is the provenance record of the stored image name, "" for an image
// without one. The error is the store's: the record could not be read, and
// whether there is one is not known.
func (i *Images) origin(ctx context.Context, name string) (string, error) {
	rec, err := i.blobs.Get(ctx, name+originSuffix)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read its provenance record: %w", err)
	}
	return string(rec), nil
}

// provenance is the provenance record of an image stored for info
// (originSuffix).
func provenance(info *UpdateInfo) string {
	switch {
	case info == nil || !info.origin.byLedger():
		return hostProvenance
	case info.record.OTAChecksum == "":
		return "ledger"
	}
	return "ledger " + strconv.FormatUint(uint64(info.record.OTAChecksumType), 10) + " " + info.record.OTAChecksum
}

// recordOrigin records the provenance of the stored image name, stored
// for info. A failed write is logged and the former record removed, so
// that the image counts as unbound to a ledger checksum. The record is
// also removed before an image is written (Store, downloadInto), and a
// removal that fails there fails the write. A record therefore names the
// bytes it was written for, unless the removal after a failed record
// write fails as well — a store failure, logged — or the files are
// changed outside the store.
func (i *Images) recordOrigin(ctx context.Context, name string, info *UpdateInfo) {
	if err := i.blobs.Put(ctx, name+originSuffix, []byte(provenance(info))); err != nil {
		i.log.WarnContext(ctx, "ota.images.origin_not_recorded", slog.String("file", name), slog.Any("err", err))
		_ = i.forgetOrigin(ctx, name) // logged; the record is gone or the store is failing
	}
}

// forgetOrigin removes the provenance record of name. A failure other
// than a missing record is logged and returned.
func (i *Images) forgetOrigin(ctx context.Context, name string) error {
	if err := i.blobs.Delete(ctx, name+originSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		i.log.WarnContext(ctx, "ota.images.origin_not_removed", slog.String("file", name), slog.Any("err", err))
		return fmt.Errorf("%w: remove the provenance record of %s: %w", ErrOTA, name, err)
	}
	return nil
}

// vouched reports whether the stored image name needs no admission: a
// local image, or one whose provenance record names the host or a ledger
// checksum the image was checked against. It is false with the error when the
// record could not be read.
func (i *Images) vouched(ctx context.Context, name string) (bool, error) {
	if n, ok := parseImageName(name); ok && n.mode == ModeLocal {
		return true, nil
	}
	rec, err := i.origin(ctx, name)
	if err != nil {
		return false, err
	}
	if rec == hostProvenance {
		return true, nil
	}
	f := strings.Fields(rec)
	if len(f) != 3 || f[0] != "ledger" {
		return false, nil
	}
	_, perr := strconv.ParseUint(f[1], 10, 8)
	return perr == nil, nil
}

// servable reports whether the stored image name may be offered and
// served: when it is vouched for, or the store admits ledger images
// unbound to a ledger checksum. It is false with the error when the store
// could not say.
func (i *Images) servable(ctx context.Context, name string) (bool, error) {
	if i.allowUnverified {
		return true, nil
	}
	return i.vouched(ctx, name)
}

// Store stores an image — DclOtaUpdateService.store
// (DclOtaUpdateService.ts:562-616 at 2fc8945be): it is written under its vendor, product, mode and version, read back and
// checked against its header (and against info's vendor, product and
// version when given), the specification version recorded; a failed check
// removes it. Store and [Images.DownloadUpdate] of one file name run one
// at a time. A provenance record that cannot be removed before the image
// is written fails the call with [ErrOTA] and nothing is written. Store holds the whole image in memory;
// [Images.StoreFrom] stores one from a reader without that.
func (i *Images) Store(ctx context.Context, image []byte, mode Mode, info *UpdateInfo) (StoredImage, error) {
	h, err := checkImage(image, info)
	if err != nil {
		return StoredImage{}, err
	}
	name := nameOf(h, mode).String()
	unlock, err := i.names.lock(ctx, name)
	if err != nil {
		return StoredImage{}, err
	}
	defer unlock()
	return i.store(ctx, name, image, info)
}

// StoreFrom is [Images.Store] for an image read from r, without holding it
// in memory when the store's Blobs implements [BlobStreamer]: the header
// is read first, checked against info's vendor, product and version when
// info is given, and names the file; then the image is written into a new
// file of that name as it is read and checked on the way
// (storeValidation), as Store checks it. Only an image that passes is
// committed; a refused one is aborted, so it leaves no file, and a stored
// image of the same name stays as it was. It returns Store's record and
// Store's errors for the same bytes; a read error of r ends it with
// [ErrOTA] wrapping that error, and so does ctx ending before the image is
// committed. StoreFrom does not bound the size of the image: the caller
// bounds r (an upload's limit). Without a BlobStreamer it reads r whole
// and calls Store.
//
// matter.js stores from a stream too (store(stream, updateInfo, mode),
// DclOtaUpdateService.ts:562-567 at 2fc8945be), writes the file first and
// checks it read back (:590-614); here, as in Store, the check comes
// before the file is visible (BD-Matter-OtaImageDigestAtStore).
func (i *Images) StoreFrom(ctx context.Context, r io.Reader, mode Mode, info *UpdateInfo) (StoredImage, error) {
	r = ctxReader{ctx: ctx, r: r}
	s, ok := i.blobs.(BlobStreamer)
	if !ok {
		image, err := io.ReadAll(r)
		if err != nil {
			return StoredImage{}, fmt.Errorf("%w: read image: %w", ErrOTA, err)
		}
		return i.Store(ctx, image, mode, info)
	}
	h, raw, err := checkHeader(r, info)
	if err != nil {
		return StoredImage{}, err
	}
	name := nameOf(h, mode).String()
	unlock, err := i.names.lock(ctx, name)
	if err != nil {
		return StoredImage{}, err
	}
	defer unlock()
	w, err := s.CreateBlob(ctx, name)
	if err != nil {
		return StoredImage{}, fmt.Errorf("%w: store %s: %w", ErrOTA, name, err)
	}
	if err := checkFile(io.TeeReader(io.MultiReader(bytes.NewReader(raw), r), w), info); err != nil {
		i.abort(ctx, name, w)
		return StoredImage{}, err
	}
	return i.commit(ctx, name, w, info)
}

// commit makes the checked bytes of w the image name, stored for info, and
// records what belongs to it. The provenance record of a former image goes before
// the new bytes are visible, as store removes it before Put. A failure discards w
// and leaves the former image.
func (i *Images) commit(ctx context.Context, name string, w BlobWriter, info *UpdateInfo) (StoredImage, error) {
	err := ctx.Err()
	if err == nil {
		if err := i.forgetOrigin(ctx, name); err != nil {
			i.abort(ctx, name, w)
			return StoredImage{}, err
		}
		err = w.Commit(ctx)
	}
	if err != nil {
		i.abort(ctx, name, w)
		return StoredImage{}, fmt.Errorf("%w: store %s: %w", ErrOTA, name, err)
	}
	return i.written(ctx, name, info)
}

// abort discards what was written to w for the image name.
func (i *Images) abort(ctx context.Context, name string, w BlobWriter) {
	if err := w.Abort(context.WithoutCancel(ctx)); err != nil {
		i.log.WarnContext(ctx, "ota.images.abort_failed", slog.String("file", name), slog.Any("err", err))
	}
}

// written records what belongs to an image just written under name, stored
// for info: its specification version and its provenance. The entry it returns
// is read back; when that fails the image stays stored and the call fails.
func (i *Images) written(ctx context.Context, name string, info *UpdateInfo) (StoredImage, error) {
	var spec uint32
	if info != nil {
		spec = info.SpecificationVersion
	}
	i.recordMeta(ctx, name, spec)
	i.recordOrigin(ctx, name, info)
	i.log.DebugContext(ctx, "ota.images.stored", slog.String("file", name))
	st, ok, err := i.entry(ctx, name)
	switch {
	case err != nil:
		return StoredImage{}, fmt.Errorf("%w: read back the stored image %s: %w", ErrOTA, name, err)
	case !ok:
		return StoredImage{}, fmt.Errorf("%w: the image %s just stored is not in the store", ErrOTA, name)
	}
	return st, nil
}

// discard removes the image name with its records. What cannot be removed
// stays and fails nothing: the image is checked before it is used again.
func (i *Images) discard(ctx context.Context, name string) {
	_ = i.blobs.Delete(ctx, name)
	i.discardRecords(ctx, name)
}

func (i *Images) discardRecords(ctx context.Context, name string) {
	_ = i.blobs.Delete(ctx, name+metaSuffix)
	_ = i.blobs.Delete(ctx, name+originSuffix)
}

// ctxReader reads from r while ctx has not ended, so a long stream ends
// with its context.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// checkImage is Store's check of a whole image before it is kept: its
// header against info's vendor, product and version when info is given,
// then the file (storeValidation).
func checkImage(image []byte, info *UpdateInfo) (otaimage.Header, error) {
	h, _, err := checkHeader(bytes.NewReader(image), info)
	if err != nil {
		return otaimage.Header{}, err
	}
	if err := checkFile(bytes.NewReader(image), info); err != nil {
		return otaimage.Header{}, err
	}
	return h, nil
}

// checkHeader reads the header from r and, when info is given, checks it
// against info's vendor, product and version. raw are the bytes read,
// prefix included.
func checkHeader(r io.Reader, info *UpdateInfo) (h otaimage.Header, raw []byte, err error) {
	h, _, raw, err = otaimage.ReadHeader(r)
	if err != nil {
		return otaimage.Header{}, nil, fmt.Errorf("%w: %w", ErrOTA, err)
	}
	if info != nil {
		if err := verifyHeader(h, *info); err != nil {
			return otaimage.Header{}, nil, err
		}
	}
	return h, raw, nil
}

// checkFile checks the whole image read from r, to its end
// (storeValidation).
func checkFile(r io.Reader, info *UpdateInfo) error {
	if _, err := otaimage.ValidateFile(r, storeValidation(info)); err != nil {
		return fmt.Errorf("%w: %w", ErrOTA, err)
	}
	return nil
}

// store is Store under name's lock, once the image is checked.
func (i *Images) store(ctx context.Context, name string, image []byte, info *UpdateInfo) (StoredImage, error) {
	if err := i.forgetOrigin(ctx, name); err != nil {
		return StoredImage{}, err
	}
	if err := i.blobs.Put(ctx, name, image); err != nil {
		return StoredImage{}, fmt.Errorf("%w: store %s: %w", ErrOTA, name, err)
	}
	return i.written(ctx, name, info)
}

// storeValidation is how Store verifies the whole file before it is kept:
// the ledger's checksum and file size when the record carries them, as
// matter.js #verifyUpdate passes them to OtaImageReader.file
// (#verifyUpdate, DclOtaUpdateService.ts:409-429 at 2fc8945be, called
// from store at DclOtaUpdateService.ts:594-595 at 2fc8945be;
// OtaImageReader.file, OtaImageReader.ts:65-110 at 2fc8945be); otherwise
// the payload size (OtaImageReader.ts:246-260 at 2fc8945be) and, ahead of
// matter.js, the header's payload digest, which matter.js's store check
// leaves to the extraction (OtaImageReader.ts:246-249 at 2fc8945be;
// extractPayload, OtaImageReader.ts:116-127 at 2fc8945be, checks it in
// #extractAndValidatePayload, OtaImageReader.ts:282-332 at 2fc8945be),
// so a truncated or corrupted local image is refused before it is offered
// over BDX (BD-Matter-OtaImageDigestAtStore).
func storeValidation(info *UpdateInfo) otaimage.FileOptions {
	opts := otaimage.FileOptions{SkipFullChecksum: true}
	if info == nil {
		return opts
	}
	l := &info.record // empty without one
	if l.OTAFileSize > 0 {
		size := l.OTAFileSize
		opts.ExpectedTotalSize = &size
	}
	if l.OTAChecksum != "" {
		opts.SkipFullChecksum = false
		opts.ExpectedChecksum = l.OTAChecksum
		opts.ChecksumType = l.OTAChecksumType
	}
	return opts
}

// recordMeta writes the record beside the stored image name, or removes it for
// the version 0, which stands for matter.js's unset value
// (isSpecificationVersion, DclOtaUpdateService.ts:73-75 at 2fc8945be). It
// returns no error: the callers have a usable image either way. Mirrors
// matter.js #recordMetadata (DclOtaUpdateService.ts:489-512 at 2fc8945be).
func (i *Images) recordMeta(ctx context.Context, name string, spec uint32) {
	var err error
	if spec == 0 {
		err = i.blobs.Delete(ctx, name+metaSuffix)
	} else {
		err = i.blobs.Put(ctx, name+metaSuffix, []byte(strconv.FormatUint(uint64(spec), 10)))
	}
	if err != nil {
		i.log.WarnContext(ctx, "ota.images.meta_not_stored", slog.String("file", name), slog.Any("err", err))
	}
}

// readMeta is the recorded specification version of the stored image
// name, 0 when none is recorded. A record that cannot be read or holds no
// valid version is removed, so it is reported once. Mirrors matter.js
// #readMetadata (DclOtaUpdateService.ts:514-545 at 2fc8945be).
func (i *Images) readMeta(ctx context.Context, name string) uint32 {
	m, err := i.blobs.Get(ctx, name+metaSuffix)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err == nil {
		v, perr := strconv.ParseUint(string(m), 10, 32)
		if perr == nil && v > 0 {
			return uint32(v)
		}
		i.log.WarnContext(ctx, "ota.images.meta_invalid_removed", slog.String("file", name))
	} else {
		i.log.WarnContext(ctx, "ota.images.meta_unreadable_removed", slog.String("file", name), slog.Any("err", err))
	}
	if err := i.blobs.Delete(ctx, name+metaSuffix); err != nil {
		i.log.WarnContext(ctx, "ota.images.meta_not_removed", slog.String("file", name), slog.Any("err", err))
	}
	return 0
}

// verifyHeader is #verifyUpdate's header check (DclOtaUpdateService.ts:409-445
// at 2fc8945be).
func verifyHeader(h otaimage.Header, info UpdateInfo) error {
	switch {
	case h.VendorID != info.VendorID:
		return fmt.Errorf("%w: the update is of vendor %d, its image of vendor %d", ErrOTA, info.VendorID, h.VendorID)
	case h.ProductID != info.ProductID:
		return fmt.Errorf("%w: the update is for product %d, its image for product %d", ErrOTA, info.ProductID, h.ProductID)
	case h.SoftwareVersion != info.SoftwareVersion:
		return fmt.Errorf("%w: the update is to software version %d, its image has version %d", ErrOTA, info.SoftwareVersion, h.SoftwareVersion)
	}
	return nil
}

// UnreadableImageError is a stored image the store failed to read, in the error
// of [Images.Find], which joins one per image (errors.Join); errors.As finds
// the first. The failure is the storage's and says nothing about the image: a
// file whose content is no OTA image was read and is not one of these. It
// matches [ErrOTA] and the cause.
type UnreadableImageError struct {
	// Filename is the image's, as [DeleteOptions].Filename takes it.
	Filename string
	// SoftwareVersion is the version the file name states.
	SoftwareVersion uint32
	// Err is the store's error.
	Err error
}

func (e *UnreadableImageError) Error() string {
	return fmt.Sprintf("softwareupdate: the stored OTA image %s cannot be read: %v", e.Filename, e.Err)
}

func (e *UnreadableImageError) Unwrap() []error { return []error{ErrOTA, e.Err} }

// unreadable logs that the stored image n, named name, could not be read and
// returns it as an error.
func (i *Images) unreadable(ctx context.Context, name string, n imageName, err error) *UnreadableImageError {
	i.log.WarnContext(ctx, "ota.images.unreadable", slog.String("file", name), slog.Any("err", err))
	version := uint32(math.MaxUint32) // a name may state more than a version holds
	if n.version <= math.MaxUint32 {
		version = uint32(n.version)
	}
	return &UnreadableImageError{Filename: name, SoftwareVersion: version, Err: err}
}

// joinUnreadable joins the errors of images that could not be read; nil for
// none.
func joinUnreadable(unread []*UnreadableImageError) error {
	errs := make([]error, 0, len(unread))
	for _, e := range unread {
		errs = append(errs, e)
	}
	return errors.Join(errs...)
}

// entry reads a stored image's entry from its header
// (#checkEntry, DclOtaUpdateService.ts:1138-1174 at 2fc8945be). It is false
// without an error for what was read and is no image: a file of another name,
// one that is gone, and one whose content is no OTA image, which is logged.
// The error is the store's: the file could not be read.
func (i *Images) entry(ctx context.Context, name string) (StoredImage, bool, error) {
	n, ok := parseImageName(name)
	if !ok {
		return StoredImage{}, false, nil
	}
	b, err := i.openBlob(ctx, name)
	if errors.Is(err, fs.ErrNotExist) {
		return StoredImage{}, false, nil
	}
	if err != nil {
		return StoredImage{}, false, err
	}
	defer closeBlob(b)
	r := newBlobReader(b)
	h, _, _, err := otaimage.ReadHeader(r)
	if r.err != nil {
		return StoredImage{}, false, r.err
	}
	if err != nil {
		i.log.WarnContext(ctx, "ota.images.damaged", slog.String("file", name), slog.Any("err", err))
		return StoredImage{}, false, nil
	}
	st := StoredImage{
		Filename: name, VendorID: h.VendorID, ProductID: h.ProductID, SoftwareVersion: h.SoftwareVersion,
		SoftwareVersionString: h.SoftwareVersionString, MinApplicable: h.MinApplicableSoftwareVersion,
		MaxApplicable: h.MaxApplicableSoftwareVersion, Mode: n.mode, Size: int(b.Size()), //nolint:gosec // a stored file's size
	}
	st.SpecificationVersion = i.readMeta(ctx, name)
	return st, true, nil
}

// Find lists the stored images opts selects, ordered by mode (prod, test,
// local), vendor, product and version — DclOtaUpdateService.find
// (DclOtaUpdateService.ts:1017-1174 at 2fc8945be). The products are the
// ones the images' headers state.
//
// The error is nil only when the store was read whole, so an empty list
// without one means that no such image is stored. When single images could not
// be read, the others are returned beside an error that joins an
// [UnreadableImageError] for each, selected by its file name; when the store
// could not be listed, or ctx ended, there is no list. A file whose content is
// no OTA image is logged (ota.images.damaged) and left out: it was read, and
// it is no image.
func (i *Images) Find(ctx context.Context, opts FindOptions) ([]StoredImage, error) {
	stored, unread, err := i.find(ctx, opts)
	if err != nil {
		return nil, err
	}
	return stored, joinUnreadable(unread)
}

// find is Find with the images that could not be read apart from the error of
// a store that could not be listed or of ctx, with which nothing is returned.
func (i *Images) find(ctx context.Context, opts FindOptions) ([]StoredImage, []*UnreadableImageError, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, listFailed(err)
	}
	files, err := i.blobs.List(ctx)
	if err != nil {
		return nil, nil, listFailed(err)
	}
	selects := func(n imageName) bool {
		return (opts.Modes == 0 || opts.Modes.Has(n.mode)) && opts.Products.has(n)
	}
	var out []StoredImage
	var unread []*UnreadableImageError
	for _, file := range files {
		st, ok, err := i.entry(ctx, file)
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return nil, nil, listFailed(ended)
			}
			if n, _ := parseImageName(file); selects(n) {
				unread = append(unread, i.unreadable(ctx, file, n, err))
			}
			continue
		}
		if ok && selects(imageName{vendor: uint64(st.VendorID), product: uint64(st.ProductID), mode: st.Mode}) {
			out = append(out, st)
		}
	}
	order := map[Mode]int{ModeProd: 0, ModeTest: 1, ModeLocal: 2}
	slices.SortStableFunc(out, func(a, b StoredImage) int {
		return cmp.Or(cmp.Compare(order[a.Mode], order[b.Mode]), cmp.Compare(a.VendorID, b.VendorID),
			cmp.Compare(a.ProductID, b.ProductID), cmp.Compare(a.SoftwareVersion, b.SoftwareVersion))
	})
	return out, unread, nil
}

func listFailed(err error) error { return fmt.Errorf("%w: list stored images: %w", ErrOTA, err) }

// DeleteOptions select the stored images [Images.Delete] removes —
// delete's options (DclOtaUpdateService.ts:1208-1215 at 2fc8945be).
type DeleteOptions struct {
	// Filename names one stored image ("fff1.8000.prod.3"); the other
	// fields are then not read.
	Filename string
	// Products selects the images of a vendor or a product by their file
	// names; required without Filename: [Images.Delete] refuses to remove
	// every product's.
	Products Products
	// Modes narrows them to these storage modes; the zero value is every
	// mode.
	Modes ModeSet
}

// Delete removes the stored images opts selects, each with its recorded
// specification version, and returns how many it removed — matter.js
// DclOtaUpdateService.delete (DclOtaUpdateService.ts:1208-1295 at
// 2fc8945be). A filename that is not an OTA filename is refused; one that
// names no stored image removes nothing and is no error
// (DclOtaUpdateService.ts:1229-1242 at 2fc8945be). Without a filename the
// vendor is required (DclOtaUpdateService.ts:1266-1268 at 2fc8945be). A product narrows the selection with or without
// a mode, where matter.js narrows by product only together with a mode
// (BD-Matter-OtaImages-DeleteProductWithoutMode).
func (i *Images) Delete(ctx context.Context, opts DeleteOptions) (int, error) {
	if opts.Filename == "" && opts.Products.scope == everyProduct {
		return 0, fmt.Errorf("%w: delete options name neither a file nor products", ErrOTA)
	}
	if opts.Filename != "" && !filenamePattern.MatchString(opts.Filename) {
		return 0, fmt.Errorf("%w: invalid OTA filename format: %s", ErrOTA, opts.Filename)
	}
	names, err := i.blobs.List(ctx)
	if err != nil {
		return 0, listFailed(err)
	}
	deleted := 0
	for _, name := range names {
		if opts.Filename != "" {
			if name != opts.Filename {
				continue
			}
		} else if n, ok := parseImageName(name); !ok || !opts.Products.has(n) || (opts.Modes != 0 && !opts.Modes.Has(n.mode)) {
			continue
		}
		i.discardRecords(ctx, name)
		if err := i.blobs.Delete(ctx, name); err != nil {
			return deleted, fmt.Errorf("%w: delete %s: %w", ErrOTA, name, err)
		}
		deleted++
	}
	if deleted > 0 {
		i.log.InfoContext(ctx, "ota.images.deleted", slog.Int("count", deleted))
	}
	return deleted, nil
}

// Trim removes ledger images until the stored ones hold at most
// [ImagesConfig].MaxTotalSize together, and returns how many it removed. It
// takes only those of products needed answers false for, the largest first; an
// image the host stored itself, in any mode, stays. A ledger image it removed is
// downloaded again once a node needs it. needed runs on the caller's goroutine.
//
// An image that cannot be read, or of which the store cannot say who supplied
// it, stays; the others are trimmed, and the error names it.
//
// matter.js keeps an image of a product no node has (#cleanupObsoleteUpdates,
// packages/node/src/behavior/system/software-update/SoftwareUpdateManager.ts:783-785
// at 2fc8945be): BD-Matter-OtaImages-TotalSizeBounded.
func (i *Images) Trim(ctx context.Context, needed func(vid datatype.VendorID, pid uint16) bool) (int, error) {
	if i.maxTotal < 0 {
		return 0, nil
	}
	stored, unread, err := i.find(ctx, FindOptions{})
	if err != nil {
		return 0, err
	}
	total := int64(0)
	for _, st := range stored {
		total += int64(st.Size)
	}
	if total <= i.maxTotal {
		return 0, joinUnreadable(unread)
	}
	slices.SortStableFunc(stored, func(a, b StoredImage) int { return cmp.Compare(b.Size, a.Size) })
	removed := 0
	for _, st := range stored {
		if total <= i.maxTotal {
			break
		}
		if st.Mode == ModeLocal || needed(st.VendorID, st.ProductID) {
			continue
		}
		rec, err := i.origin(ctx, st.Filename)
		if err != nil {
			unread = append(unread, i.unreadable(ctx, st.Filename, imageName{version: uint64(st.SoftwareVersion)}, err))
			continue
		}
		if rec == hostProvenance {
			continue
		}
		if err := i.evict(ctx, st.Filename); err != nil {
			return removed, errors.Join(err, joinUnreadable(unread))
		}
		total -= int64(st.Size)
		removed++
		i.log.InfoContext(ctx, "ota.images.evicted", slog.String("file", st.Filename), slog.Int("bytes", st.Size))
	}
	if total > i.maxTotal {
		i.log.WarnContext(ctx, "ota.images.over_total_size", slog.Int64("bytes", total), slog.Int64("max", i.maxTotal))
	}
	return removed, joinUnreadable(unread)
}

// evict removes the stored image name while no writer of the name runs.
func (i *Images) evict(ctx context.Context, name string) error {
	unlock, err := i.names.lock(ctx, name)
	if err != nil {
		return err
	}
	defer unlock()
	_, err = i.Delete(ctx, DeleteOptions{Filename: name})
	return err
}

// Open opens the stored image named filename for a BDX transfer
// (fileDesignatorForUpdate, DclOtaUpdateService.ts:1177-1192 at 2fc8945be).
// A name that is not an OTA filename is refused as matter.js refuses it and, as no stored image has
// it, wraps fs.ErrNotExist; a missing image wraps the Blobs error, and so does
// one whose provenance record cannot be read, which is not opened.
func (i *Images) Open(ctx context.Context, filename string) (bdx.Blob, error) {
	if !filenamePattern.MatchString(filename) {
		return nil, fmt.Errorf("%w: invalid OTA filename format: %s: %w", ErrOTA, filename, fs.ErrNotExist)
	}
	ok, err := i.servable(ctx, filename)
	if err != nil {
		return nil, fmt.Errorf("%w: stored OTA image %s: %w", ErrOTA, filename, err)
	}
	if !ok {
		i.log.WarnContext(ctx, "dcl.ota.no_checksum", slog.String("file", filename),
			slog.String("message", fmt.Sprintf("OTA image %s: the stored image is not bound to a ledger checksum; not served", filename)))
		return nil, fmt.Errorf("%w: stored OTA image %s is not bound to a ledger checksum; ImagesConfig.AllowUnverifiedLedgerImages admits it: %w",
			ErrOTA, filename, fs.ErrNotExist)
	}
	b, err := i.openBlob(ctx, filename)
	if err != nil {
		return nil, fmt.Errorf("%w: OTA file not found: %s: %w", ErrOTA, filename, err)
	}
	return b, nil
}

// CheckOptions configure [Images.CheckForUpdate]; the zero value asks both
// ledgers and no stored image.
type CheckOptions struct {
	// Stored are the modes of the stored images considered beside the
	// ledgers; the zero value considers none, every other set the prod
	// images too ([StoredModes]). The [Manager]'s check sets it from
	// [Config].AllowTestImages and [Config].AllowLocalImages, as its
	// QueryImage answer selects.
	Stored ModeSet
	// Ledgers are the ledgers asked. They do not choose the stored images:
	// matter.js's one isProduction does both, and leaves test and local
	// images out when it is true (DclOtaUpdateService.ts:318-324 at
	// 2fc8945be).
	Ledgers Ledgers
}

// CheckForUpdate is the applicable update of vid/pid over current: the
// stored images opts names, then the ledgers; the highest version wins, on
// equal versions a stored image before a ledger one. Nothing found is
// [dcl.ErrNotFound] ([dcl.ErrNoApplicableVersion] when a ledger lists
// versions of which none applies): the check completed. A ledger lookup that
// failed, and a stored image that could not be read and may have been the
// update ([UnreadableImageError]; an unreadable store or an ended ctx, all of
// them), are returned when no update was found, and never as
// [dcl.ErrNotFound]. Beside an update found they are no error: it stands
// although a higher version may have been missed, and the image is logged
// (ota.images.unreadable).
//
// Mirrors matter.js packages/protocol/src/dcl/DclOtaUpdateService.ts:299-383 at 2fc8945be
// (checkForUpdate); the stored images are selected as
// [Images.applicable] selects them, called as at
// DclOtaUpdateService.ts:318-324 at 2fc8945be.
func (i *Images) CheckForUpdate(ctx context.Context, vid datatype.VendorID, pid uint16, current uint32, opts CheckOptions) (UpdateInfo, error) {
	// The highest version first.
	stored, unread, readErr := i.applicable(ctx, vid, pid, current, opts.Stored)
	u, err := i.askLedgers(ctx, opts.Ledgers, func(l *dcl.OTAVersions) (dcl.OTAUpdate, error) { return l.CheckForUpdate(ctx, vid, pid, current) })
	if len(stored) > 0 && (err != nil || stored[0].SoftwareVersion >= u.SoftwareVersion) {
		return storedUpdate(stored[0]), nil //nolint:nilerr // a stored image stands whatever a ledger answered
	}
	return u, notFoundOr(err, readErr, unread)
}

// CheckForVersion is CheckForUpdate for one software version, whatever
// else is stored or listed: the stored image of it when there is one, and
// then no ledger is asked. An image of another version that could not be read
// is no error.
func (i *Images) CheckForVersion(ctx context.Context, vid datatype.VendorID, pid uint16, current, version uint32, opts CheckOptions) (UpdateInfo, error) {
	stored, unread, readErr := i.applicable(ctx, vid, pid, current, opts.Stored)
	for _, st := range stored {
		if st.SoftwareVersion == version {
			return storedUpdate(st), nil
		}
	}
	u, err := i.askLedgers(ctx, opts.Ledgers, func(l *dcl.OTAVersions) (dcl.OTAUpdate, error) {
		return l.CheckForVersion(ctx, vid, pid, current, version)
	})
	unread = slices.DeleteFunc(unread, func(e *UnreadableImageError) bool { return e.SoftwareVersion != version })
	return u, notFoundOr(err, readErr, unread)
}

// notFoundOr is the error of a check whose ledger lookup ended with err and
// whose read of the stored images ended with readErr and left out unread: nil
// when the ledger has an update, [dcl.ErrNotFound] only when nothing failed.
func notFoundOr(err, readErr error, unread []*UnreadableImageError) error {
	failed := errors.Join(readErr, joinUnreadable(unread))
	switch {
	case err == nil || failed == nil:
		return err
	case errors.Is(err, dcl.ErrNotFound):
		return failed
	}
	return errors.Join(err, failed)
}

// askLedgers asks the ledgers named; an offline store finds nothing, unless ctx
// has ended.
func (i *Images) askLedgers(ctx context.Context, which Ledgers, ask func(*dcl.OTAVersions) (dcl.OTAUpdate, error)) (UpdateInfo, error) {
	if i.offline() {
		if err := ctx.Err(); err != nil {
			return UpdateInfo{}, fmt.Errorf("%w: %w", ErrOTA, err)
		}
		return UpdateInfo{}, dcl.ErrNotFound
	}
	asked := *i.ledger
	switch which {
	case ProductionLedger:
		asked.TestClient = nil
	case TestLedger:
		asked.Client = nil
	case BothLedgers:
	}
	u, err := ask(&asked)
	if err != nil {
		return UpdateInfo{}, err
	}
	v, from := u.SoftwareVersion, originLedger
	if u.Source == dcl.SourceTest {
		from = originTestLedger
	}
	return UpdateInfo{
		VendorID: v.VID, ProductID: v.PID, SoftwareVersion: v.SoftwareVersion, SoftwareVersionString: v.SoftwareVersionString,
		MinApplicable: v.MinApplicableSoftwareVersion, MaxApplicable: v.MaxApplicableSoftwareVersion,
		ReleaseNotesURL: v.ReleaseNotesURL, SpecificationVersion: v.SpecificationVersion, Source: u.Source, origin: from, record: v,
	}, nil
}

// storedUpdate is a stored image as an update.
func storedUpdate(st StoredImage) UpdateInfo {
	u := UpdateInfo{
		VendorID: st.VendorID, ProductID: st.ProductID, SoftwareVersion: st.SoftwareVersion, SoftwareVersionString: st.SoftwareVersionString,
		MaxApplicable: st.SoftwareVersion - 1, SpecificationVersion: st.SpecificationVersion, Source: sourceOf(st.Mode),
	}
	if st.Mode == ModeLocal {
		u.origin = originHost
	}
	if st.MinApplicable != nil {
		u.MinApplicable = *st.MinApplicable
	}
	if st.MaxApplicable != nil {
		u.MaxApplicable = *st.MaxApplicable
	}
	return u
}

// applicable are the stored images of vid/pid a node at current can
// update to and the store serves: newer than current, current inside the
// image's applicable range, prod images and those of the other modes
// that modes names, none for the zero value; highest version first and, on equal versions,
// local before test before prod. The update check
// ([Images.CheckForUpdate]) and the QueryImage answer
// (the update manager's UpdateExistsFor) both select through it, so the version a
// check reports is one a QueryImage is offered. That the store serves
// the image (ImagesConfig.AllowUnverifiedLedgerImages) is Go's own
// condition.
//
// unread are the images of vid/pid above current, by their file names, that
// could not be read or whose provenance could not; err is the error of a store
// that could not be listed or of ctx, with which nothing else is returned. A
// caller that finds no image among those returned knows that there is none
// only without either.
//
// Mirrors matter.js packages/protocol/src/dcl/DclOtaUpdateService.ts:394-407 at 2fc8945be
// (findApplicable; STORED_MODE_PRECEDENCE at
// DclOtaUpdateService.ts:59 at 2fc8945be).
func (i *Images) applicable(ctx context.Context, vid datatype.VendorID, pid uint16, current uint32, modes ModeSet) (out []StoredImage, unread []*UnreadableImageError, err error) {
	if modes == 0 {
		return nil, nil, nil
	}
	stored, unread, err := i.find(ctx, FindOptions{Products: OneProduct(vid, pid), Modes: modes | modeSetProd})
	if err != nil {
		return nil, nil, err
	}
	unread = slices.DeleteFunc(unread, func(e *UnreadableImageError) bool { return e.SoftwareVersion <= current })
	for _, st := range stored {
		if st.SoftwareVersion <= current || !st.AppliesTo(current) {
			continue
		}
		ok, err := i.servable(ctx, st.Filename)
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return nil, nil, listFailed(ended)
			}
			unread = append(unread, i.unreadable(ctx, st.Filename, imageName{version: uint64(st.SoftwareVersion)}, err))
			continue
		}
		if !ok {
			i.log.DebugContext(ctx, "ota.images.unverified_not_offered", slog.String("file", st.Filename))
			continue
		}
		out = append(out, st)
	}
	slices.SortStableFunc(out, func(a, b StoredImage) int {
		return cmp.Or(cmp.Compare(b.SoftwareVersion, a.SoftwareVersion),
			cmp.Compare(storedModePrecedence(a.Mode), storedModePrecedence(b.Mode)))
	})
	return out, unread, nil
}

// storedModePrecedence is STORED_MODE_PRECEDENCE: local 0, test 1, prod 2
// (DclOtaUpdateService.ts:59 at 2fc8945be).
func storedModePrecedence(mode Mode) int {
	switch mode {
	case ModeLocal:
		return 0
	case ModeTest:
		return 1
	default:
		return 2
	}
}

func sourceOf(m Mode) dcl.Source {
	switch m {
	case ModeProd:
		return dcl.SourceProduction
	case ModeTest:
		return dcl.SourceTest
	case ModeLocal:
	}
	return dcl.SourceLocal
}

func modeOf(source dcl.Source) Mode {
	switch source {
	case dcl.SourceProduction:
		return ModeProd
	case dcl.SourceTest:
		return ModeTest
	case dcl.SourceLocal:
	}
	return ModeLocal
}

// storedCheck is what the check of a stored image found —
// #checkStoredImage's verdict (DclOtaUpdateService.ts:450-472 at 2fc8945be).
type storedCheck int

const (
	// storedMissing: no image is stored under the name.
	storedMissing storedCheck = iota
	// storedUnchecked: one is stored, and the caller wants it replaced.
	storedUnchecked
	storedValid
	storedInvalid
	// storedUnreadable is a stored image the store fails to read: the error is
	// the storage's and says nothing about the image content.
	storedUnreadable
)

// checkStored validates the stored image name against info as Store
// validates a new one — #checkStoredImage over #verifyUpdate
// (DclOtaUpdateService.ts:409-472 at 2fc8945be): the ledger's whole-file
// checksum and size when info carries them, the header's ids and version.
// With replace it only looks whether there is one. The error is why the
// image cannot be read.
func (i *Images) checkStored(ctx context.Context, name string, info UpdateInfo, replace bool) (storedCheck, error) {
	b, err := i.openBlob(ctx, name)
	if err == nil {
		defer closeBlob(b)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return storedMissing, nil
	case replace:
		return storedUnchecked, nil
	case err != nil:
		i.log.InfoContext(ctx, "ota.images.stored_unreadable", slog.String("file", name), slog.Any("err", err))
		return storedUnreadable, err
	}
	r := newBlobReader(b)
	h, err := otaimage.ValidateFile(r, storeValidation(&info))
	if r.err != nil {
		i.log.InfoContext(ctx, "ota.images.stored_unreadable", slog.String("file", name), slog.Any("err", r.err))
		return storedUnreadable, r.err
	}
	if err == nil {
		err = verifyHeader(h, info)
	}
	if err != nil {
		i.log.InfoContext(ctx, "ota.images.stored_invalid", slog.String("file", name), slog.Any("err", err))
		return storedInvalid, nil
	}
	return storedValid, nil
}

// DownloadUpdate returns the store's filename of a checked image for info, so
// the caller can serve it: the image already stored if it validates, else, and
// always with force, one fetched from info's URL (downloadUpdate,
// DclOtaUpdateService.ts:636-731 at 2fc8945be). A stored image that failed
// validation or cannot be read is removed first. One that force replaces gives way
// to the fetched image once that is checked, and stays when the download fails or
// its image is refused. The specification version in info is recorded beside the
// image.
//
// Offline (no ledger) nothing is downloaded and the call fails with
// [ErrOTA] unless a stored image validates: after removing one that failed
// validation, when none is stored, and — keeping the stored image, since
// nothing could replace it — when it cannot be read or force is set.
//
// A ledger update needs the ledger's whole-file checksum unless
// [ImagesConfig].AllowUnverifiedLedgerImages admits it without: an update
// whose record states none, and an update of a stored ledger image that
// carries no record of a checksum it was checked against, are refused
// with [ErrOTA] before anything else — nothing is downloaded, and the
// stored image is kept but not reused. An image the host supplied itself
// needs none.
//
// Calls for one file name, and [Images.Store] of it, run one at a time: a
// second call waits for the first and then finds the image the first
// stored.
func (i *Images) DownloadUpdate(ctx context.Context, info UpdateInfo, force bool) (string, error) {
	name := info.imageName().String()
	unlock, err := i.names.lock(ctx, name)
	if err != nil {
		return "", err
	}
	defer unlock()
	why, err := i.unboundReason(ctx, name, info)
	if err != nil {
		return "", fmt.Errorf("%w: stored OTA image %s (%s): %w", ErrOTA, name, info.SoftwareVersionString, err)
	}
	unverified := why != ""
	if unverified && !i.allowUnverified {
		i.log.WarnContext(ctx, "dcl.ota.no_checksum", slog.String("file", name), slog.String("source", string(info.Source)),
			slog.String("message", fmt.Sprintf("OTA image %s (%s): %s; not downloaded or served", name, info.SoftwareVersionString, why)))
		return "", fmt.Errorf("%w: OTA image %s (%s): %s, so the image is not downloaded or served; ImagesConfig.AllowUnverifiedLedgerImages admits it",
			ErrOTA, name, info.SoftwareVersionString, why)
	}
	got, err := i.downloadUpdate(ctx, name, info, force)
	if err == nil && unverified {
		i.log.WarnContext(ctx, "dcl.ota.no_checksum_admitted", slog.String("file", name), slog.String("source", string(info.Source)),
			slog.String("message", fmt.Sprintf("OTA image %s (%s): %s; admitted by AllowUnverifiedLedgerImages", got, info.SoftwareVersionString, why)))
	}
	return got, err
}

// unboundReason says why the update's image is not bound to a ledger
// checksum; "" when it is, or when the host supplied the image, which
// needs none. The error is the store's, which could not say.
func (i *Images) unboundReason(ctx context.Context, name string, info UpdateInfo) (string, error) {
	switch {
	case info.origin.hostSupplied():
		return "", nil
	case info.origin.byLedger() && info.record.OTAChecksum == "":
		return "the ledger record states no checksum (otaChecksum)", nil
	case info.origin == originStore:
		if ok, err := i.vouched(ctx, name); err != nil || !ok {
			return "the stored image is not bound to a ledger checksum", err
		}
	}
	return "", nil
}

// downloadUpdate is DownloadUpdate past the checksum rule.
func (i *Images) downloadUpdate(ctx context.Context, name string, info UpdateInfo, force bool) (string, error) {
	check, readErr := i.checkStored(ctx, name, info, force)
	if check == storedValid {
		i.log.InfoContext(ctx, "ota.images.reused", slog.String("file", name))
		if info.SpecificationVersion != 0 {
			i.recordMeta(ctx, name, info.SpecificationVersion)
		}
		// Validated against info's ledger checksum, when it states one.
		if info.origin.byLedger() && info.record.OTAChecksum != "" {
			i.recordOrigin(ctx, name, &info)
		}
		return name, nil
	}
	// An image that force replaces may be good: it stays until another is there
	// (BD-Matter-OTAImage-HiddenUntilVerified). Offline one that cannot be read
	// stays too: see keepStored,
	// DclOtaUpdateService.ts:667-672 at 2fc8945be.
	if check == storedInvalid || check == storedUnreadable && !i.offline() {
		i.discard(ctx, name)
	}
	if i.offline() {
		switch check {
		case storedUnreadable:
			return "", fmt.Errorf("%w: offline, and stored image %s (%s) is unreadable, it stays stored: %w",
				ErrOTA, name, info.SoftwareVersionString, readErr)
		case storedUnchecked:
			return "", fmt.Errorf("%w: offline, so image %s (%s) cannot be downloaded anew, the stored one stays",
				ErrOTA, name, info.SoftwareVersionString)
		case storedMissing, storedValid, storedInvalid:
		}
		return "", fmt.Errorf("%w: offline, and the store has no valid image %s (%s)",
			ErrOTA, name, info.SoftwareVersionString)
	}
	if !info.origin.downloadable() {
		return "", fmt.Errorf("%w: the update to %s (%s) has no download URL", ErrOTA, name, info.SoftwareVersionString)
	}
	if s, ok := i.blobs.(BlobStreamer); ok {
		if err := i.downloadInto(ctx, s, name, info); err != nil {
			return "", err
		}
		return name, nil
	}
	var buf bytes.Buffer
	i.sizeDownloadBuffer(&buf, info.record)
	if err := i.fetch(ctx, info, &buf); err != nil {
		return "", fmt.Errorf("%w: %w", ErrOTA, err)
	}
	if _, err := dcl.VerifyImage(bytes.NewReader(buf.Bytes()), info.record, i.log); err != nil {
		return "", fmt.Errorf("%w: %w", ErrOTA, err)
	}
	// Store's checks, under the lock DownloadUpdate holds for name: the
	// header matches info, so Store would pick the same name.
	if _, err := checkImage(buf.Bytes(), &info); err != nil {
		return "", err
	}
	if _, err := i.store(ctx, name, buf.Bytes(), &info); err != nil {
		return "", err
	}
	return name, nil
}

// sizeDownloadBuffer grows buf, before a download without a
// [BlobStreamer], to the size the ledger record announces — within the
// download's bound (dcl.OTAVersions.MaxImageSize, else
// dcl.DefaultMaxImageSize), past which the download is refused before its
// request anyway — plus the read-ahead bytes.Buffer.ReadFrom asks for, so
// the image arrives in one allocation instead of a regrowing buffer. A
// record without a size leaves buf as it is.
func (i *Images) sizeDownloadBuffer(buf *bytes.Buffer, v dcl.SoftwareVersion) {
	bound := int64(dcl.DefaultMaxImageSize)
	if i.ledger != nil && i.ledger.MaxImageSize > 0 {
		bound = i.ledger.MaxImageSize
	}
	if v.OTAFileSize == 0 || v.OTAFileSize > uint64(bound) || v.OTAFileSize > uint64(math.MaxInt-bytes.MinRead) { //nolint:gosec // bound is positive
		return
	}
	buf.Grow(int(v.OTAFileSize) + bytes.MinRead) //nolint:gosec // at most math.MaxInt-bytes.MinRead, checked above
}

// downloadInto is DownloadUpdate's download through a [BlobStreamer]: the
// image is written into a new file of name as it arrives and checked on the way,
// and committed only when it passed, so a failure leaves the stored image and its
// records as they were.
func (i *Images) downloadInto(ctx context.Context, s BlobStreamer, name string, info UpdateInfo) error {
	w, err := s.CreateBlob(ctx, name)
	if err != nil {
		return fmt.Errorf("%w: store %s: %w", ErrOTA, name, err)
	}
	if err := i.fetchChecked(ctx, info, w); err != nil {
		i.abort(ctx, name, w)
		return err
	}
	_, err = i.commit(ctx, name, w, &info)
	return err
}

// fetchChecked downloads info's image into w and runs the checks of the buffered
// path on the bytes as they pass: the ledger's checksum and size
// (dcl.VerifyImage), then [Images.Store]'s file and header checks, with the same
// errors. An image that fails one is read to its end all the same.
func (i *Images) fetchChecked(ctx context.Context, info UpdateInfo, w io.Writer) error {
	checks := [...]func(io.Reader) error{
		func(r io.Reader) error {
			if _, err := dcl.VerifyImage(r, info.record, i.log); err != nil {
				return fmt.Errorf("%w: %w", ErrOTA, err)
			}
			return nil
		},
		func(r io.Reader) error {
			h, err := otaimage.ValidateFile(r, storeValidation(&info))
			if err != nil {
				return fmt.Errorf("%w: %w", ErrOTA, err)
			}
			return verifyHeader(h, info)
		},
	}
	var (
		running sync.WaitGroup
		refused [len(checks)]error
		to      [len(checks) + 1]io.Writer
		pipes   [len(checks)]*io.PipeWriter
	)
	end := func(err error) {
		for _, pw := range pipes {
			_ = pw.CloseWithError(err) // the end of the file without one; only the first counts
		}
	}
	defer end(io.ErrUnexpectedEOF) // should fetch not return
	to[len(checks)] = w
	for n, check := range checks {
		r, pw := io.Pipe()
		pipes[n], to[n] = pw, pw
		running.Go(func() {
			refused[n] = check(r)
			_, _ = io.Copy(io.Discard, r) // the other check and w still take the bytes
		})
	}
	err := i.fetch(ctx, info, io.MultiWriter(to[:]...))
	end(err)
	running.Wait()
	if err != nil {
		return fmt.Errorf("%w: %w", ErrOTA, err)
	}
	return cmp.Or(refused[:]...)
}

// headerPrefix is the OTA file's fixed prefix: file identifier, total
// size, header size (otaimage.ReadHeader reads it first).
const headerPrefix = 4 + 8 + 4

// errHeaderRead ends a download once headerWriter holds the header.
var errHeaderRead = errors.New("softwareupdate: the OTA header is read")

// headerWriter keeps the first bytes of an OTA file up to the end of its
// header — the prefix and the header size the prefix states — and then
// refuses more with errHeaderRead, which ends the download. It keeps at
// most the prefix and otaimage.MaxHeaderSize bytes; a header size above
// that ends it after the prefix, which otaimage.ReadHeader refuses. A file
// shorter than its header is kept whole.
type headerWriter struct{ buf []byte }

// done reports whether buf holds the header the prefix states.
func (h *headerWriter) done() bool {
	if len(h.buf) < headerPrefix {
		return false
	}
	n := binary.LittleEndian.Uint32(h.buf[12:headerPrefix])
	return n > otaimage.MaxHeaderSize || len(h.buf) >= headerPrefix+int(n)
}

func (h *headerWriter) Write(p []byte) (int, error) {
	if h.done() {
		return 0, errHeaderRead
	}
	take := min(len(p), headerPrefix+otaimage.MaxHeaderSize-len(h.buf))
	h.buf = append(h.buf, p[:take]...)
	if h.done() {
		return take, errHeaderRead
	}
	return take, nil
}

// VersionBound is the highest software version an image applies to, made by
// [UpTo]; the zero value names none.
type VersionBound struct {
	version uint32
	named   bool
}

// UpTo is the bound of the versions up to and including version.
func UpTo(version uint32) VersionBound { return VersionBound{version: version, named: true} }

// LocalImageOptions are the fields of a local image's [UpdateInfo] its
// header may not carry — updateInfoFromStream's options
// (DclOtaUpdateService.ts:862-884 at 2fc8945be).
type LocalImageOptions struct {
	// MinApplicable is used when the header states none.
	MinApplicable uint32
	// MaxApplicable is used when the header states none; the zero value is
	// the image's version minus one.
	MaxApplicable VersionBound
	// SpecificationVersion is the Matter specification version the image
	// implements, recorded with it when it is stored; 0 is unknown.
	SpecificationVersion uint32
}

// UpdateInfoFromImage reads the header of the OTA image r and returns its
// update, of [dcl.SourceLocal], for [Images.Store] with [ModeLocal] — matter.js
// updateInfoFromStream (DclOtaUpdateService.ts:862-922 at 2fc8945be): the
// header's ids, version and applicable range, opts where the header states
// none.
func UpdateInfoFromImage(r io.Reader, opts LocalImageOptions) (UpdateInfo, error) {
	h, _, _, err := otaimage.ReadHeader(r)
	if err != nil {
		return UpdateInfo{}, fmt.Errorf("%w: %w", ErrOTA, err)
	}
	u := UpdateInfo{
		VendorID: h.VendorID, ProductID: h.ProductID, SoftwareVersion: h.SoftwareVersion,
		SoftwareVersionString: h.SoftwareVersionString, MinApplicable: opts.MinApplicable, MaxApplicable: h.SoftwareVersion - 1,
		SpecificationVersion: opts.SpecificationVersion, Source: dcl.SourceLocal, origin: originHost,
	}
	if h.MinApplicableSoftwareVersion != nil {
		u.MinApplicable = *h.MinApplicableSoftwareVersion
	}
	switch {
	case h.MaxApplicableSoftwareVersion != nil:
		u.MaxApplicable = *h.MaxApplicableSoftwareVersion
	case opts.MaxApplicable.named:
		u.MaxApplicable = opts.MaxApplicable.version
	}
	if h.ReleaseNotesURL != nil {
		u.ReleaseNotesURL = dclseam.WebURL(*h.ReleaseNotesURL)
	}
	return u, nil
}

// UpdateInfoFromURL reads the header of the OTA image at the HTTP(S) URL
// fileURL and returns its update, of [dcl.SourceLocal]; [Images.DownloadUpdate]
// then downloads it from that URL into [ModeLocal] — matter.js
// createUpdateInfoFromFile (DclOtaUpdateService.ts:945-1002 at 2fc8945be).
// The download ends once the header's bytes are in (at most
// [otaimage.MaxHeaderSize] and the 16-byte prefix); the rest of the image
// is not fetched.
// Another scheme is refused (a local file is [UpdateInfoFromImage]'s), and
// so is every URL offline, without a fetch. The host names the URL, so
// both downloads take [dcl.OTAVersions.DownloadHostURL]: http and a
// server on the local network are admitted, which a ledger record's URL
// is not.
func (i *Images) UpdateInfoFromURL(ctx context.Context, fileURL string, opts LocalImageOptions) (UpdateInfo, error) {
	scheme, _, _ := strings.Cut(fileURL, ":")
	if scheme = strings.ToLower(scheme); scheme != "https" && scheme != "http" {
		return UpdateInfo{}, fmt.Errorf("%w: the URL is neither http nor https; UpdateInfoFromImage reads a local file", ErrOTA)
	}
	if i.offline() {
		return UpdateInfo{}, fmt.Errorf("%w: offline, so %s is not fetched; UpdateInfoFromImage reads an image without the network", ErrOTA, fileURL)
	}
	// Only the header is read: the download ends once its bytes are in.
	var head headerWriter
	if err := i.ledger.DownloadHostURL(ctx, dcl.SoftwareVersion{OTAURL: fileURL}, &head); err != nil && !errors.Is(err, errHeaderRead) {
		return UpdateInfo{}, fmt.Errorf("%w: image at %s: %w", ErrOTA, fileURL, err)
	}
	u, err := UpdateInfoFromImage(bytes.NewReader(head.buf), opts)
	if err != nil {
		return UpdateInfo{}, fmt.Errorf("image at %s: %w", fileURL, err)
	}
	u.origin, u.record = originHostURL, dcl.SoftwareVersion{
		VID: u.VendorID, PID: u.ProductID, SoftwareVersion: u.SoftwareVersion, SoftwareVersionString: u.SoftwareVersionString,
		SoftwareVersionValid: true, OTAURL: fileURL, MinApplicableSoftwareVersion: u.MinApplicable,
		MaxApplicableSoftwareVersion: u.MaxApplicable, ReleaseNotesURL: u.ReleaseNotesURL, SpecificationVersion: u.SpecificationVersion,
	}
	return u, nil
}
