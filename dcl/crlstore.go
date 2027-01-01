// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/internal/atomicfile"
)

// CRLNamespace is one of the two sets of records of a [CRLStore]. Both are
// keyed by issuer; they are apart because a record of the first is large and
// changes when the issuer publishes a list, and one of the second is small and
// changes with the days.
type CRLNamespace string

// The namespaces of a [CRLStore]: the CRLs of an issuer, and when they were
// last looked up. Mirrors matter.js packages/protocol/src/dcl/
// DclCertificateService.ts:416-419 at 2fc8945be, the storage contexts "crls"
// and "crlLookups".
const (
	CRLRecords       CRLNamespace = "crls"
	CRLLookupRecords CRLNamespace = "crlLookups"
)

// CRLStore keeps the revocation lists the CertificateStore of controller/dcl
// accepted, between runs: the list in use at each distribution point of an
// issuer, so that an older one served later, or a point or a ledger that cannot
// be reached, does not undo a revocation the controller knows of. It stands
// beside [Store] and not in its blob, which is written whole at every change
// of a certificate: the lists of one issuer can hold megabytes.
//
// A record is a value under a namespace and a key. The key is an issuer's
// authority key identifier in uppercase hexadecimal. The value belongs to the
// CertificateStore, and what it reads it checks as it checks a download: a
// value that does not parse is nothing stored, and a list revokes only after
// its signature verified again.
//
// The CertificateStore calls from several goroutines: Get at any time, Set,
// Delete and Keys one after another. It calls while a certificate is checked,
// and an error is logged and changes no answer; the lookup goes on as if nothing
// were stored.
//
// A store owes an answer within 3 seconds, after which ctx ends. One that does
// not return then, because it does not watch ctx or waits on a device that is
// gone, is left behind: the check, the update or the Close goes on without it.
// Until such a call returns nothing else is changed, so that a late write
// overtakes no newer one, and what a check accepts meanwhile is stored with a
// later lookup of its issuer. After CertificateStore.Close returned nothing more
// is called.
type CRLStore interface {
	// Get returns the value under key; nil and no error when there is none.
	Get(ctx context.Context, ns CRLNamespace, key string) ([]byte, error)
	// Set replaces the value under key. The store keeps no reference to value.
	Set(ctx context.Context, ns CRLNamespace, key string, value []byte) error
	// Delete removes the value under key; no value is no error.
	Delete(ctx context.Context, ns CRLNamespace, key string) error
	// Keys returns the keys that hold a value, in any order.
	Keys(ctx context.Context, ns CRLNamespace) ([]string, error)
}

// MemoryCRLStore is a [CRLStore] in memory: nothing survives the process, so
// after a restart an older list counts again until a newer one is served. The
// zero value is ready to use.
type MemoryCRLStore struct {
	// mu guards values.
	mu     sync.Mutex
	values map[CRLNamespace]map[string][]byte
}

// Get implements [CRLStore].
func (m *MemoryCRLStore) Get(_ context.Context, ns CRLNamespace, key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.values[ns][key]), nil
}

// Set implements [CRLStore].
func (m *MemoryCRLStore) Set(_ context.Context, ns CRLNamespace, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.values == nil {
		m.values = map[CRLNamespace]map[string][]byte{}
	}
	if m.values[ns] == nil {
		m.values[ns] = map[string][]byte{}
	}
	m.values[ns][key] = slices.Clone(value)
	return nil
}

// Delete implements [CRLStore].
func (m *MemoryCRLStore) Delete(_ context.Context, ns CRLNamespace, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.values[ns], key)
	return nil
}

// Keys implements [CRLStore].
func (m *MemoryCRLStore) Keys(_ context.Context, ns CRLNamespace) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.values[ns]))
	for key := range m.values[ns] {
		keys = append(keys, key)
	}
	return keys, nil
}

// DirectoryCRLStore is a [CRLStore] in a directory the host names: one
// directory for each namespace, one file for each key, each written as the file of
// a [FileStore] is. The directory belongs to one process.
type DirectoryCRLStore struct {
	// Path is the directory; it is created with the first record.
	Path string
}

// maxCRLKeyLength is the longest key of a [DirectoryCRLStore]: what a file
// name holds beside the suffix of a temporary file. An authority key
// identifier is 40 digits in practice.
const maxCRLKeyLength = 200

// errCRLKey is a record name a [DirectoryCRLStore] makes no file of.
var errCRLKey = errors.New("dcl: a CRL record needs a namespace and a key of letters and digits")

func crlName(name string) bool {
	return name != "" && len(name) <= maxCRLKeyLength && !slices.ContainsFunc([]byte(name), func(c byte) bool {
		return (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z')
	})
}

func (d DirectoryCRLStore) file(ns CRLNamespace, key string) (string, error) {
	if !crlName(string(ns)) || !crlName(key) {
		return "", fmt.Errorf("%w: %.80q, %.80q", errCRLKey, ns, key)
	}
	return filepath.Join(d.Path, string(ns), key), nil
}

// Get implements [CRLStore].
func (d DirectoryCRLStore) Get(_ context.Context, ns CRLNamespace, key string) ([]byte, error) {
	file, err := d.file(ns, key)
	if err != nil {
		return nil, err
	}
	return readFile(file)
}

// Set implements [CRLStore].
func (d DirectoryCRLStore) Set(_ context.Context, ns CRLNamespace, key string, value []byte) error {
	file, err := d.file(ns, key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(file, value)
}

// Delete implements [CRLStore].
func (d DirectoryCRLStore) Delete(_ context.Context, ns CRLNamespace, key string) error {
	file, err := d.file(ns, key)
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Keys implements [CRLStore]. A file whose name is no key, such as a temporary
// one a crash left, is not listed.
func (d DirectoryCRLStore) Keys(_ context.Context, ns CRLNamespace) ([]string, error) {
	if !crlName(string(ns)) {
		return nil, fmt.Errorf("%w: %.80q", errCRLKey, ns)
	}
	entries, err := os.ReadDir(filepath.Join(d.Path, string(ns)))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.Type().IsRegular() && crlName(e.Name()) {
			keys = append(keys, e.Name())
		}
	}
	return keys, nil
}
