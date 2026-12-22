// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"encoding/hex"
	"strconv"

	"thingfabric.dev/go-fabric/cluster/core"
	admdef "thingfabric.dev/go-fabric/cluster/spec/administratorcommissioning"
	gencommdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	netcommdef "thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// commandKey names a command of the root's commissioning clusters.
type commandKey struct {
	cluster datatype.ClusterID
	command datatype.CommandID
}

// commandNames are the commissioning commands a device-side report
// records, by the names the classifier reads.
var commandNames = map[commandKey]string{
	{gencommdef.ClusterID, gencommdef.CmdArmFailSafe}:               "ArmFailSafe",
	{gencommdef.ClusterID, gencommdef.CmdSetRegulatoryConfig}:       "SetRegulatoryConfig",
	{gencommdef.ClusterID, gencommdef.CmdCommissioningComplete}:     "CommissioningComplete",
	{gencommdef.ClusterID, gencommdef.CmdSetTcAcknowledgements}:     "SetTCAcknowledgements",
	{opcredsdef.ClusterID, opcredsdef.CmdAttestationRequest}:        "AttestationRequest",
	{opcredsdef.ClusterID, opcredsdef.CmdCertificateChainRequest}:   "CertificateChainRequest",
	{opcredsdef.ClusterID, opcredsdef.CmdCsrRequest}:                "CSRRequest",
	{opcredsdef.ClusterID, opcredsdef.CmdAddNoc}:                    "AddNOC",
	{opcredsdef.ClusterID, opcredsdef.CmdUpdateNoc}:                 "UpdateNOC",
	{opcredsdef.ClusterID, opcredsdef.CmdUpdateFabricLabel}:         "UpdateFabricLabel",
	{opcredsdef.ClusterID, opcredsdef.CmdRemoveFabric}:              "RemoveFabric",
	{opcredsdef.ClusterID, opcredsdef.CmdAddTrustedRootCertificate}: "AddTrustedRootCertificate",
	{netcommdef.ClusterID, netcommdef.CmdScanNetworks}:              "ScanNetworks",
	{netcommdef.ClusterID, netcommdef.CmdAddOrUpdateWiFiNetwork}:    "AddOrUpdateWiFiNetwork",
	{netcommdef.ClusterID, netcommdef.CmdAddOrUpdateThreadNetwork}:  "AddOrUpdateThreadNetwork",
	{netcommdef.ClusterID, netcommdef.CmdRemoveNetwork}:             "RemoveNetwork",
	{netcommdef.ClusterID, netcommdef.CmdConnectNetwork}:            "ConnectNetwork",
	{netcommdef.ClusterID, netcommdef.CmdReorderNetwork}:            "ReorderNetwork",
	{admdef.ClusterID, admdef.CmdOpenCommissioningWindow}:           "OpenCommissioningWindow",
	{admdef.ClusterID, admdef.CmdOpenBasicCommissioningWindow}:      "OpenBasicCommissioningWindow",
	{admdef.ClusterID, admdef.CmdRevokeCommissioning}:               "RevokeCommissioning",
}

// commandOf is the record of an answered commissioning command: its name
// and answer, and of the request only scalars that are no secret
// (notes/reads/2026-12-14-fact-pairing-report-node.md §5: of AddNOC the
// AdminVendorID, the lengths and whether an ICAC came; of
// AddOrUpdateWiFiNetwork the SSID and the credential's length; of
// OpenCommissioningWindow nothing — its verifier and salt never). secrets
// receives the request's secret values so the capture scrubs them from
// every log line: the Wi-Fi credentials. fabric is AddNOC's new fabric
// index, 0 for every other command.
func commandOf(e pairsignal.Event, secrets func(...string)) (cmd diagreport.Command, fabric uint8, ok bool) {
	name, ok := commandNames[commandKey{datatype.ClusterID(e.Cluster), datatype.CommandID(e.Command)}]
	if !ok {
		return diagreport.Command{}, 0, false
	}
	cmd = diagreport.Command{At: e.At, Name: name, PASE: e.PASE, IMStatus: e.Status, Code: e.ClusterCode, FabricIndex: e.FabricIndex}
	code := func(v uint8) { cmd.Code = &v }
	switch r := e.Fields; name {
	case "ArmFailSafe":
		if req, ok := specserver.RequestOf[gencommdef.ArmFailSafeRequest](r); ok {
			s := req.ExpiryLengthSeconds
			cmd.ExpirySeconds = &s
		}
	case "AddNOC":
		if req, ok := specserver.RequestOf[opcredsdef.AddNocRequest](r); ok {
			v := uint16(req.AdminVendorId)
			icac := req.IcacValue != nil && len(*req.IcacValue) > 0
			cmd.AdminVendorID, cmd.ICAC, cmd.NOCBytes = &v, &icac, len(req.NocValue)
		}
	case "AddOrUpdateWiFiNetwork":
		if req, ok := specserver.RequestOf[netcommdef.AddOrUpdateWiFiNetworkRequest](r); ok {
			n := len(req.Credentials)
			cmd.SSID, cmd.CredentialBytes = string(req.Ssid), &n
			if n > 0 {
				secrets(credentialForms(req.Credentials)...)
			}
		}
	}
	switch resp := e.Response; resp.(type) {
	case nil:
	default:
		if v, ok := specserver.RequestOf[gencommdef.ArmFailSafeResponse](resp); ok {
			code(uint8(v.ErrorCode))
			cmd.DebugText = v.DebugText
		} else if v, ok := specserver.RequestOf[gencommdef.SetRegulatoryConfigResponse](resp); ok {
			code(uint8(v.ErrorCode))
			cmd.DebugText = v.DebugText
		} else if v, ok := specserver.RequestOf[gencommdef.CommissioningCompleteResponse](resp); ok {
			code(uint8(v.ErrorCode))
			cmd.DebugText = v.DebugText
		} else if v, ok := specserver.RequestOf[gencommdef.SetTcAcknowledgementsResponse](resp); ok {
			code(uint8(v.ErrorCode))
		} else if v, ok := specserver.RequestOf[core.NOCResponse](resp); ok {
			// The server's own response type (cluster/core
			// OperationalCredentials.handleAddNOC).
			code(uint8(v.StatusCode))
			cmd.DebugText = v.DebugText
			if v.StatusCode == opcredsdef.NodeOperationalCertStatusOk {
				fabric = uint8(v.FabricIndex)
			}
		} else if v, ok := specserver.RequestOf[opcredsdef.NocResponse](resp); ok {
			code(uint8(v.StatusCode))
			if v.DebugText != nil {
				cmd.DebugText = *v.DebugText
			}
			if v.FabricIndex != nil && v.StatusCode == opcredsdef.NodeOperationalCertStatusOk {
				fabric = uint8(*v.FabricIndex)
			}
		} else if v, ok := specserver.RequestOf[netcommdef.NetworkConfigResponse](resp); ok {
			code(uint8(v.NetworkingStatus))
			if v.DebugText != nil {
				cmd.DebugText = *v.DebugText
			}
		} else if v, ok := specserver.RequestOf[netcommdef.ConnectNetworkResponse](resp); ok {
			code(uint8(v.NetworkingStatus))
			if v.DebugText != nil {
				cmd.DebugText = *v.DebugText
			}
			if !v.ErrorValue.Null {
				ev := v.ErrorValue.Value
				cmd.ErrorValue = &ev
			}
		} else if v, ok := specserver.RequestOf[netcommdef.ScanNetworksResponse](resp); ok {
			code(uint8(v.NetworkingStatus))
		}
	}
	return cmd, fabric, true
}

// credentialForms are the forms a Wi-Fi credential may take in a log
// line: raw, hex and quoted.
func credentialForms(c []byte) []string {
	return []string{string(c), hex.EncodeToString(c), strconv.Quote(string(c))}
}
