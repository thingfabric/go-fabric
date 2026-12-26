// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/carbondioxideconcentrationmeasurement"
	"thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	"thingfabric.dev/go-fabric/cluster/spec/modeselect"
	"thingfabric.dev/go-fabric/cluster/spec/occupancysensing"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/cluster/spec/pressuremeasurement"
	"thingfabric.dev/go-fabric/cluster/spec/thermostat"
	"thingfabric.dev/go-fabric/cluster/spec/thermostatuserinterfaceconfiguration"
	"thingfabric.dev/go-fabric/cluster/spec/userlabel"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// The IDM cases: matter.js's TC-IDM-*.test.ts, whose TH is chip's or
// matter.js's all-clusters app. The TS addresses that app's endpoint 1;
// the mirrored step addresses the daemon's first endpoint serving the
// cluster (goStep.at), and a step whose attribute the daemon does not serve
// is skipped on that attribute's PICS (goStep.need).

func init() {
	for _, c := range []func() goCertCase{caseIDM11, caseIDM13, caseIDM21, caseIDM31, caseIDM41, caseIDM51, caseIDM63, caseIDM64} {
		registerGoCert(c)
	}
}

// faultInjectionCluster is chip's test-only FaultInjection cluster, served
// by an nlfaultinject build only (TC-IDM-1.3.test.ts:57-63); its id stands above
// `FAULT_INJECTION_CLUSTER` in chip's fault-injection-cluster.xml:30-31 at
// 043d5633.
const faultInjectionCluster datatype.ClusterID = 0xFFF1FC06

// caseIDM11 mirrors TC-IDM-1.1: the TH invokes OnOff on and off; the DUT
// answers each with Success and acts on the path it was sent.
func caseIDM11() goCertCase {
	var n *client.Node
	invokeAndRead := func(th *goTH, cmd datatype.CommandID, want bool) error {
		if _, err := th.invoke(n, cmdPath(th.ep, onoff.ClusterID, cmd), nil, false, client.InvokeOptions{}); err != nil {
			return err
		}
		v, err := th.readValue(n, attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff))
		if err != nil {
			return err
		}
		if v.El.Bool != want {
			return fmt.Errorf("OnOff reads %s after command 0x%02X, want %v", describeNode(v), cmd, want)
		}
		th.note("OnOff command 0x%02X on endpoint %d: Success, OnOff=%v", cmd, th.ep, want)
		return nil
	}
	return goCertCase{
		tc: "TC-IDM-1.1", line: 57, pics: []string{"MCORE.IDM.C.InvokeRequest"}, at: "OO.S",
		steps: []goStep{
			{n: "1", line: 58, title: "Invoke Request with one CommandDataIB, specific endpoint, cluster and command", run: func(th *goTH) error {
				var err error
				if _, n, err = th.commission("dut"); err != nil {
					return err
				}
				return invokeAndRead(th, onoff.CmdOn, true)
			}},
			{n: "2", line: 78, title: "Invoke Request with a wildcard endpoint", na: "Out of Scope in CHIP's certification harness (TC-IDM-1.1.test.ts:83)"},
			{n: "3", line: 85, title: "Invoke Request with one CommandDataIB, three times", run: func(th *goTH) error {
				for range 3 {
					if err := invokeAndRead(th, onoff.CmdOff, false); err != nil {
						return err
					}
				}
				return nil
			}},
		},
	}
}

// caseIDM13 mirrors TC-IDM-1.3: a batched Invoke Request with two unique
// paths, each answered with Success (in how many messages is not checked);
// the steps in which the TH
// answers with injected faults need chip's FaultInjection cluster. The case
// declares the controller capability batch-invoke (TC-IDM-1.3.test.ts:130) beside its PICS:
// matter.js skips it for a controller that cannot batch. The Go controller
// can (client.Node.InvokeBatch), and step 1 is that batch.
func caseIDM13() goCertCase {
	var n *client.Node
	noFaults := func(th *goTH) error {
		v, err := th.readValue(n, attrPath(0, descriptor.ClusterID, descriptor.AttrServerList))
		if err != nil {
			return err
		}
		for _, c := range v.Children {
			if c.El.Uint == uint64(faultInjectionCluster) {
				return errors.New("the daemon serves FaultInjection: the fault steps can run, port them")
			}
		}
		return goSkip("(b) not supported: the TH's deliberately wrong answers are armed through chip's FaultInjection "+
			"cluster (0x%X, an nlfaultinject build only, TC-IDM-1.3.test.ts:57-63), which the reference daemon "+
			"does not serve (its root ServerList checked)", uint32(faultInjectionCluster))
	}
	return goCertCase{
		tc: "TC-IDM-1.3", line: 127, pics: []string{"MCORE.IDM.C.InvokeRequest.BatchCommands"}, at: "OO.S",
		steps: []goStep{
			{n: "0.1", line: 136, title: "Commission TH Client and DUT to TH device (Server)", run: func(th *goTH) error {
				var err error
				_, n, err = th.commission("dut")
				if err == nil {
					th.note("commissioned; the daemon admits %d paths per invoke", n.MaxPathsPerInvoke())
				}
				return err
			}},
			{n: "0.2", line: 167, title: "TH Client sends FailAtFault to the FaultInjection cluster", at: "", run: noFaults},
			{n: "1", line: 214, title: "Invoke Request with multiple valid unique paths, answered in one response", run: func(th *goTH) error {
				if limit := n.MaxPathsPerInvoke(); limit < 2 {
					return fmt.Errorf("the daemon admits %d paths per invoke: a batch of two cannot travel in one message", limit)
				}
				ctx := th.ctx
				res, err := n.InvokeBatch(ctx, []client.CommandRequest{
					{Endpoint: th.ep, Request: onoff.OnRequest{}},
					{Endpoint: th.ep, Request: onoff.OffRequest{}},
				}, client.InvokeOptions{})
				if err != nil {
					return err
				}
				if len(res) != 2 || res[0].Status != contract.StatusSuccess || res[1].Status != contract.StatusSuccess {
					return fmt.Errorf("batch of On, Off answered %+v, want two Success", res)
				}
				th.note("On and Off on endpoint %d in one Invoke Request: both Success", th.ep)
				return nil
			}},
			{n: "2", line: 236, title: "TH answers each command in its own Invoke Response Message", run: noFaults},
			{n: "3", line: 262, title: "TH answers each command in its own message, in inverted order", run: noFaults},
			{n: "4", line: 293, title: "TH answers only the first command", run: noFaults},
			{n: "5", line: 319, title: "Invoke Request with one valid CommandDataIB, answered normally", run: func(th *goTH) error {
				if _, err := th.invoke(n, cmdPath(th.ep, onoff.ClusterID, onoff.CmdOn), nil, false, client.InvokeOptions{}); err != nil {
					return err
				}
				th.note("OnOff.On on endpoint %d: Success", th.ep)
				return nil
			}},
		},
	}
}

// wildcard is a read path with the named parts set.
func wildcard(ep *datatype.EndpointNumber, cluster *datatype.ClusterID, attr *datatype.AttributeID) im.ConcreteAttributePath {
	var p im.ConcreteAttributePath
	if ep != nil {
		p.Endpoint, p.HasEndpoint = *ep, true
	}
	if cluster != nil {
		p.Cluster, p.HasCluster = *cluster, true
	}
	if attr != nil {
		p.Attribute, p.HasAttribute = *attr, true
	}
	return p
}

func ptr[T any](v T) *T { return &v }

// isType holds a value to one TLV data type.
type isType func(spec.Node) bool

func tlvIn(types ...tlv.ElementType) isType {
	return func(n spec.Node) bool { return slices.Contains(types, n.El.Type) }
}

var (
	isBool     = tlvIn(tlv.TypeBoolFalse, tlv.TypeBoolTrue)
	isString   = tlvIn(tlv.TypeUTF8Str1, tlv.TypeUTF8Str2, tlv.TypeUTF8Str4, tlv.TypeUTF8Str8)
	isUnsigned = tlvIn(tlv.TypeUnsignedInt1, tlv.TypeUnsignedInt2, tlv.TypeUnsignedInt4, tlv.TypeUnsignedInt8, tlv.TypeNull)
	isSigned   = tlvIn(tlv.TypeSignedInt1, tlv.TypeSignedInt2, tlv.TypeSignedInt4, tlv.TypeSignedInt8, tlv.TypeNull)
	isFloat    = tlvIn(tlv.TypeFloat4, tlv.TypeFloat8, tlv.TypeNull)
	isStruct   = tlvIn(tlv.TypeStructure)
	isList     = tlvIn(tlv.TypeArray, tlv.TypeList)
	isOctets   = func(n spec.Node) bool {
		return isList(n) && len(n.Children) > 0 && tlvIn(tlv.TypeOctetStr1, tlv.TypeOctetStr2, tlv.TypeOctetStr4, tlv.TypeOctetStr8)(n.Children[0])
	}
)

// caseIDM21 mirrors TC-IDM-2.1: the TH reads concrete and wildcard paths
// and one attribute of every data type; the DUT reports no path outside the
// one asked for, with values of the type the attribute declares.
func caseIDM21() goCertCase {
	var n *client.Node
	readAll := func(th *goTH, p im.ConcreteAttributePath) ([]interaction.AttributeData, error) {
		r, err := th.read(n, p)
		if err != nil {
			return nil, err
		}
		if len(r.Attributes) == 0 {
			return nil, fmt.Errorf("read %s reported nothing", describePath(p))
		}
		for i := range r.Attributes {
			a := &r.Attributes[i]
			if (p.HasEndpoint && a.Path.Endpoint != p.Endpoint) || (p.HasCluster && a.Path.Cluster != p.Cluster) ||
				(p.HasAttribute && a.Path.Attribute != p.Attribute) {
				return nil, fmt.Errorf("read %s reported %s, outside the path", describePath(p), describePath(a.Path))
			}
		}
		return r.Attributes, nil
	}
	endpointsOf := func(as []interaction.AttributeData) int {
		seen := map[uint16]bool{}
		for i := range as {
			seen[uint16(as[i].Path.Endpoint)] = true
		}
		return len(seen)
	}
	paths := func(p im.ConcreteAttributePath, least, minEndpoints int) func(th *goTH) error {
		return func(th *goTH) error {
			as, err := readAll(th, p)
			if err != nil {
				return err
			}
			if len(as) < least || endpointsOf(as) < minEndpoints {
				return fmt.Errorf("read %s reported %d attributes on %d endpoints, want at least %d on %d", describePath(p), len(as), endpointsOf(as), least, minEndpoints)
			}
			th.note("read %s: %d attributes on %d endpoints, every one on the path", describePath(p), len(as), endpointsOf(as))
			return nil
		}
	}
	typed := func(cluster datatype.ClusterID, attr datatype.AttributeID, is isType, kind string) func(th *goTH) error {
		return func(th *goTH) error {
			v, err := th.readValue(n, attrPath(th.ep, cluster, attr))
			if err != nil {
				return err
			}
			if !is(v) {
				return fmt.Errorf("%d/0x%04X/0x%04X reads %s (TLV type 0x%02X), not %s", th.ep, cluster, attr, describeNode(v), v.El.Type, kind)
			}
			th.note("%d/0x%04X/0x%04X reads %s, %s", th.ep, cluster, attr, describeNode(v), kind)
			return nil
		}
	}
	nEP := 0
	return goCertCase{
		tc: "TC-IDM-2.1", line: 167, pics: []string{"MCORE.IDM.C.ReadRequest"},
		steps: []goStep{
			{n: "1", line: 168, title: "read one attribute on a given cluster and endpoint", run: func(th *goTH) error {
				var err error
				if _, n, err = th.commission("dut"); err != nil {
					return err
				}
				nEP = len(th.pics.sorted)
				return paths(attrPath(0, basicinfo.ClusterID, basicinfo.AttrVendorId), 1, 1)(th)
			}},
			{n: "2", line: 201, title: "read every attribute of one cluster", run: func(th *goTH) error {
				return paths(wildcard(new(datatype.EndpointNumber(0)), ptr(basicinfo.ClusterID), nil), 10, 1)(th)
			}},
			{n: "3", line: 231, title: "read all attributes in all clusters and all endpoints", run: func(th *goTH) error {
				return paths(wildcard(nil, nil, nil), 100, nEP)(th)
			}},
			{n: "4", line: 263, title: "read a specific attribute from all clusters on all endpoints", run: func(th *goTH) error {
				return paths(wildcard(nil, nil, new(datatype.AttributeID(0xFFFD))), nEP, nEP)(th)
			}},
			{n: "5", line: 290, title: "read all attributes from a specific cluster on all endpoints", run: func(th *goTH) error {
				return paths(wildcard(nil, ptr(descriptor.ClusterID), nil), nEP, nEP)(th)
			}},
			{n: "6", line: 318, title: "read a specific attribute from a specific cluster on all endpoints", run: func(th *goTH) error {
				return paths(wildcard(nil, ptr(descriptor.ClusterID), ptr(descriptor.AttrServerList)), nEP, nEP)(th)
			}},
			{n: "7", line: 349, title: "read all attributes from all clusters on a given endpoint", run: func(th *goTH) error {
				return paths(wildcard(new(datatype.EndpointNumber(1)), nil, nil), 10, 1)(th)
			}},
			{n: "8", line: 377, title: "read a specific attribute from all clusters on a given endpoint", run: func(th *goTH) error {
				return paths(wildcard(new(datatype.EndpointNumber(1)), nil, new(datatype.AttributeID(0xFFFD))), 2, 1)(th)
			}},
			{
				n: "9", line: 405, title: "read an attribute of data type bool", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_Bool",
				at: "OO.S", need: "OO.S.A0000", run: typed(onoff.ClusterID, onoff.AttrOnOff, isBool, "bool"),
			},
			{
				n: "10", line: 435, title: "read an attribute of data type string", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_String",
				at: "MOD.S", need: "MOD.S.A0000", run: typed(modeselect.ClusterID, modeselect.AttrDescription, isString, "string"),
			},
			{
				n: "11", line: 465, title: "read an attribute of data type unsigned integer", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_UnsignedInteger",
				at: "LVL.S", need: "LVL.S.A0000", run: typed(levelcontrol.ClusterID, levelcontrol.AttrCurrentLevel, isUnsigned, "unsigned integer"),
			},
			{
				n: "12", line: 495, title: "read an attribute of data type signed integer", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_SignedInteger",
				at: "PRS.S", need: "PRS.S.A0000", run: typed(pressuremeasurement.ClusterID, pressuremeasurement.AttrMeasuredValue, isSigned, "signed integer"),
			},
			{
				n: "13", line: 521, title: "read an attribute of data type floating point", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_FloatingPoint",
				at: "CDOCONC.S", need: "CDOCONC.S.A0000",
				run: typed(carbondioxideconcentrationmeasurement.ClusterID, carbondioxideconcentrationmeasurement.AttrMeasuredValue, isFloat, "floating point"),
			},
			{
				n: "14", line: 549, title: "read an attribute of data type octet string", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_OctetString",
				run: typed(operationalcredentials.ClusterID, operationalcredentials.AttrTrustedRootCertificates, isOctets, "a list of octet strings"),
			},
			{
				n: "15", line: 580, title: "read an attribute of data type struct", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_Struct",
				run: typed(generalcommissioning.ClusterID, generalcommissioning.AttrBasicCommissioningInfo, isStruct, "struct"),
			},
			{
				n: "16", line: 614, title: "read an attribute of data type list", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_List",
				at: "MOD.S", need: "MOD.S.A0002", run: typed(modeselect.ClusterID, modeselect.AttrSupportedModes, isList, "list"),
			},
			{
				n: "17", line: 644, title: "read an attribute of data type enum", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_Enum",
				at: "OCC.S", need: "OCC.S.A0001", run: typed(occupancysensing.ClusterID, occupancysensing.AttrOccupancySensorType, isUnsigned, "enum"),
			},
			{
				n: "18", line: 674, title: "read an attribute of data type bitmap", pics: "MCORE.IDM.C.ReadRequest.Attribute.DataType_Bitmap",
				at: "LVL.S", need: "LVL.S.A000f", run: typed(levelcontrol.ClusterID, levelcontrol.AttrOptions, isUnsigned, "bitmap"),
			},
			{n: "19", line: 700, title: "read an attribute three times", at: "OO.S", run: func(th *goTH) error {
				var seen []string
				for range 3 {
					v, err := th.readValue(n, attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff))
					if err != nil {
						return err
					}
					if !isBool(v) {
						return fmt.Errorf("OnOff reads %s, not a bool", describeNode(v))
					}
					seen = append(seen, describeNode(v))
				}
				if seen[0] != seen[1] || seen[1] != seen[2] {
					return fmt.Errorf("three reads of OnOff answered %v", seen)
				}
				th.note("three reads of %d/OnOff: %v", th.ep, seen)
				return nil
			}},
			{n: "20", line: 731, title: "read something larger than 1 MTU, chunked", run: func(th *goTH) error {
				// The TS's proxy for a report over one MTU (TC-IDM-2.1.test.ts:744-758): more
				// than 100 attributes, which the client reassembles from its chunks.
				return paths(wildcard(nil, nil, nil), 101, nEP)(th)
			}},
			{n: "21", line: 774, title: "read with manufacturer-specific clusters and attributes", run: func(th *goTH) error {
				// The wildcard read holds more than 100 attributes (TC-IDM-2.1.test.ts:782-792)
				// and at least one cluster at or above
				// MANUFACTURER_SPECIFIC_CLUSTER_THRESHOLD (:793-811, :55) —
				// the daemon's UnitTesting under --unit-testing, as
				// matter.js's all-clusters app serves Unit Testing (:51-54).
				as, err := readAll(th, wildcard(nil, nil, nil))
				if err != nil {
					return err
				}
				if len(as) <= 100 {
					return fmt.Errorf("the wildcard read returned %d attributes, want more than 100", len(as))
				}
				var ms []datatype.ClusterID
				for i := range as {
					if c := as[i].Path.Cluster; c >= manufacturerSpecificClusterThreshold && !slices.Contains(ms, c) {
						ms = append(ms, c)
					}
				}
				if len(ms) == 0 {
					return fmt.Errorf("no manufacturer-specific cluster (>= 0x%X) among the %d attributes of the wildcard read", manufacturerSpecificClusterThreshold, len(as))
				}
				th.note("%d attributes; manufacturer-specific clusters found: %s", len(as), hexIDs(ms))
				return nil
			}},
		},
	}
}

// caseIDM31 mirrors TC-IDM-3.1: the TH writes one attribute of each data
// type; the DUT answers Success and the value reads back.
func caseIDM31() goCertCase {
	var n *client.Node
	writeBack := func(cluster datatype.ClusterID, attr datatype.AttributeID, v spec.Encodable, want string) func(th *goTH) error {
		return func(th *goTH) error {
			p := attrPath(th.ep, cluster, attr)
			if err := th.write(n, p, v, client.WriteOptions{}); err != nil {
				return err
			}
			got, err := th.readValue(n, p)
			if err != nil {
				return err
			}
			if describeNode(got) != want {
				return fmt.Errorf("%s reads %s after the write, want %s", describePath(p), describeNode(got), want)
			}
			th.note("wrote %s to %s: Success, reads back", want, describePath(p))
			return nil
		}
	}
	labels := listOf(userlabel.LabelStruct{Label: "room", Value: "kitchen"}, userlabel.LabelStruct{Label: "floor", Value: "1"})
	return goCertCase{
		tc: "TC-IDM-3.1", line: 213, pics: []string{"MCORE.IDM.C.WriteRequest"},
		steps: []goStep{
			{n: "1", line: 214, title: "modify one attribute on a given cluster and endpoint", at: "LVL.S", need: "LVL.S.A0011", run: func(th *goTH) error {
				var err error
				if _, n, err = th.commission("dut"); err != nil {
					return err
				}
				return writeBack(levelcontrol.ClusterID, levelcontrol.AttrOnLevel, spec.Uint8(2), "2")(th)
			}},
			{n: "2", line: 236, title: "modify one attribute on all endpoints", run: func(th *goTH) error {
				p := wildcard(nil, ptr(identify.ClusterID), ptr(identify.AttrIdentifyTime))
				st, err := n.Write(th.ctx, []client.WriteRequest{{Path: p, Value: spec.Uint16(5)}}, client.WriteOptions{})
				if err != nil {
					return err
				}
				var written []uint16
				for _, s := range st {
					if s.Status == contract.StatusSuccess {
						written = append(written, uint16(s.Path.Endpoint))
					}
				}
				if len(written) <= 1 {
					return fmt.Errorf("a wildcard write of IdentifyTime succeeded on %d endpoints (%+v): it must reach more than one", len(written), st)
				}
				for _, ep := range written {
					v, err := th.readValue(n, attrPath(datatype.EndpointNumber(ep), identify.ClusterID, identify.AttrIdentifyTime))
					if err != nil {
						return err
					}
					if !isUnsigned(v) || v.El.Uint > 5 {
						// The TH has begun to count it down
						// (TC-IDM-3.1.test.ts:278-280).
						return fmt.Errorf("endpoint %d reports IdentifyTime %s after the write of 5", ep, describeNode(v))
					}
				}
				th.note("IdentifyTime written on %d endpoints, each reads at most 5", len(written))
				return nil
			}},
			{
				n: "3", line: 290, title: "write an attribute of data type bool", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_Bool",
				need: "BINFO.S.A0010", run: writeBack(basicinfo.ClusterID, basicinfo.AttrLocalConfigDisabled, spec.Bool(true), "true"),
			},
			{
				n: "4", line: 306, title: "write an attribute of data type string", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_String",
				need: "BINFO.S.A0005", run: writeBack(basicinfo.ClusterID, basicinfo.AttrNodeLabel, spec.String("node"), `"node"`),
			},
			{
				n: "5", line: 322, title: "write an attribute of data type unsigned integer", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_UnsignedInteger",
				at: "LVL.S.A0010", need: "LVL.S.A0010", run: writeBack(levelcontrol.ClusterID, levelcontrol.AttrOnOffTransitionTime, spec.Uint16(1), "1"),
			},
			{
				n: "6", line: 338, title: "write an attribute of data type signed integer", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_SignedInteger",
				at: "TSTAT.S", need: "TSTAT.S.A0010", run: writeBack(thermostat.ClusterID, thermostat.AttrLocalTemperatureCalibration, spec.Int8(-5), "-5"),
			},
			// Steps 7, 8, 9 and 13 write UnitTesting on endpoint 1, which the
			// daemon serves under --unit-testing (examples/reference-bridge
			// unit_testing.go), as matter.js's all-clusters app serves it
			// (unitTestingPath, TC-IDM-3.1.test.ts:72-78; the values :80-85).
			{
				n: "7", line: 354, title: "write an attribute of data type float", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_FloatingPoint",
				run: func(th *goTH) error {
					return writeBackAt(th, n, unitTestingPath(unitTestingAttrFloatSingle), spec.Float32(1.5), "1.5")
				},
			},
			{
				n: "8", line: 375, title: "write an attribute of data type octet string", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_OctetString",
				run: func(th *goTH) error {
					return writeBackAt(th, n, unitTestingPath(unitTestingAttrOctetString), spec.Bytes([]byte{0x01, 0x02, 0xa5, 0x5a, 0xff}), "0102a55aff")
				},
			},
			{
				n: "9", line: 396, title: "write an attribute of data type struct", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_Struct",
				run: func(th *goTH) error { return idm31WriteStruct(th, n) },
			},
			{
				n: "10", line: 409, title: "write an attribute of data type list", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_List",
				at: "ULABEL.S", need: "ULABEL.S.A0000", run: writeBack(userlabel.ClusterID, userlabel.AttrLabelList, labels, `[["room", "kitchen"], ["floor", "1"]]`),
			},
			{
				n: "11", line: 429, title: "write an attribute of data type enum", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_Enum",
				at: "TSUIC.S", need: "TSUIC.S.A0000",
				run: writeBack(thermostatuserinterfaceconfiguration.ClusterID, thermostatuserinterfaceconfiguration.AttrTemperatureDisplayMode, spec.Uint8(1), "1"),
			},
			{
				n: "12", line: 448, title: "write an attribute of data type bitmap", pics: "MCORE.IDM.C.WriteRequest.Attribute.DataType_Bitmap",
				at: "CC.S", need: "CC.S.A000f", run: writeBack(colorcontrol.ClusterID, colorcontrol.AttrOptions, spec.Uint8(1), "1"),
			},
			{
				n: "13", line: 464, title: "write a large list larger than 1 MTU",
				run: func(th *goTH) error { return idm31WriteLongList(th, n) },
			},
			{n: "14", line: 492, title: "write one attribute three times", at: "TSUIC.S", need: "TSUIC.S.A0000", run: func(th *goTH) error {
				for range 3 {
					if err := writeBack(thermostatuserinterfaceconfiguration.ClusterID, thermostatuserinterfaceconfiguration.AttrTemperatureDisplayMode, spec.Uint8(1), "1")(th); err != nil {
						return err
					}
				}
				return nil
			}},
			{n: "15", line: 513, title: "write two clusters with the data versions read before", at: "LVL.S", need: "LVL.S.A0011 & BINFO.S.A0005", run: func(th *goTH) error {
				label := attrPath(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)
				level := attrPath(th.ep, levelcontrol.ClusterID, levelcontrol.AttrOnLevel)
				r, err := th.read(n, label, level)
				if err != nil {
					return err
				}
				versions := map[datatype.ClusterID]datatype.DataVersion{}
				for i := range r.Attributes {
					versions[r.Attributes[i].Path.Cluster] = *r.Attributes[i].DataVersion
				}
				lv, ok1 := versions[basicinfo.ClusterID]
				ov, ok2 := versions[levelcontrol.ClusterID]
				if !ok1 || !ok2 {
					return fmt.Errorf("the read reported data versions %v, not both clusters'", versions)
				}
				st, err := n.Write(th.ctx, []client.WriteRequest{
					{Path: label, Value: spec.String("tc-idm-3-1-step-15"), DataVersion: &lv},
					{Path: level, Value: spec.Uint8(3), DataVersion: &ov},
				}, client.WriteOptions{})
				if err != nil {
					return err
				}
				if err := st.Err(); err != nil || len(st) != 2 {
					return fmt.Errorf("the version-conditional write answered %+v: %w", st, err)
				}
				// Beyond the plan, as the TS (`rejected`, TC-IDM-3.1.test.ts:585-599): the
				// stale version must now be refused.
				st, err = n.Write(th.ctx, []client.WriteRequest{{Path: label, Value: spec.String("tc-idm-3-1-stale"), DataVersion: &lv}}, client.WriteOptions{})
				if err != nil {
					return err
				}
				if len(st) != 1 || st[0].Status != contract.StatusDataVersionMismatch {
					return fmt.Errorf("a write with the stale data version answered %+v, want DATA_VERSION_MISMATCH", st)
				}
				got, err := th.readValue(n, label)
				if err != nil {
					return err
				}
				if got.El.String != "tc-idm-3-1-step-15" {
					return fmt.Errorf("NodeLabel reads %s after the writes", describeNode(got))
				}
				th.note("both clusters written at versions %d/%d; the stale version refused with DATA_VERSION_MISMATCH", lv, ov)
				return nil
			}},
		},
	}
}

// goReports collects a subscription's reports for one attribute.
type goReports struct {
	mu   sync.Mutex
	seen []string
	ch   chan struct{}
}

func newGoReports() *goReports { return &goReports{ch: make(chan struct{}, 64)} }

func (r *goReports) add(v string) {
	r.mu.Lock()
	r.seen = append(r.seen, v)
	r.mu.Unlock()
	select {
	case r.ch <- struct{}{}:
	default:
	}
}

func (r *goReports) values() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

// The intervals of TC-IDM-4.1 (tc-idm-4.1-support.ts:27-28).
const (
	idm41MinFloor   = 10 * time.Second
	idm41MaxCeiling = 80 * time.Second
	// idm41ReportWait is the TS's REPORT_WAIT_TIMEOUT (tc-idm-4.1-support.ts:35).
	idm41ReportWait = idm41MinFloor + 20*time.Second
)

// subscribeOne subscribes to attribute paths with the given bounds and
// collects each path's reported values.
func (th *goTH) subscribeOne(n *client.Node, minFloor, maxCeiling time.Duration, paths ...im.ConcreteAttributePath) (sub *client.Subscription, reports map[im.ConcreteAttributePath]*goReports, err error) {
	reports = map[im.ConcreteAttributePath]*goReports{}
	for _, p := range paths {
		reports[p] = newGoReports()
	}
	sub, err = n.Subscribe(th.ctx, client.SubscribeRequest{
		Attributes: paths, MinIntervalFloor: interaction.Interval(minFloor), MaxIntervalCeiling: interaction.Interval(maxCeiling),
		Updated: func(_ context.Context, r *client.Report) error {
			for _, p := range paths {
				if v, ok := r.Value(p.Endpoint, p.Cluster, p.Attribute); ok {
					reports[p].add(describeNode(v))
				}
			}
			return nil
		},
	})
	if err != nil {
		return nil, nil, err
	}
	th.t.Cleanup(sub.Close)
	if sub.ID() == 0 {
		return nil, nil, errors.New("the SubscribeResponse carried no subscription id")
	}
	if mi := sub.MaxInterval(); mi < minFloor || mi > max(time.Hour, maxCeiling) {
		return nil, nil, fmt.Errorf("the SubscribeResponse's MaxInterval %s is outside [%s, %s]", mi, minFloor, max(time.Hour, maxCeiling))
	}
	for _, p := range paths {
		if len(reports[p].values()) == 0 {
			return nil, nil, fmt.Errorf("the priming report carried no value for %s", describePath(p))
		}
	}
	return sub, reports, nil
}

// checkEachModifies refuses values of which one is what the attribute has when
// it is written: such a write is no change, and its report never comes. primed
// is the value of the priming report.
func checkEachModifies(primed string, want []string) error {
	for i, w := range want {
		if w == primed {
			return fmt.Errorf("value %d, %s, is what the attribute has already: writing it changes nothing to report", i+1, w)
		}
		primed = w
	}
	return nil
}

// reportedSince tells whether one of the reports after the first mark ones
// carried want.
func reportedSince(seen []string, mark int, want string) bool {
	return slices.Contains(seen[mark:], want)
}

// subscribeAndModify is tc-idm-4.1-support.ts:102 subscribeAndModify:
// subscribe, write each value, and hold the DUT to a report of each value
// that arrived after its write began. The next write waits for that report,
// so that the interval's floor does not join two of them.
func (th *goTH) subscribeAndModify(n *client.Node, p im.ConcreteAttributePath, values []spec.Encodable, want []string) error {
	sub, reports, err := th.subscribeOne(n, idm41MinFloor, idm41MaxCeiling, p)
	if err != nil {
		return err
	}
	defer sub.Close()
	r := reports[p]
	if primed := r.values(); len(primed) > 0 {
		if err := checkEachModifies(primed[len(primed)-1], want); err != nil {
			return fmt.Errorf("%s: %w", describePath(p), err)
		}
	}
	for i, v := range values {
		mark := len(r.values())
		if err := th.write(n, p, v, client.WriteOptions{}); err != nil {
			return err
		}
		ok := waitFor(th.ctx, idm41ReportWait, func() bool { return reportedSince(r.values(), mark, want[i]) })
		if !ok {
			return fmt.Errorf("no report of %s = %s within %s of the write; reports since then %v", describePath(p), want[i], idm41ReportWait, r.values()[mark:])
		}
	}
	th.note("subscription %d on %s (MaxInterval %s) reported %v", sub.ID(), describePath(p), sub.MaxInterval(), r.values())
	return nil
}

// caseIDM41 mirrors TC-IDM-4.1: the TH subscribes; the DUT answers with a
// priming report and a SubscribeResponse within the bounds, and reports
// each value written to the subscribed attribute.
func caseIDM41() goCertCase {
	var n *client.Node
	modify := func(cluster datatype.ClusterID, attr datatype.AttributeID, values []spec.Encodable, want []string) func(th *goTH) error {
		return func(th *goTH) error { return th.subscribeAndModify(n, attrPath(th.ep, cluster, attr), values, want) }
	}
	return goCertCase{
		tc: "TC-IDM-4.1", line: 87, pics: []string{"MCORE.IDM.C.SubscribeRequest"},
		steps: []goStep{
			{n: "1", line: 92, title: "subscription request for an attribute", pics: "MCORE.IDM.C.SubscribeRequest", at: "OO.S", run: func(th *goTH) error {
				var err error
				if _, n, err = th.commission("dut"); err != nil {
					return err
				}
				sub, _, err := th.subscribeOne(n, idm41MinFloor, idm41MaxCeiling, attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff))
				if err != nil {
					return err
				}
				th.note("subscription %d, MaxInterval %s", sub.ID(), sub.MaxInterval())
				sub.Close()
				return nil
			}},
			{n: "2", line: 160, title: "TH sends a report data, DUT acknowledges", pics: "MCORE.IDM.C.SubscribeRequest", at: "OO.S", run: func(th *goTH) error {
				sub, reports, err := th.subscribeOne(n, idm41MinFloor, idm41MaxCeiling, attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff))
				if err != nil {
					return err
				}
				defer sub.Close()
				th.note("subscription %d primed with %v", sub.ID(), reports[attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff)].values())
				return nil
			}},
			{
				n: "3", line: 194, title: "subscription to a bool attribute, modified", pics: "MCORE.IDM.C.SubscribeRequest.Attribute.DataType_Bool", need: "BINFO.S.A0010",
				run: modify(basicinfo.ClusterID, basicinfo.AttrLocalConfigDisabled, []spec.Encodable{spec.Bool(true), spec.Bool(false), spec.Bool(true)}, []string{"true", "false", "true"}),
			},
			{
				n: "4", line: 214, title: "subscription to a string attribute, modified", pics: "MCORE.IDM.C.SubscribeRequest.Attribute.DataType_String", need: "BINFO.S.A0005",
				run: modify(basicinfo.ClusterID, basicinfo.AttrNodeLabel, []spec.Encodable{spec.String("tc-idm-4-1-a"), spec.String("tc-idm-4-1-b"), spec.String("tc-idm-4-1-c")},
					[]string{`"tc-idm-4-1-a"`, `"tc-idm-4-1-b"`, `"tc-idm-4-1-c"`}),
			},
			{
				n: "5", line: 234, title: "subscription to an unsigned integer attribute, modified", pics: "MCORE.IDM.C.SubscribeRequest.Attribute.DataType_UnsignedInteger",
				at: "LVL.S.A0010", need: "LVL.S.A0010",
				run: modify(levelcontrol.ClusterID, levelcontrol.AttrOnOffTransitionTime, []spec.Encodable{spec.Uint16(1), spec.Uint16(2), spec.Uint16(3)}, []string{"1", "2", "3"}),
			},
			{
				n: "6", line: 254, title: "subscription to a signed integer attribute, modified", pics: "MCORE.IDM.C.SubscribeRequest.Attribute.DataType_Integer",
				at: "TSTAT.S", need: "TSTAT.S.A0010",
				run: modify(thermostat.ClusterID, thermostat.AttrLocalTemperatureCalibration, []spec.Encodable{spec.Int8(-7), spec.Int8(-12), spec.Int8(-15)}, []string{"-7", "-12", "-15"}),
			},
			{
				// The float attribute on endpoint 1 (TC-IDM-4.1.test.ts:279-284), each value
				// exact in single precision (:285-286).
				n: "7", line: 274, title: "subscription to a float attribute, modified", pics: "MCORE.IDM.C.SubscribeRequest.Attribute.DataType_FloatingPoint",
				run: func(th *goTH) error {
					return th.subscribeAndModify(n, unitTestingPath(unitTestingAttrFloatSingle),
						[]spec.Encodable{spec.Float32(0.5), spec.Float32(-2.25), spec.Float32(3.75)}, []string{"0.5", "-2.25", "3.75"})
				},
			},
			{
				n: "8", line: 295, title: "subscription to a list attribute, modified", pics: "MCORE.IDM.C.SubscribeRequest.Attribute.DataType_List",
				at: "ULABEL.S", need: "ULABEL.S.A0000",
				run: modify(userlabel.ClusterID, userlabel.AttrLabelList, []spec.Encodable{
					listOf(userlabel.LabelStruct{Label: "a", Value: "1"}),
					listOf(userlabel.LabelStruct{Label: "b", Value: "2"}),
					listOf(userlabel.LabelStruct{Label: "c", Value: "3"}),
				}, []string{`[["a", "1"]]`, `[["b", "2"]]`, `[["c", "3"]]`}),
			},
			{n: "9", line: 318, title: "TH withholds reports for the maximum interval", na: "Not verifiable/Out of scope in CHIP's certification harness: " +
				"forcing the TH to withhold reports and replay an expired subscription id has no defined mechanism (TC-IDM-4.1.test.ts:325-328)"},
			{
				n: "10", line: 330, title: "subscription to multiple attributes", pics: "MCORE.IDM.C.SubscribeRequest.MultipleAttributes",
				at: "OO.S & LVL.S.A0001 & I.S.A0000", run: func(th *goTH) error {
					ps := []im.ConcreteAttributePath{
						attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff),
						attrPath(th.ep, levelcontrol.ClusterID, levelcontrol.AttrRemainingTime),
						attrPath(th.ep, identify.ClusterID, identify.AttrIdentifyTime),
					}
					sub, _, err := th.subscribeOne(n, idm41MinFloor, idm41MaxCeiling, ps...)
					if err != nil {
						return err
					}
					defer sub.Close()
					th.note("subscription %d primed every one of OnOff, RemainingTime, IdentifyTime on endpoint %d", sub.ID(), th.ep)
					return nil
				},
			},
		},
	}
}

// caseIDM51 mirrors TC-IDM-5.1: a timed invoke and a timed write.
func caseIDM51() goCertCase {
	var n *client.Node
	const timeout = 2 * time.Second // TIMED_INTERACTION_TIMEOUT (TC-IDM-5.1.test.ts:25)
	return goCertCase{
		tc: "TC-IDM-5.1", line: 48, pics: []string{"MCORE.IDM.C"}, at: "OO.S",
		steps: []goStep{
			{n: "1", line: 49, title: "Timed Request, then an Invoke Request", pics: "MCORE.IDM.C.InvokeRequest", run: func(th *goTH) error {
				var err error
				if _, n, err = th.commission("dut"); err != nil {
					return err
				}
				if _, err := th.invoke(n, cmdPath(th.ep, onoff.ClusterID, onoff.CmdOn), nil, false, client.InvokeOptions{Timed: true, TimedTimeout: timeout}); err != nil {
					return err
				}
				v, err := th.readValue(n, attrPath(th.ep, onoff.ClusterID, onoff.AttrOnOff))
				if err != nil || !v.El.Bool {
					return fmt.Errorf("OnOff reads %s after the timed On: %w", describeNode(v), err)
				}
				th.note("timed On (timeout %s) on endpoint %d: Success, OnOff=true", timeout, th.ep)
				return nil
			}},
			{n: "2", line: 84, title: "Timed Request, then a WriteRequestMessage", pics: "MCORE.IDM.C.WriteRequest", need: "OO.S.A4001", run: func(th *goTH) error {
				p := attrPath(th.ep, onoff.ClusterID, onoff.AttrOnTime)
				if err := th.write(n, p, spec.Uint16(2), client.WriteOptions{Timed: true, TimedTimeout: timeout}); err != nil {
					return err
				}
				v, err := th.readValue(n, p)
				if err != nil || v.El.Uint != 2 {
					return fmt.Errorf("OnTime reads %s after the timed write of 2: %w", describeNode(v), err)
				}
				th.note("timed write of OnTime=2 (timeout %s): Success, reads back", timeout)
				return nil
			}},
			{
				n: "3", line: 115, title: "Timed Request the TH does not answer", pics: "MCORE.IDM.C.WriteRequest | MCORE.IDM.C.InvokeRequest",
				na: "Not testable / Out of Scope in CHIP's certification harness (TC-IDM-5.1.test.ts:123)",
			},
		},
	}
}

// startUpEvent is the event TC-IDM-6.3 and 6.4 read: BasicInformation
// StartUp on the root (EVENT_PATH, TC-IDM-6.3.test.ts:35).
var startUpEvent = im.ConcreteEventPath{Endpoint: 0, Cluster: basicinfo.ClusterID, Event: basicinfo.EventStartUp, HasEndpoint: true, HasCluster: true, HasEvent: true}

// caseIDM63 mirrors TC-IDM-6.3: the TH reads a supported event.
func caseIDM63() goCertCase {
	return goCertCase{
		tc: "TC-IDM-6.3", line: 46, pics: []string{"MCORE.IDM.C", "MCORE.IDM.C.ReadRequest", "MCORE.IDM.C.ReadEvent"},
		steps: []goStep{
			{n: "1", line: 51, title: "Read Request Message for a supported event", run: func(th *goTH) error {
				_, n, err := th.commission("dut")
				if err != nil {
					return err
				}
				r, err := n.Read(th.ctx, client.ReadRequest{Events: []im.ConcreteEventPath{startUpEvent}, IncludeKnownVersions: true})
				if err != nil {
					return err
				}
				for i := range r.Events {
					e := &r.Events[i]
					if e.Path.Endpoint != 0 || e.Path.Cluster != basicinfo.ClusterID || e.Path.Event != basicinfo.EventStartUp {
						return fmt.Errorf("the read returned event %+v outside the requested path", e.Path)
					}
				}
				// Beyond the TS, which accepts an empty answer (`readEvents`,
				// TC-IDM-6.3.test.ts:65-69): the daemon emitted the event when it
				// started, so the record is there.
				if len(r.Events) == 0 {
					return errors.New("the read of BasicInformation.StartUp returned no event; the daemon emits one at start")
				}
				th.note("read of 0/BasicInformation/StartUp: %d event(s), every one on the path", len(r.Events))
				return nil
			}},
		},
	}
}

// caseIDM64 mirrors TC-IDM-6.4: the TH subscribes to a supported event.
func caseIDM64() goCertCase {
	var n *client.Node
	subscribe := func(th *goTH, minFloor, maxCeiling time.Duration) error {
		primed := make(chan uint32, 1)
		sub, err := n.Subscribe(th.ctx, client.SubscribeRequest{
			Events: []im.ConcreteEventPath{startUpEvent}, MinIntervalFloor: interaction.Interval(minFloor), MaxIntervalCeiling: interaction.Interval(maxCeiling),
			Updated: func(_ context.Context, r *client.Report) error {
				select {
				case primed <- r.SubscriptionID:
				default:
				}
				return nil
			},
		})
		if err != nil {
			return err
		}
		defer sub.Close()
		if sub.ID() == 0 {
			return errors.New("the SubscribeResponse carried no subscription id")
		}
		if mi := sub.MaxInterval(); mi < minFloor || mi > max(time.Hour, maxCeiling) {
			return fmt.Errorf("MaxInterval %s is outside [%s, %s]", mi, minFloor, max(time.Hour, maxCeiling))
		}
		th.note("event subscription %d with %s/%s: MaxInterval %s", sub.ID(), minFloor, maxCeiling, sub.MaxInterval())
		select {
		case id := <-primed:
			if id != sub.ID() {
				return fmt.Errorf("the priming report names subscription %d, the response %d", id, sub.ID())
			}
			th.note("priming report for subscription %d", id)
		default:
			// Without an event in the log it is empty
			// (`carriesData: false`, TC-IDM-6.4.test.ts:164-167); Subscribe
			// returned, so it arrived.
		}
		return nil
	}
	notTestable := "Not testable / Out of Scope for V1.0 in CHIP's certification harness"
	return goCertCase{
		tc: "TC-IDM-6.4", line: 64, pics: []string{"MCORE.IDM.C", "MCORE.IDM.C.SubscribeRequest", "MCORE.IDM.C.SubscribeEvent"},
		steps: []goStep{
			{n: "1", line: 69, title: "Subscribe Request Message for a supported event", run: func(th *goTH) error {
				var err error
				if _, n, err = th.commission("dut"); err != nil {
					return err
				}
				return subscribe(th, 10*time.Second, 100*time.Second) // STEP_1_MIN_INTERVAL, STEP_1_MAX_INTERVAL (TC-IDM-6.4.test.ts:39-40)
			}},
			{n: "2", line: 128, title: "TH sends Report Data, DUT answers Status Response", run: func(th *goTH) error {
				return subscribe(th, 20*time.Second, 400*time.Second) // STEP_2_MIN_INTERVAL, STEP_2_MAX_INTERVAL (TC-IDM-6.4.test.ts:41-42)
			}},
			{n: "3", line: 172, title: "TH does not respond with Report Data", na: notTestable + " (TC-IDM-6.4.test.ts:176)"},
			{n: "4", line: 178, title: "TH does not send a Subscribe Response", na: notTestable + " (TC-IDM-6.4.test.ts:183)"},
			{n: "5", line: 185, title: "TH sends Report Data with an invalid SubscriptionId", na: notTestable + " (TC-IDM-6.4.test.ts:190)"},
			{n: "6", line: 192, title: "TH sends Report Data after the max interval", na: notTestable + " (TC-IDM-6.4.test.ts:197)"},
		},
	}
}

// manufacturerSpecificClusterThreshold is TC-IDM-2.1's
// MANUFACTURER_SPECIFIC_CLUSTER_THRESHOLD (TC-IDM-2.1.test.ts:55): a
// cluster id with a nonzero vendor prefix.
const manufacturerSpecificClusterThreshold = 0x10000

// hexIDs renders cluster ids for a step's evidence.
func hexIDs[T ~uint32](ids []T) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, fmt.Sprintf("0x%08X", id))
	}
	return strings.Join(parts, ", ")
}

// CHIP's UnitTesting cluster as the reference daemon serves it under
// --unit-testing (examples/reference-bridge/unit_testing.go), after
// matter.js support/chip-testing/src/cert/unit-testing-cluster.ts at
// 2fc8945be: the cluster id (:83), its endpoint UNIT_TESTING_ENDPOINT (:64,
// the daemon's Aggregator), the attributes the data-type steps write
// (:91-106) and LONG_OCTET_STRING_ENTRY (:70).
const (
	unitTestingClusterID               datatype.ClusterID      = 0xFFF1FC05
	unitTestingEndpoint                datatype.EndpointNumber = 1
	unitTestingAttrFloatSingle         datatype.AttributeID    = 0x17
	unitTestingAttrOctetString         datatype.AttributeID    = 0x19
	unitTestingAttrStructAttr          datatype.AttributeID    = 0x25
	unitTestingAttrListLongOctetString datatype.AttributeID    = 0x2A
)

var unitTestingLongOctetStringEntry = bytes.Repeat([]byte("0123456789abcdef"), 32)

// unitTestingPath is TC-IDM-3.1's unitTestingPath (TC-IDM-3.1.test.ts:72-78).
func unitTestingPath(attr datatype.AttributeID) im.ConcreteAttributePath {
	return attrPath(unitTestingEndpoint, unitTestingClusterID, attr)
}

// writeBackAt writes v to p and holds the read-back to want, as
// TC-IDM-3.1's writeAndReadBack does.
func writeBackAt(th *goTH, n *client.Node, p im.ConcreteAttributePath, v spec.Encodable, want string) error {
	if err := th.write(n, p, v, client.WriteOptions{}); err != nil {
		return err
	}
	got, err := th.readValue(n, p)
	if err != nil {
		return err
	}
	if describeNode(got) != want {
		return fmt.Errorf("%s reads %s after the write, want %s", describePath(p), describeNode(got), want)
	}
	th.note("wrote %s to %s: Success, reads back", want, describePath(p))
	return nil
}

// idm31WriteStruct is TC-IDM-3.1 step 9: STRUCT_VALUE written to
// UnitTesting.structAttr and read back field by field (isStructValue,
// TC-IDM-3.1.test.ts:82, :97-105; a field is matched by its id).
func idm31WriteStruct(th *goTH, n *client.Node) error {
	p := unitTestingPath(unitTestingAttrStructAttr)
	value := encodable(func(enc *tlv.Encoder, tag tlv.Tag) {
		enc.StartStruct(tag)
		enc.PutUint(tlv.ContextTag(0), 7)
		enc.PutBool(tlv.ContextTag(1), true)
		enc.PutUint(tlv.ContextTag(2), 2)
		enc.PutOctets(tlv.ContextTag(3), []byte{0xde, 0xad})
		enc.PutUTF8(tlv.ContextTag(4), "")
		enc.PutUint(tlv.ContextTag(5), 5)
		enc.PutFloat32(tlv.ContextTag(6), 1.5)
		enc.PutFloat64(tlv.ContextTag(7), -0.25)
		_ = enc.EndContainer()
	})
	if err := th.write(n, p, value, client.WriteOptions{}); err != nil {
		return err
	}
	got, err := th.readValue(n, p)
	if err != nil {
		return err
	}
	want := []string{"7", "true", "2", "dead", `""`, "5", "1.5", "-0.25"}
	for tag, w := range want {
		f, ok := structField(got, uint8(tag))
		if !ok {
			return fmt.Errorf("%s reads %s after the write: no field %d", describePath(p), describeNode(got), tag)
		}
		if describeNode(f) != w {
			return fmt.Errorf("%s field %d reads %s after the write, want %s", describePath(p), tag, describeNode(f), w)
		}
	}
	th.note("wrote %s to %s: Success, reads back field by field", describeNode(got), describePath(p))
	return nil
}

// reClientWriteChunks is the Go client's own record of a write: the
// number of WriteRequest messages it sent (client/interaction/write.go,
// matter.controller.interaction.write at Debug).
var reClientWriteChunks = regexp.MustCompile(`msg=matter\.controller\.interaction\.write .*?chunks=(\d+)`)

// idm31WriteLongList is TC-IDM-3.1 step 13: LONG_LIST_VALUE, three
// 512-byte entries, written to UnitTesting.listLongOctetString and read
// back (isLongListValue, TC-IDM-3.1.test.ts:85, :107-113). matter.js
// proves the chunking on its TH's log (expectChunkedWrite,
// tc-idm-3.1-support.ts:119, :158-162); mirrored, the TH is the Go controller
// and the step's evidence is its own count of WriteRequest messages, at
// least two. The TS's n/a over a TCP session (chunkedWriteNotApplicable,
// tc-idm-3.1-support.ts:77-92) is not mirrored: the Go TH's sessions are UDP,
// and a write that went as one message fails the step.
func idm31WriteLongList(th *goTH, n *client.Node) error {
	p := unitTestingPath(unitTestingAttrListLongOctetString)
	entries := [][]byte{unitTestingLongOctetStringEntry, unitTestingLongOctetStringEntry, unitTestingLongOctetStringEntry}
	value := encodable(func(enc *tlv.Encoder, tag tlv.Tag) { spec.PutList(spec.PutBytes)(enc, tag, entries) })
	logFrom := len(th.logs.String())
	if err := th.write(n, p, value, client.WriteOptions{}); err != nil {
		return err
	}
	got, err := th.readValue(n, p)
	if err != nil {
		return err
	}
	if len(got.Children) != len(entries) {
		return fmt.Errorf("%s reads %d entries after the write, want %d", describePath(p), len(got.Children), len(entries))
	}
	for i, c := range got.Children {
		if !bytes.Equal(c.El.Octets, unitTestingLongOctetStringEntry) {
			return fmt.Errorf("%s entry %d reads %d bytes that are not LONG_OCTET_STRING_ENTRY", describePath(p), i, len(c.El.Octets))
		}
	}
	m := reClientWriteChunks.FindStringSubmatch(th.logs.String()[logFrom:])
	if m == nil {
		return errors.New("the TH logged no matter.controller.interaction.write line for the write, so its chunks cannot be counted")
	}
	chunks, _ := strconv.Atoi(m[1])
	if chunks < 2 {
		return fmt.Errorf("the TH sent the write as %d WriteRequest message, want at least 2 (chunked)", chunks)
	}
	th.note("wrote %d entries of %d bytes to %s in %d WriteRequest messages: Success, reads back", len(entries), len(unitTestingLongOctetStringEntry), describePath(p), chunks)
	return nil
}

// TestSubscribeAndModifyAttribution: a value reported before its write does not
// count for it, and a value the attribute has already is no modification.
func TestSubscribeAndModifyAttribution(t *testing.T) {
	seen := []string{"false", "true", "false"}
	if reportedSince(seen, 3, "true") {
		t.Error("the report of the first write counts for the third")
	}
	if !reportedSince([]string{"false", "true", "false", "true"}, 3, "true") {
		t.Error("the third write's own report does not count")
	}
	if err := checkEachModifies("false", []string{"true", "false", "true"}); err != nil {
		t.Error(err)
	}
	if checkEachModifies("true", []string{"true"}) == nil || checkEachModifies("1", []string{"2", "2"}) == nil {
		t.Error("a write of the value the attribute has passes for a modification")
	}
}
