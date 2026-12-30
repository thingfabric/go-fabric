// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package endpoint

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/cover"
	"thingfabric.dev/go-fabric/cluster/fan"
	"thingfabric.dev/go-fabric/cluster/levelcontrol"
	cclight "thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/spec"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	fandef "thingfabric.dev/go-fabric/cluster/spec/fancontrol"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	tstatdef "thingfabric.dev/go-fabric/cluster/spec/thermostat"
	wcdef "thingfabric.dev/go-fabric/cluster/spec/windowcovering"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/cluster/thermo"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// handFormServer is a server of a cluster whose requests the bridge decodes
// into cluster/core's hand-written forms: only its id and attributes are
// read by the gate.
type handFormServer struct{ id uint32 }

func (handFormServer) MatterRead(ctx context.Context, _ datatype.AttributeID) (any, bool) {
	return nil, false
}

func (handFormServer) MatterWrite(_ context.Context, attrID datatype.AttributeID, _ any) ([]datatype.AttributeID, error) {
	return []datatype.AttributeID{attrID}, nil
}

// MatterDescribe implements [contract.ClusterServer].
func (s handFormServer) MatterDescribe() contract.ClusterDescription {
	return paritytest.Describe(datatype.ClusterID(s.id))
}

func (handFormServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}

// fanState is a FanControl host port that holds nothing.
type fanState struct{}

func (fanState) FanState(context.Context) fandef.State                { return fandef.State{} }
func (fanState) ApplyFanSettings(context.Context, fandef.Patch) error { return nil }

// TestRequestGateReachesEveryServer: the one request gate sits in the
// dispatcher in front of every server a wire command reaches
// ([requestHeld], matter.js ProtocolService.ts:340-343, :664-698 at
// 2fc8945be), so the servers without a gate of their own — the
// specserver.HostHandlers-based self-held servers and the hand-written
// cluster/core servers — refuse a value an enum does not define with
// CONSTRAINT_ERROR, and log a misfit that only gets a warning, before
// their handler runs. judged states whether the gate judges the payload
// (refuses it or logs a warning): a request in the definition's generated
// form is judged; a server's own form is not judged, whatever its Go field
// names (no judgement by matching names).
func TestRequestGateReachesEveryServer(t *testing.T) {
	newOr := func(srv contract.ClusterServer, err error) contract.ClusterServer {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return srv
	}
	thermostat := func() contract.ClusterServer {
		return newOr(thermo.NewThermostat(thermo.ThermostatConfig{Version: versiontest.Profile(), Features: tstatdef.FeatureHeating}))
	}
	covering := func() contract.ClusterServer {
		return newOr(cover.New(cover.Config{Version: versiontest.Profile(), Features: wcdef.FeatureLift | wcdef.FeaturePositionAwareLift}))
	}
	fanServer := func() contract.ClusterServer {
		return newOr(fan.New(fan.Config{Version: versiontest.Profile(), Features: fandef.FeatureStep, Source: fanState{}}))
	}
	level := func() contract.ClusterServer {
		lvl := uint8(10)
		return newOr(levelcontrol.New(levelcontrol.HeldConfig{Version: versiontest.Profile(), Features: lvldef.FeatureLighting, CurrentLevel: &lvl}))
	}
	color := func() contract.ClusterServer {
		return newOr(cclight.New(cclight.Config{Version: versiontest.Profile(), Features: ccdef.FeatureHueSaturation}))
	}
	icd := func() contract.ClusterServer {
		return newOr(mattercore.NewICDManagement(mattercore.ICDManagementConfig{Version: versiontest.Profile()}))
	}
	identify := func() contract.ClusterServer {
		return mustNew(mattercore.NewIdentify(mattercore.IdentifyConfig{Version: versiontest.Profile()}))
	}
	hand := func(id uint32) func() contract.ClusterServer {
		return func() contract.ClusterServer { return handFormServer{id} }
	}

	for _, c := range []struct {
		name   string
		srv    func() contract.ClusterServer
		cmd    datatype.CommandID
		fields any
		judged bool
		status contract.Status // the gate's answer; Success: warning only
	}{
		{"Thermostat SetpointRaiseLower, undefined Mode", thermostat, tstatdef.CmdSetpointRaiseLower, tstatdef.SetpointRaiseLowerRequest{Mode: 9}, true, contract.StatusConstraintError},
		{"WindowCovering GoToLiftPercentage over 10000 (no enum field)", covering, wcdef.CmdGoToLiftPercentage, wcdef.GoToLiftPercentageRequest{LiftPercent100thsValue: 10001}, true, contract.StatusSuccess},
		{"FanControl Step, undefined Direction", fanServer, fandef.CmdStep, fandef.StepRequest{Direction: 9}, true, contract.StatusConstraintError},
		{"LevelControl Move, undefined MoveMode", level, lvldef.CmdMove, lvldef.MoveRequest{MoveMode: 9, Rate: spec.NullOf[uint8]()}, true, contract.StatusConstraintError},
		{"ColorControl MoveHue, undefined MoveMode", color, ccdef.CmdMoveHue, ccdef.MoveHueRequest{MoveMode: 9, Rate: 1}, true, contract.StatusConstraintError},
		{"ICDManagement RegisterClient, undefined ClientType", icd, icddef.CmdRegisterClient, icddef.RegisterClientRequest{Key: make([]byte, 16), ClientType: 9}, true, contract.StatusConstraintError},
		// TriggerEffect's two enum fields are relaxed (IdentifyServer.ts:212-216
		// at 2fc8945be): nothing the gate refuses or warns of.
		{"Identify TriggerEffect, undefined EffectIdentifier (relaxed)", identify, identifydef.CmdTriggerEffect, identifydef.TriggerEffectRequest{EffectIdentifier: 0x42}, false, contract.StatusSuccess},
		// A request without fields is judged as {}: IdentifyTime is missing.
		{"Identify Identify, without fields", identify, identifydef.CmdIdentify, nil, true, contract.StatusSuccess},
		// The generated form is judged, whichever server takes it.
		{
			"GeneralCommissioning SetRegulatoryConfig, generated form", hand(uint32(gencommdef.ClusterID)), gencommdef.CmdSetRegulatoryConfig,
			gencommdef.SetRegulatoryConfigRequest{NewRegulatoryConfig: 9},
			true, contract.StatusSuccess,
		},
		{
			"OperationalCredentials CertificateChainRequest, generated form", hand(uint32(opcredsdef.ClusterID)), opcredsdef.CmdCertificateChainRequest,
			opcredsdef.CertificateChainRequestRequest{CertificateType: 9},
			true, contract.StatusInvalidCommand,
		},
		// A server's own form is not judged, whatever its Go field names:
		// the gate reads the definition's own form or a declared one only.
		{
			"GeneralCommissioning SetRegulatoryConfig, a server's own form", hand(uint32(gencommdef.ClusterID)), gencommdef.CmdSetRegulatoryConfig,
			handRegulatory{NewRegulatoryConfig: 9},
			false, contract.StatusSuccess,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			defer slog.SetDefault(prev)

			srv := c.srv()
			err := requestHeld(context.Background(), spec.DefinitionsOf(versiontest.Profile()), srv, c.cmd, c.fields)
			if got := specserver.StatusOf(err); got != c.status {
				t.Errorf("gate: %v (%v), want %v", got, err, c.status)
			}
			warned := strings.Contains(logged.String(), "request validation error")
			if judged := err != nil || warned; judged != c.judged {
				t.Errorf("judged %v, want %v (log %q)", judged, c.judged, logged.String())
			}
			if c.status == contract.StatusSuccess {
				return
			}
			// Through the dispatcher: the refusal is the command's answer.
			d := gateDispatcher(t, datatype.PrivilegeAdminister, srv)
			path := im.ConcreteCommandPath{Endpoint: 2, Cluster: srv.MatterDescribe().ID, Command: c.cmd}
			if res := d.Invoke(caseCtx(false), contract.SubjectOf(caseCtx(false)), path, c.fields); res.Status != c.status {
				t.Errorf("Invoke: %v, want %v", res.Status, c.status)
			}
			if res := d.InvokeAuthorized(caseCtx(false), contract.SubjectOf(caseCtx(false)), im.WildcardCommandPath{Cluster: path.Cluster, Command: c.cmd}, c.fields, nil); len(res) != 1 || res[0].Status != c.status {
				t.Errorf("InvokeAuthorized (wildcard, group): %+v, want one %v", res, c.status)
			}
		})
	}
}

// handRegulatory stands for a server's own request form: the gate never
// reads it, whatever its field names.
type handRegulatory struct{ NewRegulatoryConfig uint8 }
