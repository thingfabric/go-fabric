// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package im

// White-box test for AttributeReport.marshal — lives in package im (not im_test)
// to access unexported tag constants (tagAttributeDataDataVersion,
// tagAttributeReportData) so the assertion can be precise about which TLV
// context tag is being checked.

import (
	"testing"

	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// TestAttributeReport_DataVersionPresent: a data-bearing AttributeReport
// encodes its AttributeDataIB with a DataVersion (context tag 0), which
// Matter §8.9.2.8 requires in a report. connectedhomeip's ReadClient ends
// the processing of the report when the field is missing (GetDataVersion,
// src/app/ReadClient.cpp:908-909 at 043d5633).
//
// The test encodes a non-status AttributeReport and walks the raw TLV to verify
// that at least one context-tag-0 element exists inside the AttributeDataIB
// struct (i.e. the DataVersion field is actually emitted on the wire).
func TestAttributeReport_DataVersionPresent(t *testing.T) {
	t.Parallel()

	// Build a single data-bearing AttributeReport (not a status report).
	// DataVersion=0 is passed deliberately — an ordinary version, which
	// marshal encodes as it is. The test asserts presence only.
	rep := AttributeReport{
		Path: ConcreteAttributePath{
			Endpoint:     1,
			HasEndpoint:  true,
			Cluster:      0x0006,
			HasCluster:   true,
			Attribute:    0x0000,
			HasAttribute: true,
		},
		Value:       AttributeValue{Value: true},
		IsStatus:    false,
		DataVersion: 0, // an ordinary version: still encoded
	}

	// Encode via ReportData.MarshalTLV using a trivial valueWriter.
	rd := ReportData{Reports: []AttributeReport{rep}}
	enc := tlv.NewEncoder()
	rd.MarshalTLV(enc, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, v AttributeValue) error {
		e.PutBool(tag, true)
		return nil // value does not matter for this test
	})
	wire, err := enc.Bytes()
	if err != nil {
		t.Fatalf("ReportData.MarshalTLV: %v", err)
	}

	// Walk the raw TLV stream and locate the DataVersion field.
	//
	// Expected structure (Matter §10.7.3 / §10.6.4.1):
	//   Structure (anonymous)                ← ReportDataMessage
	//     [1] Array AttributeReports
	//       Structure (anonymous)            ← AttributeReportIB
	//         [1] Structure AttributeDataIB  ← tagAttributeReportData == 1
	//           [0] uint DataVersion         ← tagAttributeDataDataVersion == 0  ← must exist
	//           [1] List AttributePathIB
	//           [2] value
	//         EndContainer
	//       EndContainer
	//     EndContainer
	//   EndContainer
	dec := tlv.NewDecoder(wire)
	foundDataVersion := false

	// State machine: we track when we're inside an AttributeDataIB struct
	// (opened by a context-tag-1 Structure inside an AttributeReportIB).
	type frame struct {
		inAttrDataIB bool
	}
	var stack []frame

	for {
		el, err := dec.Next()
		if err != nil {
			break
		}
		if el.IsEndContainer {
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			continue
		}
		// Check for DataVersion field: context tag 0, uint, inside an
		// AttributeDataIB container.
		if len(stack) > 0 && stack[len(stack)-1].inAttrDataIB {
			if el.Tag.Kind == tlv.TagKindContext && el.Tag.Number == uint32(tagAttributeDataDataVersion) {
				foundDataVersion = true
			}
		}
		if el.IsContainer {
			// Determine whether this is an AttributeDataIB opener:
			// context tag == tagAttributeReportData (1) and TypeStructure.
			isAttrDataIB := el.Tag.Kind == tlv.TagKindContext &&
				el.Tag.Number == uint32(tagAttributeReportData) &&
				el.Type == tlv.TypeStructure
			stack = append(stack, frame{inAttrDataIB: isAttrDataIB})
		}
	}

	if !foundDataVersion {
		t.Error("AttributeDataIB missing DataVersion (context tag 0); " +
			"connectedhomeip's ReadClient refuses such a report")
	}
}
