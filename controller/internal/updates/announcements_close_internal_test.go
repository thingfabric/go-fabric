// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package updates

import (
	"context"
	"errors"
	"testing"
)

// TestAnnouncementsCloseCancelsItsLifetime: the announcements' writes run
// under a lifetime close cancels before it waits for them, so a write in
// flight ends instead of keeping close waiting (review #153).
func TestAnnouncementsCloseCancelsItsLifetime(t *testing.T) {
	t.Parallel()
	m := &Manager{}
	m.life, m.stopLife = context.WithCancel(context.Background())
	defer m.stopLife()
	a := newAnnouncements(m)
	ended := make(chan error, 1)
	a.work.Add(1)
	go func() {
		defer a.work.Done()
		<-a.life.Done()
		ended <- a.life.Err()
	}()
	a.close()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the write in flight ended with %v, want its cancel", err)
	}
	if m.life.Err() != nil {
		t.Fatal("close canceled the manager's lifetime")
	}
}
