// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/cluster/spec/descriptor"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/setup"
)

// The device-side DD cases: matter.js's TC-DD-3.18, 3.20 and 3.21 have its
// controller as the DUT commissioner and all-clusters apps as the THs.
// Read mirrored, the daemon is the commissionee: it advertises the
// discriminator its code names and no other, it is commissioned from its
// QR code, it goes back into commissioning mode once its last fabric is
// removed, and it serves the endpoints the case reaches. The DD cases
// whose substance is the controller's alone (parsing and refusing
// onboarding payloads) are in gocert_dddut_test.go.

func init() {
	for _, c := range []func() goCertCase{caseDD318, caseDD320, caseDD321} {
		registerGoCert(c)
	}
}

// The DD budgets (support/chip-testing/test/cert/tc-dd-support.ts:83-84,
// :928, :939).
const (
	ddCommissioningLogTimeout = 30 * time.Second
	ddMDNSTimeout             = 30 * time.Second
	ddAbsentGiveUp            = 20 * time.Second
	ddAbsentWait              = 90 * time.Second
)

// ddPICS is the DD cases' PICS (TC-DD-3.20.test.ts:40).
var ddPICS = []string{"MCORE.ROLE.COMMISSIONER", "MCORE.DD.QR_COMMISSIONING"}

// ddRun is a DD case's commissioner and the nodes it commissioned.
type ddRun struct {
	ctrl  *gocontroller.Controller
	nodes map[*bridgeProcess]*client.Node
}

func (d *ddRun) setup(th *goTH) error {
	if d.ctrl != nil {
		return nil
	}
	var err error
	if d.ctrl, err = th.controller("dut"); err != nil {
		return err
	}
	d.nodes = map[*bridgeProcess]*client.Node{}
	return nil
}

// discriminatorHonored is recordDiscriminatorHonored
// (tc-dd-support.ts:987-1014), read mirrored: a code naming a discriminator
// no device advertises commissions nothing — the daemon answers to its own
// discriminator only — and the daemon stays commissionable.
func (d *ddRun) discriminatorHonored(devices ...*bridgeProcess) func(th *goTH) error {
	return func(th *goTH) error {
		if err := d.setup(th); err != nil {
			return err
		}
		dev := th.dut
		// absentDiscriminator (tc-dd-support.ts:950-960): the device's
		// discriminator with every bit flipped, which no device of the run
		// may advertise.
		absent := dev.info.discriminator ^ 0xFFF
		if slices.ContainsFunc(devices, func(b *bridgeProcess) bool { return b.info.discriminator == absent }) {
			return fmt.Errorf("discriminator %d was meant to name no device in this run", absent)
		}
		code, err := qrWith(dev.info.qrCode, absent)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(th.ctx, ddAbsentGiveUp)
		defer cancel()
		if n, err := d.ctrl.Pair(ctx, gocontroller.ByCode(code), gocontroller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}}); err == nil {
			_ = d.ctrl.Registry().Decommission(th.ctx, n)
			return fmt.Errorf("a code naming discriminator %d commissioned a device", absent)
		}
		// The probe is recordCommissionable (tc-dd-support.ts:992).
		for _, b := range append([]*bridgeProcess{dev}, devices...) {
			if _, err := th.commissionableOf(b); err != nil {
				return fmt.Errorf("after the refused code: %w", err)
			}
		}
		th.note("a code naming discriminator %d (no device advertises it) commissioned nothing within %s; the device still advertises %d", absent, ddAbsentGiveUp, dev.info.discriminator)
		return nil
	}
}

// reCommissionablePublished is the daemon naming the DNS-SD instance it
// publishes its commissionable record under (bridge/bridge.go
// matter.mdns.commissioning_published) — the line matter.js reads its own
// TH's instance from (COMMISSIONABLE_INSTANCE, tc-dd-support.ts:1164-1167).
var reCommissionablePublished = regexp.MustCompile(`msg=matter\.mdns\.commissioning_published .*?instance=([0-9A-Fa-f]+)`)

// commissionableInstances is thCommissionableInstanceNames
// (tc-dd-support.ts:1181-1213): every instance name the device's own log
// says it has published its commissionable record under, since its start
// — a device may publish again under another name, and a resolver may
// still hold the earlier one. It waits up to COMMISSIONING_LOG_TIMEOUT for
// the first; matter.js waits that long for the device to decide what it
// advertises (ADVERTISING_DECIDED :246-250) and INSTANCE_NAME_DELAY more
// (:1170) for the name, which the daemon states on one line. Empty where
// the log names none, and the caller then matches by discriminator.
func commissionableInstances(th *goTH, dev *bridgeProcess) []string {
	read := func() []string {
		var out []string
		for _, m := range reCommissionablePublished.FindAllStringSubmatch(dev.snapshotStderr(), -1) {
			if !slices.Contains(out, m[1]) {
				out = append(out, m[1])
			}
		}
		return out
	}
	waitFor(th.ctx, ddCommissioningLogTimeout, func() bool { return len(read()) > 0 })
	return read()
}

// commissionableOf is commissionableCheck (tc-dd-support.ts:1219-1222): the
// device can be found as commissionable, under an instance name its log has. A
// record under another name is no evidence; it may be of another device or of
// a daemon that is gone.
func (th *goTH) commissionableOf(dev *bridgeProcess) (*discovery.Device, error) {
	instances := commissionableInstances(th, dev)
	found, err := th.commissionableAmong(dev.info.discriminator, dev.info.port, ddMDNSTimeout, instances)
	if err != nil {
		return nil, err
	}
	if len(instances) == 0 {
		th.note("the device's log names no commissionable instance; %s was matched by discriminator %d", found.InstanceID, dev.info.discriminator)
	}
	return found, nil
}

// commissionableStep is recordCommissionable (tc-dd-support.ts:1228-1234),
// which is commissionableCheck recorded.
func (d *ddRun) commissionableStep(b func(th *goTH) *bridgeProcess) func(th *goTH) error {
	return func(th *goTH) error {
		if err := d.setup(th); err != nil {
			return err
		}
		dev := b(th)
		found, err := th.commissionableOf(dev)
		if err != nil {
			return err
		}
		th.note("commissionable record %s for discriminator %d, the instance the device's log names", found.InstanceID, dev.info.discriminator)
		return nil
	}
}

// parseStep is recordParse (tc-dd-support.ts:312-341), read mirrored: the
// QR code the device prints decodes to its own discriminator and passcode.
func parseStep(b func(th *goTH) *bridgeProcess) func(th *goTH) error {
	return func(th *goTH) error {
		dev := b(th)
		p, err := setup.DecodeQRCode(dev.info.qrCode)
		if err != nil {
			return fmt.Errorf("the device's QR code %q: %w", dev.info.qrCode, err)
		}
		if p.Discriminator != dev.info.discriminator || p.Passcode != dev.info.passcode {
			return fmt.Errorf("the QR code names discriminator %d passcode %d, the device %d and %d", p.Discriminator, p.Passcode, dev.info.discriminator, dev.info.passcode)
		}
		th.note("QR %s: version %d, vendor 0x%04X product 0x%04X, flow %d, discriminator %d", dev.info.qrCode, p.Version, p.VendorID, p.ProductID, p.CustomFlow, p.Discriminator)
		return nil
	}
}

// commissionByQR is commissionByQr (tc-dd-support.ts:1788): the device is
// commissioned from its QR code and advertises its operational record.
func (d *ddRun) commissionByQR(b func(th *goTH) *bridgeProcess) func(th *goTH) error {
	return func(th *goTH) error {
		if err := d.setup(th); err != nil {
			return err
		}
		dev := b(th)
		n, err := th.pair(d.ctrl, dev.info.qrCode)
		if err != nil {
			return err
		}
		d.nodes[dev] = n
		addr, ok := n.PeerAddress()
		if !ok {
			return errors.New("the commissioned node has no operational address")
		}
		inst := operationalInstance(d.ctrl.Fabric().Identity.CompressedFabricID, addr.NodeID)
		if _, err := th.operationalPresent(inst, ddCommissioningLogTimeout); err != nil {
			return err
		}
		th.note("commissioned from %s as node %d; it advertises %s", dev.info.qrCode, addr.NodeID, inst)
		return nil
	}
}

// interacts is TC-DD-3.18's step 4: the commissioner still reads the
// device.
func (d *ddRun) interacts(b func(th *goTH) *bridgeProcess) func(th *goTH) error {
	return func(th *goTH) error {
		n := d.nodes[b(th)]
		if n == nil {
			return errors.New("the device was not commissioned by the preceding steps")
		}
		v, err := th.readValue(n, attrPath(0, basicinfo.ClusterID, basicinfo.AttrVendorId))
		if err != nil {
			return err
		}
		th.note("read VendorID 0x%04X", v.El.Uint)
		return nil
	}
}

func dutDevice(th *goTH) *bridgeProcess { return th.dut }

// caseDD318 mirrors TC-DD-3.18: two devices commissioned in turn from
// their QR codes, both reachable after. Steps 1.a and 1.b hold each TH to
// its own instance (commissionableCheck, TC-DD-3.18.test.ts:130, :142).
func caseDD318() goCertCase {
	d := &ddRun{}
	var th2 *bridgeProcess
	second := func(th *goTH) *bridgeProcess {
		if th2 == nil {
			th2 = th.device(1)
		}
		return th2
	}
	return goCertCase{
		tc: "TC-DD-3.18", line: 97, pics: ddPICS,
		steps: []goStep{
			{n: "0", line: 103, title: "the commissioner uses the discriminator the code names", run: func(th *goTH) error {
				return d.discriminatorHonored(second(th))(th)
			}},
			{n: "1.a", line: 113, title: "TH1 in commissioning mode", run: func(th *goTH) error {
				if th.dut.info.discriminator == second(th).info.discriminator {
					return errors.New("the two THs advertise the same discriminator")
				}
				return d.commissionableStep(dutDevice)(th)
			}},
			{n: "1.b", line: 137, title: "TH2 in commissioning mode", run: d.commissionableStep(second)},
			{n: "2.a", line: 146, pics: "MCORE.DD.SCAN_QR_CODE", title: "scan TH1's QR code", run: parseStep(dutDevice)},
			{n: "2.b", line: 159, title: "commission TH1 from its QR code", run: d.commissionByQR(dutDevice)},
			{n: "3.a", line: 183, pics: "MCORE.DD.SCAN_QR_CODE", title: "scan TH2's QR code", run: parseStep(second)},
			{n: "3.b", line: 196, title: "commission TH2 from its QR code", run: d.commissionByQR(second)},
			{n: "4.a", line: 219, title: "the commissioner can still interact with TH1", run: d.interacts(dutDevice)},
			{n: "4.b", line: 225, title: "the commissioner can still interact with TH2", run: d.interacts(second)},
		},
	}
}

// caseDD320 mirrors TC-DD-3.20: commissioned, unpaired, back into
// commissioning mode, commissioned again.
func caseDD320() goCertCase {
	d := &ddRun{}
	var unpairedAt int
	return goCertCase{
		tc: "TC-DD-3.20", line: 38, pics: ddPICS,
		steps: []goStep{
			{n: "0", line: 43, title: "the commissioner uses the discriminator the code names", run: d.discriminatorHonored()},
			{n: "1", line: 53, title: "TH in commissioning mode", run: d.commissionableStep(dutDevice)},
			{n: "2.a", line: 59, pics: "MCORE.DD.SCAN_QR_CODE", title: "scan TH's QR code", run: parseStep(dutDevice)},
			{n: "2.b", line: 71, title: "commission TH from its QR code", run: d.commissionByQR(dutDevice)},
			// recordUnpair (tc-dd-support.ts:1620-1666 at 2fc8945be): the
			// removed fabric's operational instance answers before the
			// removal — the control of the absence check after it — then
			// the fabric removal, and the device ending the fabric's
			// presence: its operational record withdrawn, as its log
			// reports, and unanswered on the wire.
			{n: "3", line: 85, title: "unpair the TH", run: func(th *goTH) error {
				n := d.nodes[th.dut]
				if n == nil {
					return errors.New("the TH was not commissioned by the preceding step")
				}
				fi, err := th.ownFabricIndex(n)
				if err != nil {
					return err
				}
				addr, _ := n.PeerAddress()
				inst := operationalInstance(d.ctrl.Fabric().Identity.CompressedFabricID, addr.NodeID)
				live, err := th.operationalPresent(inst, ddMDNSTimeout)
				if err != nil {
					return fmt.Errorf("before the removal: %w", err)
				}
				th.note("the TH answered for %s before the removal", inst)
				unpairedAt = len(th.dut.snapshotStderr())
				if err := d.ctrl.Registry().Decommission(th.ctx, n); err != nil {
					return fmt.Errorf("RemoveFabric: %w", err)
				}
				delete(d.nodes, th.dut)
				if !waitFor(th.ctx, 15*time.Second, func() bool {
					return strings.Contains(th.dut.snapshotStderr()[unpairedAt:], "msg=matter.mdns.fabric_withdrawn")
				}) {
					return errors.New("the TH logged no withdrawal of the removed fabric's record")
				}
				if err := th.operationalAbsent(inst, live, ddCommissioningLogTimeout); err != nil {
					return err
				}
				th.note("removed fabric %d; the TH withdrew %s", fi, inst)
				return nil
			}},
			// recordBackInCommissioningMode (tc-dd-support.ts:1691-1742): the
			// device without a fabric opens its window again and advertises.
			{n: "4", line: 93, title: "the TH back in commissioning mode", run: func(th *goTH) error {
				if !waitFor(th.ctx, ddCommissioningLogTimeout, func() bool {
					return strings.Contains(th.dut.snapshotStderr()[unpairedAt:], "msg=commissioning.own_window.open")
				}) {
					return errors.New("the TH logged no reopened commissioning window after its last fabric left")
				}
				return d.commissionableStep(dutDevice)(th)
			}},
			{n: "5.a", line: 100, pics: "MCORE.DD.SCAN_QR_CODE", title: "scan TH's QR code", run: parseStep(dutDevice)},
			{n: "5.b", line: 112, title: "commission TH from its QR code again", run: d.commissionByQR(dutDevice)},
		},
	}
}

// caseDD321 mirrors TC-DD-3.21: commissioned from its QR code, the device's
// On/Off Light endpoints each take an On.
func caseDD321() goCertCase {
	d := &ddRun{}
	return goCertCase{
		tc: "TC-DD-3.21", line: 84, pics: ddPICS,
		steps: []goStep{
			{n: "0", line: 89, title: "the commissioner uses the discriminator the code names", run: d.discriminatorHonored()},
			{n: "1", line: 99, title: "TH in commissioning mode", run: d.commissionableStep(dutDevice)},
			{n: "2.a", line: 105, pics: "MCORE.DD.SCAN_QR_CODE", title: "scan TH's QR code", run: parseStep(dutDevice)},
			{n: "2.b", line: 117, title: "commission TH from its QR code", run: d.commissionByQR(dutDevice)},
			{n: "3", line: 131, title: "each On/Off Light endpoint takes an On", run: func(th *goTH) error {
				n := d.nodes[th.dut]
				if n == nil {
					return errors.New("the TH was not commissioned by the preceding step")
				}
				eps, err := onOffLightEndpoints(th, n)
				if err != nil {
					return err
				}
				// The TS holds its all-clusters TH to two such endpoints
				// (TC-DD-3.21.test.ts:141-145), that app's topology; the reference daemon's
				// topology has what it has, and the step is about each.
				if len(eps) == 0 {
					return errors.New("the TH implements the On/Off Light device type on no endpoint")
				}
				for _, ep := range eps {
					if _, err := th.invoke(n, cmdPath(datatype.EndpointNumber(ep), onoff.ClusterID, onoff.CmdOn), emptyFields, false, client.InvokeOptions{}); err != nil {
						return err
					}
					v, err := th.readValue(n, attrPath(datatype.EndpointNumber(ep), onoff.ClusterID, onoff.AttrOnOff))
					if err != nil {
						return err
					}
					if !v.El.Bool {
						return fmt.Errorf("endpoint %d reports OnOff false after the On", ep)
					}
				}
				th.note("On/Off Light endpoints %v each took an On and report OnOff true", eps)
				return nil
			}},
		},
	}
}

// onOffLightEndpoints is TC-DD-3.21.test.ts:50-82: the root's PartsList
// entries whose DeviceTypeList holds the On/Off Light (0x0100, :36).
func onOffLightEndpoints(th *goTH, n *client.Node) ([]uint16, error) {
	parts, err := th.readValue(n, attrPath(0, descriptor.ClusterID, descriptor.AttrPartsList))
	if err != nil {
		return nil, err
	}
	var out []uint16
	for _, p := range parts.Children {
		ep := uint16(p.El.Uint) //nolint:gosec // an endpoint number
		dts, err := th.readValue(n, attrPath(datatype.EndpointNumber(ep), descriptor.ClusterID, descriptor.AttrDeviceTypeList))
		if err != nil {
			return nil, err
		}
		for _, dt := range dts.Children {
			if id, ok := structField(dt, 0); ok && id.El.Uint == 0x0100 {
				out = append(out, ep)
				break
			}
		}
	}
	return out, nil
}
