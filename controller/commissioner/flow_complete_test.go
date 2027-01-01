// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import (
	"testing"

	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// TestCompletionIsUnconfirmedWithoutAResponse: a device may refuse
// CommissioningComplete with a status after it kept the fabric; only its
// response with an error code says that it did not.
func TestCompletionIsUnconfirmedWithoutAResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer func(path im.ConcreteCommandPath) []byte
		want   bool
	}{
		{"a status", func(path im.ConcreteCommandPath) []byte { return invokeStatusOf(path, contract.StatusFailure) }, true},
		{"an error code", func(path im.ConcreteCommandPath) []byte {
			path.Command = gencomm.CmdCommissioningCompleteResponse
			return invokeResponseOf(path, gencomm.CommissioningCompleteResponse{ErrorCode: gencomm.CommissioningErrorInvalidAuthentication})
		}, false},
		{"no fail-safe", func(path im.ConcreteCommandPath) []byte {
			path.Command = gencomm.CmdCommissioningCompleteResponse
			return invokeResponseOf(path, gencomm.CommissioningCompleteResponse{ErrorCode: gencomm.CommissioningErrorNoFailSafe})
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _ := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
				path, _, err := decodeInvoke(req.payload)
				if err != nil {
					return 0, nil, false
				}
				return im.OpcodeInvokeResponse, tc.answer(path), true
			})
			if _, err := f.completeCommissioning(t.Context()); err == nil || f.unconfirmed != tc.want {
				t.Fatalf("error %v, unconfirmed %v, want %v", err, f.unconfirmed, tc.want)
			}
		})
	}
}
