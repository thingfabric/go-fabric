// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/protocol/src/peer/ControllerCommissioningFlow.ts (matter.js) — pin lifts are followed function by function.

package commissioner

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	netcomm "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	"thingfabric.dev/go-fabric/thread"
	"thingfabric.dev/go-fabric/transport/btp"
)

// The network steps of the flow (steps 16 and 17). Mirrors matter.js
// packages/protocol/src/peer/ControllerCommissioningFlow.ts:1638-2071 at
// effbe2151 with its helpers (:941-1134, #scanNetworks :2073-2104) and
// constants (:308, :326-327).

// WiFiNetwork are the credentials of the Wi-Fi network the device is to
// join — matter.js wifiNetwork (ControllerCommissioningFlow.ts:102-105).
type WiFiNetwork struct {
	SSID        string
	Credentials string
}

// ThreadNetwork is the Thread network the device is to join — matter.js
// threadNetwork (ControllerCommissioningFlow.ts:110-113) with the operational dataset as bytes (the
// hex string matter.js takes is the caller's to decode).
type ThreadNetwork struct {
	// NetworkName, when set, must match the dataset's; empty takes the
	// dataset's (resolveThreadNetworkName, ControllerCommissioningFlow.ts:279-302).
	NetworkName string
	// OperationalDataset is the Thread operational dataset (MeshCoP TLVs).
	OperationalDataset []byte
}

// Error kinds of the network steps (ControllerCommissioningFlow.ts:252-270).
var (
	// ErrWifiOrThreadNetworkCredentialsNotConfigured: the device has no
	// Ethernet and no connected network, and no credentials were given
	// (ControllerCommissioningFlow.ts:252).
	ErrWifiOrThreadNetworkCredentialsNotConfigured = errors.New("commissioner: Wi-Fi or Thread network credentials not configured") //nolint:revive,staticcheck // matter.js's class, by name
	// ErrWifiNetworkSetupFailed: the device refused the Wi-Fi network or
	// could not connect to it (ControllerCommissioningFlow.ts:255).
	ErrWifiNetworkSetupFailed = errors.New("commissioner: Wi-Fi network setup failed") //nolint:revive,staticcheck // matter.js's class, by name
	// ErrThreadNetworkSetupFailed: the device refused the Thread network
	// or could not connect to it (ControllerCommissioningFlow.ts:258).
	ErrThreadNetworkSetupFailed = errors.New("commissioner: Thread network setup failed") //nolint:revive,staticcheck // matter.js's class, by name
	// ErrThreadNetworkNameMismatch: the given network name contradicts the
	// dataset's (ControllerCommissioningFlow.ts:270).
	ErrThreadNetworkNameMismatch = errors.New("commissioner: Thread network name mismatch") //nolint:revive,staticcheck // matter.js's class, by name
)

// Timing of the network steps.
const (
	// BTPIdleAliveInterval is the period of the failsafe re-arm on a BLE
	// channel during long actions, which keeps the BTP session alive
	// (BTP_IDLE_ALIVE_INTERVAL, ControllerCommissioningFlow.ts:308).
	BTPIdleAliveInterval = 25 * time.Second
	// MinNetworkScanTimeout and MinNetworkConnectTimeout floor what the device
	// says of a scan's and a connect's length
	// (ControllerCommissioningFlow.ts:326-327).
	MinNetworkScanTimeout    = 60 * time.Second
	MinNetworkConnectTimeout = 60 * time.Second
)

// meshCopNetworkName is the Network Name MeshCoP TLV type (matter.js
// packages/protocol/src/thread/meshcopTlvTypes.ts:18).
const meshCopNetworkName = 3

// threadNetworkNameOf is the Network Name of a Thread operational
// dataset, the whole dataset decoded as OperationalDataset.decode does
// (thread.DecodeDataset; OperationalDataset.ts:53-69 at
// effbe2151): a stream that does not walk and a known TLV of the wrong
// size both fail, and resolveThreadNetworkName then keeps the supplied
// name (ControllerCommissioningFlow.ts:284-291). ok is false without a
// Network Name TLV.
func threadNetworkNameOf(dataset []byte) (name string, ok bool, err error) {
	d, err := thread.DecodeDataset(dataset)
	if err != nil {
		return "", false, err
	}
	if d.NetworkName == nil {
		return "", false, nil
	}
	return *d.NetworkName, true, nil
}

// resolveThreadNetworkName is ControllerCommissioningFlow.ts:272-302. The name
// is what the device's scan is searched for, so a given one that contradicts
// the dataset is an error, and none given is the dataset's. If the dataset
// does not decode there is nothing to compare: the given name goes on, and the
// device judges the dataset.
func resolveThreadNetworkName(t *ThreadNetwork, log *slog.Logger) (string, error) {
	datasetName, has, err := threadNetworkNameOf(t.OperationalDataset)
	if err != nil {
		log.Warn("matter.controller.commissioning.thread_dataset_undecodable", slog.Any("err", err))
		return t.NetworkName, nil
	}
	if t.NetworkName == "" {
		return datasetName, nil
	}
	if has && datasetName != t.NetworkName {
		return "", newError(ErrThreadNetworkNameMismatch, fmt.Sprintf("the Thread network name given is %q, the one in the dataset %q", t.NetworkName, datasetName), nil)
	}
	return t.NetworkName, nil
}

// decodeNetworks decodes a reported Networks attribute value by its shape;
// its constraints are not checked. matter.js decodes an attribute of a
// data report with decodeAttributeValueWithSchema
// (packages/protocol/src/action/client/InputChunk.ts:308-312 at effbe2151),
// which hands the value to the schema's decodeTlv
// (packages/protocol/src/interaction/AttributeDataDecoder.ts:333-335), and
// decodeTlv does not validate (packages/types/src/tlv/TlvSchema.ts:64-66):
// an octet string is read at any length (TlvString.ts:66-81), a field the
// struct does not define is skipped and a missing one is left unset
// (TlvObject.ts:205-251).
// A chip Linux app that finds no Ethernet interface reports one connected
// entry with an empty NetworkID (connectedhomeip
// src/platform/Linux/NetworkCommissioningEthernetDriver.cpp:39-46,
// Linux/NetworkCommissioningDriver.h:218-240 at 043d5633), which the generated
// NetworkInfoStruct decoder, holding NetworkID to 1..32 bytes, refused.
func decodeNetworks(n spec.Node) ([]netcomm.NetworkInfoStruct, error) {
	networksType := spec.Type{Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Kind: spec.KindStruct, Struct: netcomm.NetworkInfoStructDef}}}
	v, err := spec.DecodeValue(networksType, n)
	if err != nil {
		return nil, err
	}
	entries, ok := v.([]any)
	if !ok {
		return nil, errors.New("commissioner: the list is null")
	}
	out := make([]netcomm.NetworkInfoStruct, 0, len(entries))
	for i, e := range entries {
		fields, ok := e.(map[uint32]any)
		if !ok {
			return nil, fmt.Errorf("commissioner: entry %d is null", i)
		}
		var info netcomm.NetworkInfoStruct
		for j := range netcomm.NetworkInfoStructDef.Fields {
			f := &netcomm.NetworkInfoStructDef.Fields[j]
			switch f.Name {
			case "NetworkId":
				info.NetworkId, _ = fields[f.ID].([]byte)
			case "Connected":
				info.Connected, _ = fields[f.ID].(bool)
			}
		}
		out = append(out, info)
	}
	return out, nil
}

// rootNetwork is what was collected of the root endpoint's network: the
// features and the networks (ControllerCommissioningFlow.ts:1703-1708).
func (f *flow) rootNetwork() (featureMap uint32, networks []netcomm.NetworkInfoStruct) {
	for _, n := range f.data.networkFeatures {
		if n.endpoint == rootEndpoint {
			featureMap = n.featureMap
			break
		}
	}
	for _, n := range f.data.networkStatus {
		if n.endpoint == rootEndpoint {
			networks = n.networks
			break
		}
	}
	return featureMap, networks
}

func (f *flow) concurrentNotFalse() bool {
	return f.data.supportsConcurrentConnection == nil || *f.data.supportsConcurrentConnection
}

// validateNetwork is step 16.1 (#validateNetwork, ControllerCommissioningFlow.ts:1651-1689): without
// Wi-Fi or Thread credentials, a device with neither an Ethernet
// interface (or no NetworkCommissioning at all) nor a connected network
// cannot be commissioned.
func (f *flow) validateNetwork(context.Context) (stepResult, error) {
	if f.data.networkFeatures == nil || f.data.networkStatus == nil {
		return 0, newError(ErrCommissioning, "internal error: the network features and the network status of the device were not read", nil)
	}
	wifi := f.opts.WiFiNetwork
	tn := f.opts.ThreadNetwork
	if (wifi == nil || wifi.SSID == "" || wifi.Credentials == "") && (tn == nil || len(tn.OperationalDataset) == 0) {
		anyEthernet := len(f.data.networkFeatures) == 0
		for _, n := range f.data.networkFeatures {
			if n.featureMap&uint32(netcomm.FeatureEthernetNetworkInterface) != 0 {
				anyEthernet = true
			}
		}
		anyConnected := len(f.data.networkStatus) == 0
		for _, s := range f.data.networkStatus {
			for _, n := range s.networks {
				if n.Connected {
					anyConnected = true
				}
			}
		}
		if !anyEthernet && !anyConnected {
			return 0, newError(ErrWifiOrThreadNetworkCredentialsNotConfigured, "The device has neither Ethernet nor a network yet, and there are no Wi-Fi or Thread credentials to give it.", nil)
		}
	}
	return stepSuccess, nil
}

// networkTimeouts reads ScanMaxTimeSeconds and ConnectMaxTimeSeconds, each
// floored at 60 s (ControllerCommissioningFlow.ts:1736-1749, :1924-1937).
func (f *flow) networkTimeouts(ctx context.Context) (scan, connect time.Duration, err error) {
	v, ok, err := f.readValues(ctx, rootAttr(netcomm.ClusterID, netcomm.AttrScanMaxTimeSeconds), rootAttr(netcomm.ClusterID, netcomm.AttrConnectMaxTimeSeconds))
	if err != nil {
		return 0, 0, err
	}
	seconds := func(i int) time.Duration {
		if !ok[i] {
			return 0
		}
		s, err := spec.DecodeUint[uint8](8)(v[i])
		if err != nil {
			return 0
		}
		return time.Duration(s) * time.Second
	}
	return max(seconds(0), MinNetworkScanTimeout), max(seconds(1), MinNetworkConnectTimeout), nil
}

// statusText is NetworkCommissioningStatus[status] with the number.
func statusText(s netcomm.NetworkCommissioningStatusEnum) string {
	return fmt.Sprintf("%s (%d)", enumName(netcomm.NetworkCommissioningStatusEnumDef, uint64(s)), s)
}

// scanHintSuffix is the hint matter.js appends to a setup failure.
func scanHintSuffix(hint string) string {
	if hint == "" {
		return ""
	}
	return " (" + hint + " - verify network name and availability)"
}

// configureNetworkWifi is step 16.2 (#configureNetworkWifi, ControllerCommissioningFlow.ts:1691-1870):
// skipped without credentials, without the root's Wi-Fi feature, or when
// the root's first network is connected already; the scan for the SSID
// on a concurrent device, its failures only a hint; the failsafe armed for
// the connect and the CASE reconnect; AddOrUpdateWiFiNetwork with the
// breadcrumb, the network then read back by its index; ConnectNetwork
// unless it is connected. A dropped channel ends the step successfully
// and the flow goes on as non-concurrent.
func (f *flow) configureNetworkWifi(ctx context.Context) (stepResult, error) {
	wifi := f.opts.WiFiNetwork
	if wifi == nil {
		return stepSkipped, nil
	}
	if f.data.networkFeatures != nil && f.data.networkStatus != nil {
		fm, nets := f.rootNetwork()
		if fm&uint32(netcomm.FeatureWiFiNetworkInterface) == 0 {
			f.log.DebugContext(ctx, "matter.controller.commissioning.no_wifi_interface")
			return stepSkipped, nil
		}
		if len(nets) > 0 && nets[0].Connected {
			f.log.DebugContext(ctx, "matter.controller.commissioning.wifi_already_connected")
			f.data.successfullyConnected = true
			return stepSkipped, nil
		}
	}
	scanMax, connectMax, err := f.networkTimeouts(ctx)
	if err != nil {
		return 0, err
	}
	hint := ""
	if f.concurrentNotFalse() {
		bc := f.nextBreadcrumb()
		scan, why, err := f.scanNetworks(ctx, netcomm.ScanNetworksRequest{Ssid: &spec.Nullable[[]byte]{Value: []byte(wifi.SSID)}, Breadcrumb: &bc}, scanMax)
		switch {
		case err != nil:
			return 0, err
		case scan == nil:
			hint = "scan failed: " + why
		case scan.NetworkingStatus != netcomm.NetworkCommissioningStatusSuccess:
			hint = "scan failed: status=" + statusText(scan.NetworkingStatus) + debugSuffix(", ", scan.DebugText)
		case scan.WiFiScanResults == nil || len(*scan.WiFiScanResults) == 0:
			hint = "the device's scan did not find the network"
		}
		if scan != nil {
			n := 0
			if scan.WiFiScanResults != nil {
				n = len(*scan.WiFiScanResults)
			}
			// The scan names the SSID, so a result is the network.
			matched := scan.NetworkingStatus == netcomm.NetworkCommissioningStatusSuccess && n > 0
			f.noteScan(scan.NetworkingStatus, n, &matched)
		}
		if hint != "" {
			f.log.WarnContext(ctx, "matter.controller.commissioning.wifi_scan", slog.String("ssid", wifi.SSID), slog.String("hint", hint))
		}
	}
	if err := f.ensureFailsafeTimerFor(ctx, f.connectNetworkFailsafeTime(connectMax)); err != nil {
		return 0, err
	}
	network, err := f.addWiFiNetwork(ctx, wifi, hint)
	if f.absorbChannelDrop(err) {
		return stepSuccess, nil
	}
	if err != nil {
		return 0, err
	}
	if network.Connected {
		f.data.successfullyConnected = true
		return stepSuccess, nil
	}
	conn, dropped, err := f.invokeConnectNetwork(ctx, network.NetworkId, connectMax)
	if err != nil {
		return 0, err
	}
	if dropped {
		return stepSuccess, nil
	}
	if conn.NetworkingStatus != netcomm.NetworkCommissioningStatusSuccess {
		return 0, newError(ErrWifiNetworkSetupFailed, "The device did not get onto the Wi-Fi network \""+wifi.SSID+"\""+debugSuffix(": ", conn.DebugText)+scanHintSuffix(hint), nil)
	}
	f.data.successfullyConnected = true
	return stepSuccess, nil
}

// configureNetworkThread is step 16.3 (#configureNetworkThread,
// ControllerCommissioningFlow.ts:1872-2072): skipped once a network connected, without a dataset,
// without the root's Thread feature, or when the root's first network is
// connected; the network name resolved; the scan when a name is known on
// a concurrent device, its failures only a hint;
// AddOrUpdateThreadNetwork, the network read back, ConnectNetwork.
func (f *flow) configureNetworkThread(ctx context.Context) (stepResult, error) {
	if f.data.successfullyConnected {
		f.log.InfoContext(ctx, "matter.controller.commissioning.thread_skipped_connected")
		return stepSkipped, nil
	}
	tn := f.opts.ThreadNetwork
	if tn == nil {
		return stepSkipped, nil
	}
	if f.data.networkFeatures != nil && f.data.networkStatus != nil {
		fm, nets := f.rootNetwork()
		if fm&uint32(netcomm.FeatureThreadNetworkInterface) == 0 {
			f.log.DebugContext(ctx, "matter.controller.commissioning.no_thread_interface")
			return stepSkipped, nil
		}
		if len(nets) > 0 && nets[0].Connected {
			f.log.DebugContext(ctx, "matter.controller.commissioning.thread_already_connected")
			return stepSkipped, nil
		}
	}
	name, err := resolveThreadNetworkName(tn, f.log)
	if err != nil {
		return 0, err
	}
	scanMax, connectMax, err := f.networkTimeouts(ctx)
	if err != nil {
		return 0, err
	}
	// A dataset that does not decode was logged by the name resolution
	// and is compared by name only.
	ds, _ := thread.DecodeDataset(tn.OperationalDataset)
	hint, err := f.threadScanHint(ctx, name, ds, scanMax)
	if err != nil {
		return 0, err
	}
	if err := f.ensureFailsafeTimerFor(ctx, f.connectNetworkFailsafeTime(connectMax)); err != nil {
		return 0, err
	}
	network, err := f.addThreadNetwork(ctx, tn.OperationalDataset, hint)
	if f.absorbChannelDrop(err) {
		return stepSuccess, nil
	}
	if err != nil {
		return 0, err
	}
	if network.Connected {
		return stepSuccess, nil
	}
	conn, dropped, err := f.invokeConnectNetwork(ctx, network.NetworkId, connectMax)
	if err != nil {
		return 0, err
	}
	if dropped {
		return stepSuccess, nil
	}
	if conn.NetworkingStatus != netcomm.NetworkCommissioningStatusSuccess {
		return 0, newError(ErrThreadNetworkSetupFailed, "The device did not get onto the Thread network: status="+statusText(conn.NetworkingStatus)+debugSuffix(", ", conn.DebugText)+scanHintSuffix(hint), nil)
	}
	return stepSuccess, nil
}

// threadScanHint is the Thread scan of ControllerCommissioningFlow.ts:
// 1935-1970 at effbe2151: only with a network
// name on a concurrent device; its failures, and a scan without the
// network, are a hint. matter.js compares the scan results by network
// name only (ControllerCommissioningFlow.ts:1957-1958 at effbe2151);
// beside it, the module's own diagnosis compares them with the dataset ds
// (nil when it did not decode) by Extended PAN ID and channel
// (datasetScan), and a network found on another channel is a hint too.
func (f *flow) threadScanHint(ctx context.Context, name string, ds *thread.OperationalDataset, scanMax time.Duration) (string, error) {
	if name == "" {
		f.log.InfoContext(ctx, "matter.controller.commissioning.thread_scan_skipped", slog.String("reason", "no network name"))
		return "", nil
	}
	if !f.concurrentNotFalse() {
		return "", nil
	}
	bc := f.nextBreadcrumb()
	scan, why, err := f.scanNetworks(ctx, netcomm.ScanNetworksRequest{Breadcrumb: &bc}, scanMax)
	hint := ""
	switch {
	case err != nil:
		return "", err
	case scan == nil:
		hint = "scan failed: " + why
	case scan.NetworkingStatus != netcomm.NetworkCommissioningStatusSuccess:
		hint = "scan failed: status=" + statusText(scan.NetworkingStatus) + debugSuffix(", ", scan.DebugText)
	case scan.ThreadScanResults == nil || len(*scan.ThreadScanResults) == 0:
		hint = "the device's scan found no Thread network"
	default:
		found := false
		for _, r := range *scan.ThreadScanResults {
			if r.NetworkName == name {
				found = true
			}
		}
		if !found {
			hint = "the device's scan did not find \"" + name + "\""
		}
		c := datasetScan(*scan.ThreadScanResults, ds)
		f.noteScanDataset(c)
		switch {
		case c.matched == nil:
		case !*c.matched && found:
			hint = "network \"" + name + "\" found in scan results, but not with the dataset's Extended PAN ID"
		case c.moved():
			hint = joinHint(hint, "network found on channel "+channelList(c.channels)+", dataset says "+strconv.Itoa(int(*c.datasetChannel)))
		}
	}
	if scan != nil {
		n, matched := 0, false
		if scan.ThreadScanResults != nil {
			n = len(*scan.ThreadScanResults)
			for _, r := range *scan.ThreadScanResults {
				matched = matched || r.NetworkName == name
			}
		}
		f.noteScan(scan.NetworkingStatus, n, &matched)
	}
	if hint != "" {
		f.log.WarnContext(ctx, "matter.controller.commissioning.thread_scan", slog.String("network_name", name), slog.String("hint", hint))
	}
	return hint, nil
}

// datasetScanComparison is a Thread scan compared with the dataset to be
// provisioned (StepData.DatasetChannel, ScanExtPANIDMatched,
// ScanChannels).
type datasetScanComparison struct {
	datasetChannel *uint16
	// matched is whether a result carries the dataset's Extended PAN ID,
	// nil when the dataset carries none; channels are those results'
	// channels, each once, in scan order.
	matched  *bool
	channels []uint16
}

// moved reports whether the dataset's network was found, but not on the
// dataset's channel: the network moved channel, the dataset is stale.
func (c datasetScanComparison) moved() bool {
	return c.matched != nil && *c.matched && c.datasetChannel != nil && !slices.Contains(c.channels, *c.datasetChannel)
}

// datasetScan compares Thread scan results with the dataset ds by
// Extended PAN ID and channel. A scan result carries the Extended PAN ID
// as a uint64 the device reads big-endian from the eight bytes
// (connectedhomeip src/platform/OpenThread/GenericThreadStackManagerImpl_OpenThread.hpp:668
// at 043d5633, Encoding::BigEndian::Get64 of mExtendedPanId; this module's
// Thread server encodes it the same, cluster/core/network_commissioning_thread.go
// scanResult); a dataset without an eight-byte Extended PAN ID is not
// compared.
func datasetScan(results []netcomm.ThreadInterfaceScanResultStruct, ds *thread.OperationalDataset) datasetScanComparison {
	var c datasetScanComparison
	if ds == nil {
		return c
	}
	c.datasetChannel = ds.Channel
	if len(ds.ExtPANID) != thread.ExtPANIDLen {
		return c
	}
	xp := binary.BigEndian.Uint64(ds.ExtPANID)
	matched := false
	for _, r := range results {
		if r.ExtendedPanId != xp {
			continue
		}
		matched = true
		if !slices.Contains(c.channels, r.Channel) {
			c.channels = append(c.channels, r.Channel)
		}
	}
	c.matched = &matched
	return c
}

// channelList is channels as "25" or "25, 26".
func channelList(channels []uint16) string {
	s := make([]string, len(channels))
	for i, ch := range channels {
		s[i] = strconv.Itoa(int(ch))
	}
	return strings.Join(s, ", ")
}

// joinHint appends b to the hint a.
func joinHint(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

func debugSuffix(sep string, text *string) string {
	if text == nil || *text == "" {
		return ""
	}
	return sep + deviceText(*text)
}

// addWiFiNetwork adds the network to the device and reads it back by the index
// the device gave it. hint, what the scan found, goes into a refusal's text.
func (f *flow) addWiFiNetwork(ctx context.Context, wifi *WiFiNetwork, hint string) (netcomm.NetworkInfoStruct, error) {
	bc := f.nextBreadcrumb()
	res, err := f.invoke(ctx, netcomm.AddOrUpdateWiFiNetworkRequest{Ssid: []byte(wifi.SSID), Credentials: []byte(wifi.Credentials), Breadcrumb: &bc}, true)
	if err != nil {
		return netcomm.NetworkInfoStruct{}, err
	}
	var resp netcomm.NetworkConfigResponse
	if err := response(res, "NetworkConfigResponse", resp.DecodeTLV); err != nil {
		return netcomm.NetworkInfoStruct{}, err
	}
	f.noteNetwork(netcomm.CmdAddOrUpdateWiFiNetwork, resp.NetworkingStatus, nil, resp.DebugText)
	if resp.NetworkingStatus != netcomm.NetworkCommissioningStatusSuccess {
		return netcomm.NetworkInfoStruct{}, newError(ErrWifiNetworkSetupFailed, "The device refused the Wi-Fi network \""+wifi.SSID+"\""+debugSuffix(": ", resp.DebugText)+scanHintSuffix(hint), nil)
	}
	if resp.NetworkIndex == nil {
		return netcomm.NetworkInfoStruct{}, newError(ErrWifiNetworkSetupFailed, "The device's answer has no network index", nil)
	}
	return f.networkAt(ctx, *resp.NetworkIndex, ErrWifiNetworkSetupFailed)
}

// addThreadNetwork is [flow.addWiFiNetwork] for a Thread dataset.
func (f *flow) addThreadNetwork(ctx context.Context, dataset []byte, hint string) (netcomm.NetworkInfoStruct, error) {
	bc := f.nextBreadcrumb()
	res, err := f.invoke(ctx, netcomm.AddOrUpdateThreadNetworkRequest{OperationalDataset: dataset, Breadcrumb: &bc}, true)
	if err != nil {
		return netcomm.NetworkInfoStruct{}, err
	}
	var resp netcomm.NetworkConfigResponse
	if err := response(res, "NetworkConfigResponse", resp.DecodeTLV); err != nil {
		return netcomm.NetworkInfoStruct{}, err
	}
	f.noteNetwork(netcomm.CmdAddOrUpdateThreadNetwork, resp.NetworkingStatus, nil, resp.DebugText)
	if resp.NetworkingStatus != netcomm.NetworkCommissioningStatusSuccess {
		return netcomm.NetworkInfoStruct{}, newError(ErrThreadNetworkSetupFailed, "The device refused the Thread network: status="+statusText(resp.NetworkingStatus)+debugSuffix(", ", resp.DebugText)+scanHintSuffix(hint), nil)
	}
	if resp.NetworkIndex == nil {
		return netcomm.NetworkInfoStruct{}, newError(ErrThreadNetworkSetupFailed, "The device's answer has no network index", nil)
	}
	return f.networkAt(ctx, *resp.NetworkIndex, ErrThreadNetworkSetupFailed)
}

// networkAt reads the root's Networks and returns the entry at index
// (ControllerCommissioningFlow.ts:1813-1825, :2011-2025).
func (f *flow) networkAt(ctx context.Context, index uint8, kind error) (netcomm.NetworkInfoStruct, error) {
	v, ok, err := f.readValues(ctx, rootAttr(netcomm.ClusterID, netcomm.AttrNetworks))
	if err != nil {
		return netcomm.NetworkInfoStruct{}, err
	}
	var nets []netcomm.NetworkInfoStruct
	if ok[0] {
		if nets, err = decodeNetworks(v[0]); err != nil {
			return netcomm.NetworkInfoStruct{}, fmt.Errorf("%w: Networks: %w", errUnexpectedResponse, err)
		}
	}
	if int(index) >= len(nets) {
		return netcomm.NetworkInfoStruct{}, newError(kind, fmt.Sprintf("The device does not list a network %d, though it gave that index", index), nil)
	}
	return nets[index], nil
}

// scanNetworks is #scanNetworks (ControllerCommissioningFlow.ts:2073-2104):
// the failsafe armed for the
// scan, ScanNetworks with the scan time as processing time. A refusal
// with a status, a missing response or none in time is no failure: the
// reason is returned instead of the response. Any other error is.
func (f *flow) scanNetworks(ctx context.Context, req netcomm.ScanNetworksRequest, scanTime time.Duration) (*netcomm.ScanNetworksResponse, string, error) {
	if err := f.ensureFailsafeTimerFor(ctx, scanTime); err != nil {
		return nil, "", err
	}
	res, err := f.invokeWith(ctx, req, interaction.InvokeOptions{ExpectedProcessingTime: scanTime})
	if err != nil {
		var se *interaction.StatusError
		var pm *exchange.PeerMessageMissingError
		if errors.As(err, &se) || errors.As(err, &pm) {
			return nil, err.Error(), nil
		}
		return nil, "", err
	}
	if !res.HasFields {
		return nil, "no ScanNetworksResponse received", nil
	}
	var resp netcomm.ScanNetworksResponse
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return nil, "", fmt.Errorf("%w: ScanNetworksResponse: %w", errUnexpectedResponse, err)
	}
	return &resp, "", nil
}

// invokeConnectNetwork is #invokeConnectNetwork (ControllerCommissioningFlow.ts:1108-1134): the failsafe
// armed, ConnectNetwork with the breadcrumb and the connect time as
// processing time; a dropped channel is reported, not an error.
func (f *flow) invokeConnectNetwork(ctx context.Context, networkID []byte, connectMax time.Duration) (netcomm.ConnectNetworkResponse, bool, error) {
	if err := f.ensureFailsafeTimerFor(ctx, f.connectNetworkFailsafeTime(connectMax)); err != nil {
		return netcomm.ConnectNetworkResponse{}, false, err
	}
	resp, err := f.connectNetwork(ctx, networkID, connectMax)
	if f.absorbChannelDrop(err) {
		return resp, true, nil
	}
	return resp, false, err
}

// connectNetwork sends ConnectNetwork and decodes its response.
func (f *flow) connectNetwork(ctx context.Context, networkID []byte, connectMax time.Duration) (netcomm.ConnectNetworkResponse, error) {
	bc := f.nextBreadcrumb()
	res, err := f.invokeWith(ctx, netcomm.ConnectNetworkRequest{NetworkId: networkID, Breadcrumb: &bc}, interaction.InvokeOptions{ExpectedProcessingTime: connectMax})
	if err != nil {
		return netcomm.ConnectNetworkResponse{}, err
	}
	var resp netcomm.ConnectNetworkResponse
	if err := response(res, "ConnectNetworkResponse", resp.DecodeTLV); err != nil {
		return netcomm.ConnectNetworkResponse{}, err
	}
	var errorValue *int32
	if !resp.ErrorValue.Null {
		v := resp.ErrorValue.Value
		errorValue = &v
	}
	f.noteNetwork(netcomm.CmdConnectNetwork, resp.NetworkingStatus, errorValue, resp.DebugText)
	return resp, nil
}

// connectNetworkFailsafeTime is #connectNetworkFailsafeTime (ControllerCommissioningFlow.ts:1003-1025):
// on BLE, or for a device that declared itself non-concurrent, the
// failsafe covers the connect and the CASE reconnect, at least the
// default failsafe; else the connect time.
func (f *flow) connectNetworkFailsafeTime(connectMax time.Duration) time.Duration {
	if f.ble || !f.concurrentNotFalse() {
		return max(connectMax+CASEReconnectTimeout, f.defaultFailSafe)
	}
	return connectMax
}

// isChannelDrop is #isCommissioningChannelDrop (ControllerCommissioningFlow.ts:1027-1056): the BLE
// channel gone, or the peer unresponsive (a missing response counts).
func isChannelDrop(err error) bool {
	var pu *exchange.PeerUnresponsiveError
	var pm *exchange.PeerMessageMissingError
	return errors.Is(err, btp.ErrDisconnected) || errors.As(err, &pu) || errors.As(err, &pm)
}

// handleChannelDrop is ControllerCommissioningFlow.ts:1058-1071: no re-arm
// goes over a lost channel, and the reconnect is a non-concurrent device's.
func (f *flow) handleChannelDrop(err error) {
	f.log.Warn("matter.controller.commissioning.channel_dropped", slog.Any("err", err))
	concurrent := false
	f.data.supportsConcurrentConnection = &concurrent
	f.stopArmInterval()
}

// absorbChannelDrop reports whether err is the loss of the commissioning
// channel in a step that brings the device onto its network. The device then
// counts as one that left for that network: the step has succeeded, and the
// flow goes on as with a non-concurrent device
// (ControllerCommissioningFlow.ts:1085-1096 at effbe2151,
// #withCommissioningChannelDropFallback).
func (f *flow) absorbChannelDrop(err error) bool {
	if err == nil || !isChannelDrop(err) {
		return false
	}
	f.handleChannelDrop(err)
	return true
}

// armInterval is the BLE re-arm timer (#armFailsafeInterval, ControllerCommissioningFlow.ts:951-988):
// every period the failsafe is re-armed for the larger of the default
// failsafe and what is left, while the PASE session lives and the
// cumulative failsafe has room. The JCM consent wait runs it on IP too
// (keepFailsafeArmed).
//
// Beyond matter.js (review II, R2-P6-fsm-1860, Fable read F5, F6): the
// period is BTPIdleAliveInterval, or half the default failsafe when that
// is shorter, so a short FailSafeExpiryLengthSeconds does not lapse
// between two re-arms; each re-arm runs on a context [flow.stopArmInterval]
// cancels, and stopArmInterval awaits a re-arm in flight, so none
// overlaps the expiry after a failure or a cancel (expireFailsafe
// detaches the timer and awaits or cancels the re-arm) or outlives the consent
// wait; and the timer that ends on its own — the cumulative limit, a closed session, a failed re-arm —
// says why on lapsed, once. matter.js sends each periodic re-arm with the
// caller's abort signal (#requestAbort, ControllerCommissioningFlow.ts:971
// → :892 → :544 at effbe2151); a re-arm here runs on the interval's own
// context, so one can still leave between the caller's cancel and the
// step's return, but never behind the expiry, which cancels and awaits it
// first (awaitArmInterval).
type armInterval struct {
	timer    clock.Timer
	stopped  bool
	cancel   context.CancelFunc
	inflight sync.WaitGroup
	// lapsed receives the cause once when the timer ends on its own.
	lapsed chan error
}

func (f *flow) armIntervalRunning() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.armTimer != nil && !f.armTimer.stopped
}

// currentArmInterval is the running timer, nil for none.
func (f *flow) currentArmInterval() *armInterval {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.armTimer == nil || f.armTimer.stopped {
		return nil
	}
	return f.armTimer
}

// detachArmInterval stops the timer — no further period — and returns
// it with a re-arm that may be in flight, nil for none: matter.js
// #expireFailsafe stopping #armFailsafeInterval
// (packages/protocol/src/peer/ControllerCommissioningFlow.ts:1154-1155 at
// effbe2151). The caller awaits the re-arm (awaitArmInterval) or cancels
// it (cancelArmInterval).
func (f *flow) detachArmInterval() *armInterval {
	f.mu.Lock()
	defer f.mu.Unlock()
	ai := f.armTimer
	if ai != nil {
		ai.stopped = true
		ai.timer.Stop()
		f.armTimer = nil
	}
	return ai
}

// awaitArmInterval awaits a re-arm of ai in flight without cancelling it,
// bounded by ctx — `await this.#periodicArm` (ControllerCommissioningFlow.ts:1163 at effbe2151), so the
// re-arm cannot arm the fail-safe again behind the expiry. ctx ending
// cancels it.
func awaitArmInterval(ctx context.Context, ai *armInterval) {
	if ai == nil {
		return
	}
	settled := make(chan struct{})
	go func() {
		ai.inflight.Wait()
		close(settled)
	}()
	select {
	case <-settled:
	case <-ctx.Done():
	}
	ai.cancel()
	<-settled
}

// cancelArmInterval cancels a re-arm of ai in flight and waits for it to
// return: nothing is sent after it, so nothing waits for its answer.
func cancelArmInterval(ai *armInterval) {
	if ai == nil {
		return
	}
	ai.cancel()
	ai.inflight.Wait()
}

// stopArmInterval stops the timer, cancels a re-arm in flight and waits
// for it to return.
func (f *flow) stopArmInterval() {
	f.mu.Lock()
	ai := f.armTimer
	if ai != nil {
		ai.stopped = true
		ai.timer.Stop()
		ai.cancel()
		f.armTimer = nil
	}
	f.mu.Unlock()
	if ai != nil {
		ai.inflight.Wait()
	}
}

// startArmInterval (re)starts the timer (ControllerCommissioningFlow.ts:952-988) and returns it.
func (f *flow) startArmInterval(ctx context.Context) *armInterval {
	f.stopArmInterval()
	actx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ai := &armInterval{cancel: cancel, lapsed: make(chan error, 1)}
	f.mu.Lock()
	f.armTimer = ai
	f.scheduleArm(actx, ai)
	f.mu.Unlock()
	return ai
}

// armPeriod is the re-arm period: BTPIdleAliveInterval, or half the
// default failsafe when that is shorter (F5).
func (f *flow) armPeriod() time.Duration {
	if half := f.defaultFailSafe / 2; half > 0 && half < BTPIdleAliveInterval {
		return half
	}
	return BTPIdleAliveInterval
}

// endArmInterval ends ai on its own, with cause on lapsed — unless it was
// stopped already.
func (f *flow) endArmInterval(ai *armInterval, cause error) {
	f.mu.Lock()
	if ai.stopped || f.armTimer != ai {
		f.mu.Unlock()
		return
	}
	ai.stopped = true
	ai.timer.Stop()
	ai.cancel()
	f.armTimer = nil
	f.mu.Unlock()
	ai.lapsed <- cause
}

// scheduleArm arms the next period; f.mu is held.
func (f *flow) scheduleArm(ctx context.Context, ai *armInterval) {
	ai.timer = f.c.cfg.Clock.AfterFunc(f.armPeriod(), func() {
		f.mu.Lock()
		if ai.stopped || f.armTimer != ai {
			f.mu.Unlock()
			return
		}
		ia := f.ia
		expiry := f.commissioningExpiry
		f.mu.Unlock()
		if s := ia.Session(); s != nil && s.IsClosed() {
			f.log.DebugContext(ctx, "matter.controller.commissioning.rearm_skipped", slog.String("reason", "session closed"))
			f.endArmInterval(ai, exchange.ErrSessionClosed)
			return
		}
		now := f.now()
		if expiry.IsZero() || !now.Before(expiry) {
			msg := "Commissioning time exceeds the maximum timeframe"
			if i := f.data.basicCommissioningInfo; i != nil && i.MaxCumulativeFailsafeSeconds != 0 {
				msg += fmt.Sprintf(" of %ds", i.MaxCumulativeFailsafeSeconds)
			}
			f.endArmInterval(ai, newError(ErrCommissioningTimeout, msg, nil))
			return
		}
		f.log.DebugContext(ctx, "matter.controller.commissioning.rearm_periodic", slog.Duration("left", expiry.Sub(now)))
		// The next period is armed now; the re-arm runs beside the step.
		f.mu.Lock()
		if ai.stopped || f.armTimer != ai {
			f.mu.Unlock()
			return
		}
		f.scheduleArm(ctx, ai)
		ai.inflight.Add(1)
		f.mu.Unlock()
		_, err := f.armFailsafe(ctx, max(f.defaultFailSafe, f.failSafeTimeLeft()))
		ai.inflight.Done()
		if err != nil && ctx.Err() == nil {
			f.log.WarnContext(ctx, "matter.controller.commissioning.rearm_periodic_failed", slog.Any("err", err))
			f.endArmInterval(ai, err)
		}
	})
}
