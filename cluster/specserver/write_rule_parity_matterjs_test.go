// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package specserver_test

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// identifyWithRule is an Identify server holding IdentifyTime 5, its own
// rule refusing 7 and counting its calls.
func identifyWithRule(t *testing.T, ruleCalls *int, snk *sink) *specserver.Server {
	t.Helper()
	srv, err := specserver.New(identify.Definition(versiontest.Profile()), specserver.Selection{}, specserver.Config{
		Initial:  map[datatype.AttributeID]any{identify.AttrIdentifyTime: uint16(5)},
		Handlers: map[datatype.CommandID]specserver.CommandHandler{identify.CmdIdentify: func(context.Context, any) (any, error) { return nil, nil }},
		Sink:     snk,
		WriteRule: func(_ context.Context, _ datatype.AttributeID, v any) error {
			*ruleCalls++
			if v == uint16(7) {
				return spec.Errorf(contract.StatusConstraintError, "the author's rule refuses 7")
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return srv
}

// TestWriteRuleAndVetoOrderParityMatterJS: the author's rule judges every
// write, the held value included (matter.js validates the assigned value
// with no comparison, StructManager.ts:272, :278-298 at 2fc8945be); the
// host's veto is behind the held-value comparison — a write of the held
// value calls no veto, reaches no Sink, advances no data version and
// notifies nothing (Datasource.ts:1405-1408, :1615-1617, :1672-1673,
// :1692-1697) — and a host veto, set or removed, never removes the rule.
func TestWriteRuleAndVetoOrderParityMatterJS(t *testing.T) {
	ctx := contract.WithSubject(context.Background(), contract.InternalSubject())
	var ruleCalls, vetoCalls int
	snk := &sink{}
	srv := identifyWithRule(t, &ruleCalls, snk)
	refuse := errors.New("host refuses")
	srv.SetBeforeWrite(func(context.Context, datatype.AttributeID, any) error { vetoCalls++; return refuse })
	notified := 0
	defer srv.OnAttributeChange(func(context.Context, contract.Change) { notified++ })()
	before := srv.MatterDataVersion()

	changedIDs, err := srv.MatterWrite(ctx, identify.AttrIdentifyTime, uint64(5))
	changed := len(changedIDs) > 0
	if err != nil || changed {
		t.Fatalf("held value: changed %v err %v, want unchanged and accepted", changed, err)
	}
	if ruleCalls != 1 || vetoCalls != 0 || len(snk.writes) != 0 {
		t.Fatalf("held value: rule %d veto %d sink %d, want 1 0 0", ruleCalls, vetoCalls, len(snk.writes))
	}
	if v := srv.MatterDataVersion(); v != before || notified != 0 {
		t.Fatalf("held value: version %d → %d, %d notifications", before, v, notified)
	}

	if _, err := srv.MatterWrite(ctx, identify.AttrIdentifyTime, uint64(6)); !errors.Is(err, refuse) {
		t.Fatalf("a change: %v, want the host veto's refusal", err)
	}
	if vetoCalls != 1 {
		t.Fatalf("a change: veto %d, want 1", vetoCalls)
	}

	for _, host := range []func(context.Context, datatype.AttributeID, any) error{
		func(context.Context, datatype.AttributeID, any) error { return nil },
		nil,
	} {
		srv.SetBeforeWrite(host)
		if st := statusOf(func() error { _, err := srv.MatterWrite(ctx, identify.AttrIdentifyTime, uint64(7)); return err }()); st != contract.StatusConstraintError {
			t.Fatalf("rule after SetBeforeWrite(%v): status %v, want ConstraintError", host != nil, st)
		}
	}
}
