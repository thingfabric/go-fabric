// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/handshake"
	"thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/spake2"
	"thingfabric.dev/go-fabric/transport/message"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// Cases of the commissioner and controller role that connectedhomeip has as
// operator instructions alone (src/app/tests/suites/certification at 043d5633,
// every step disabled) and matter.js does not automate. The Go controller is the
// DUT. TC-DA-1.6 is with the other attestation cases (gocert_da_test.go).

func init() {
	registerGoCert(caseSC24)
	registerGoCert(caseSC44)
	registerGoCert(caseDD37)
}

// chipYAML is the origin of a case with chip's YAML file as its source.
func chipYAML(file string) string { return "connectedhomeip `" + file + "`" }

// --- TC-SC-2.4 -----------------------------------------------------------------

// paseSilence is how long the TH listens after the DUT's status report. A
// message the DUT still had to send, or a new attempt, would come in this time:
// it is longer than one round of MRP retransmissions to a peer that answers.
const paseSilence = 10 * time.Second

// paseTH is a device that runs PASE up to Pake2 and there confirms with a
// wrong cB. It speaks over a socket of its own, so what the DUT sends is what it
// received.
type paseTH struct {
	conn     *net.UDPConn
	verifier *spake2.Verifier
	salt     []byte
	request  []byte
	response []byte

	mu      sync.Mutex
	counter datatype.MessageCounter
	// got are the opcodes of the messages received, retransmissions and
	// standalone acknowledgements left out.
	got    []mrp.SCOpcode
	seen   map[datatype.MessageCounter]bool
	report []mrp.StatusReport
	failed error
	// late is closed by the first message after a status report.
	late chan struct{}
}

func startPaseTH() (*paseTH, error) {
	conn, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		return nil, err
	}
	p := &paseTH{conn: conn, salt: make([]byte, 32), seen: map[datatype.MessageCounter]bool{}, counter: 1, late: make(chan struct{})}
	_, _ = rand.Read(p.salt)
	go p.serve()
	return p, nil
}

func (p *paseTH) serve() {
	buf := make([]byte, 2048)
	for {
		n, from, err := p.conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if err := p.receive(slices.Clone(buf[:n]), from); err != nil {
			p.mu.Lock()
			p.failed = errors.Join(p.failed, err)
			p.mu.Unlock()
		}
	}
}

func (p *paseTH) receive(b []byte, from *net.UDPAddr) error {
	hdr, hl, err := message.UnmarshalHeader(b)
	if err != nil {
		return err
	}
	proto, pl, err := message.UnmarshalProtocolHeader(b[hl:])
	if err != nil {
		return err
	}
	op, body := mrp.SCOpcode(proto.Opcode), b[hl+pl:]
	if op == mrp.StandaloneAckOpcode {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	answer, payload := mrp.StandaloneAckOpcode, []byte(nil)
	if !p.seen[hdr.MessageCounter] {
		p.seen[hdr.MessageCounter] = true
		if i := slices.Index(p.got, mrp.SCOpcodeStatusReport); i >= 0 && i == len(p.got)-1 {
			close(p.late)
		}
		p.got = append(p.got, op)
		if answer, payload, err = p.answerLocked(op, body); err != nil {
			return err
		}
	}
	p.counter++
	head, err := message.Header{MessageCounter: p.counter, DestSize: message.DestNodeID, DestNodeID: hdr.SourceNodeID}.MarshalPacket()
	if err != nil {
		return err
	}
	ph, err := message.ProtocolHeader{
		NeedsAck: answer != mrp.StandaloneAckOpcode, HasAck: true, AckCounter: hdr.MessageCounter,
		Opcode: uint8(answer), ExchangeID: proto.ExchangeID, ProtocolID: mrp.SecureChannelProtocolID,
	}.MarshalPayload()
	if err != nil {
		return err
	}
	_, err = p.conn.WriteToUDP(slices.Concat(head, ph, payload), from)
	return err
}

// answerLocked is the TH's answer to a message; an acknowledgement alone for
// one the case does not expect.
func (p *paseTH) answerLocked(op mrp.SCOpcode, body []byte) (mrp.SCOpcode, []byte, error) {
	switch op {
	case mrp.SCOpcodePBKDFParamRequest:
		req, err := spake2.DecodePBKDFParamRequest(body)
		if err != nil {
			return 0, nil, err
		}
		const iterations = 1000
		vc, err := spake2.NewVerifierContext(daPasscode, p.salt, iterations)
		if err != nil {
			return 0, nil, err
		}
		random := make([]byte, spake2.PBKDFRandomSize)
		_, _ = rand.Read(random)
		resp := spake2.PBKDFParamResponse{
			InitiatorRandom: req.InitiatorRandom, ResponderRandom: random, ResponderSessionID: 0x4242,
			Parameters: &spake2.PBKDFParameters{Iterations: iterations, Salt: p.salt},
		}
		p.request, p.response = body, resp.Marshal()
		sum := sha256.Sum256(slices.Concat([]byte(spake2.MatterContext), p.request, p.response))
		p.verifier = spake2.NewVerifier(vc, nil, nil, sum[:])
		return mrp.SCOpcodePBKDFParamResponse, p.response, nil
	case mrp.SCOpcodePake1:
		if p.verifier == nil {
			return 0, nil, errors.New("a Pake1 before the PBKDFParamRequest")
		}
		x, err := spake2.DecodePake1(body)
		if err != nil {
			return 0, nil, err
		}
		out, err := p.verifier.ProcessPake1(x)
		if err != nil {
			return 0, nil, err
		}
		// Everything but cB is what a device with the passcode answers.
		out.CB[len(out.CB)-1] ^= 1
		return mrp.SCOpcodePake2, spake2.EncodePake2(out), nil
	case mrp.SCOpcodeStatusReport:
		r, ok := mrp.DecodeStatusReport(body)
		if !ok {
			return 0, nil, fmt.Errorf("a status report that does not decode: %x", body)
		}
		p.report = append(p.report, r)
	default:
	}
	return mrp.StandaloneAckOpcode, nil, nil
}

func (p *paseTH) received() ([]mrp.SCOpcode, []mrp.StatusReport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.got), slices.Clone(p.report), p.failed
}

// caseSC24 is chip's TC-SC-2.4 (Test_TC_SC_2_4.yaml:16-52): PASE with a
// device whose Pake2 confirms wrongly. The file numbers no step; the numbers
// here are their order.
func caseSC24() goCertCase {
	var peer *paseTH
	var pairErr error
	nth := func(i int, op mrp.SCOpcode, what string) func(*goTH) error {
		return func(th *goTH) error {
			if peer == nil {
				return errors.New("the TH did not start")
			}
			got, _, err := peer.received()
			if err != nil {
				return err
			}
			if len(got) <= i || got[i] != op {
				return fmt.Errorf("the TH received the opcodes %v, want %s as number %d", got, what, i+1)
			}
			th.note("the TH received the %s", what)
			return nil
		}
	}
	return goCertCase{
		tc: "TC-SC-2.4", origin: chipYAML("Test_TC_SC_2_4.yaml"), role: roleDUT, noDaemon: true, pics: []string{"MCORE.ROLE.COMMISSIONER"},
		finalize: func(*goTH) {
			if peer != nil {
				_ = peer.conn.Close()
			}
		},
		steps: []goStep{
			{n: "1", title: "DUT generates and sends PBKDFParamRequest", run: func(th *goTH) error {
				var err error
				if peer, err = startPaseTH(); err != nil {
					return err
				}
				c, err := th.controller("dut")
				if err != nil {
					return err
				}
				code, err := setup.ManualCode(daDiscriminator, daPasscode)
				if err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(th.ctx, daCommission)
				defer cancel()
				if _, pairErr = c.Pair(ctx, gocontroller.ByCode(code), gocontroller.PairOptions{
					Address: peer.conn.LocalAddr().(*net.UDPAddr), OnAttestationFailure: attestation.Policy{On: attestation.Accept},
				}); pairErr == nil {
					return errors.New("the DUT commissioned a TH that did not confirm the passcode")
				}
				return nth(0, mrp.SCOpcodePBKDFParamRequest, "PBKDFParamRequest")(th)
			}},
			{n: "2", title: "TH generates and sends PBKDFParamResponse", run: nth(1, mrp.SCOpcodePake1, "Pake1 that answers its PBKDFParamResponse")},
			{n: "3", title: "DUT generates and sends Pake1", run: nth(1, mrp.SCOpcodePake1, "Pake1")},
			{n: "4", title: "TH generates and sends Pake2 with an invalid cB", run: nth(2, mrp.SCOpcodeStatusReport, "status report that answers its Pake2")},
			{n: "5", title: "DUT verifies Pake2.cB: a FAILURE report with INVALID_PARAMETER, and nothing after it", run: func(th *goTH) error {
				if peer == nil {
					return errors.New("the TH did not start")
				}
				if !errors.Is(pairErr, handshake.ErrPasscodeMismatch) {
					return fmt.Errorf("the DUT's commissioning failed for another reason: %w", pairErr)
				}
				silence, cancel := context.WithTimeout(th.ctx, paseSilence)
				defer cancel()
				select {
				case <-peer.late: // what came is judged below
				case <-silence.Done():
					if err := th.ctx.Err(); err != nil {
						return err
					}
				}
				got, reports, err := peer.received()
				if err != nil {
					return err
				}
				want := mrp.StatusReport{General: mrp.GeneralStatusFailure, Protocol: uint16(mrp.SecureChannelStatusInvalidParam)}
				if len(reports) != 1 || !bytes.Equal(reports[0].Encode(), want.Encode()) {
					return fmt.Errorf("the TH received the reports %+v, want one %+v", reports, want)
				}
				if len(got) != 3 {
					return fmt.Errorf("the TH received the opcodes %v, want nothing after the status report", got)
				}
				th.note("one report, FAILURE of SECURE_CHANNEL with INVALID_PARAMETER; no message in the %s after it; the DUT's host is told: %v", paseSilence, pairErr)
				return nil
			}},
		},
	}
}

// --- TC-SC-4.4 -----------------------------------------------------------------

// movingApp is chip's all-clusters app in a container on a network of its own,
// where its addresses can change without the DUT's. The other image cases share
// the host's network.
type movingApp struct {
	name, network, bridge string
	prefix                string // the /64, "fd4d:4154:xxxx:yyyy::"
}

func (a *movingApp) docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput() //nolint:gosec // the suite's own argv
	if err != nil {
		return string(out), fmt.Errorf("docker %s: %w\n%s", args[0], err, out)
	}
	return string(out), nil
}

// start runs the app beside the DNS-SD daemon it publishes through: the host's,
// which the shared harness container uses, is not on this network.
func (a *movingApp) start(th *goTH) error {
	h, err := startHarness() // pulls the image
	if err != nil {
		return err
	}
	id := os.Getpid() & 0xffff
	a.name, a.network, a.bridge = fmt.Sprintf("gofabric-chip-moving-%d", os.Getpid()), fmt.Sprintf("gofabric-moving-%d", os.Getpid()), fmt.Sprintf("gfmove%x", id)
	a.prefix = fmt.Sprintf("fd4d:4154:%x:1::", id)
	if _, err := a.docker(th.ctx, "network", "create", "--ipv6", "--subnet", a.prefix+"/64", "-o", "com.docker.network.bridge.name="+a.bridge, a.network); err != nil {
		return err
	}
	script := "mkdir -p /run/dbus && dbus-daemon --system --fork && avahi-daemon -D --no-chroot --no-drop-root && sleep 1 && " +
		"exec /bin/chip-all-clusters-app --discriminator " + strconv.Itoa(daDiscriminator) + " --passcode " + strconv.Itoa(daPasscode)
	if _, err := a.docker(th.ctx, "run", "-d", "--name", a.name, "--network", a.network, "--cap-add", "NET_ADMIN",
		"--sysctl", "net.ipv4.conf.all.promote_secondaries=0", "--sysctl", "net.ipv4.conf.default.promote_secondaries=0",
		"--entrypoint", "sh", h.image, "-c", script); err != nil {
		return err
	}
	if !waitFor(th.ctx, 30*time.Second, func() bool { return strings.Contains(a.log(), daReady) }) {
		return fmt.Errorf("the app logged no %q; its last lines:\n%s", daReady, lastLines(a.log(), 20))
	}
	return nil
}

func (a *movingApp) log() string {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, _ := a.docker(ctx, "logs", a.name)
	return out
}

func (a *movingApp) stop() {
	if a.name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, _ = a.docker(ctx, "rm", "-f", a.name)
	_, _ = a.docker(ctx, "network", "rm", a.network)
}

// addresses are the app's addresses on its interface, as "address/bits".
func (a *movingApp) addresses(ctx context.Context) ([]string, error) {
	out, err := a.docker(ctx, "exec", a.name, "ip", "-o", "addr", "show", "dev", "eth0")
	if err != nil {
		return nil, err
	}
	var all []string
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) > 3 && (f[2] == "inet" || f[2] == "inet6") {
			all = append(all, f[3])
		}
	}
	return all, nil
}

// move gives the app another address for every one it has, in the same subnets.
func (a *movingApp) move(ctx context.Context) (before, after []string, err error) {
	if before, err = a.addresses(ctx); err != nil {
		return nil, nil, err
	}
	for _, old := range before {
		ip, subnet, err := net.ParseCIDR(old)
		if err != nil {
			return nil, nil, err
		}
		next := slices.Clone(ip)
		next[len(next)-1] ^= 0x40 // another host of the subnet
		bits, _ := subnet.Mask.Size()
		to := fmt.Sprintf("%s/%d", next, bits)
		del := []string{"exec", a.name, "ip", "addr", "del", old, "dev", "eth0"}
		change := [][]string{{"exec", a.name, "ip", "addr", "add", to, "dev", "eth0", "nodad"}, del}
		if ip.To4() != nil {
			// A second IPv4 address of a subnet goes with the first one where
			// promote_secondaries is 0.
			change = [][]string{del, {"exec", a.name, "ip", "addr", "add", to, "dev", "eth0"}}
		}
		for _, args := range change {
			if _, err := a.docker(ctx, args...); err != nil {
				return nil, nil, err
			}
		}
	}
	after, err = a.addresses(ctx)
	return before, after, err
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// addressOfPeer is the address the DUT reaches the TH at now.
func addressOfPeer(c *gocontroller.Controller) string {
	if d := c.SessionDiagnostics(); len(d.Peers) == 1 {
		return d.Peers[0].OperationalAddress
	}
	return ""
}

// caseSC44 is chip's TC-SC-4.4 ("DUT reads Vendor Id attribute from TH",
// Test_TC_SC_4_4.yaml:16-121): the DUT finds
// a TH again whose IP address changed. Step 1 has the TH commission the DUT
// there; here the DUT commissions the TH, which puts both on one fabric too.
func caseSC44() goCertCase {
	app := &movingApp{}
	var (
		ctrl          *gocontroller.Controller
		node          *client.Node
		before, after []string
	)
	readVendor := func(th *goTH) error {
		if node == nil {
			return errors.New("the DUT commissioned no TH")
		}
		start := time.Now()
		v, err := th.readValue(node, attrPath(0, basicinformation.ClusterID, basicinformation.AttrVendorId))
		if err != nil {
			return err
		}
		const testVendor = 0xFFF1 // the app's (`Data = 65521`, Test_TC_SC_4_4.yaml:66)
		if v.El.Uint != testVendor {
			return fmt.Errorf("VendorID=%#x, want %#x", v.El.Uint, testVendor)
		}
		th.note("VendorID=%#x, read in %s at %s", v.El.Uint, time.Since(start).Round(10*time.Millisecond), addressOfPeer(ctrl))
		return nil
	}
	return goCertCase{
		tc: "TC-SC-4.4", origin: chipYAML("Test_TC_SC_4_4.yaml"), role: roleDUT, noDaemon: true, image: true,
		// `MCORE.ROLE.CONTROLLER`, Test_TC_SC_4_4.yaml:18-19, and `BINFO.C.A0002`, :43: the Go controller is a controller that reads
		// any attribute of a node.
		pics: []string{"MCORE.ROLE.CONTROLLER"}, declare: map[string]string{"MCORE.ROLE.CONTROLLER": "1", "BINFO.C.A0002": "1"},
		failureLog: func(*goTH) string { return "the TH's last log lines:\n" + lastLines(app.log(), 60) },
		finalize: func(th *goTH) {
			if node != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				_ = ctrl.Registry().Decommission(ctx, node)
			}
			app.stop()
		},
		steps: []goStep{
			{n: "1", title: "The TH is commissioned", run: func(th *goTH) (err error) {
				if err := app.start(th); err != nil {
					return err
				}
				if ctrl, err = th.controllerWith("dut", func(c *gocontroller.Config) { c.Interfaces = []string{app.bridge} }); err != nil {
					return err
				}
				code, err := setup.ManualCode(daDiscriminator, daPasscode)
				if err != nil {
					return err
				}
				if node, err = th.pair(ctrl, code); err != nil {
					return err
				}
				th.note("the DUT commissioned the TH at %s", addressOfPeer(ctrl))
				return nil
			}},
			{n: "2", title: "DUT reads the VendorID attribute from the TH", pics: "BINFO.C.A0002", run: readVendor},
			{n: "3", title: "Change the IP address of the TH within the same network", run: func(th *goTH) (err error) {
				if before, after, err = app.move(th.ctx); err != nil {
					return err
				}
				if len(after) != len(before) {
					return fmt.Errorf("the TH had %v and has %v, want as many", before, after)
				}
				for _, a := range after {
					if slices.Contains(before, a) {
						return fmt.Errorf("the TH kept %s", a)
					}
				}
				th.note("the TH had %v and has %v", before, after)
				return nil
			}},
			{n: "4", title: "DUT reads the VendorID attribute from the TH", pics: "BINFO.C.A0002", run: func(th *goTH) error {
				if err := readVendor(th); err != nil {
					return err
				}
				at := addressOfPeer(ctrl)
				if !slices.ContainsFunc(after, func(a string) bool {
					ip, _, _ := strings.Cut(a, "/")
					return strings.HasPrefix(at, "["+ip+"]") || strings.HasPrefix(at, "["+ip+"%") || strings.HasPrefix(at, ip+":")
				}) {
					return fmt.Errorf("the DUT reaches the TH at %s, none of its new addresses %v", at, after)
				}
				return nil
			}},
		},
	}
}

// --- TC-DD-3.7 -----------------------------------------------------------------

// caseDD37 is chip's TC-DD-3.7 (Test_TC_DD_3_7.yaml:16-143) up to step 6: the
// TH restarts after the DUT armed its fail-safe, and the DUT commissions it from
// discovery on. The DUT's host is asked about the TH's attestation after the
// fail-safe is armed, and restarts the TH before it answers.
func caseDD37() goCertCase {
	d := &dutRun{}
	var before string // the TH's log up to its restart
	stage := func(name, what string) func(*goTH) error {
		return func(th *goTH) error {
			for line := range strings.Lines(before) {
				if !slices.ContainsFunc(ddStages[name], func(part string) bool { return !strings.Contains(line, part) }) {
					th.note("%s: %s", what, strings.TrimSpace(line))
					return nil
				}
			}
			return fmt.Errorf("the TH's log up to its restart has no line for: %s", what)
		}
	}
	return goCertCase{
		tc: "TC-DD-3.7", origin: chipYAML("Test_TC_DD_3_7.yaml"), role: roleDUT, pics: []string{"MCORE.ROLE.COMMISSIONER"}, finalize: d.finalize,
		steps: []goStep{
			{n: "1", title: "The DUT knows the region, its fabric, and the date and time", run: func(*goTH) error {
				return goSkip("the date, time and timezone of the DUT need a person in front of it")
			}},
			{n: "2", title: "Commissioner and Commissionee discover each other and connect", run: func(th *goTH) error {
				if err := d.setup(th); err != nil {
					return err
				}
				if err := d.advertising(th); err != nil {
					return err
				}
				ctx, cancel := context.WithTimeout(th.ctx, 2*time.Minute)
				defer cancel()
				restarted := false
				n, err := d.ctrl.Pair(ctx, gocontroller.ByCode(th.dut.info.manualCode), gocontroller.PairOptions{OnAttestationFailure: attestation.Policy{
					Decide: func(context.Context, []attestation.Finding) (bool, string, error) {
						if !restarted {
							restarted = true
							before = th.dut.snapshotStderr()
							th.dut = th.dut.restart(th.t)
						}
						return true, "", nil
					},
				}})
				if err == nil {
					d.node = n
					return errors.New("the DUT reports the TH as commissioned, though it restarted in between")
				}
				if !restarted {
					return fmt.Errorf("the commissioning failed before the TH was restarted: %w", err)
				}
				th.note("the DUT's attempt ended with: %v", err)
				return stage("discovered", "the DUT connected to the TH")(th)
			}},
			{n: "3", title: "Establish encryption keys with PASE", run: stage("pase", "the TH established PASE")},
			{n: "4", title: "Commissioner re-arms the Fail-safe timer", run: stage("failSafe", "the TH armed the fail-safe for the DUT")},
			{n: "5", title: "Reboot TH and prepare for commissioning", run: func(th *goTH) error {
				if before == "" {
					return errors.New("the TH was not restarted")
				}
				return d.advertising(th)
			}},
			{n: "6", title: "Commissioner should return to step 2", run: func(th *goTH) error {
				from := mark(th)
				if err := d.commission(th, th.dut.info.manualCode); err != nil {
					return err
				}
				if _, err := awaitTHLine(th, from, certLogTimeout, ddStages["discovered"]...); err != nil {
					return err
				}
				if _, err := awaitTHLine(th, from, ddCommissioningLogTimeout, logCommissioned); err != nil {
					return err
				}
				th.note("the DUT discovered the TH again and commissioned it")
				return nil
			}},
			{n: "7-21", title: "The flow again, the TH restarted at the network step", na: "step 16 asks for the same state as step 13 after the restart, and the case file shows two log lines of chip-tool for it, not what another commissioner has to show (Test_TC_DD_3_7.yaml:448-456)"},
		},
	}
}
