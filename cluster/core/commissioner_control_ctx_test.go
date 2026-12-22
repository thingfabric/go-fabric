// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"
	"testing/synctest"
)

type ccCtxKey struct{}

// TestCommissionerControlPortsCarryTheRequestValues pins #814: the
// Approver and the ReverseCommissioner run under the values of the command
// that started them, not under context.Background(); the command's
// cancellation does not end them, Close does.
func TestCommissionerControlPortsCarryTheRequestValues(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		approveCtx := make(chan context.Context, 1)
		commissionCtx := make(chan context.Context, 1)
		h := newCCHarness(t, func(cfg *CommissionerControlConfig) {
			approver := cfg.Approver
			cfg.Approver = approverFunc(func(ctx context.Context, r CommissioningApprovalRequest) (bool, error) {
				approveCtx <- ctx
				return approver.Approve(ctx, r)
			})
			cfg.Commissioner = reverseCommissionerFunc(func(ctx context.Context, _ ReverseCommissioning) error {
				commissionCtx <- ctx
				<-ctx.Done()
				return ctx.Err()
			})
		})
		ctx, cancel := context.WithCancel(context.WithValue(caseCtx(clientNode), ccCtxKey{}, "request"))
		if err := h.request(ctx, goodRequest); err != nil {
			t.Fatalf("RequestCommissioningApproval: %v", err)
		}
		cancel()
		<-h.approved
		actx := <-approveCtx
		synctest.Wait()
		if v := actx.Value(ccCtxKey{}); v != "request" {
			t.Fatalf("Approver ctx value = %v, want the request's", v)
		}
		if actx.Err() != nil {
			t.Fatal("the approval ended with the request's context")
		}
		h.decisions <- true
		h.events.next(t)

		ctx, cancel = context.WithCancel(context.WithValue(caseCtx(clientNode), ccCtxKey{}, "commission"))
		if _, err := h.commission(ctx, goodRequest, 30); err != nil {
			t.Fatalf("CommissionNode: %v", err)
		}
		cancel()
		cctx := <-commissionCtx
		synctest.Wait()
		if v := cctx.Value(ccCtxKey{}); v != "commission" {
			t.Fatalf("CommissionNode ctx value = %v, want the request's", v)
		}
		if cctx.Err() != nil {
			t.Fatal("the commissioning ended with the request's context")
		}
		if err := h.c.Close(context.Background()); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if cctx.Err() == nil {
			t.Fatal("Close did not end the commissioning")
		}
	})
}
