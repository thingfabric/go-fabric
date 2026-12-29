// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"fmt"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	chimedef "thingfabric.dev/go-fabric/cluster/spec/chime"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
	"thingfabric.dev/go-fabric/surface"
)

// nvChimePort is a chime with one sound.
type nvChimePort struct{}

func (nvChimePort) InstalledChimeSounds(context.Context) ([]chimedef.ChimeSoundStruct, error) {
	return []chimedef.ChimeSoundStruct{{ChimeId: 0, Name: "Ding"}, {ChimeId: 1, Name: "Dong"}}, nil
}
func (nvChimePort) PlayChimeSound(context.Context, uint8) error { return nil }

// nvStreams is a camera's encoders: every stream port, allocating
// nothing a test asks of it.
type nvStreams struct{}

func (nvStreams) AudioStreamAllocate(context.Context, csdef.AudioStreamStruct) (uint16, error) {
	return 3, nil
}
func (nvStreams) AudioStreamDeallocate(context.Context, uint16) error { return nil }
func (nvStreams) VideoStreamAllocate(context.Context, csdef.VideoStreamStruct) (uint16, error) {
	return 1, nil
}

func (nvStreams) VideoStreamAllocated(context.Context, csdef.VideoStreamStruct, csdef.StreamAllocationAction) {
}
func (nvStreams) VideoStreamModify(context.Context, uint16, *bool, *bool) error { return nil }
func (nvStreams) VideoStreamDeallocate(context.Context, uint16) error           { return nil }
func (nvStreams) SnapshotStreamAllocate(context.Context, csdef.SnapshotStreamStruct) (uint16, error) {
	return 2, nil
}
func (nvStreams) SnapshotStreamModify(context.Context, uint16, *bool, *bool) error { return nil }
func (nvStreams) SnapshotStreamDeallocate(context.Context, uint16) error           { return nil }
func (nvStreams) CaptureSnapshot(context.Context, *uint16, csdef.VideoResolutionStruct) (csdef.CaptureSnapshotResponse, error) {
	return csdef.CaptureSnapshotResponse{}, nil
}

// nvCamera is a kit Camera with its streams and a push transport.
func nvCamera(t *testing.T, key string) node.Endpoint {
	t.Helper()
	avs := cameraRequired()
	avs.Features = csdef.FeatureAudio | csdef.FeatureVideo | csdef.FeatureSnapshot
	avs.AudioStreamPort, avs.VideoStreamPort, avs.SnapshotStreamPort, avs.SnapshotCapturePort = nvStreams{}, nvStreams{}, nvStreams{}, nvStreams{}
	cam, err := device.NewCamera(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey(key), Name: key},
		padef.Declare{PushTransportPort: pushPort{}}, avs)
	if err != nil {
		t.Fatal(err)
	}
	return cam
}

// nvConnection is a kept push transport.
func nvConnection(id uint16) padef.TransportConfigurationStruct {
	return padef.TransportConfigurationStruct{
		ConnectionId: id, TransportStatus: padef.TransportStatusInactive, FabricIndex: 1,
		TransportOptions: &padef.TransportOptionsStruct{
			StreamUsage: padef.StreamUsageRecording, TlsEndpointId: 1, Url: "https://camera.example/push/",
			TriggerOptions: padef.TransportTriggerOptionsStruct{TriggerType: padef.TransportTriggerTypeContinuous},
			IngestMethod:   padef.IngestMethodsCmafIngest,
			ContainerOptions: padef.ContainerOptionsStruct{
				ContainerType: padef.ContainerFormatCmaf, CmafContainerOptions: &padef.CMAFContainerOptionsStruct{SegmentDuration: 4000, ChunkDuration: 1000},
			},
		},
	}
}

// nvServer is the kit server of cluster on the device at ep.
func nvServer(t *testing.T, n *node.Node, ep datatype.EndpointNumber, cluster datatype.ClusterID) any {
	t.Helper()
	srv := n.Bridge().Topology().FindByID(ep).Source.(*device.Device).Server(cluster)
	if srv == nil {
		t.Fatalf("no server 0x%04X on endpoint %d", cluster, ep)
	}
	return srv
}

// TestNonVolatileUnwritableSurvivesARestart: a nonvolatile attribute
// without write access the module holds — the camera's stream priorities
// and push transports, a light's OnOff — is served after a restart as it
// was before it, as every nonvolatile attribute is; the Chime's
// selection with it.
func TestNonVolatileUnwritableSurvivesARestart(t *testing.T) {
	t.Parallel()
	camera := func(t *testing.T, key string) node.Endpoint { t.Helper(); return nvCamera(t, key) }
	chime := nvDevice(device.NewChime, chimedef.Declare{ChimePort: nvChimePort{}})
	cases := map[string]struct {
		tc     nvCase
		change func(t *testing.T, n *node.Node, ep datatype.EndpointNumber)
		// dropped: the value names fabric 1, which the node does not
		// have: restored, it is dropped at the start as every
		// fabric-scoped entry of a fabric gone (contract.FabricScopedState),
		// and the store then holds the empty list.
		dropped bool
	}{
		"CameraAvStreamManagement.StreamUsagePriorities": {
			tc: nvCase{key: "cam", build: camera, cluster: csdef.ClusterID, attr: csdef.AttrStreamUsagePriorities},
			change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
				t.Helper()
				srv := nvServer(t, n, ep, csdef.ClusterID).(specserver.AttributeSetter)
				if err := srv.SetAttributes(context.Background(), specbase.Values{
					csdef.AttrSupportedStreamUsages: []csdef.StreamUsageEnum{csdef.StreamUsageLiveView, csdef.StreamUsageRecording},
					csdef.AttrStreamUsagePriorities: []csdef.StreamUsageEnum{csdef.StreamUsageRecording, csdef.StreamUsageLiveView},
				}); err != nil {
					t.Fatal(err)
				}
			},
		},
		"CameraAvStreamManagement.AllocatedAudioStreams": {
			tc: nvCase{key: "cam", build: camera, cluster: csdef.ClusterID, attr: csdef.AttrAllocatedAudioStreams},
			change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
				t.Helper()
				srv := nvServer(t, n, ep, csdef.ClusterID).(specserver.Restorer)
				if err := srv.RestoreAttributes(context.Background(), specbase.Values{csdef.AttrAllocatedAudioStreams: []csdef.AudioStreamStruct{{
					AudioStreamId: 3, StreamUsage: csdef.StreamUsageLiveView, AudioCodec: csdef.AudioCodecOpus, ChannelCount: 1, SampleRate: 48000, BitRate: 64000, BitDepth: 16,
				}}}); err != nil {
					t.Fatal(err)
				}
			},
		},
		"PushAvStreamTransport.CurrentConnections": {
			dropped: true,
			tc:      nvCase{key: "cam", build: camera, cluster: padef.ClusterID, attr: padef.AttrCurrentConnections},
			change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
				t.Helper()
				srv := nvServer(t, n, ep, padef.ClusterID).(specserver.Restorer)
				if err := srv.RestoreAttributes(context.Background(), specbase.Values{padef.AttrCurrentConnections: []padef.TransportConfigurationStruct{nvConnection(7)}}); err != nil {
					t.Fatal(err)
				}
			},
		},
		"OnOff.OnOff": {
			tc: nvCase{key: "light", build: nvDevice(device.NewOnOffLight), cluster: onoffdef.ClusterID, attr: onoffdef.AttrOnOff},
			change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
				t.Helper()
				if err := nvServer(t, n, ep, onoffdef.ClusterID).(specserver.AttributeSetter).SetAttributes(context.Background(), specbase.Values{onoffdef.AttrOnOff: true}); err != nil {
					t.Fatal(err)
				}
			},
		},
		"Chime.SelectedChime": {
			tc: nvCase{key: "chime", build: chime, cluster: chimedef.ClusterID, attr: chimedef.AttrSelectedChime},
			change: func(t *testing.T, n *node.Node, ep datatype.EndpointNumber) {
				t.Helper()
				if err := nvServer(t, n, ep, chimedef.ClusterID).(specserver.AttributeSetter).SetAttributes(context.Background(), specbase.Values{chimedef.AttrSelectedChime: uint8(1)}); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := minimalConfig(nil)
			st := memstore.New()
			cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
			n, ep := nvRun(t, cfg, c.tc)
			path := attrPath(ep, c.tc.cluster, c.tc.attr)
			before := dispatchRead(t, n, path)
			c.change(t, n, ep)
			served := dispatchRead(t, n, path)
			if served == before {
				t.Fatalf("the change left %s", served)
			}
			if err := n.Stop(t.Context()); err != nil {
				t.Fatal(err)
			}
			again, ep := nvRun(t, cfg, c.tc)
			got := dispatchRead(t, again, attrPath(ep, c.tc.cluster, c.tc.attr))
			if c.dropped {
				key := fmt.Sprintf("nonvolatile.%s.%04x.%04x", c.tc.key, c.tc.cluster, c.tc.attr)
				if raw, _, err := st.GetSetting(t.Context(), store.Setting(key)); err != nil || raw != nvStoredTLV(t, spec.List[padef.TransportConfigurationStruct]{}) || got != before {
					t.Errorf("after the restart %s stored %q (%v), served %s; want the restored entry dropped", key, raw, err, got)
				}
				return
			}
			if got != served {
				t.Errorf("after the restart %s, served %s before it", got, served)
			}
		})
	}
}

// TestNonVolatileUnwritableBadStoredValue: a stored value of a
// nonvolatile attribute without write access that no longer decodes, or
// that the server refuses, is not restored — the server starts from its
// declaration and the node starts — and the list of a server that keeps
// it in its own form comes back typed.
func TestNonVolatileUnwritableBadStoredValue(t *testing.T) {
	t.Parallel()
	camera := nvCase{key: "cam", build: func(t *testing.T, key string) node.Endpoint { t.Helper(); return nvCamera(t, key) }}
	audio := fmt.Sprintf("nonvolatile.cam.%04x.%04x", csdef.ClusterID, csdef.AttrAllocatedAudioStreams)
	priorities := fmt.Sprintf("nonvolatile.cam.%04x.%04x", csdef.ClusterID, csdef.AttrStreamUsagePriorities)
	for name, raw := range map[string]string{
		"not hex":         "zz",
		"another type":    nvStoredTLV(t, uint64(5)),
		"a broken stream": nvStoredTLV(t, spec.List[csdef.AudioStreamStruct]{{AudioStreamId: 3, ChannelCount: 0, SampleRate: 48000}}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := minimalConfig(nil)
			st := memstore.New()
			cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
			if err := st.SetSettings(t.Context(), map[store.SettingKey]string{
				store.Setting(audio):      raw,
				store.Setting(priorities): nvStoredTLV(t, []csdef.StreamUsageEnum{csdef.StreamUsageRecording}),
			}); err != nil {
				t.Fatal(err)
			}
			n, ep := nvRun(t, cfg, camera)
			if got := dispatchRead(t, n, attrPath(ep, csdef.ClusterID, csdef.AttrAllocatedAudioStreams)); got != "[]" {
				t.Errorf("AllocatedAudioStreams %s, want none", got)
			}
			v, ok := nvServer(t, n, ep, csdef.ClusterID).(interface {
				StreamUsagePriorities() []csdef.StreamUsageEnum
			})
			if !ok {
				t.Fatal("the stream management serves no StreamUsagePriorities")
			}
			if got := v.StreamUsagePriorities(); len(got) != 1 || got[0] != csdef.StreamUsageRecording {
				t.Errorf("StreamUsagePriorities %v, want the stored [Recording]", got)
			}
		})
	}
}
