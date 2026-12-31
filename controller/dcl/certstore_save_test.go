// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package dcl

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"thingfabric.dev/go-fabric/dcl"
)

// heldStore holds its first save until release is closed.
type heldStore struct {
	dcl.MemoryStore
	saves   atomic.Int32
	release chan struct{}
}

func (s *heldStore) Save(ctx context.Context, data []byte) error {
	if s.saves.Add(1) == 1 {
		<-s.release
	}
	return s.MemoryStore.Save(ctx, data)
}

// TestSavedIndexIsTheLatest: of two changes saved at once the store ends with
// the later one, also when the save of the earlier takes longer: a certificate
// that was deleted stays so after a restart.
func TestSavedIndexIsTheLatest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const id = "0102030405060708090A0B0C0D0E0F1011121314"
		held := &heldStore{release: make(chan struct{})}
		s, err := OpenCertificateStore(t.Context(), CertificateOptions{Store: held})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.storeCertificate(id, []byte{1}, CertificateMetadata{SubjectKeyID: id}, false)
		go s.saveIndex(t.Context())
		synctest.Wait()
		go s.DeleteCertificate(t.Context(), id)
		synctest.Wait()
		close(held.release)
		synctest.Wait()
		data, err := held.Load(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if held.saves.Load() != 2 || strings.Contains(string(data), id) {
			t.Fatalf("after %d saves the store holds %s, want the certificate gone", held.saves.Load(), data)
		}
	})
}

// TestSaveOfTheIndexEndsWithItsContext: a save waiting for the one before it
// gives up when its caller does.
func TestSaveOfTheIndexEndsWithItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		held := &heldStore{release: make(chan struct{})}
		s, err := OpenCertificateStore(t.Context(), CertificateOptions{Store: held})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		go s.saveIndex(t.Context())
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		returned := false
		go func() { s.saveIndex(ctx); returned = true }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		if !returned {
			t.Error("the waiting save did not end with its context")
		}
		close(held.release)
		synctest.Wait()
	})
}
