// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"encoding/hex"
	"fmt"
	"net"
	"strconv"
	"testing"

	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	"thingfabric.dev/go-fabric/cluster/spec/networkcommissioning"
	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/thread/otbr/otbrtest"
)

func init() { registerGoCert(caseCNET421) }

const cnetSupport = "tc-cnet-support.ts"

// cnetThreadDeclare are the NetworkCommissioning codes of an endpoint with the
// Thread feature alone, as cluster/core.ThreadNetworkCommissioning serves it
// on the --otbr endpoint; the committed slices describe the Ethernet root.
var cnetThreadDeclare = map[string]string{
	"CNET.S": "1", "CNET.S.F00": "0", "CNET.S.F01": "1", "CNET.S.F02": "0",
	"CNET.S.C00.Rsp": "1", "CNET.S.C03.Rsp": "1", "CNET.S.C04.Rsp": "1", "CNET.S.C06.Rsp": "1", "CNET.S.C08.Rsp": "1",
}

// caseCNET421 mirrors TC-CNET-4.21 (TC-CNET-4.21.test.ts:9 at effbe2151,
// cnetClientCase, tc-cnet-support.ts:133-225), read mirrored as TC-CNET-4.20
// is: the Go TH sends the commands and the daemon's answers are what is held.
// matter.js's device configures Thread on its root; the daemon has Thread on
// the endpoint of the border router it is given (--otbr), which here is
// thread/otbr/otbrtest.
func caseCNET421() goCertCase {
	var node *client.Node
	var ctrl *gocontroller.Controller
	// The dataset of chip's TBRM cases and its Extended PAN ID, the
	// NetworkID (THREAD_DATASET, THREAD_NETWORK_ID, tc-cnet-support.ts:28-37).
	dataset, _ := hex.DecodeString("0e080000000000010000000300001235060004001fffe002082ad51c02fe8f64f20708fddb8af85255f93a051083e2b9b2cc609b" +
		"00125adbf823ea2ab20102c4d904100a133626c411d7de02a570ca3c3d80470c0402a0f7f8031054687265616441637469766554657374")
	network, _ := hex.DecodeString("2ad51c02fe8f64f2")
	bc := func(step uint64) *uint64 { return &step } // each step's number as Breadcrumb (tc-cnet-support.ts:68-69)
	step := func(n string, line int, title, pics string, cmd datatype.CommandID, name string, fields spec.Encodable) goStep {
		return goStep{n: n, line: line, file: cnetSupport, title: title, pics: pics, run: func(th *goTH) error {
			ep := datatype.EndpointNumber(th.extraEPs[0])
			from := mark(th)
			if _, err := th.invoke(node, cmdPath(ep, networkcommissioning.ClusterID, cmd), fields, true, client.InvokeOptions{}); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if _, err := awaitTHLine(th, from, certLogTimeout, "msg=matter.rx.im.invoke ", fmt.Sprintf(`req_paths="ep=%d cl=0x0031 cmd=0x%X"`, ep, cmd)); err != nil {
				return fmt.Errorf("the daemon received %s: %w", name, err)
			}
			th.note("%s NetworkingStatus=0; the daemon received it on endpoint %d", name, ep)
			return nil
		}}
	}
	return goCertCase{
		tc: "TC-CNET-4.21", line: 9, pics: []string{"CNET.C.F01"}, declare: cnetThreadDeclare,
		companion: func(t *testing.T) []string {
			t.Helper()
			agent := otbrtest.New(otbrtest.Options{})
			t.Cleanup(agent.Close)
			return []string{"--otbr", "http://" + net.JoinHostPort(agent.Host(), strconv.Itoa(agent.Port()))}
		},
		finalize: func(th *goTH) {
			// CommissioningComplete first, so that no armed fail-safe is
			// left for a fabric that is gone (tc-cnet-support.ts:130-131, :212-224).
			if node != nil {
				_, _ = th.invoke(node, cmdPath(0, generalcommissioning.ClusterID, generalcommissioning.CmdCommissioningComplete), nil, false, client.InvokeOptions{})
				_ = ctrl.Registry().Decommission(th.ctx, node)
			}
		},
		steps: []goStep{
			{n: "0", line: 144, file: cnetSupport, title: "Preconditions: the DUT commissions the TH", run: func(th *goTH) (err error) {
				if len(th.extraEPs) != 1 {
					return fmt.Errorf("the --otbr daemon serves %v beyond the committed endpoints; the border router is one", th.extraEPs)
				}
				from := mark(th)
				if ctrl, node, err = th.commission("dut"); err != nil {
					return err
				}
				if _, err := awaitTHLine(th, from, ddCommissioningLogTimeout, logCommissioned); err != nil {
					return err
				}
				th.note("commissioned; the TH logged its CommissioningComplete answered")
				return nil
			}},
			step("1", 147, "DUT sends the ScanNetwork command to the TH", "CNET.C.C00.Tx", networkcommissioning.CmdScanNetworks, "scanNetworks", networkcommissioning.ScanNetworksRequest{Breadcrumb: bc(1)}),
			{n: "2", line: 153, file: cnetSupport, title: "DUT sends the ArmFailSafe command to the TH", run: func(th *goTH) error {
				// FAIL_SAFE_SECONDS (tc-cnet-support.ts:22).
				if _, err := th.invoke(node, cmdPath(0, generalcommissioning.ClusterID, generalcommissioning.CmdArmFailSafe),
					generalcommissioning.ArmFailSafeRequest{ExpiryLengthSeconds: 60, Breadcrumb: 2}, true, client.InvokeOptions{}); err != nil {
					return fmt.Errorf("armFailSafe: %w", err)
				}
				th.note("armFailSafe ErrorCode=0")
				return nil
			}},
			step("3", 186, "DUT sends the AddOrUpdateThreadNetwork command to the TH", "CNET.C.C03.Tx", networkcommissioning.CmdAddOrUpdateThreadNetwork, "addOrUpdateThreadNetwork", networkcommissioning.AddOrUpdateThreadNetworkRequest{OperationalDataset: dataset, Breadcrumb: bc(3)}),
			step("4", 192, "DUT sends the ConnectNetwork command to the TH", "CNET.C.C06.Tx", networkcommissioning.CmdConnectNetwork, "connectNetwork", networkcommissioning.ConnectNetworkRequest{NetworkId: network, Breadcrumb: bc(4)}),
			step("5", 198, "DUT sends the ReorderNetwork command to the TH", "CNET.C.C08.Tx", networkcommissioning.CmdReorderNetwork, "reorderNetwork", networkcommissioning.ReorderNetworkRequest{NetworkId: network, NetworkIndex: 0, Breadcrumb: bc(5)}),
			step("6", 206, "DUT sends the RemoveNetwork command to the TH", "CNET.C.C04.Tx", networkcommissioning.CmdRemoveNetwork, "removeNetwork", networkcommissioning.RemoveNetworkRequest{NetworkId: network, Breadcrumb: bc(6)}),
		},
	}
}
