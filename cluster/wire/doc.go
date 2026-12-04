// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package wire holds the TLV codecs for Matter application-cluster
// command payloads. The IM dispatcher calls these to decode inbound
// InvokeRequest payloads into typed Go structs before handing them
// off to the cluster-server implementations on Custom DPs.
//
// Layout: one file per cluster (onoff.go, levelcontrol.go, doorlock.go,
// …). Each file defines:
//
//   - Request / response structs with exported fields.
//   - DecodeXRequest(tlv.Element) (X, error) functions.
//   - EncodeXResponse(*tlv.Encoder, X) writers (for clusters that
//     emit response payloads; OnOff reports a status).
//
// Reference: Matter Core Spec 1.5.1 §1.5 (OnOff), §1.6 (LevelControl).
package wire
