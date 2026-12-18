// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package core_test

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

type watchCtxKey struct{}

// TestGencomm_FailSafeExpiresAfterArmContextEnds pins #814: the expiry
// watcher does not end with the context the arm ran under. Both arm paths —
// the ArmFailSafe command and the role's ArmFailSafeFor — are armed under a
// context that is cancelled right after the arm returns; the deadline still
// expires the fail-safe and runs the expiry hook, under a context that keeps
// the arm's values and is not cancelled.
func TestGencomm_FailSafeExpiresAfterArmContextEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arm  func(ctx context.Context, gc *core.GeneralCommissioning) error
	}{
		{"command", func(ctx context.Context, gc *core.GeneralCommissioning) error {
			ctx = contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 3})
			resp, err := gc.MatterInvoke(ctx, 0x00, gencommdef.ArmFailSafeRequest{ExpiryLengthSeconds: 2})
			if err == nil && resp.(gencommdef.ArmFailSafeResponse).ErrorCode != gencommdef.CommissioningErrorOk {
				t.Fatalf("ArmFailSafe ErrorCode = %v", resp.(gencommdef.ArmFailSafeResponse).ErrorCode)
			}
			return err
		}},
		{"internal", func(ctx context.Context, gc *core.GeneralCommissioning) error {
			return gc.Ctl().ArmFailSafeFor(ctx, 2, 3)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				type seen struct {
					value     any
					cancelled bool
				}
				fired := make(chan seen, 1)
				gc := newGencomm(t, core.GeneralCommissioningConfig{
					LocationCapability:          gencommdef.RegulatoryLocationTypeIndoor,
					FailSafeExpiryLengthSeconds: 600,
					FailSafeContext: core.ExpiringFailSafe(func(ctx context.Context, _ datatype.FabricIndex) {
						fired <- seen{value: ctx.Value(watchCtxKey{}), cancelled: ctx.Err() != nil}
					}),
				})
				ctx, cancel := context.WithCancel(context.WithValue(context.Background(), watchCtxKey{}, "request"))
				if err := tc.arm(ctx, gc); err != nil {
					t.Fatalf("arm: %v", err)
				}
				cancel()
				time.Sleep(3 * time.Second)
				synctest.Wait()
				select {
				case s := <-fired:
					if s.value != "request" {
						t.Errorf("expiry hook ctx value = %v, want the arm's value", s.value)
					}
					if s.cancelled {
						t.Error("expiry hook ran under a cancelled context")
					}
				default:
					t.Fatal("the fail-safe did not expire after the arm's context was cancelled")
				}
				if gc.FailSafeArmed() {
					t.Fatal("FailSafeArmed = true after the deadline")
				}
			})
		})
	}
}
