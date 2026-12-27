// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	tbrm "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	dgthread "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
	"thingfabric.dev/go-fabric/tlv"
)

// The two Thread cases of a controller: the DUT sends the commands of
// ThreadNetworkDiagnostics and ThreadBorderRouterManagement. The TH is the
// daemon on a simulated border router (thread/otbr/otbrtest), whose endpoint
// carries both clusters; matter.js's THs are chip's apps, with
// ThreadNetworkDiagnostics on the root (`ENDPOINT`, TC-DGTHREAD-3.4.test.ts:22-30) and
// ThreadBorderRouterManagement on the network-manager app
// (certTest, TC-TBRM-3.1.test.ts:133-141).

func init() {
	registerGoCert(caseDGTHREAD34)
	registerGoCert(caseTBRM31)
}

// threadDUT is the DUT of one of the cases and the node it commissioned.
type threadDUT struct {
	ctrl *gocontroller.Controller
	node *client.Node
}

// borderRouter starts the simulated border router the TH is given.
func borderRouter(t *testing.T) []string {
	t.Helper()
	agent := otbrtest.New(otbrtest.Options{})
	t.Cleanup(agent.Close)
	return []string{"--otbr", "http://" + net.JoinHostPort(agent.Host(), strconv.Itoa(agent.Port()))}
}

func (d *threadDUT) commission(th *goTH) (err error) {
	if len(th.extraEPs) != 1 {
		return fmt.Errorf("the --otbr daemon serves %v beyond the committed endpoints; the border router is one", th.extraEPs)
	}
	from := mark(th)
	if d.ctrl, d.node, err = th.commission("dut"); err != nil {
		return err
	}
	if _, err := awaitTHLine(th, from, ddCommissioningLogTimeout, logCommissioned); err != nil {
		return err
	}
	th.note("the DUT commissioned the TH")
	return nil
}

func (d *threadDUT) finalize(th *goTH) {
	if d.node != nil {
		_ = d.ctrl.Registry().Decommission(th.ctx, d.node)
	}
}

// invokeSeen sends cmd from the DUT to the border router's endpoint and returns
// the answer and the fields the TH received.
func (d *threadDUT) invokeSeen(th *goTH, cluster datatype.ClusterID, cmd datatype.CommandID, name string, fields spec.Encodable, opts client.InvokeOptions) (client.Result, observedInvoke, error) {
	if d.node == nil {
		return client.Result{}, observedInvoke{}, errors.New("the DUT commissioned no TH")
	}
	before, err := th.observedMark()
	if err != nil {
		return client.Result{}, observedInvoke{}, err
	}
	res, err := th.invoke(d.node, cmdPath(datatype.EndpointNumber(th.extraEPs[0]), cluster, cmd), fields, false, opts)
	if err != nil {
		return res, observedInvoke{}, fmt.Errorf("%s: %w", name, err)
	}
	seen, err := th.receivedCommand(before, cluster, cmd, name)
	return res, seen, err
}

// caseDGTHREAD34 mirrors TC-DGTHREAD-3.4 (certTest, TC-DGTHREAD-3.4.test.ts:27).
func caseDGTHREAD34() goCertCase {
	d := &threadDUT{}
	return goCertCase{
		tc: "TC-DGTHREAD-3.4", line: 27, role: roleDUT, pics: []string{"DGTHREAD.C"}, companion: borderRouter, observe: true, finalize: d.finalize,
		// MATTERJS_CONTROLLER_PICS, InProcessControllerAdapter.ts:350-352.
		declare: map[string]string{"DGTHREAD.C": "1", "DGTHREAD.C.C00.Tx": "1", "DGTHREAD.C.A0006": "1"},
		steps: []goStep{
			{n: "1", line: 35, title: "Commission TH to DUT", run: d.commission},
			{n: "2", line: 38, title: "DUT sends ResetCounts Command to TH", pics: "DGTHREAD.C.C00.Tx", run: func(th *goTH) error {
				_, seen, err := d.invokeSeen(th, dgthread.ClusterID, dgthread.CmdResetCounts, "ResetCounts", nil, client.InvokeOptions{})
				if err != nil {
					return err
				}
				if seen.Request != "" {
					if n, err := observedNode(seen.Request); err != nil || len(n.Children) != 0 {
						return fmt.Errorf("the TH received ResetCounts with fields: %s (%w)", seen.Request, err)
					}
				}
				th.note("the TH received ResetCounts without fields on endpoint %d and answered success", th.extraEPs[0])
				return nil
			}},
			{n: "3", line: 54, title: "DUT reads OverrunCount attribute from TH", pics: "DGTHREAD.C.A0006", run: func(th *goTH) error {
				if d.node == nil {
					return errors.New("the DUT commissioned no TH")
				}
				v, err := th.readValue(d.node, attrPath(datatype.EndpointNumber(th.extraEPs[0]), dgthread.ClusterID, dgthread.AttrOverrunCount))
				if err != nil {
					return err
				}
				if v.El.Type < tlv.TypeUnsignedInt1 || v.El.Type > tlv.TypeUnsignedInt8 {
					return fmt.Errorf("OverrunCount is %s, not an unsigned integer", describeNode(v))
				}
				th.note("OverrunCount=%d", v.El.Uint)
				return nil
			}},
		},
	}
}

// tbrmTimed is the timed interaction of both Set commands
// (TIMED_INTERACTION_TIMEOUT, TC-TBRM-3.1.test.ts:24).
const tbrmTimed = 2 * time.Second

// The datasets of the case (ACTIVE_DATASET, PENDING_DATASET,
// TC-TBRM-3.1.test.ts:27-42); the delay timer of the pending one is 300 s, so
// that it does not become the active one before step 4 reads both.
const (
	tbrmActive = "0e080000000000010000000300001235060004001fffe002082ad51c02fe8f64f20708fddb8af85255f93a051083e2b9b2cc609b" +
		"00125adbf823ea2ab20102c4d904100a133626c411d7de02a570ca3c3d80470c0402a0f7f8031054687265616441637469766554657374"
	tbrmPending = "0e080000000000020000330800000000000100003404000493e035060004001fffe002082ad51c02fe8f64f20708fddb8af852" +
		"55f93a051083e2b9b2cc609b00125adbf823ea2ab20102c4d904100a133626c411d7de02a570ca3c3d80470c0402a0f7f8030d" +
		"54687265616450656e64696e67000300000c"
)

// caseTBRM31 mirrors TC-TBRM-3.1 (certTest, TC-TBRM-3.1.test.ts:133).
func caseTBRM31() goCertCase {
	d := &threadDUT{}
	active, err := hex.DecodeString(tbrmActive)
	if err != nil {
		panic(err)
	}
	pending, err := hex.DecodeString(tbrmPending)
	if err != nil {
		panic(err)
	}
	const breadcrumb = uint64(2) // `BREADCRUMB`, TC-TBRM-3.1.test.ts:45
	general := func(th *goTH, cmd datatype.CommandID, name string, fields spec.Encodable) error {
		if _, err := th.invoke(d.node, cmdPath(0, generalcommissioning.ClusterID, cmd), fields, true, client.InvokeOptions{}); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	// The dataset read back is compared with the one set, as matter.js does
	// beyond the plan (expectDataset, TC-TBRM-3.1.test.ts:120-131).
	get := func(cmd datatype.CommandID, name string, fields spec.Encodable, want []byte) func(*goTH) error {
		return func(th *goTH) error {
			res, _, err := d.invokeSeen(th, tbrm.ClusterID, cmd, name, fields, client.InvokeOptions{})
			if err != nil {
				return err
			}
			var resp tbrm.DatasetResponse
			if err := resp.DecodeTLV(res.Fields); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if !bytes.Equal(resp.Dataset, want) {
				return fmt.Errorf("%s answered %X, want %X", name, resp.Dataset, want)
			}
			th.note("the TH received %s and answered the dataset set before (%d bytes)", name, len(want))
			return nil
		}
	}
	return goCertCase{
		tc: "TC-TBRM-3.1", line: 133, role: roleDUT, pics: []string{"TBRM.C"}, companion: borderRouter, observe: true, finalize: d.finalize,
		// MATTERJS_CONTROLLER_PICS, InProcessControllerAdapter.ts:395-399.
		declare: map[string]string{"TBRM.C": "1", "TBRM.C.C00.Tx": "1", "TBRM.C.C01.Tx": "1", "TBRM.C.C03.Tx": "1", "TBRM.C.C04.Tx": "1"},
		steps: []goStep{
			{n: "0", line: 142, title: "Preconditions: the DUT commissions the TH", run: d.commission},
			{n: "1", line: 159, title: "In a CASE session, DUT sends SetActiveDatasetRequest to TH", pics: "TBRM.C.C03.Tx", run: func(th *goTH) error {
				if d.node == nil {
					return errors.New("the DUT commissioned no TH")
				}
				// FAIL_SAFE_SECONDS, TC-TBRM-3.1.test.ts:44.
				if err := general(th, generalcommissioning.CmdArmFailSafe, "ArmFailSafe", generalcommissioning.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 1}); err != nil {
					return err
				}
				bc := breadcrumb
				_, seen, err := d.invokeSeen(th, tbrm.ClusterID, tbrm.CmdSetActiveDatasetRequest, "SetActiveDatasetRequest", tbrm.SetActiveDatasetRequestRequest{ActiveDataset: active, Breadcrumb: &bc}, client.InvokeOptions{Timed: true, TimedTimeout: tbrmTimed})
				if err != nil {
					return err
				}
				var req tbrm.SetActiveDatasetRequestRequest
				if err := decodeObserved(seen.Request, &req); err != nil {
					return err
				}
				if !bytes.Equal(req.ActiveDataset, active) || req.Breadcrumb == nil || *req.Breadcrumb != breadcrumb {
					return errors.New("the TH received another ActiveDataset or Breadcrumb than the DUT sent")
				}
				if err := general(th, generalcommissioning.CmdCommissioningComplete, "CommissioningComplete", nil); err != nil {
					return err
				}
				th.note("the TH received the ActiveDataset (%d bytes) and Breadcrumb %d and answered success once its border router had it", len(active), breadcrumb)
				return nil
			}},
			{n: "2", line: 199, title: "In a CASE session, DUT sends SetPendingDatasetRequest to TH", pics: "TBRM.C.C04.Tx", run: func(th *goTH) error {
				_, seen, err := d.invokeSeen(th, tbrm.ClusterID, tbrm.CmdSetPendingDatasetRequest, "SetPendingDatasetRequest", tbrm.SetPendingDatasetRequestRequest{PendingDataset: pending}, client.InvokeOptions{Timed: true, TimedTimeout: tbrmTimed})
				if err != nil {
					return err
				}
				var req tbrm.SetPendingDatasetRequestRequest
				if err := decodeObserved(seen.Request, &req); err != nil {
					return err
				}
				if !bytes.Equal(req.PendingDataset, pending) {
					return errors.New("the TH received another PendingDataset than the DUT sent")
				}
				th.note("the TH received the PendingDataset (%d bytes)", len(pending))
				return nil
			}},
			{n: "3", line: 220, title: "In a CASE session, DUT sends GetActiveDatasetRequest to TH", pics: "TBRM.C.C00.Tx", run: get(tbrm.CmdGetActiveDatasetRequest, "GetActiveDatasetRequest", tbrm.GetActiveDatasetRequestRequest{}, active)},
			{n: "4", line: 237, title: "In a CASE session, DUT sends GetPendingDatasetRequest to TH", pics: "TBRM.C.C01.Tx", run: get(tbrm.CmdGetPendingDatasetRequest, "GetPendingDatasetRequest", tbrm.GetPendingDatasetRequestRequest{}, pending)},
		},
	}
}
