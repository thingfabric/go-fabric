// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/mattercert"
	"thingfabric.dev/go-fabric/tlv"
)

// TC-DA-1.3 and TC-OPCREDS-3.3 with the Go controller as the DUT. Both prove
// the controller by the fields of the commands its device received. matter.js
// reads them from the device's log; the reference daemon writes them to a file
// (--th-observe, examples/reference-bridge/observe.go), as the TLV of the
// command, and they are decoded here with the clusters' definitions.

func init() {
	registerGoCert(caseDA13)
	registerGoCert(caseOPCREDS33)
}

// observedInvoke is a line of the daemon's --th-observe file.
type observedInvoke struct {
	Endpoint datatype.EndpointNumber `json:"endpoint"`
	Cluster  datatype.ClusterID      `json:"cluster"`
	Command  datatype.CommandID      `json:"command"`
	Fabric   datatype.FabricIndex    `json:"fabric"`
	PASE     bool                    `json:"pase"`
	Request  string                  `json:"request"`
	Response string                  `json:"response"`
	Status   contract.Status         `json:"status"`
}

// observedMark is where the daemon's file stands now.
func (th *goTH) observedMark() (int, error) {
	all, err := th.observedFrom(0)
	return len(all), err
}

// observedFrom are the commands the daemon served from entry at on.
func (th *goTH) observedFrom(at int) ([]observedInvoke, error) {
	if th.observed == "" {
		return nil, errors.New("the case does not run its daemon with --th-observe")
	}
	data, err := os.ReadFile(th.observed)
	if err != nil {
		return nil, err
	}
	var out []observedInvoke
	for line := range strings.Lines(string(data)) {
		if !strings.HasSuffix(line, "\n") {
			break // being written
		}
		var in observedInvoke
		if err := json.Unmarshal([]byte(line), &in); err != nil {
			return nil, fmt.Errorf("the daemon's observed command %q: %w", line, err)
		}
		out = append(out, in)
	}
	if at > len(out) {
		return nil, fmt.Errorf("the daemon's file holds %d commands, fewer than the %d before", len(out), at)
	}
	return out[at:], nil
}

// receivedCommand waits for the daemon to serve a command from entry at on.
func (th *goTH) receivedCommand(at int, cluster datatype.ClusterID, command datatype.CommandID, name string) (observedInvoke, error) {
	var found observedInvoke
	var err error
	if !waitFor(th.ctx, ddCommissioningLogTimeout, func() bool {
		var all []observedInvoke
		if all, err = th.observedFrom(at); err != nil {
			return true
		}
		for _, in := range all {
			if in.Cluster == cluster && in.Command == command {
				found = in
				return true
			}
		}
		return false
	}) {
		return found, fmt.Errorf("the TH received no %s", name)
	}
	return found, err
}

func (th *goTH) receivedOpCreds(at int, command datatype.CommandID, name string) (observedInvoke, error) {
	return th.receivedCommand(at, opdef.ClusterID, command, name)
}

// decodeObserved decodes the TLV of a command's fields into v.
func decodeObserved(h string, v interface{ DecodeTLV(n spec.Node) error }) error {
	n, err := observedNode(h)
	if err != nil {
		return err
	}
	return v.DecodeTLV(n)
}

func observedNode(h string) (spec.Node, error) {
	b, err := hex.DecodeString(h)
	if err != nil {
		return spec.Node{}, err
	}
	if len(b) == 0 {
		return spec.Node{}, errors.New("the TH recorded no fields")
	}
	return spec.ReadElement(tlv.NewDecoder(b))
}

// --- TC-DA-1.3 -------------------------------------------------------------------

// attestationNonceLength is §11.18.6.1's (NONCE_LENGTH, tc-da-support.ts:13 at
// effbe2151).
const attestationNonceLength = 32

type da13Run struct {
	dut dutRun
	// nonces are Nonce_1 and Nonce_2, requests what the TH received.
	marks    [2]int
	requests [2]observedInvoke
	nonces   [2][]byte
}

// caseDA13 mirrors TC-DA-1.3 (certTest, TC-DA-1.3.test.ts:101 at effbe2151): the DUT draws a
// new 32-byte AttestationNonce for every commissioning.
func caseDA13() goCertCase {
	r := &da13Run{}
	commission := func(i int) func(th *goTH) error {
		return func(th *goTH) (err error) {
			if err := r.dut.setup(th); err != nil {
				return err
			}
			if r.marks[i], err = th.observedMark(); err != nil {
				return err
			}
			return r.dut.commission(th, th.dut.info.qrCode)
		}
	}
	length := func(i int) func(th *goTH) error {
		return func(th *goTH) (err error) {
			if r.requests[i], err = th.receivedOpCreds(r.marks[i], opdef.CmdAttestationRequest, "AttestationRequest"); err != nil {
				return err
			}
			var req opdef.AttestationRequestRequest
			if err := decodeObserved(r.requests[i].Request, &req); err != nil {
				return err
			}
			if len(req.AttestationNonce) != attestationNonceLength {
				return fmt.Errorf("Nonce_%d is %d bytes, %d expected", i+1, len(req.AttestationNonce), attestationNonceLength)
			}
			r.nonces[i] = req.AttestationNonce
			th.note("the TH received an AttestationRequest; Nonce_%d is %d bytes", i+1, len(req.AttestationNonce))
			return nil
		}
	}
	received := func(i int) func(th *goTH) error {
		return func(th *goTH) error {
			if r.requests[i].Request == "" {
				return errors.New("the TH received no AttestationRequest")
			}
			th.note("AttestationRequest over PASE: %v", r.requests[i].PASE)
			return nil
		}
	}
	nonce := func(i int) func(th *goTH) error {
		return func(th *goTH) error {
			if len(r.nonces[i]) == 0 {
				return fmt.Errorf("the TH recorded no Nonce_%d", i+1)
			}
			th.note("Nonce_%d = %x", i+1, r.nonces[i])
			return nil
		}
	}
	return goCertCase{
		tc: "TC-DA-1.3", line: 101, role: roleDUT, observe: true, pics: []string{"MCORE.ROLE.COMMISSIONER"},
		steps: []goStep{
			{n: "1", line: 106, title: "Start the commissioning process of TH1 on DUT", run: commission(0)},
			{n: "2", line: 107, title: "DUT generates 32-byte AttestationNonce", run: length(0)},
			{n: "3", line: 108, title: "DUT sends AttestationRequest with AttestationNonce to TH1", run: received(0)},
			{n: "4", line: 111, title: "TH1 records the AttestationNonce as Nonce_1", run: nonce(0)},
			{n: "5", line: 114, title: "TH1 responds with a well-formed AttestationResponse", run: func(th *goTH) error {
				var resp opdef.AttestationResponse
				if err := decodeObserved(r.requests[0].Response, &resp); err != nil {
					return err
				}
				if len(resp.AttestationElements) == 0 || len(resp.AttestationSignature) == 0 {
					return fmt.Errorf("the TH answered with %d bytes of AttestationElements and a signature of %d", len(resp.AttestationElements), len(resp.AttestationSignature))
				}
				th.note("the TH answered with %d bytes of AttestationElements", len(resp.AttestationElements))
				return nil
			}},
			{n: "6", line: 115, title: "DUT completes the commissioning process successfully", run: func(th *goTH) error {
				if r.dut.node == nil {
					return errors.New("step 1 commissioned no node")
				}
				in, err := th.receivedCommand(r.marks[0], gcdef.ClusterID, gcdef.CmdCommissioningComplete, "CommissioningComplete")
				if err != nil {
					return err
				}
				return completed(th, in)
			}},
			{n: "7", line: 127, title: "Factory reset TH1 so that it is commissionable again", run: func(th *goTH) error {
				restored, err := r.dut.restore(th)
				if err == nil && !restored {
					err = errors.New("TH1 was not commissioned before the reset")
				}
				return err
			}},
			{n: "8", line: 132, title: "Start the commissioning process of TH1 on DUT again", run: commission(1)},
			{n: "9", line: 133, title: "DUT generates 32-byte AttestationNonce", run: length(1)},
			{n: "10", line: 134, title: "DUT sends AttestationRequest with AttestationNonce to TH1", run: received(1)},
			{n: "11", line: 137, title: "TH1 records the AttestationNonce as Nonce_2", run: nonce(1)},
			{n: "12", line: 140, title: "Nonce_1 and Nonce_2 are different", run: func(th *goTH) error {
				if len(r.nonces[0]) == 0 || len(r.nonces[1]) == 0 {
					return errors.New("a nonce was not recorded")
				}
				if bytes.Equal(r.nonces[0], r.nonces[1]) {
					return fmt.Errorf("Nonce_1 and Nonce_2 are both %x", r.nonces[0])
				}
				th.note("Nonce_1 = %x, Nonce_2 = %x", r.nonces[0], r.nonces[1])
				return nil
			}},
		},
	}
}

// completed holds a CommissioningComplete to ErrorCode OK, over CASE.
func completed(th *goTH, in observedInvoke) error {
	var resp gcdef.CommissioningCompleteResponse
	if err := decodeObserved(in.Response, &resp); err != nil {
		return err
	}
	if resp.ErrorCode != gcdef.CommissioningErrorOk || in.PASE {
		return fmt.Errorf("the TH answered CommissioningComplete (over PASE: %v) with ErrorCode %d", in.PASE, resp.ErrorCode)
	}
	th.note("the TH answered CommissioningComplete with ErrorCode OK on fabric %d", in.Fabric)
	return nil
}

// --- TC-OPCREDS-3.3 ----------------------------------------------------------------

// opcredsClientPICS is what the Go controller declares of the
// OperationalCredentials client, after matter.js's declarations for its own
// (InProcessControllerAdapter.ts:473-483 at effbe2151). They are not in
// goTHPICS: a TH case mirrors these codes onto the daemon.
var opcredsClientPICS = map[string]string{
	"OPCREDS.C": "1", "OPCREDS.C.A0002": "1", "OPCREDS.C.A0003": "1", "OPCREDS.C.A0004": "1", "OPCREDS.C.A0005": "1",
	"OPCREDS.C.C04.Tx": "1", "OPCREDS.C.C06.Tx": "1", "OPCREDS.C.C07.Tx": "1", "OPCREDS.C.C09.Tx": "1", "OPCREDS.C.C0a.Tx": "1", "OPCREDS.C.C0b.Tx": "1",
}

const (
	rootPublicKeyLength = 65               // ROOT_PUBLIC_KEY_LENGTH, TC-OPCREDS-3.3.test.ts:61
	maxLabelBytes       = 32               // MAX_LABEL_BYTES, TC-OPCREDS-3.3.test.ts:64
	opcredsFabricLabel  = "go-fabric cert" // FABRIC_LABEL, TC-OPCREDS-3.3.test.ts:67
)

type opcreds33Run struct {
	dut    dutRun
	mark   int
	csr    opdef.CsrResponse
	addNOC *opdef.AddNocRequest
	fabric *opdef.FabricDescriptorStruct
}

func (r *opcreds33Run) node() (*client.Node, error) {
	if r.dut.node == nil {
		return nil, errors.New("step 2 commissioned no node")
	}
	return r.dut.node, nil
}

// sawCommand is a step that the TH received a command of step 2's
// commissioning.
func (r *opcreds33Run) sawCommand(command datatype.CommandID, name string) func(th *goTH) error {
	return func(th *goTH) error {
		in, err := th.receivedOpCreds(r.mark, command, name)
		if err == nil {
			th.note("the TH received %s and answered with status %s", name, in.Status)
		}
		return err
	}
}

// readsAttribute is readsAttribute (TC-OPCREDS-3.3.test.ts:406-425): the DUT
// reads an attribute of the TH's cluster.
func (r *opcreds33Run) readsAttribute(id datatype.AttributeID, name string) func(th *goTH) error {
	return func(th *goTH) error {
		n, err := r.node()
		if err != nil {
			return err
		}
		v, err := th.readValue(n, attrPath(0, opdef.ClusterID, id))
		if err != nil {
			return err
		}
		th.note("%s = %s", name, describeNode(v))
		return nil
	}
}

// nocSubject is a NOC's node, fabric and public key.
func nocSubject(noc []byte) (*mattercert.Certificate, error) {
	c, err := mattercert.Decode(noc)
	if err != nil {
		return nil, fmt.Errorf("NOCValue is no Matter certificate: %w", err)
	}
	return c, nil
}

// csrPublicKey is the key of the CSR in NOCSRElements ([1] certSigningRequest),
// its own signature verified, as the 65-byte point.
func csrPublicKey(elements []byte) ([]byte, error) {
	n, err := spec.ReadElement(tlv.NewDecoder(elements))
	if err != nil {
		return nil, fmt.Errorf("NOCSRElements: %w", err)
	}
	var der, nonce []byte
	if err := spec.DecodeFields(n, "NOCSRElements",
		spec.Bind(1, "certSigningRequest", true, &der, spec.DecodeBytesIn(1, math.MaxInt)),
		spec.Bind(2, "csrNonce", true, &nonce, spec.DecodeBytesIn(32, 32))); err != nil {
		return nil, err
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		return nil, fmt.Errorf("the CSR: %w", err)
	}
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("the CSR's signature: %w", err)
	}
	key, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok {
		return nil, fmt.Errorf("the CSR's key is a %T", csr.PublicKey)
	}
	return key.Bytes()
}

// caseOPCREDS33 mirrors TC-OPCREDS-3.3 (certTest, TC-OPCREDS-3.3.test.ts:455 at effbe2151): the
// commands a commissioning sends OperationalCredentials, their fields against
// each other and against the fabric the device then holds, and the DUT's later
// use of the cluster.
func caseOPCREDS33() goCertCase { //nolint:funlen // the case's step list, one entry per TS step
	r := &opcreds33Run{}
	return goCertCase{
		tc: "TC-OPCREDS-3.3", line: 455, role: roleDUT, observe: true, pics: []string{"OPCREDS.C"}, declare: opcredsClientPICS,
		steps: []goStep{
			{n: "1", line: 460, title: "Factory reset TH, so that its NOC list is empty", run: func(th *goTH) error {
				// A daemon started on an empty database is as good as one
				// reset.
				if _, err := th.commissionable(th.dut.info.discriminator, th.dut.info.port, ddMDNSTimeout); err != nil {
					return err
				}
				th.note("the TH runs on a fresh database and advertises as commissionable")
				return nil
			}},
			{n: "2", line: 482, title: "Start the commissioning process of TH with DUT", run: func(th *goTH) (err error) {
				if r.mark, err = th.observedMark(); err != nil {
					return err
				}
				return r.dut.commission(th, th.dut.info.qrCode)
			}},
			{n: "3", line: 498, title: "TH receives AttestationRequest", run: r.sawCommand(opdef.CmdAttestationRequest, "AttestationRequest")},
			{n: "4", line: 501, title: "TH receives CertificateChainRequest", run: r.sawCommand(opdef.CmdCertificateChainRequest, "CertificateChainRequest")},
			{n: "5a", line: 504, title: "TH receives CSRRequest", pics: "OPCREDS.C.C04.Tx", run: r.sawCommand(opdef.CmdCsrRequest, "CSRRequest")},
			{n: "5b", line: 510, title: "Extract the CSRResponse values from TH: NOCSRElements and AttestationSignature", run: func(th *goTH) error {
				in, err := th.receivedOpCreds(r.mark, opdef.CmdCsrRequest, "CSRRequest")
				if err != nil {
					return err
				}
				if err := decodeObserved(in.Response, &r.csr); err != nil {
					return err
				}
				th.note("NOCSRElements = %x, AttestationSignature = %x", r.csr.NocsrElements, r.csr.AttestationSignature)
				return nil
			}},
			{n: "6", line: 531, title: "TH receives AddTrustedRootCertificate", pics: "OPCREDS.C.C0b.Tx", run: r.sawCommand(opdef.CmdAddTrustedRootCertificate, "AddTrustedRootCertificate")},
			{n: "7a", line: 537, title: "TH receives AddNOC", pics: "OPCREDS.C.C06.Tx", run: r.sawCommand(opdef.CmdAddNoc, "AddNOC")},
			{n: "7b", line: 543, title: "TH saves NOCValue, ICACValue, IPKValue, CaseAdminSubject and AdminVendorId", run: func(th *goTH) error {
				in, err := th.receivedOpCreds(r.mark, opdef.CmdAddNoc, "AddNOC")
				if err != nil {
					return err
				}
				var req opdef.AddNocRequest
				if err := decodeObserved(in.Request, &req); err != nil {
					return err
				}
				if len(req.IpkValue) == 0 || req.CaseAdminSubject == 0 || req.AdminVendorId == 0 {
					return fmt.Errorf("AddNOC carries an IPK of %d bytes, CaseAdminSubject 0x%X and AdminVendorId 0x%04X", len(req.IpkValue), req.CaseAdminSubject, req.AdminVendorId)
				}
				r.addNOC = &req
				// The key is the fabric's: its length is all a log gets.
				th.note("nocvalue1 is %d bytes, ipkvalue1 %d, caseadmin1 = 0x%X, adminvendorid1 = 0x%04X", len(req.NocValue), len(req.IpkValue), req.CaseAdminSubject, req.AdminVendorId)
				return nil
			}},
			{n: "8", line: 573, title: "Extract the FabricDescriptorStruct values from TH", run: r.readFabric},
			{n: "9", line: 609, title: "The FabricDescriptorStruct values match the AddNOC command", run: r.checkFabric},
			{n: "10", line: 672, title: "The NOC's public key is the one of the CSRResponse", run: func(th *goTH) error {
				if r.addNOC == nil {
					return errors.New("step 7b read no AddNOC")
				}
				noc, err := nocSubject(r.addNOC.NocValue)
				if err != nil {
					return err
				}
				key, err := csrPublicKey(r.csr.NocsrElements)
				if err != nil {
					return err
				}
				if !bytes.Equal(key, noc.PublicKey) {
					return fmt.Errorf("the CSR's public key is %x, the NOC's %x", key, noc.PublicKey)
				}
				th.note("both are %x", key)
				return nil
			}},
			{n: "11", line: 703, title: "Trigger the DUT to send UpdateNOC to TH", pics: "OPCREDS.C.C07.Tx", run: r.updateNOC},
			{n: "12", line: 760, title: "Trigger the DUT to send UpdateFabricLabel to TH", pics: "OPCREDS.C.C09.Tx", run: func(th *goTH) error {
				n, err := r.node()
				if err != nil {
					return err
				}
				at, err := th.observedMark()
				if err != nil {
					return err
				}
				if _, err := th.invoke(n, cmdPath(0, opdef.ClusterID, opdef.CmdUpdateFabricLabel), opdef.UpdateFabricLabelRequest{Label: opcredsFabricLabel}, true, client.InvokeOptions{}); err != nil {
					return err
				}
				_, err = th.receivedOpCreds(at, opdef.CmdUpdateFabricLabel, "UpdateFabricLabel")
				th.note("the TH received UpdateFabricLabel and answered StatusCode OK")
				return err
			}},
			{n: "13", line: 787, title: "Trigger the DUT to read SupportedFabrics", pics: "OPCREDS.C.A0002", run: r.readsAttribute(opdef.AttrSupportedFabrics, "SupportedFabrics")},
			{n: "14", line: 791, title: "Trigger the DUT to read CommissionedFabrics", pics: "OPCREDS.C.A0003", run: r.readsAttribute(opdef.AttrCommissionedFabrics, "CommissionedFabrics")},
			{n: "15", line: 795, title: "Trigger the DUT to read TrustedRootCertificates", pics: "OPCREDS.C.A0004", run: r.readsAttribute(opdef.AttrTrustedRootCertificates, "TrustedRootCertificates")},
			{n: "16", line: 804, title: "Trigger the DUT to read CurrentFabricIndex", pics: "OPCREDS.C.A0005", run: r.readsAttribute(opdef.AttrCurrentFabricIndex, "CurrentFabricIndex")},
			{n: "17", line: 808, title: "Trigger the DUT to send RemoveFabric to TH", pics: "OPCREDS.C.C0a.Tx", run: r.removeFabric},
		},
	}
}

func (r *opcreds33Run) readFabric(th *goTH) error {
	n, err := r.node()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(th.ctx, time.Minute)
	defer cancel()
	p := attrPath(0, opdef.ClusterID, opdef.AttrFabrics)
	rep, err := n.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{p}, NoFabricFilter: true, IncludeKnownVersions: true})
	if err != nil {
		return err
	}
	v, ok := rep.Value(0, opdef.ClusterID, opdef.AttrFabrics)
	if !ok {
		return errors.New("the TH reported no Fabrics")
	}
	fabrics, err := spec.DecodeList(spec.DecodeStruct[opdef.FabricDescriptorStruct])(v)
	if err != nil {
		return err
	}
	// Step 1's TH had no fabric, so the DUT's is the only one.
	if len(fabrics) != 1 {
		return fmt.Errorf("the TH holds %d fabrics, the DUT's alone expected", len(fabrics))
	}
	r.fabric = &fabrics[0]
	th.note("Fabrics = %+v", fabrics[0])
	return nil
}

func (r *opcreds33Run) checkFabric(th *goTH) error {
	if r.fabric == nil || r.addNOC == nil {
		return errors.New("step 7b or step 8 read nothing")
	}
	noc, err := nocSubject(r.addNOC.NocValue)
	if err != nil {
		return err
	}
	f := r.fabric
	var wrong []string
	check := func(ok bool, format string, args ...any) {
		if !ok {
			wrong = append(wrong, fmt.Sprintf(format, args...))
		}
	}
	check(len(f.RootPublicKey) == rootPublicKeyLength, "RootPublicKey is %d bytes, %d expected", len(f.RootPublicKey), rootPublicKeyLength)
	check(f.NodeId == noc.Subject.NodeID(), "NodeID is 0x%X, the NOC of AddNOC names 0x%X", f.NodeId, noc.Subject.NodeID())
	check(f.VendorId == r.addNOC.AdminVendorId, "VendorID is 0x%04X, AddNOC sent AdminVendorId 0x%04X", f.VendorId, r.addNOC.AdminVendorId)
	check(f.FabricId == noc.Subject.FabricID(), "FabricID is 0x%X, the NOC of AddNOC names 0x%X", f.FabricId, noc.Subject.FabricID())
	check(len(f.Label) <= maxLabelBytes, "Label is %d bytes", len(f.Label))
	if len(wrong) > 0 {
		return errors.New(strings.Join(wrong, "; "))
	}
	th.note("node 0x%X, fabric 0x%X, vendor 0x%04X as AddNOC sent them", f.NodeId, f.FabricId, f.VendorId)
	return nil
}

func (r *opcreds33Run) updateNOC(th *goTH) error {
	n, err := r.node()
	if err != nil {
		return err
	}
	if r.addNOC == nil {
		return errors.New("step 7b read no AddNOC")
	}
	at, err := th.observedMark()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(th.ctx, 2*time.Minute)
	defer cancel()
	if err := r.dut.ctrl.Registry().UpdateOperationalCertificate(ctx, n, client.CertificateUpdateOptions{}); err != nil {
		return fmt.Errorf("the DUT's certificate update: %w", err)
	}
	in, err := th.receivedOpCreds(at, opdef.CmdUpdateNoc, "UpdateNOC")
	if err != nil {
		return err
	}
	var resp opdef.NocResponse
	if err := decodeObserved(in.Response, &resp); err != nil {
		return err
	}
	if resp.StatusCode != opdef.NodeOperationalCertStatusOk {
		return fmt.Errorf("the TH answered UpdateNOC with StatusCode %d", resp.StatusCode)
	}
	var req opdef.UpdateNocRequest
	if err := decodeObserved(in.Request, &req); err != nil {
		return err
	}
	before, err := nocSubject(r.addNOC.NocValue)
	if err != nil {
		return err
	}
	after, err := nocSubject(req.NocValue)
	if err != nil {
		return err
	}
	if after.Subject.NodeID() != before.Subject.NodeID() || after.Subject.FabricID() != before.Subject.FabricID() || bytes.Equal(after.PublicKey, before.PublicKey) {
		return fmt.Errorf("UpdateNOC's NOC names node 0x%X, fabric 0x%X, key %x; AddNOC's node 0x%X, fabric 0x%X, key %x",
			after.Subject.NodeID(), after.Subject.FabricID(), after.PublicKey, before.Subject.NodeID(), before.Subject.FabricID(), before.PublicKey)
	}
	// Without a CommissioningComplete the TH rolls the update back.
	done, err := th.receivedCommand(at, gcdef.ClusterID, gcdef.CmdCommissioningComplete, "CommissioningComplete")
	if err != nil {
		return err
	}
	th.note("the TH answered UpdateNOC with StatusCode OK; the new NOC keeps the node and the fabric and has a new key")
	return completed(th, done)
}

func (r *opcreds33Run) removeFabric(th *goTH) error {
	n, err := r.node()
	if err != nil {
		return err
	}
	if r.fabric == nil {
		return errors.New("step 8 read no fabric")
	}
	at, err := th.observedMark()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(th.ctx, time.Minute)
	defer cancel()
	if err := r.dut.ctrl.Registry().Decommission(ctx, n); err != nil {
		return fmt.Errorf("the DUT's decommissioning: %w", err)
	}
	r.dut.node = nil
	in, err := th.receivedOpCreds(at, opdef.CmdRemoveFabric, "RemoveFabric")
	if err != nil {
		return err
	}
	var req opdef.RemoveFabricRequest
	if err := decodeObserved(in.Request, &req); err != nil {
		return err
	}
	var resp opdef.NocResponse
	if err := decodeObserved(in.Response, &resp); err != nil {
		return err
	}
	if req.FabricIndex != r.fabric.FabricIndex || resp.StatusCode != opdef.NodeOperationalCertStatusOk {
		return fmt.Errorf("the TH received RemoveFabric for fabric %d and answered StatusCode %d; the DUT's fabric is %d", req.FabricIndex, resp.StatusCode, r.fabric.FabricIndex)
	}
	th.note("the TH removed fabric %d", req.FabricIndex)
	return nil
}
