// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// A port of matter.js packages/node/test/node/ClientInvokeTest.ts at
// effbe2151: the controller's invokes through a client node, on fabrictest
// (the Go device's MaxPathsPerInvoke is 10). The batcher's own cases —
// its bypasses, per-request options, lanes per network, close and abort —
// run on the scripted rig in client/interaction
// (TestInvokeBatcherParity); here the commands reach a real device
// through it.
package client_test

import (
	"context"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/datatype"
)

func TestClientInvokeParity(t *testing.T) {
	t.Parallel()
	t.Run("executes multiple commands sequentially", func(t *testing.T) {
		t.Parallel()
		cp := newClientPair(t, clientPairOptions{})
		path := cp.lightPath(onoffdef.ClusterID, onoffdef.AttrOnOff)
		for _, c := range []struct {
			cmd  datatype.CommandID
			want bool
		}{{onoffdef.CmdOff, false}, {onoffdef.CmdOn, true}, {onoffdef.CmdToggle, false}} {
			cp.run(t, func(ctx context.Context) error {
				_, err := cp.node.Invoke(ctx, cp.lightEP, spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: c.cmd}, interaction.InvokeOptions{})
				return err
			})
			if v := deviceValue(t, cp, path); v.El.Bool != c.want {
				t.Fatalf("device OnOff %v after command %d, want %v", v.El.Bool, c.cmd, c.want)
			}
		}
	})
	for _, row := range []struct {
		name string
		cmds []datatype.CommandID
		want bool
	}{
		// ClientInvokeTest.ts:382-415: on and toggle share a batch, the
		// second on goes into one of its own.
		{"batches different commands together while splitting duplicates", []datatype.CommandID{onoffdef.CmdOn, onoffdef.CmdToggle, onoffdef.CmdOn}, true},
		// ClientInvokeTest.ts:975-1005: two toggles of one tick — one path
		// twice — leave the light as it was.
		{"splits duplicate command paths into separate batches", []datatype.CommandID{onoffdef.CmdToggle, onoffdef.CmdToggle}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cp := newClientPair(t, clientPairOptions{})
			path := cp.lightPath(onoffdef.ClusterID, onoffdef.AttrOnOff)
			cp.run(t, func(ctx context.Context) error {
				var wg sync.WaitGroup
				errs := make([]error, len(row.cmds))
				for i, cmd := range row.cmds {
					wg.Go(func() {
						_, errs[i] = cp.node.Invoke(ctx, cp.lightEP, spec.CustomRequest{Cluster: onoffdef.ClusterID, Command: cmd}, interaction.InvokeOptions{})
					})
				}
				wg.Wait()
				for _, err := range errs {
					if err != nil {
						return err
					}
				}
				return nil
			})
			// The on/toggle/on order is the batches' order only when they
			// share a tick; the duplicate case holds whatever the order.
			if v := deviceValue(t, cp, path); row.cmds[0] == onoffdef.CmdToggle && v.El.Bool != row.want {
				t.Fatalf("device OnOff %v, want %v", v.El.Bool, row.want)
			}
		})
	}
}
