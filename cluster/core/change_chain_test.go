// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	gendiagdef "thingfabric.dev/go-fabric/cluster/spec/generaldiagnostics"
	icddef "thingfabric.dev/go-fabric/cluster/spec/icdmanagement"
	messagesdef "thingfabric.dev/go-fabric/cluster/spec/messages"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	timesyncdef "thingfabric.dev/go-fabric/cluster/spec/timesynchronization"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// chainFaults is a fault port whose lists move with every read.
type chainFaults struct{ n uint8 }

func (f *chainFaults) MatterActiveFaults(context.Context) contract.Faults {
	f.n++
	return contract.Faults{Hardware: []uint8{1 + f.n%3}, Network: []uint8{f.n % 2}}
}

func (*chainFaults) OnMatterValueChanged(func(context.Context)) (unsubscribe func()) {
	return func() {}
}

// chainPresenter shows and takes down whatever it is asked to.
type chainPresenter struct{}

func (chainPresenter) PresentMessage(context.Context, messagesdef.MessageStruct) error { return nil }

func (chainPresenter) CancelMessage(context.Context, []byte) error { return nil }

// chains are the servers of this package that state their values, each changed
// by every way in that tells a change: act i of two goroutines. An act may be
// refused, as the state it asks for comes and goes.
var chains = map[string]func(t *testing.T) (srv paritytest.ChainServer, act func(i int)){
	"BasicInformation": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		b := NewTestBasicInformation()
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		return b, func(i int) {
			switch label := string(rune('a' + i%26)); i % 5 {
			case 0:
				_ = b.SetNodeLabel(t.Context(), label)
			case 1:
				_, _ = b.MatterWrite(peer, basicInfoAttrNodeLabel, label)
			case 2:
				_, _ = b.MatterWrite(peer, basicInfoAttrLocation, "D"+string(rune('A'+i%26)))
			case 3:
				_ = b.SetSoftwareVersion(t.Context(), uint32(i), label)
			case 4:
				_ = b.ResetLocation(t.Context())
			}
		}
	},
	"BridgedDeviceBasicInformation": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		b := mustNew(NewBridgedDeviceBasicInformation(BridgedConfig{
			Version: versiontest.Profile(), UniqueID: "0123456789abcdef0123456789abcdef",
			Stated: bdbidef.Patch{NodeLabel: new("Lamp")}, ConfigurationVersion: 1,
		}))
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		return b, func(i int) {
			switch label := string(rune('a' + i%26)); i % 5 {
			case 0:
				b.SetReachable(t.Context(), i%2 == 0)
			case 1:
				_, _ = b.SetNodeLabel(t.Context(), label)
			case 2:
				b.SetHostName(t.Context(), label)
			case 3:
				_, _ = b.IncreaseConfigurationVersion(t.Context())
			case 4:
				_, _ = b.MatterWrite(peer, bridgedBasicInfoAttrNodeLabel, label)
			}
		}
	},
	"Binding": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		b := mustNew(NewBinding(BindingConfig{Version: versiontest.Profile()}))
		list := func(i int) []bindingdef.TargetStruct {
			node, endpoint := datatype.NodeID(1+i%4), datatype.EndpointNumber(1) //nolint:gosec // small
			return []bindingdef.TargetStruct{{Node: &node, Endpoint: &endpoint, FabricIndex: datatype.FabricIndex(1 + i%2)}}
		}
		return b, func(i int) {
			switch i % 3 {
			case 0:
				_ = b.SetAttributes(t.Context(), specbase.Values{bindingAttrBinding: list(i)})
			case 1:
				_, _ = b.MatterWrite(t.Context(), bindingAttrBinding, list(i))
			case 2:
				_ = b.MatterDropFabric(t.Context(), 1)
			}
		}
	},
	"GeneralDiagnostics": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile()}))
		g.faults = &chainFaults{}
		// The worker is one goroutine, so one change at a time.
		turn := make(chan struct{}, 1)
		return g, func(int) {
			turn <- struct{}{}
			g.faultsChanged(t.Context(), g.faultsGen)
			<-turn
		}
	},
	"ICDManagement": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		s := mustNew(NewICDManagement(ICDManagementConfig{
			Version:             versiontest.Profile(),
			Features:            icddef.FeatureDynamicSitLitSupport | icddef.FeatureLongIdleTimeSupport | icddef.FeatureUserActiveModeTrigger | icddef.FeatureCheckInProtocolSupport,
			ActiveModeThreshold: 5000, UserActiveModeTriggerHint: icddef.UserActiveModeTriggerPowerCycle, OperatingMode: new(icddef.OperatingModeSit),
		}))
		t.Cleanup(func() { _ = s.Stop(context.Background()) })
		return s, func(i int) {
			switch i % 4 {
			case 0:
				_ = s.SetOperatingMode(t.Context(), icddef.OperatingModeEnum(i/4%2))
			case 1:
				_ = s.WithdrawForcedOperatingMode(t.Context())
			case 2:
				s.cmdMu.Lock()
				st, _ := s.adoptClients(t.Context(), 1, []icdClient{{fabricIndex: 1, checkInNodeID: datatype.NodeID(1 + i%5)}}) //nolint:gosec // small
				s.cmdMu.Unlock()
				endHold(st)
			case 3:
				_ = s.MatterDropFabric(t.Context(), 1)
			}
		}
	},
	"Messages": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		m := mustNew(NewMessages(MessagesConfig{Version: versiontest.Profile(), Presenter: chainPresenter{}}))
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		return m, func(i int) {
			id := make([]byte, 16)
			id[0] = byte(i % 3)
			switch i % 7 {
			case 0, 1:
				_, _ = m.MatterInvoke(peer, messagesdef.CmdPresentMessagesRequest, messagesdef.PresentMessagesRequestRequest{
					MessageId: id, StartTime: spec.NullOf[uint32](), Duration: spec.NullOf[uint64](), MessageText: "text",
				})
			case 2, 3:
				m.Presented(t.Context(), id)
			case 4:
				m.Complete(t.Context(), id, MessageOutcome{})
			case 5:
				_, _ = m.MatterInvoke(peer, messagesdef.CmdCancelMessagesRequest, messagesdef.CancelMessagesRequestRequest{MessageIds: [][]byte{id}})
			case 6:
				m.NotPresented(t.Context(), id, true)
			}
		}
	},
	"NetworkCommissioning": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		n := mustNew(NewNetworkCommissioning(NetworkCommissioningConfig{Version: versiontest.Profile()}))
		return n, func(i int) { _, _ = n.MatterWrite(t.Context(), netcommAttrInterfaceEnabled, i%2 == 0) }
	},
	"ThreadNetworkCommissioning": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		br := &simBorderRouter{}
		n := mustNew(NewThreadNetworkCommissioning(t.Context(), ThreadNetworkCommissioningConfig{Version: versiontest.Profile(), BorderRouter: br}))
		return n, func(i int) {
			if i%5 == 0 {
				n.OnFailSafeExpired(t.Context(), 1)
				return
			}
			br.mu.Lock()
			br.enabled = i%2 == 0
			br.mu.Unlock()
			n.Refresh(t.Context())
		}
	},
	"WiFiNetworkCommissioning": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		w := mustNew(NewWiFiNetworkCommissioning(WiFiNetworkCommissioningConfig{Version: versiontest.Profile(), Driver: &simDriver{}}))
		return w, func(i int) {
			if i%5 == 0 {
				w.OnFailSafeExpired(t.Context(), 1)
				return
			}
			reason := int32(i % 7) //nolint:gosec // small
			w.linkChanged(contract.WiFiLinkChange{SSID: []byte{byte('a' + i%3)}, Connected: i%2 == 0, ErrorValue: &reason})
		}
	},
	"OTASoftwareUpdateRequestor": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		r := mustNew(NewOTASoftwareUpdateRequestor(OTARequestorConfig{
			Version: versiontest.Profile(), DownloadDir: t.TempDir(), NodeInformation: func() OTANodeInformation { return OTANodeInformation{} },
		}))
		t.Cleanup(func() { _ = r.Stop(context.Background()) })
		return r, func(i int) {
			fabric := datatype.FabricIndex(1 + i%2)
			location := otadef.ProviderLocation{ProviderNodeId: datatype.NodeID(1 + i%4), FabricIndex: fabric} //nolint:gosec // small
			switch i % 6 {
			case 0:
				r.SetUpdatePossible(t.Context(), i/6%2 == 0)
			case 1:
				peer := contract.WithSubject(t.Context(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: 7})
				_, _ = r.MatterWrite(peer, otadef.AttrDefaultOtaProviders, spec.List[otadef.ProviderLocation]{location})
			case 2:
				r.removeOtaProvider(t.Context(), location)
			case 3:
				_ = r.MatterDropFabric(t.Context(), fabric)
			case 4:
				progress := uint8(i % 100) //nolint:gosec // small
				r.setProgress(t.Context(), &progress)
			case 5:
				r.updateState(t.Context(), otadef.UpdateStateEnum(2+i/6%2), otadef.ChangeReasonSuccess, nil) //nolint:gosec // Querying, DelayedOnQuery
			}
		}
	},
	"TimeSynchronization": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		s := mustNew(NewTimeSynchronization(TimeSynchronizationConfig{
			Version:  versiontest.Profile(),
			Features: timesyncdef.FeatureTimeZone | timesyncdef.FeatureNtpServer | timesyncdef.FeatureNtpClient | timesyncdef.FeatureTimeSyncClient,
		}))
		t.Cleanup(func() { _ = s.MatterClose(context.Background()) })
		peer := contract.WithSubject(t.Context(), contract.InternalSubject())
		return s, func(i int) {
			switch i % 6 {
			case 0:
				s.SetNTPServerAvailable(t.Context(), i/6%2 == 0)
			case 1:
				_, _ = s.MatterInvoke(peer, timesyncdef.CmdSetTimeZone, timesyncdef.SetTimeZoneRequest{TimeZone: []timesyncdef.TimeZoneStruct{{Offset: int32(i % 100)}}}) //nolint:gosec // small
			case 2:
				_, _ = s.MatterInvoke(peer, timesyncdef.CmdSetDstOffset, timesyncdef.SetDstOffsetRequest{DstOffset: []timesyncdef.DSTOffsetStruct{{Offset: int32(1 + i%100), ValidUntil: spec.NullOf[uint64]()}}}) //nolint:gosec // small
			case 3:
				_, _ = s.MatterInvoke(peer, timesyncdef.CmdSetDefaultNtp, timesyncdef.SetDefaultNtpRequest{DefaultNtp: spec.ValueOf([]string{"::1", "::2", "::3"}[i%3])})
			case 4:
				_, _ = s.MatterInvoke(peer, timesyncdef.CmdSetTrustedTimeSource, timesyncdef.SetTrustedTimeSourceRequest{
					TrustedTimeSource: spec.ValueOf(timesyncdef.FabricScopedTrustedTimeSourceStruct{NodeId: datatype.NodeID(1 + i%5)}), //nolint:gosec // small
				})
			case 5:
				_, _ = s.MatterInvoke(peer, timesyncdef.CmdSetTrustedTimeSource, timesyncdef.SetTrustedTimeSourceRequest{TrustedTimeSource: spec.NullOf[timesyncdef.FabricScopedTrustedTimeSourceStruct]()})
			}
		}
	},
	"GeneralCommissioning": func(t *testing.T) (paritytest.ChainServer, func(i int)) {
		t.Helper()
		g := mustNew(NewGeneralCommissioning(GeneralCommissioningConfig{
			Version: versiontest.Profile(), BasicInformation: NewTestBasicInformation(), FailSafeContext: NewTestFailSafe(),
			TermsAndConditions: &TermsAndConditionsConfig{RequiredVersion: 1},
		}))
		return g, func(i int) {
			switch i % 3 {
			case 0:
				_, _ = g.MatterWrite(t.Context(), gencommAttrBreadcrumb, uint64(i)) //nolint:gosec // small
			case 1:
				_, _ = g.handleSetTCAcknowledgements(t.Context(), gencommdef.SetTcAcknowledgementsRequest{TcVersion: uint16(1 + i%5), TcUserResponse: uint16(i % 3)}) //nolint:gosec // small
			case 2:
				_ = g.lastFabricRemoved(t.Context())
			}
		}
	},
}

// TestChangesFormAChain holds chains: every change is told in the order of the
// stores, from the value the one before it left.
func TestChangesFormAChain(t *testing.T) {
	t.Parallel()
	rounds := 1000
	if testing.Short() {
		rounds = 100
	}
	for name, build := range chains {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, act := build(t)
			paritytest.ChangesFormAChain(t, name, srv, rounds, act)
		})
	}
}

// TestFaultListsAreOneChange: the fault lists one read of the port moved are
// one change with one advance of the DataVersion.
func TestFaultListsAreOneChange(t *testing.T) {
	t.Parallel()
	g := mustNew(NewGeneralDiagnostics(GeneralDiagnosticsConfig{Version: versiontest.Profile()}))
	g.faults = &chainFaults{}
	var heard []contract.Change
	defer g.OnAttributeChange(func(_ context.Context, c contract.Change) { heard = append(heard, c) })()
	version := g.MatterDataVersion()
	g.faultsChanged(t.Context(), g.faultsGen)
	if len(heard) != 1 || len(heard[0].Values) != 2 {
		t.Errorf("heard %s; want one change of two lists", paritytest.Show(heard...))
	}
	if got := g.MatterDataVersion(); got != version+1 {
		t.Errorf("DataVersion moved by %d, want 1", got-version)
	}
	if _, ok := heard[0].Value(gendiagdef.AttrActiveHardwareFaults); !ok {
		t.Error("the change states no hardware faults")
	}
}
