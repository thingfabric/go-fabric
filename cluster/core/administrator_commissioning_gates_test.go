// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestAdmComm_OpenGates holds the order of the refusals of both open
// commands: a session without a fabric, then an armed fail-safe or an open
// administrator's window, then the fields; and that a refused open never
// reaches the controller.
func TestAdmComm_OpenGates(t *testing.T) {
	t.Parallel()
	onFabric := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, FabricFiltered: true}
	windowOpen := core.WindowStatusSnapshot{Status: admdef.CommissioningWindowStatusEnhancedWindowOpen, AdminFabricIndex: 2}
	good := admdef.OpenCommissioningWindowRequest{
		CommissioningTimeout: 180, PakePasscodeVerifier: make([]byte, 97), Discriminator: 0xFFF, Iterations: 1000, Salt: make([]byte, 16),
	}
	with := func(edit func(*admdef.OpenCommissioningWindowRequest)) admdef.OpenCommissioningWindowRequest {
		r := good
		edit(&r)
		return r
	}
	badVerifier := with(func(r *admdef.OpenCommissioningWindowRequest) { r.PakePasscodeVerifier = make([]byte, 96) })
	basic := admdef.OpenBasicCommissioningWindowRequest{CommissioningTimeout: 180}

	invalid := errors.New("INVALID_COMMAND")
	for name, tc := range map[string]struct {
		subject  contract.Subject
		armed    bool
		snapshot core.WindowStatusSnapshot
		enhanced admdef.OpenCommissioningWindowRequest
		want     error
		// basic is what the basic command answers, nil when it opens.
		basic error
	}{
		"open":                              {subject: onFabric, enhanced: good},
		"no fabric":                         {subject: contract.InternalSubject(), enhanced: good, want: core.ErrAdmCommPakeParameter, basic: core.ErrAdmCommPakeParameter},
		"no fabric, fail-safe armed":        {subject: contract.InternalSubject(), armed: true, enhanced: good, want: core.ErrAdmCommPakeParameter, basic: core.ErrAdmCommPakeParameter},
		"fail-safe armed":                   {subject: onFabric, armed: true, enhanced: good, want: core.ErrAdmCommBusy, basic: core.ErrAdmCommBusy},
		"window open":                       {subject: onFabric, snapshot: windowOpen, enhanced: good, want: core.ErrAdmCommBusy, basic: core.ErrAdmCommBusy},
		"fail-safe armed, a bad verifier":   {subject: onFabric, armed: true, enhanced: badVerifier, want: core.ErrAdmCommBusy, basic: core.ErrAdmCommBusy},
		"window open, a bad verifier":       {subject: onFabric, snapshot: windowOpen, enhanced: badVerifier, want: core.ErrAdmCommBusy, basic: core.ErrAdmCommBusy},
		"a bad verifier":                    {subject: onFabric, enhanced: badVerifier, want: core.ErrAdmCommPakeParameter},
		"too few iterations":                {subject: onFabric, enhanced: with(func(r *admdef.OpenCommissioningWindowRequest) { r.Iterations = 999 }), want: core.ErrAdmCommPakeParameter},
		"a short salt":                      {subject: onFabric, enhanced: with(func(r *admdef.OpenCommissioningWindowRequest) { r.Salt = make([]byte, 15) }), want: core.ErrAdmCommPakeParameter},
		"a wide discriminator":              {subject: onFabric, enhanced: with(func(r *admdef.OpenCommissioningWindowRequest) { r.Discriminator = 0x1000 }), want: invalid},
		"a wide discriminator, a long salt": {subject: onFabric, enhanced: with(func(r *admdef.OpenCommissioningWindowRequest) { r.Discriminator, r.Salt = 0x1000, make([]byte, 33) }), want: core.ErrAdmCommPakeParameter},
	} {
		for _, cmd := range []struct {
			id     datatype.CommandID
			fields any
			want   error
		}{{admCommCmdOpenWindow, tc.enhanced, tc.want}, {admCommCmdOpenBasicWindow, basic, tc.basic}} {
			ac := newBasicAdmComm()
			ctrl := &fakeWindowController{snapshot: tc.snapshot}
			ac.SetControllerForTest(ctrl)
			ac.SetIsFailSafeArmedForTest(func() bool { return tc.armed })
			_, err := ac.MatterInvoke(contract.WithSubject(context.Background(), tc.subject), cmd.id, cmd.fields)
			ok := errors.Is(err, cmd.want)
			if cmd.want == invalid { //nolint:errorlint // the row's own marker
				ok = specserver.StatusOf(err) == contract.StatusInvalidCommand
			}
			opened := 0
			if cmd.want == nil {
				opened = 1
			}
			if !ok || ctrl.openWindowCalls != opened {
				t.Errorf("%s, command %#x: %v with %d windows opened, want %v", name, cmd.id, err, ctrl.openWindowCalls, cmd.want)
			}
		}
	}
}

// TestAdmComm_OpenTakesTheWireFieldsAlone: whatever a caller in process hands
// over beside the command's own fields, the server states it itself: the
// administrator is the session's fabric with its vendor, the kind of window
// is the command's, and the node's commissioned state is the counter's.
func TestAdmComm_OpenTakesTheWireFieldsAlone(t *testing.T) {
	t.Parallel()
	preset := core.OpenWindowParams{
		CommissioningTimeoutSeconds: 180, PAKEPasscodeVerifier: make([]byte, 97), Discriminator: 0xABC, Iterations: 1000, Salt: make([]byte, 16),
		AdminFabricIndex: 9, AdminVendorID: 0xABCD, IsUncommissioned: true, JointFabric: true,
	}
	enhanced := core.OpenWindowParams{
		CommissioningTimeoutSeconds: 180, PAKEPasscodeVerifier: make([]byte, 97), Discriminator: 0xABC, Iterations: 1000, Salt: make([]byte, 16),
		AdminFabricIndex: 4, AdminVendorID: 0x1349,
	}
	basic := core.OpenWindowParams{CommissioningTimeoutSeconds: 180, IsBasicWindow: true, AdminFabricIndex: 4, AdminVendorID: 0x1349}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 4, FabricFiltered: true})
	for _, tc := range []struct {
		cmd   datatype.CommandID
		basic bool
		want  core.OpenWindowParams
	}{{admCommCmdOpenWindow, true, enhanced}, {admCommCmdOpenBasicWindow, false, basic}} {
		ac := newBasicAdmComm()
		ctrl := &fakeWindowController{}
		ac.SetControllerForTest(ctrl)
		ac.SetVendorIDResolverForTest(func(context.Context, datatype.FabricIndex) datatype.VendorID { return 0x1349 })
		in := preset
		in.IsBasicWindow = tc.basic
		if _, err := ac.MatterInvoke(ctx, tc.cmd, in); err != nil {
			t.Fatalf("command %#x: %v", tc.cmd, err)
		}
		if !reflect.DeepEqual(ctrl.capturedParams, tc.want) {
			t.Errorf("command %#x opened %+v, want %+v", tc.cmd, ctrl.capturedParams, tc.want)
		}
	}
}
