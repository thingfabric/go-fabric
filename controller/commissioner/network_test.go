// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package commissioner

// The network steps against a scripted Wi-Fi or Thread device — the
// behaviour of matter.js ControllerCommissioningFlow.ts:1638-2104 at
// 2fc8945be, and the device expectations of
// packages/node/test/node/ScanNetworksRejectionCommissioningTest.ts
// (a rejected scan is a hint, not a failure; a failed add is).

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	netcomm "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/btp"
)

// netValue is an attribute value of the scripted network device.
type netValue struct {
	cluster datatype.ClusterID
	attr    datatype.AttributeID
	value   spec.Encodable
}

// networksValue encodes a Networks list.
type networksValue []netcomm.NetworkInfoStruct

func (v networksValue) EncodeTLV(e *tlv.Encoder, tag tlv.Tag) {
	e.StartArray(tag)
	for _, n := range v {
		n.EncodeTLV(e, tlv.AnonymousTag())
	}
	_ = e.EndContainer()
}

// reportOfMany is a ReportData with several root attributes.
func reportOfMany(vs ...netValue) []byte {
	return encodeTLV(func(e *tlv.Encoder) {
		e.StartStruct(tlv.AnonymousTag())
		e.StartArray(tlv.ContextTag(1))
		for _, v := range vs {
			e.StartStruct(tlv.AnonymousTag())
			e.StartStruct(tlv.ContextTag(1))
			e.PutUint(tlv.ContextTag(0), 1)
			im.ConcreteAttributePath{Cluster: v.cluster, Attribute: v.attr, HasEndpoint: true, HasCluster: true, HasAttribute: true}.MarshalTLV(e, tlv.ContextTag(1))
			v.value.EncodeTLV(e, tlv.ContextTag(2))
			_ = e.EndContainer()
			_ = e.EndContainer()
		}
		_ = e.EndContainer()
		_ = e.EndContainer()
	})
}

func invokeStatusOf(path im.ConcreteCommandPath, st contract.Status) []byte {
	return encodeTLV(func(e *tlv.Encoder) {
		im.InvokeResponse{Responses: []im.InvokeResponseEntry{{Path: path, IsStatus: true, Status: im.StatusIB{Status: st}}}}.MarshalTLV(e, versiontest.IM(), nil)
	})
}

// netDevice is a scripted device with one NetworkCommissioning instance.
type netDevice struct {
	mu        sync.Mutex
	networks  networksValue
	scan      func(netcomm.ScanNetworksRequest) ([]byte, bool) // nil: Success, no results
	addStatus netcomm.NetworkCommissioningStatusEnum
	noIndex   bool
	connect   netcomm.NetworkCommissioningStatusEnum
	connected bool // a network is connected once added
	calls     []string
	crumbs    []uint64
	ssid      []byte
	creds     []byte
	dataset   []byte
	arms      []uint16
	// debug is the DebugText of a refused add and connect, after the
	// credential arrived; empty is the device's own words.
	debug string
}

func (d *netDevice) record(call string, bc *uint64) {
	d.calls = append(d.calls, call)
	if bc != nil {
		d.crumbs = append(d.crumbs, *bc)
	}
}

func (d *netDevice) handle(req imRequest) (opcode uint8, payload []byte, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch req.opcode {
	case im.OpcodeReadRequest:
		return im.OpcodeReportData, reportOfMany(
			netValue{gencomm.ClusterID, gencomm.AttrBasicCommissioningInfo, gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}},
			netValue{netcomm.ClusterID, netcomm.AttrScanMaxTimeSeconds, uintValue(20)},
			netValue{netcomm.ClusterID, netcomm.AttrConnectMaxTimeSeconds, uintValue(90)},
			netValue{netcomm.ClusterID, netcomm.AttrNetworks, d.networks},
		), true
	case im.OpcodeInvokeRequest:
		path, fields, err := decodeInvoke(req.payload)
		if err != nil {
			return 0, nil, false
		}
		switch {
		case path.Cluster == gencomm.ClusterID && path.Command == gencomm.CmdArmFailSafe:
			var r gencomm.ArmFailSafeRequest
			_ = r.DecodeTLV(fields)
			d.arms = append(d.arms, r.ExpiryLengthSeconds)
			d.record("arm", &r.Breadcrumb)
			path.Command = gencomm.CmdArmFailSafeResponse
			return im.OpcodeInvokeResponse, invokeResponseOf(path, gencomm.ArmFailSafeResponse{}), true
		case path.Command == netcomm.CmdScanNetworks:
			var r netcomm.ScanNetworksRequest
			_ = r.DecodeTLV(fields)
			d.record("scan", r.Breadcrumb)
			if d.scan != nil {
				if p, ok := d.scan(r); ok {
					return im.OpcodeInvokeResponse, p, true
				}
				return im.OpcodeInvokeResponse, invokeStatusOf(path, contract.StatusFailure), true
			}
			path.Command = netcomm.CmdScanNetworksResponse
			return im.OpcodeInvokeResponse, invokeResponseOf(path, netcomm.ScanNetworksResponse{}), true
		case path.Command == netcomm.CmdAddOrUpdateWiFiNetwork, path.Command == netcomm.CmdAddOrUpdateThreadNetwork:
			var id []byte
			if path.Command == netcomm.CmdAddOrUpdateWiFiNetwork {
				var r netcomm.AddOrUpdateWiFiNetworkRequest
				_ = r.DecodeTLV(fields)
				d.record("addWiFi", r.Breadcrumb)
				d.ssid, d.creds, id = r.Ssid, r.Credentials, r.Ssid
			} else {
				var r netcomm.AddOrUpdateThreadNetworkRequest
				_ = r.DecodeTLV(fields)
				d.record("addThread", r.Breadcrumb)
				d.dataset, id = r.OperationalDataset, []byte{1, 2, 3, 4, 5, 6, 7, 8}
			}
			resp := netcomm.NetworkConfigResponse{NetworkingStatus: d.addStatus}
			if d.debug != "" {
				resp.DebugText = &d.debug
			}
			if d.addStatus == netcomm.NetworkCommissioningStatusSuccess {
				d.networks = networksValue{{NetworkId: id, Connected: d.connected}}
				if !d.noIndex {
					idx := uint8(0)
					resp.NetworkIndex = &idx
				}
			}
			path.Command = netcomm.CmdNetworkConfigResponse
			return im.OpcodeInvokeResponse, invokeResponseOf(path, resp), true
		case path.Command == netcomm.CmdConnectNetwork:
			var r netcomm.ConnectNetworkRequest
			_ = r.DecodeTLV(fields)
			d.record("connect", r.Breadcrumb)
			path.Command = netcomm.CmdConnectNetworkResponse
			dbg := cmp.Or(d.debug, "no such network")
			resp := netcomm.ConnectNetworkResponse{NetworkingStatus: d.connect, ErrorValue: spec.Nullable[int32]{Null: true}}
			if d.connect != netcomm.NetworkCommissioningStatusSuccess {
				resp.DebugText = &dbg
			}
			return im.OpcodeInvokeResponse, invokeResponseOf(path, resp), true
		}
	}
	return 0, nil, false
}

func withoutArms(calls []string) []string {
	var out []string
	for _, c := range calls {
		if c != "arm" {
			out = append(out, c)
		}
	}
	return out
}

func (d *netDevice) callsSoFar() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.calls...)
}

// netFlow is a flow over d with the root's NetworkCommissioning features
// and Networks collected and the failsafe armed.
func netFlow(t *testing.T, d *netDevice, features netcomm.Feature, opts func(*Options)) *flow {
	t.Helper()
	f, _ := newTestFlow(t, d.handle)
	if opts != nil {
		opts(&f.opts)
	}
	f.data.networkFeatures = []networkFeature{{endpoint: 0, featureMap: uint32(features)}}
	f.data.networkStatus = []networkStatus{{endpoint: 0, networks: d.networks}}
	if _, err := f.armFailsafe(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestNetworkWiFiConfiguresAndConnects(t *testing.T) {
	t.Parallel()
	d := &netDevice{scan: func(r netcomm.ScanNetworksRequest) ([]byte, bool) {
		path := im.ConcreteCommandPath{Cluster: netcomm.ClusterID, Command: netcomm.CmdScanNetworksResponse}
		res := []netcomm.WiFiInterfaceScanResultStruct{{Ssid: r.Ssid.Value, Bssid: make([]byte, 6), Channel: 6}}
		return invokeResponseOf(path, netcomm.ScanNetworksResponse{WiFiScanResults: &res}), true
	}}
	f := netFlow(t, d, netcomm.FeatureWiFiNetworkInterface, func(o *Options) {
		o.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: "secret"}
	})
	if r, err := f.configureNetworkWifi(context.Background()); r != stepSuccess || err != nil {
		t.Fatalf("configureNetworkWifi = %v, %v", r, err)
	}
	if !f.data.successfullyConnected {
		t.Fatal("not connected")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if string(d.ssid) != "lab" || string(d.creds) != "secret" {
		t.Fatalf("ssid %q credentials %q", d.ssid, d.creds)
	}
	// The scan, the add and the connect each take the next breadcrumb
	// (`this.lastBreadcrumb++`, ControllerCommissioningFlow.ts:1753, :1795, :1121).
	var ops []string
	var crumbs []uint64
	for i, c := range d.calls {
		if c != "arm" {
			ops = append(ops, c)
			crumbs = append(crumbs, d.crumbs[i])
		}
	}
	if fmt.Sprint(ops) != "[scan addWiFi connect]" || fmt.Sprint(crumbs) != "[1 2 3]" {
		t.Fatalf("calls %v breadcrumbs %v", ops, crumbs)
	}
	// On a concurrent IP device the connect failsafe is the connect time
	// alone, 90 s, without the 5 min of the CASE reconnect
	// (#connectNetworkFailsafeTime, ControllerCommissioningFlow.ts:1013-1024).
	if f.connectNetworkFailsafeTime(90*time.Second) != 90*time.Second {
		t.Fatal("IP connect failsafe")
	}
}

func TestNetworkWiFiScanRejectedThenAddFails(t *testing.T) {
	t.Parallel()
	d := &netDevice{
		scan:      func(netcomm.ScanNetworksRequest) ([]byte, bool) { return nil, false },
		addStatus: netcomm.NetworkCommissioningStatusOutOfRange,
	}
	f := netFlow(t, d, netcomm.FeatureWiFiNetworkInterface, func(o *Options) {
		o.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: "secret"}
	})
	_, err := f.configureNetworkWifi(context.Background())
	if !errors.Is(err, ErrWifiNetworkSetupFailed) {
		t.Fatalf("err %v", err)
	}
	if msg := err.Error(); !strings.Contains(msg, `The device refused the Wi-Fi network "lab"`) || !strings.Contains(msg, "(scan failed: ") || !strings.Contains(msg, " - verify network name and availability)") {
		t.Fatalf("message %q", msg)
	}
	if got := fmt.Sprint(withoutArms(d.callsSoFar())); got != "[scan addWiFi]" {
		t.Fatalf("calls %s", got)
	}
}

func TestNetworkWiFiConnectFailsAndMissingIndex(t *testing.T) {
	t.Parallel()
	d := &netDevice{connect: netcomm.NetworkCommissioningStatusNetworkNotFound}
	f := netFlow(t, d, netcomm.FeatureWiFiNetworkInterface, func(o *Options) {
		o.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: "secret"}
	})
	_, err := f.configureNetworkWifi(context.Background())
	if !errors.Is(err, ErrWifiNetworkSetupFailed) || !strings.Contains(err.Error(), `The device did not get onto the Wi-Fi network "lab": no such network (the device's scan did not find the network - verify network name and availability)`) {
		t.Fatalf("err %v", err)
	}
	d2 := &netDevice{noIndex: true}
	f2 := netFlow(t, d2, netcomm.FeatureWiFiNetworkInterface, func(o *Options) {
		o.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: "secret"}
	})
	no := false
	f2.data.supportsConcurrentConnection = &no
	if _, err := f2.configureNetworkWifi(context.Background()); !errors.Is(err, ErrWifiNetworkSetupFailed) || !strings.Contains(err.Error(), "answer has no network index") {
		t.Fatalf("missing index: %v", err)
	}
	// A non-concurrent device is not scanned (ControllerCommissioningFlow.ts:1751).
	if got := fmt.Sprint(d2.callsSoFar()); strings.Contains(got, "scan") {
		t.Fatalf("calls %s", got)
	}
}

func TestNetworkWiFiSkips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := &netDevice{}
	f := netFlow(t, d, netcomm.FeatureEthernetNetworkInterface, func(o *Options) { o.WiFiNetwork = &WiFiNetwork{SSID: "x", Credentials: "y"} })
	if r, err := f.configureNetworkWifi(ctx); r != stepSkipped || err != nil {
		t.Fatalf("no Wi-Fi interface: %v %v", r, err)
	}
	d2 := &netDevice{networks: networksValue{{NetworkId: []byte("lab"), Connected: true}}}
	f2 := netFlow(t, d2, netcomm.FeatureWiFiNetworkInterface, func(o *Options) { o.WiFiNetwork = &WiFiNetwork{SSID: "x", Credentials: "y"} })
	if r, err := f2.configureNetworkWifi(ctx); r != stepSkipped || err != nil || !f2.data.successfullyConnected {
		t.Fatalf("already connected: %v %v", r, err)
	}
	// Thread is skipped once Wi-Fi connected (ControllerCommissioningFlow.ts:1873-1879).
	f2.opts.ThreadNetwork = &ThreadNetwork{OperationalDataset: []byte{0x03, 0x01, 'x'}}
	if r, err := f2.configureNetworkThread(ctx); r != stepSkipped || err != nil {
		t.Fatalf("thread after Wi-Fi: %v %v", r, err)
	}
	f3 := netFlow(t, &netDevice{}, netcomm.FeatureWiFiNetworkInterface, nil)
	if r, _ := f3.configureNetworkWifi(ctx); r != stepSkipped {
		t.Fatal("no credentials")
	}
	if r, _ := f3.configureNetworkThread(ctx); r != stepSkipped {
		t.Fatal("no dataset")
	}
}

// threadDataset is a MeshCoP dataset with a channel and a network name.
func threadDataset(name string) []byte {
	b := make([]byte, 0, 7+len(name))
	b = append(b, 0x00, 0x03, 0x00, 0x00, 0x0f) // channel 15
	return append(append(b, meshCopNetworkName, byte(len(name))), name...)
}

func TestNetworkThreadConfiguresAndConnects(t *testing.T) {
	t.Parallel()
	d := &netDevice{scan: func(netcomm.ScanNetworksRequest) ([]byte, bool) {
		path := im.ConcreteCommandPath{Cluster: netcomm.ClusterID, Command: netcomm.CmdScanNetworksResponse}
		res := []netcomm.ThreadInterfaceScanResultStruct{{NetworkName: "OtherNet", ExtendedAddress: make([]byte, 8)}}
		return invokeResponseOf(path, netcomm.ScanNetworksResponse{ThreadScanResults: &res}), true
	}}
	ds := threadDataset("MyHome")
	f := netFlow(t, d, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
		o.ThreadNetwork = &ThreadNetwork{OperationalDataset: ds}
	})
	if r, err := f.configureNetworkThread(context.Background()); r != stepSuccess || err != nil {
		t.Fatalf("configureNetworkThread = %v, %v", r, err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !bytes.Equal(d.dataset, ds) {
		t.Fatalf("dataset %x", d.dataset)
	}
	if got := fmt.Sprint(withoutArms(d.calls)); got != "[scan addThread connect]" {
		t.Fatalf("calls %s", got)
	}
}

// threadDatasetXP is a MeshCoP dataset on channel 11 with a network
// name and the Extended PAN ID 00 11 22 33 44 55 66 77.
func threadDatasetXP(name string) []byte {
	b := make([]byte, 0, 17+len(name))
	b = append(b, 0x00, 0x03, 0x00, 0x00, 0x0b, 0x02, 0x08, 0x00, 0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77)
	return append(append(b, meshCopNetworkName, byte(len(name))), name...)
}

// TestNetworkThreadScanComparesDataset (#831): the Thread scan is
// compared with the dataset by Extended PAN ID and channel — the
// dataset's network found on another channel, and a network of the
// dataset's name with another Extended PAN ID, are hints the step data
// and a failure name; a match on both is none.
func TestNetworkThreadScanComparesDataset(t *testing.T) {
	t.Parallel()
	const xp = 0x0011223344556677 // big-endian, as the scan result carries it
	cases := []struct {
		name     string
		results  []netcomm.ThreadInterfaceScanResultStruct
		matched  bool
		channels []uint16
		hint     string
	}{
		{"moved channel", []netcomm.ThreadInterfaceScanResultStruct{
			{NetworkName: "MyHome", ExtendedPanId: xp, Channel: 25},
		}, true, []uint16{25}, "network found on channel 25, dataset says 11"},
		{"other extended PAN id", []netcomm.ThreadInterfaceScanResultStruct{
			{NetworkName: "MyHome", ExtendedPanId: 0x7766554433221100, Channel: 11},
		}, false, nil, `network "MyHome" found in scan results, but not with the dataset's Extended PAN ID`},
		{"renamed and moved", []netcomm.ThreadInterfaceScanResultStruct{
			{NetworkName: "Other", ExtendedPanId: xp, Channel: 25}, {NetworkName: "Other", ExtendedPanId: xp, Channel: 26},
		}, true, []uint16{25, 26}, `the device's scan did not find "MyHome"; network found on channel 25, 26, dataset says 11`},
		{"matches", []netcomm.ThreadInterfaceScanResultStruct{
			{NetworkName: "MyHome", ExtendedPanId: xp, Channel: 25}, {NetworkName: "MyHome", ExtendedPanId: xp, Channel: 11},
		}, true, []uint16{25, 11}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := &netDevice{connect: netcomm.NetworkCommissioningStatusNetworkNotFound, scan: func(netcomm.ScanNetworksRequest) ([]byte, bool) {
				path := im.ConcreteCommandPath{Cluster: netcomm.ClusterID, Command: netcomm.CmdScanNetworksResponse}
				res := slices.Clone(c.results)
				for i := range res {
					res[i].ExtendedAddress = make([]byte, 8)
				}
				return invokeResponseOf(path, netcomm.ScanNetworksResponse{ThreadScanResults: &res}), true
			}}
			f := netFlow(t, d, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
				o.ThreadNetwork = &ThreadNetwork{OperationalDataset: threadDatasetXP("MyHome")}
			})
			_, err := f.configureNetworkThread(context.Background())
			if !errors.Is(err, ErrThreadNetworkSetupFailed) {
				t.Fatalf("err = %v", err)
			}
			if c.hint == "" {
				if strings.Contains(err.Error(), "verify network name") {
					t.Fatalf("a hint without a mismatch: %v", err)
				}
			} else if !strings.Contains(err.Error(), "("+c.hint+" - verify network name and availability)") {
				t.Fatalf("err = %v, want the hint %q", err, c.hint)
			}
			ev := f.takeData()
			if ev == nil || ev.DatasetChannel == nil || *ev.DatasetChannel != 11 {
				t.Fatalf("dataset channel: %+v", ev)
			}
			if ev.ScanExtPANIDMatched == nil || *ev.ScanExtPANIDMatched != c.matched || !slices.Equal(ev.ScanChannels, c.channels) {
				t.Fatalf("matched %v channels %v, want %v %v", ev.ScanExtPANIDMatched, ev.ScanChannels, c.matched, c.channels)
			}
		})
	}
}

// TestNetworkThreadScanDatasetWithoutExtPANID: a dataset without an
// Extended PAN ID is compared by name only.
func TestNetworkThreadScanDatasetWithoutExtPANID(t *testing.T) {
	t.Parallel()
	d := &netDevice{scan: func(netcomm.ScanNetworksRequest) ([]byte, bool) {
		path := im.ConcreteCommandPath{Cluster: netcomm.ClusterID, Command: netcomm.CmdScanNetworksResponse}
		res := []netcomm.ThreadInterfaceScanResultStruct{{NetworkName: "MyHome", ExtendedPanId: 1, Channel: 25, ExtendedAddress: make([]byte, 8)}}
		return invokeResponseOf(path, netcomm.ScanNetworksResponse{ThreadScanResults: &res}), true
	}}
	f := netFlow(t, d, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
		o.ThreadNetwork = &ThreadNetwork{OperationalDataset: threadDataset("MyHome")}
	})
	if r, err := f.configureNetworkThread(context.Background()); r != stepSuccess || err != nil {
		t.Fatalf("configureNetworkThread = %v, %v", r, err)
	}
	ev := f.takeData()
	if ev == nil || ev.ScanExtPANIDMatched != nil || ev.ScanChannels != nil || ev.DatasetChannel == nil || *ev.DatasetChannel != 15 {
		t.Fatalf("step data %+v", ev)
	}
}

func TestNetworkThreadFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// A supplied name that contradicts the dataset's (ControllerCommissioningFlow.ts:293-298).
	f := netFlow(t, &netDevice{}, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
		o.ThreadNetwork = &ThreadNetwork{NetworkName: "Other", OperationalDataset: threadDataset("MyHome")}
	})
	if _, err := f.configureNetworkThread(ctx); !errors.Is(err, ErrThreadNetworkNameMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	// No name: no scan; the add refused.
	d := &netDevice{addStatus: netcomm.NetworkCommissioningStatusBoundsExceeded}
	f2 := netFlow(t, d, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
		o.ThreadNetwork = &ThreadNetwork{OperationalDataset: []byte{0x00, 0x03, 0x00, 0x00, 0x0f}}
	})
	_, err := f2.configureNetworkThread(ctx)
	if !errors.Is(err, ErrThreadNetworkSetupFailed) || !strings.Contains(err.Error(), "The device refused the Thread network: status=BoundsExceeded (2)") {
		t.Fatalf("add refused: %v", err)
	}
	if got := fmt.Sprint(d.callsSoFar()); strings.Contains(got, "scan") {
		t.Fatalf("scanned without a name: %s", got)
	}
	// The connect refused.
	d3 := &netDevice{connect: netcomm.NetworkCommissioningStatusAuthFailure}
	f3 := netFlow(t, d3, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
		o.ThreadNetwork = &ThreadNetwork{OperationalDataset: threadDataset("MyHome")}
	})
	if _, err := f3.configureNetworkThread(ctx); !errors.Is(err, ErrThreadNetworkSetupFailed) || !strings.Contains(err.Error(), "did not get onto the Thread network: status=AuthFailure (7), no such network (the device's scan found no Thread network") {
		t.Fatalf("connect refused: %v", err)
	}
	// Already connected after the add.
	d4 := &netDevice{connected: true}
	f4 := netFlow(t, d4, netcomm.FeatureThreadNetworkInterface, func(o *Options) {
		o.ThreadNetwork = &ThreadNetwork{OperationalDataset: threadDataset("MyHome")}
	})
	if r, err := f4.configureNetworkThread(ctx); r != stepSuccess || err != nil || strings.Contains(fmt.Sprint(d4.callsSoFar()), "connect") {
		t.Fatalf("connected on add: %v %v %v", r, err, d4.callsSoFar())
	}
}

func TestResolveThreadNetworkName(t *testing.T) {
	t.Parallel()
	log := discard()
	for _, c := range []struct {
		given   string
		dataset []byte
		want    string
		err     error
	}{
		{"", threadDataset("MyHome"), "MyHome", nil},
		{"MyHome", threadDataset("MyHome"), "MyHome", nil},
		{"Other", threadDataset("MyHome"), "", ErrThreadNetworkNameMismatch},
		{"Given", []byte{0x03, 0x05, 'a'}, "Given", nil},          // undecodable: the given name
		{"", []byte{0x00}, "", nil},                               // truncated header
		{"", []byte{0x03, 0xff, 0x00}, "", nil},                   // truncated extended length
		{"", []byte{0x03, 0xff, 0x00, 0x02, 'h', 'i'}, "hi", nil}, // extended length
		{"Given", []byte{0x00, 0x01, 0x0b}, "Given", nil},         // no name TLV
		// A dataset that walks but does not decode — a one-byte PAN ID
		// TLV (OperationalDataset.ts:123-124) — keeps the given name rather
		// than verify it against the Network Name TLV it carries
		// (resolveThreadNetworkName's catch, ControllerCommissioningFlow.ts:286-291).
		{"Other", append([]byte{0x01, 0x01, 0x0b}, threadDataset("MyHome")...), "Other", nil},
	} {
		got, err := resolveThreadNetworkName(&ThreadNetwork{NetworkName: c.given, OperationalDataset: c.dataset}, log)
		if got != c.want || !errors.Is(err, c.err) {
			t.Errorf("resolve(%q, %x) = %q, %v; want %q, %v", c.given, c.dataset, got, err, c.want, c.err)
		}
	}
}

func TestValidateNetwork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f, _ := newTestFlow(t, (&netDevice{}).handle)
	if _, err := f.validateNetwork(ctx); !errors.Is(err, ErrCommissioning) {
		t.Fatalf("uncollected: %v", err)
	}
	f.data.networkFeatures = []networkFeature{{featureMap: uint32(netcomm.FeatureWiFiNetworkInterface)}}
	f.data.networkStatus = []networkStatus{{networks: []netcomm.NetworkInfoStruct{{NetworkId: []byte("x")}}}}
	if _, err := f.validateNetwork(ctx); !errors.Is(err, ErrWifiOrThreadNetworkCredentialsNotConfigured) {
		t.Fatalf("Wi-Fi device without credentials: %v", err)
	}
	f.opts.WiFiNetwork = &WiFiNetwork{SSID: "lab", Credentials: "secret"}
	if r, err := f.validateNetwork(ctx); r != stepSuccess || err != nil {
		t.Fatalf("with credentials: %v", err)
	}
	f.opts.WiFiNetwork = nil
	f.data.networkStatus[0].networks[0].Connected = true
	if _, err := f.validateNetwork(ctx); err != nil {
		t.Fatalf("connected: %v", err)
	}
	f.data.networkStatus = nil
	f.data.networkFeatures = []networkFeature{{featureMap: uint32(netcomm.FeatureEthernetNetworkInterface)}}
	f.data.networkStatus = []networkStatus{}
	if _, err := f.validateNetwork(ctx); err != nil {
		t.Fatalf("Ethernet: %v", err)
	}
}

func TestNetworkStepsRegistration(t *testing.T) {
	t.Parallel()
	names := func(f *flow) string {
		var out []string
		for _, s := range f.steps {
			if s.number == 16 {
				out = append(out, fmt.Sprintf("%d.%d %s rearm=%v", s.number, s.sub, s.name, s.reArm))
			}
		}
		return strings.Join(out, "; ")
	}
	f, _ := newTestFlow(t, (&netDevice{}).handle)
	if got := names(f); got != "" {
		t.Fatalf("IP without credentials: %s", got)
	}
	f.opts.WiFiNetwork = &WiFiNetwork{SSID: "a", Credentials: "b"}
	f.opts.ThreadNetwork = &ThreadNetwork{OperationalDataset: []byte{1}}
	f.initializeSteps()
	if got := names(f); got != "16.1 NetworkCommissioning.Validate rearm=false; 16.2 NetworkCommissioning.Wifi rearm=true; 16.3 NetworkCommissioning.Thread rearm=true" {
		t.Fatalf("with credentials: %s", got)
	}
	f.opts.WiFiNetwork, f.opts.ThreadNetwork = nil, nil
	f.ble = true
	f.initializeSteps()
	if got := names(f); got != "16.1 NetworkCommissioning.Validate rearm=false" {
		t.Fatalf("BLE: %s", got)
	}
}

func TestChannelDropFallback(t *testing.T) {
	t.Parallel()
	f, _ := newTestFlow(t, (&netDevice{}).handle)
	for _, err := range []error{
		fmt.Errorf("wrapped: %w", btp.ErrDisconnected),
		&exchange.PeerUnresponsiveError{},
		&exchange.PeerMessageMissingError{Timeout: time.Second},
	} {
		if !isChannelDrop(err) {
			t.Errorf("%v is no channel drop", err)
		}
	}
	if isChannelDrop(context.Canceled) {
		t.Error("a cancel is a channel drop")
	}
	if !f.absorbChannelDrop(btp.ErrDisconnected) || f.data.supportsConcurrentConnection == nil || *f.data.supportsConcurrentConnection {
		t.Fatalf("a dropped channel: concurrent %v, want false", f.data.supportsConcurrentConnection)
	}
	if f.absorbChannelDrop(errors.New("spec")) || f.absorbChannelDrop(nil) {
		t.Fatal("an error that is no drop, or none, was taken for one")
	}
	// Non-concurrent: the connect failsafe covers the CASE reconnect too.
	if got := f.connectNetworkFailsafeTime(time.Minute); got != time.Minute+CASEReconnectTimeout {
		t.Fatalf("connectNetworkFailsafeTime = %v", got)
	}
}

// TestFlowRearmsBeforeNetworkStep: a step with reArmFailsafe re-arms
// first (ControllerCommissioningFlow.ts:412-421, step.reArmFailsafe; the
// re-arm is left out there when the previous step's bookkeeping just made
// one, which this test does not reach).
func TestFlowRearmsBeforeNetworkStep(t *testing.T) {
	t.Parallel()
	d := &netDevice{}
	f, _ := newTestFlow(t, d.handle)
	ran := 0
	f.steps = []step{
		{number: 7, sub: 1, name: "GeneralCommissioning.ArmFailsafe", run: func(ctx context.Context) (stepResult, error) { return f.armFailsafe(ctx, 0) }},
		{number: 16, sub: 2, name: "NetworkCommissioning.Wifi", reArm: true, run: func(context.Context) (stepResult, error) { ran++; return stepSuccess, nil }},
	}
	if err := f.execute(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(d.callsSoFar()); got != "[arm arm]" || ran != 1 {
		t.Fatalf("calls %s, ran %d", got, ran)
	}
}

func TestBLERearmInterval(t *testing.T) {
	t.Parallel()
	d := &netDevice{}
	f, clock := newTestFlow(t, d.handle)
	f.ble = true
	ctx := context.Background()
	if _, err := f.armFailsafe(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.ensureFailsafeTimerFor(ctx, time.Second); err != nil {
		t.Fatal(err)
	}
	if !f.armIntervalRunning() {
		t.Fatal("no re-arm timer on BLE")
	}
	before := len(d.callsSoFar())
	clock.Advance(BTPIdleAliveInterval)
	eventually(t, "a periodic ArmFailSafe", func() bool { return len(d.callsSoFar()) > before })
	f.stopArmInterval()
	if f.armIntervalRunning() {
		t.Fatal("re-arm timer still running")
	}
	// Past the cumulative failsafe the timer stops on its own (ControllerCommissioningFlow.ts:983-985).
	f.startArmInterval(ctx)
	clock.Advance(16 * time.Minute)
	eventually(t, "the timer stops", func() bool { return !f.armIntervalRunning() })
}

// TestDecodeNetworksReadsAReportedValueByShape: a reported Networks value is
// decoded by its shape, its constraints unchecked, as matter.js decodes a
// data report. The entry is the one a chip Linux app reports when it finds
// no Ethernet interface: an empty NetworkID, connected
// (connectedhomeip src/platform/Linux/NetworkCommissioningDriver.h:218-240
// at 043d5633). A value of the wrong shape is still refused.
func TestDecodeNetworksReadsAReportedValueByShape(t *testing.T) {
	t.Parallel()
	node := func(t *testing.T, build func(enc *tlv.Encoder)) spec.Node {
		t.Helper()
		enc := tlv.NewEncoder()
		build(enc)
		b, err := enc.Bytes()
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	t.Run("an empty NetworkID", func(t *testing.T) {
		t.Parallel()
		nets, err := decodeNetworks(versiontest.Profile(), node(t, func(enc *tlv.Encoder) {
			enc.StartArray(tlv.AnonymousTag())
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutOctets(tlv.ContextTag(0), nil)
			enc.PutBool(tlv.ContextTag(1), true)
			_ = enc.EndContainer()
			_ = enc.EndContainer()
		}))
		if err != nil {
			t.Fatalf("decodeNetworks: %v", err)
		}
		if len(nets) != 1 || len(nets[0].NetworkId) != 0 || !nets[0].Connected {
			t.Fatalf("networks = %+v, want one connected entry with an empty NetworkID", nets)
		}
	})
	t.Run("a NetworkID longer than 32 bytes and an unknown field", func(t *testing.T) {
		t.Parallel()
		id := bytes.Repeat([]byte{0xA5}, 40)
		nets, err := decodeNetworks(versiontest.Profile(), node(t, func(enc *tlv.Encoder) {
			enc.StartArray(tlv.AnonymousTag())
			enc.StartStruct(tlv.AnonymousTag())
			enc.PutOctets(tlv.ContextTag(0), id)
			enc.PutUint(tlv.ContextTag(9), 7)
			_ = enc.EndContainer()
			_ = enc.EndContainer()
		}))
		if err != nil {
			t.Fatalf("decodeNetworks: %v", err)
		}
		if len(nets) != 1 || !bytes.Equal(nets[0].NetworkId, id) || nets[0].Connected {
			t.Fatalf("networks = %+v, want one unconnected entry with the 40-byte NetworkID", nets)
		}
	})
	t.Run("the wrong shape", func(t *testing.T) {
		t.Parallel()
		for name, build := range map[string]func(enc *tlv.Encoder){
			"not a list": func(enc *tlv.Encoder) { enc.PutUint(tlv.AnonymousTag(), 1) },
			"an entry that is not a struct": func(enc *tlv.Encoder) {
				enc.StartArray(tlv.AnonymousTag())
				enc.PutUint(tlv.AnonymousTag(), 1)
				_ = enc.EndContainer()
			},
			"a null list": func(enc *tlv.Encoder) { enc.PutNull(tlv.AnonymousTag()) },
			"a null entry": func(enc *tlv.Encoder) {
				enc.StartArray(tlv.AnonymousTag())
				enc.PutNull(tlv.AnonymousTag())
				_ = enc.EndContainer()
			},
			"a NetworkID that is not an octet string": func(enc *tlv.Encoder) {
				enc.StartArray(tlv.AnonymousTag())
				enc.StartStruct(tlv.AnonymousTag())
				enc.PutUint(tlv.ContextTag(0), 1)
				_ = enc.EndContainer()
				_ = enc.EndContainer()
			},
		} {
			if nets, err := decodeNetworks(versiontest.Profile(), node(t, build)); err == nil {
				t.Errorf("%s: decoded %+v, want an error", name, nets)
			}
		}
	})
}
