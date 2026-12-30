// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package boolcfg_test

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/cluster/boolcfg"
	def "thingfabric.dev/go-fabric/cluster/spec/booleanstateconfiguration"
)

// holdingDelegate waits in CurrentSensitivityLevelChanged.
type holdingDelegate struct {
	delegate
	entered, release chan struct{}
}

func (d *holdingDelegate) CurrentSensitivityLevelChanged(context.Context, uint8) error {
	close(d.entered)
	<-d.release
	return nil
}

// TestWrittenSensitivityFollowsTheServersState: a host's
// SetCurrentSensitivityLevel that lands while the Delegate takes a
// controller's write leaves the served value and the server's state equal,
// at the write's level: the write is stored last.
func TestWrittenSensitivityFollowsTheServersState(t *testing.T) {
	t.Parallel()
	d := &holdingDelegate{entered: make(chan struct{}), release: make(chan struct{})}
	s, err := boolcfg.New(boolcfg.Config{Version: versiontest.Profile(), Features: def.FeatureSensitivityLevel, SupportedSensitivityLevels: 4, Delegate: d})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.MatterWrite(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrCurrentSensitivityLevel, uint64(1))
		done <- err
	}()
	<-d.entered
	if err := s.SetCurrentSensitivityLevel(context.Background(), 2); err != nil {
		t.Fatal(err)
	}
	close(d.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	state := s.State().CurrentSensitivityLevel
	served, _ := s.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), def.AttrCurrentSensitivityLevel)
	if fmt.Sprintf("%d", served) != strconv.FormatUint(uint64(state), 10) || state != 1 {
		t.Errorf("CurrentSensitivityLevel serves %v while the server's state is %d, want 1", served, state)
	}
}
