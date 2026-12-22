// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package ca_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/ca"
)

// failingSaves is a MemoryStore whose Save fails while fail is set.
type failingSaves struct {
	ca.MemoryStore
	fail bool
}

var errSave = errors.New("store down")

func (s *failingSaves) Save(ctx context.Context, st ca.Stored) error {
	if s.fail {
		return errSave
	}
	return s.MemoryStore.Save(ctx, st)
}

// TestGenerateNOCSerials holds which attempts take a certificate id and
// which the store sees: a refused subject takes none, an attempt whose save
// fails takes one and hands out no certificate, and a CA loaded again
// continues after the last saved one.
func TestGenerateNOCSerials(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &failingSaves{}
	cfg := ca.Config{Store: st, Clock: clocktest.New(issuedAt)}
	c, err := ca.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	pub := newKey(t)
	serial := func(c *ca.CA) []byte {
		t.Helper()
		noc, err := c.GenerateNOC(ctx, pub, 1, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		return decode(t, noc).SerialNumber
	}
	saved := func() uint64 {
		s, _, _ := st.Load(ctx)
		return s.NextCertificateID
	}
	if got := serial(c); !bytes.Equal(got, []byte{1}) || saved() != 2 {
		t.Fatalf("the first NOC: serial %x, saved %d", got, saved())
	}
	if _, err := c.GenerateNOC(ctx, []byte{4}, 1, 1, nil); err == nil {
		t.Error("a NOC for a key that is none")
	}
	if _, err := c.GenerateNOC(ctx, pub, 1, 1, []uint32{0x1_0000}); !errors.Is(err, ca.ErrInvalidCATs) {
		t.Errorf("a CAT of version 0: %v", err)
	}
	if saved() != 2 {
		t.Errorf("a refused subject saved the counter %d", saved())
	}
	st.fail = true
	if noc, err := c.GenerateNOC(ctx, pub, 1, 1, nil); !errors.Is(err, errSave) || noc != nil {
		t.Errorf("a failed save handed out %x, %v", noc, err)
	}
	st.fail = false
	if got := serial(c); !bytes.Equal(got, []byte{3}) || saved() != 4 {
		t.Errorf("after a failed save: serial %x, saved %d, want 3 and 4", got, saved())
	}
	again, err := ca.New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := serial(again); !bytes.Equal(got, []byte{4}) {
		t.Errorf("the CA loaded again: serial %x, want 4", got)
	}
	// Neither the fabric id nor the node id is judged here.
	if _, err := again.GenerateNOC(ctx, pub, 0, 0, nil); err != nil {
		t.Errorf("fabric 0 and node 0: %v", err)
	}
}
