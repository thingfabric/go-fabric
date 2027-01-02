// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/internal/atomicfile"
	"thingfabric.dev/go-fabric/internal/storeseam"
)

// manifestName is the file in [Dir] that says what the snapshot holds.
const manifestName = "manifest.json"

// manifestFormat is the format this release writes and reads.
const manifestFormat = 1

// ErrMismatch is a snapshot a start cannot take as the one a backup wrote: its
// manifest is missing or unreadable, a file is missing or is not the one the manifest
// names, or a store in it is unsound ([store.ErrSnapshotUnsound]), of a newer release
// ([store.ErrSchemaNewer]) or made during a factory reset
// ([store.ErrSnapshotResetPending]), which errors.Is tells apart.
var ErrMismatch = errors.New("backup: the snapshot does not match its manifest")

// manifest is the content of [manifestName].
type manifest struct {
	Format int             `json:"format"`
	Time   time.Time       `json:"time"`
	Files  []manifestEntry `json:"files"`
	// Missed are the files the backup could not copy and had no older copy of.
	Missed []missedEntry `json:"missed,omitempty"`
}

type missedEntry struct {
	Name  string `json:"name"`
	Store bool   `json:"store"`
}

type manifestEntry struct {
	Name string `json:"name"`
	// Store tells a store from a plain file.
	Store  bool   `json:"store"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// Time is that of the snapshot the file was made for where it is an older one, which
	// a backup that could not copy the file carried over.
	Time time.Time `json:"time,omitzero"`
}

// older reports whether the file is from an earlier snapshot than the others.
func (e manifestEntry) older() bool { return !e.Time.IsZero() }

func (m *manifest) entry(name string) (manifestEntry, bool) {
	for _, e := range m.Files {
		if e.Name == name {
			return e, true
		}
	}
	return manifestEntry{}, false
}

func (m *manifest) missed(name string) bool {
	return slices.ContainsFunc(m.Missed, func(e missedEntry) bool { return e.Name == name })
}

// snapshot is [Dir] as a start finds it.
type snapshot struct {
	dir      string
	manifest manifest
	// id tells the snapshot from every other: the hash of its manifest.
	id string
	// err is a manifest that is missing or not one; the files are then unknown. unread says
	// that it is there and could not be read, which is no word about what it holds.
	err    error
	unread bool
	// changed: an entry is not as the disk has it.
	changed bool
	// bad holds why a file of the manifest cannot be taken.
	bad map[string]error
}

// readSnapshot reads the snapshot of the directory, nil when there is none.
func readSnapshot(dir string) (*snapshot, error) { return readFolder(dir, Dir) }

// readFolder is [readSnapshot] for the folder name.
func readFolder(dir, name string) (*snapshot, error) {
	s := &snapshot{dir: filepath.Join(dir, name), bad: map[string]error{}}
	if info, err := os.Stat(s.dir); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if !info.IsDir() {
		s.err = fmt.Errorf("backup: %s is no folder", name)
		return s, nil
	}
	b, err := os.ReadFile(filepath.Join(s.dir, manifestName))
	if err != nil {
		s.err, s.unread = err, !errors.Is(err, fs.ErrNotExist)
		return s, nil //nolint:nilerr // kept in s
	}
	sum := sha256.Sum256(b)
	s.id = hex.EncodeToString(sum[:])
	s.err = s.parse(b)
	return s, nil
}

func (s *snapshot) parse(b []byte) error {
	if err := json.Unmarshal(b, &s.manifest); err != nil {
		return err
	}
	if s.manifest.Format != manifestFormat {
		return fmt.Errorf("backup: the manifest has format %d, this release reads %d", s.manifest.Format, manifestFormat)
	}
	names := make([]string, 0, len(s.manifest.Files)+len(s.manifest.Missed))
	for _, e := range s.manifest.Files {
		names = append(names, e.Name)
	}
	for _, e := range s.manifest.Missed {
		names = append(names, e.Name)
	}
	seen := map[string]bool{}
	for _, name := range names {
		if err := checkName(name); err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("backup: the manifest names %q twice", name)
		}
		seen[name] = true
	}
	return nil
}

// verify holds each file to the manifest and checks that a start can take it. checks
// are those of the plain files, by name.
func (s *snapshot) verify(ctx context.Context, checks map[string]func([]byte) error) error {
	if s.err != nil {
		return nil //nolint:nilerr // mismatch and refuse tell it
	}
	for _, e := range s.manifest.Files {
		err := s.verifyEntry(ctx, e, checks[e.Name])
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			s.bad[e.Name] = err
		}
	}
	return nil
}

func (s *snapshot) verifyEntry(ctx context.Context, e manifestEntry, check func([]byte) error) error {
	path := filepath.Join(s.dir, e.Name)
	size, sum, err := hashFile(ctx, path)
	if err != nil {
		return err
	}
	if size != e.Size || sum != e.SHA256 {
		return errors.New("backup: it is not the file the manifest names")
	}
	if e.Store {
		return checkCopy(ctx, path)
	}
	if check == nil {
		return nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // a checked name in the host's directory
	if err != nil {
		return err
	}
	return check(data)
}

// checkCopy checks that the snapshot of a store at path is one [store.Restore] takes.
func checkCopy(ctx context.Context, path string) error {
	for _, suffix := range []string{"-wal", "-journal"} {
		if info, err := os.Lstat(path + suffix); err == nil && info.Size() > 0 {
			return fmt.Errorf("backup: %s lies beside it", filepath.Base(path)+suffix)
		}
	}
	return storeseam.CheckSnapshot(ctx, path)
}

// mismatch is the refusal of the whole snapshot, nil for one a start can take. An older
// copy it carries is its own store's alone.
func (s *snapshot) mismatch() error {
	if s.err != nil {
		return fmt.Errorf("%w: %w", ErrMismatch, s.err)
	}
	for _, e := range s.manifest.Files {
		if err := s.bad[e.Name]; err != nil && !e.older() {
			return refusal(e.Name, err)
		}
	}
	return nil
}

// refuse is why the snapshot has nothing for name, nil when it has.
func (s *snapshot) refuse(name string) error {
	if s.err != nil {
		return fmt.Errorf("%w: %w", ErrMismatch, s.err)
	}
	if s.manifest.missed(name) {
		return refusal(name, errors.New("backup: the backup could not copy it"))
	}
	if _, ok := s.manifest.entry(name); !ok {
		return refusal(name, errors.New("backup: the manifest does not name it"))
	}
	if err := s.bad[name]; err != nil {
		return refusal(name, err)
	}
	return nil
}

// ownersAlone takes the access of others from the snapshot's folder and files.
func (s *snapshot) ownersAlone(dir string) error {
	entries, err := os.ReadDir(s.dir)
	errs := append(make([]error, 0, len(entries)+2), err, ownersAlone(dir, s.dir))
	for _, e := range entries {
		errs = append(errs, ownersAlone(dir, filepath.Join(s.dir, e.Name())))
	}
	return errors.Join(errs...)
}

// mayHold reports whether the snapshot may hold something of name; without one it does
// not.
func (s *snapshot) mayHold(name string) bool {
	if s == nil {
		return false
	}
	_, named := s.manifest.entry(name)
	return named || s.err != nil
}

func refusal(name string, err error) error {
	return fmt.Errorf("%w: %s: %w", ErrMismatch, name, err)
}

// writeManifest puts m in the place of the manifest of the folder dir.
func writeManifest(dir string, m manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.WriteFile(filepath.Join(dir, manifestName), append(b, '\n'))
}

// hashFile is the size and the SHA-256 of the file at path.
func hashFile(ctx context.Context, path string) (size int64, sum string, err error) {
	f, err := os.Open(path) //nolint:gosec // a checked name in the host's directory
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if size, err = io.Copy(h, &ctxReader{ctx: ctx, r: f}); err != nil {
		return 0, "", err
	}
	return size, hex.EncodeToString(h.Sum(nil)), nil
}

// ctxReader ends a long copy with its context.
type ctxReader struct {
	ctx context.Context //nolint:containedctx // it lives as long as the call that made it
	r   io.Reader
}

func (r *ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
