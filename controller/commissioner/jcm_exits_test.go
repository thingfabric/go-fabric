// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// The exits of the commissioner's trust verification, its place among the
// flow's steps and what its failure leaves on the device.
package commissioner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	gencomm "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// runTrust runs t's stages and returns the failure and its cause.
func runTrust(ctx context.Context, t *jcmTrust) (failure jcm.Failure, cause error) {
	err := t.run(ctx)
	if errors.As(err, &failure) && err.Error() == failure.Error() {
		return failure, nil // no cause behind it
	}
	return failure, err
}

// TestJCMTrustEveryExit: the stage, the result and the cause of each exit,
// and the stages the host hears of: every one that ended, the failed one
// last.
func TestJCMTrustEveryExit(t *testing.T) {
	t.Parallel()
	const (
		idle    = jcm.StageIdle
		admin   = jcm.StageVerifyingAdministratorInformation
		vendor  = jcm.StagePerformingVendorIDVerification
		consent = jcm.StageAskingUserForConsent
	)
	boom := errors.New("boom")
	for _, c := range []struct {
		name  string
		set   func(tr *jcmTrust)
		want  jcm.Failure
		cause error
		heard []jcm.Stage
		// asked is whether the host was asked for consent.
		asked bool
	}{
		{"no failure", func(*jcmTrust) {}, jcm.Failure{Stage: jcm.StageComplete}, nil, []jcm.Stage{idle, admin, vendor, consent, jcm.StageComplete}, true},

		{"the invalid endpoint", func(tr *jcmTrust) { tr.info.AdminEndpointID, tr.info.AdminFabricIndex = jcm.InvalidEndpointID, 0 }, jcm.Failure{Stage: admin, Result: jcm.InvalidAdministratorEndpointID}, nil, []jcm.Stage{idle, admin}, false},
		{"index 0", func(tr *jcmTrust) { tr.info.AdminFabricIndex, tr.info.AdminNOC = 0, nil }, jcm.Failure{Stage: admin, Result: jcm.InvalidAdministratorFabricIndex}, nil, []jcm.Stage{idle, admin}, false},
		{"a NOC that does not decode", func(tr *jcmTrust) { tr.info.AdminNOC = []byte{0x15} }, jcm.Failure{Stage: admin, Result: jcm.InvalidAdministratorCAT}, nil, []jcm.Stage{idle, admin}, false},
		{"no administrator CAT", func(tr *jcmTrust) { tr.info.AdminNOC = tr.info.AdminICAC }, jcm.Failure{Stage: admin, Result: jcm.InvalidAdministratorCAT}, nil, []jcm.Stage{idle, admin}, false},

		{"no trust anchors", func(tr *jcmTrust) { tr.opts.TrustAnchors, tr.signer = nil, nil }, jcm.Failure{Stage: vendor, Result: jcm.VendorIDVerificationFailed}, jcm.ErrNoTrustAnchor, []jcm.Stage{idle, admin, vendor}, false},
		{"no session to sign on", func(tr *jcmTrust) { tr.signer = nil }, jcm.Failure{Stage: vendor, Result: jcm.VendorIDVerificationFailed}, jcm.ErrNoSession, []jcm.Stage{idle, admin, vendor}, false},
		{"no anchor of the vendor", func(tr *jcmTrust) {
			tr.opts.TrustAnchors = func(context.Context, datatype.VendorID, []byte) ([]byte, error) { return nil, boom }
		}, jcm.Failure{Stage: vendor, Result: jcm.VendorIDVerificationFailed}, boom, []jcm.Stage{idle, admin, vendor}, false},

		{"no consent port", func(tr *jcmTrust) { tr.opts.Consent = nil }, jcm.Failure{Stage: consent, Result: jcm.TrustVerificationDelegateNotSet}, nil, []jcm.Stage{idle, admin, vendor, consent}, false},
		{"the fail-safe not kept", func(tr *jcmTrust) {
			tr.keepArmed = func(context.Context) (func(), <-chan error, error) { return nil, nil, boom }
		}, jcm.Failure{Stage: consent, Result: jcm.InternalError}, boom, []jcm.Stage{idle, admin, vendor, consent}, false},
		{"the consent failed", func(tr *jcmTrust) {
			ask := tr.opts.Consent
			tr.opts.Consent = func(ctx context.Context, info jcm.Info) (bool, error) { _, _ = ask(ctx, info); return true, boom }
		}, jcm.Failure{Stage: consent, Result: jcm.InternalError}, boom, []jcm.Stage{idle, admin, vendor, consent}, true},
		{"denied", func(tr *jcmTrust) {
			ask := tr.opts.Consent
			tr.opts.Consent = func(ctx context.Context, info jcm.Info) (bool, error) { _, _ = ask(ctx, info); return false, nil }
		}, jcm.Failure{Stage: consent, Result: jcm.UserDeniedConsent}, nil, []jcm.Stage{idle, admin, vendor, consent}, true},
	} {
		d := &delegate{consent: true}
		tr, f := newTrust(t, d)
		if err := tr.parse(f.report(t)); err != nil {
			t.Fatal(err)
		}
		var heard []jcm.Stage
		var results []jcm.Result
		tr.opts.Progress = func(_ context.Context, s jcm.Stage, r jcm.Result) {
			heard, results = append(heard, s), append(results, r)
		}
		c.set(tr)
		got, cause := runTrust(t.Context(), tr)
		if got.Result != c.want.Result || got.Stage != c.want.Stage && c.want.Result != jcm.Success {
			t.Errorf("%s: %s at %s, want %s at %s", c.name, got.Result, got.Stage, c.want.Result, c.want.Stage)
		}
		if !errors.Is(cause, c.cause) {
			t.Errorf("%s: cause %v, want %v", c.name, cause, c.cause)
		}
		if !slices.Equal(heard, c.heard) || d.asked != c.asked {
			t.Errorf("%s: heard %v, asked %v; want %v, %v", c.name, heard, d.asked, c.heard, c.asked)
			continue
		}
		for i, r := range results {
			want := jcm.Success
			if i == len(results)-1 {
				want = c.want.Result
			}
			if r != want {
				t.Errorf("%s: %s reported %s, want %s", c.name, heard[i], r, want)
			}
		}
	}
}

// endedConsent runs a parsed trust verification in a bubble, lets end end it
// once the host is asked, and returns the outcome. A Consent that ignores its
// context answers true, and only after the verification returned.
func endedConsent(t *testing.T, ignores bool, end func(cancel context.CancelFunc, lapse chan<- error)) (failure jcm.Failure, cause error) {
	t.Helper()
	tr, f := newTrust(t, &delegate{}) // its CA issues on the wall clock
	if err := tr.parse(f.report(t)); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		release, lapse := make(chan struct{}), make(chan error, 1)
		returned := false
		tr.opts.Consent = func(ctx context.Context, _ jcm.Info) (bool, error) {
			defer func() { returned = true }()
			if ignores {
				<-release
				return true, nil
			}
			<-ctx.Done()
			return false, ctx.Err()
		}
		var logged bytes.Buffer
		tr.log = slog.New(slog.NewTextHandler(&logged, nil))
		stopped := 0
		tr.keepArmed = func(context.Context) (func(), <-chan error, error) { return func() { stopped++ }, lapse, nil }
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			failure, cause = runTrust(ctx, tr)
		}()
		synctest.Wait() // the host is asked and does not answer
		began := time.Now()
		end(cancel, lapse)
		<-done
		if waited := time.Since(began); waited != 0 {
			t.Errorf("the stage ended after %v, want at once", waited)
		}
		synctest.Wait()
		if returned == ignores {
			t.Errorf("Consent returned: %v; want it told with the stage's end", returned)
		}
		if stopped != 1 {
			t.Errorf("the re-arm ended %d times, want once", stopped)
		}
		before, reason := failure, cause
		close(release)
		synctest.Wait()
		if !returned || failure != before || cause != reason { //nolint:errorlint // the same outcome
			t.Errorf("the late answer changed the outcome to %+v, %v", failure, cause)
		}
		if n := strings.Count(logged.String(), "consent_dropped"); n != 1 {
			t.Errorf("%d log lines of the dropped answer, want 1", n)
		}
	})
	return failure, cause
}

// TestJCMConsentEndsWithContext: the context's end ends the stage with it as
// the cause, whether or not the host's Consent honours it; a late yes is not
// taken.
func TestJCMConsentEndsWithContext(t *testing.T) {
	t.Parallel()
	for _, ignores := range []bool{false, true} {
		t.Run(fmt.Sprintf("ignores=%v", ignores), func(t *testing.T) {
			t.Parallel()
			f, cause := endedConsent(t, ignores, func(cancel context.CancelFunc, _ chan<- error) { cancel() })
			if f != (jcm.Failure{Stage: jcm.StageAskingUserForConsent, Result: jcm.InternalError}) || !errors.Is(cause, context.Canceled) {
				t.Errorf("%+v, cause %v; want InternalError of the cancel", f, cause)
			}
		})
	}
}

// TestJCMConsentEndsWhenRearmLapses: a fail-safe that can be kept no longer
// ends the stage with its cause, whatever the host's Consent does.
func TestJCMConsentEndsWhenRearmLapses(t *testing.T) {
	t.Parallel()
	gone := errors.New("the fail-safe lapsed")
	for _, ignores := range []bool{false, true} {
		t.Run(fmt.Sprintf("ignores=%v", ignores), func(t *testing.T) {
			t.Parallel()
			f, cause := endedConsent(t, ignores, func(_ context.CancelFunc, lapse chan<- error) { lapse <- gone })
			if f != (jcm.Failure{Stage: jcm.StageAskingUserForConsent, Result: jcm.InternalError}) || !errors.Is(cause, gone) {
				t.Errorf("%+v, cause %v; want InternalError of the lapse", f, cause)
			}
		})
	}
}

// editedReport is f's report with the value of one attribute replaced.
func (f *jfbFabric) editedReport(t *testing.T, cluster datatype.ClusterID, attribute datatype.AttributeID, value func(e *tlv.Encoder)) *interaction.Report {
	t.Helper()
	r := f.report(t)
	for i := range r.Attributes {
		if r.Attributes[i].Path.Cluster == cluster && r.Attributes[i].Path.Attribute == attribute {
			r.Attributes[i].Value = nodeOf(t, value)
		}
	}
	return r
}

// parsed is what a trust verification took from r.
func parsed(t *testing.T, r *interaction.Report) (jcm.Info, error) {
	t.Helper()
	tr, _ := newTrust(t, &delegate{})
	err := tr.parse(r)
	return tr.info, err
}

func (f *jfbFabric) descriptor() opcredsdef.FabricDescriptorStruct {
	return opcredsdef.FabricDescriptorStruct{RootPublicKey: f.rootPub, VendorId: f.vendorID, FabricId: f.fabricID, NodeId: f.nodeID, FabricIndex: datatype.FabricIndex(f.index)}
}

// withFabrics is f's report with these Fabrics.
func (f *jfbFabric) withFabrics(t *testing.T, fabrics ...opcredsdef.FabricDescriptorStruct) *interaction.Report {
	t.Helper()
	return f.editedReport(t, opCredsCluster, opcredsdef.AttrFabrics, func(e *tlv.Encoder) {
		spec.List[opcredsdef.FabricDescriptorStruct](fabrics).EncodeTLV(e, tlv.AnonymousTag())
	})
}

// otherWithStatement is another fabric's entry that carries a VID
// Verification Statement.
func (f *jfbFabric) otherWithStatement() opcredsdef.FabricDescriptorStruct {
	statement := make([]byte, 85)
	d := f.descriptor()
	d.FabricIndex, d.VidVerificationStatement = datatype.FabricIndex(f.index+1), &statement
	return d
}

// TestJCMParseStatementBeforeMatchRejects: a statement on an entry ahead of
// the administrator's refuses the device, though it is another fabric's.
func TestJCMParseStatementBeforeMatchRejects(t *testing.T) {
	f := newJFBFabric(t)
	if _, err := parsed(t, f.withFabrics(t, f.otherWithStatement(), f.descriptor())); !errors.Is(err, errJCMParse) || !strings.Contains(err.Error(), "Statement") {
		t.Errorf("error %v, want the statement refused", err)
	}
}

// TestJCMParseStatementAfterMatchIsNotRead: the entries after the
// administrator's are not looked at.
func TestJCMParseStatementAfterMatchIsNotRead(t *testing.T) {
	f := newJFBFabric(t)
	info, err := parsed(t, f.withFabrics(t, f.descriptor(), f.otherWithStatement()))
	if err != nil || info.AdminFabricID != f.fabricID {
		t.Errorf("fabric id %#x, %v", info.AdminFabricID, err)
	}
}

// TestJCMParseRefusesWhatItNeeds: the refusals of the parse beside
// TestJCMParseRefusals', each by its text.
func TestJCMParseRefusesWhatItNeeds(t *testing.T) {
	f := newJFBFabric(t)
	anon := tlv.AnonymousTag()
	index := func(v func(e *tlv.Encoder)) *interaction.Report {
		return f.editedReport(t, jfadef.ClusterID, jfadef.AttrAdministratorFabricIndex, v)
	}
	noc := func(edit func(*opcredsdef.NOCStruct)) *interaction.Report {
		n := opcredsdef.NOCStruct{Noc: f.noc, FabricIndex: datatype.FabricIndex(f.index)}
		n.Icac.Value = f.icac
		edit(&n)
		return f.editedReport(t, opCredsCluster, opcredsdef.AttrNocs, func(e *tlv.Encoder) { spec.List[opcredsdef.NOCStruct]{n}.EncodeTLV(e, anon) })
	}
	roots := func(certs ...[]byte) *interaction.Report {
		return f.editedReport(t, opCredsCluster, opcredsdef.AttrTrustedRootCertificates, func(e *tlv.Encoder) { rawBytesList(certs).EncodeTLV(e, anon) })
	}
	short, moved := f.descriptor(), f.descriptor()
	short.RootPublicKey, moved.FabricIndex = f.rootPub[:64], 9
	for name, c := range map[string]struct {
		report *interaction.Report
		want   string
	}{
		"index 0":                   {index(func(e *tlv.Encoder) { e.PutUint(anon, 0) }), "AdministratorFabricIndex is null"},
		"an index of another shape": {index(func(e *tlv.Encoder) { e.PutOctets(anon, []byte{2}) }), "no JointFabricAdministrator"},
		"a root key of 64 bytes":    {f.withFabrics(t, short), "root public key of 64 bytes"},
		"no fabric of the index":    {f.withFabrics(t, moved), "no fabric 2"},
		"no NOC of the index":       {noc(func(n *opcredsdef.NOCStruct) { n.FabricIndex = 9 }), "no NOC"},
		"an empty NOC":              {noc(func(n *opcredsdef.NOCStruct) { n.Noc = nil }), "no NOC"},
		"an empty ICAC":             {noc(func(n *opcredsdef.NOCStruct) { n.Icac.Value = nil }), "no ICAC"},
		"a root that is none":       {roots([]byte{0x15}, f.rcac), "trusted root"},
	} {
		if _, err := parsed(t, c.report); !errors.Is(err, errJCMParse) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if info, err := parsed(t, roots()); !errors.Is(err, errJCMParse) || info.AdminFabricIndex != 0 {
		t.Errorf("no root of the fabric: %v, index %d kept", err, info.AdminFabricIndex)
	}
}

// TestJCMParseTakesTheNextEndpoint: an AdministratorFabricIndex that does not
// decode is passed over for another endpoint's, and of several the last one
// is taken.
func TestJCMParseTakesTheNextEndpoint(t *testing.T) {
	f := newJFBFabric(t)
	at := func(ep datatype.EndpointNumber, v func(e *tlv.Encoder)) interaction.AttributeData {
		return interaction.AttributeData{
			Path:  im.ConcreteAttributePath{Endpoint: ep, Cluster: jfadef.ClusterID, Attribute: jfadef.AttrAdministratorFabricIndex, HasEndpoint: true, HasCluster: true, HasAttribute: true},
			Value: nodeOf(t, v),
		}
	}
	octets := func(e *tlv.Encoder) { e.PutOctets(tlv.AnonymousTag(), []byte{2}) }
	index := func(e *tlv.Encoder) { e.PutUint(tlv.AnonymousTag(), uint64(f.index)) }
	r := f.report(t)
	r.Attributes = append(r.Attributes, at(4, octets), at(5, index), at(6, octets))
	if info, err := parsed(t, r); err != nil || info.AdminEndpointID != 5 {
		t.Errorf("endpoint %d, %v; want 5", info.AdminEndpointID, err)
	}
}

// TestJCMTrustStepRunsAfterAttestationBeforeCertificates runs the flow's
// steps, each replaced by one that only succeeds, for every combination of
// the options that add one: the reported numbers ascend, and the trust
// verification stands between the attestation and the certificates.
func TestJCMTrustStepRunsAfterAttestationBeforeCertificates(t *testing.T) {
	t.Parallel()
	for i := range 16 {
		joint, ble, wifi, threadNet := i&1 != 0, i&2 != 0, i&4 != 0, i&8 != 0
		name := fmt.Sprintf("joint=%v ble=%v wifi=%v thread=%v", joint, ble, wifi, threadNet)
		dev := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
		f, _ := newTestFlow(t, dev.handle)
		f.ble = ble
		if joint {
			f.opts.JointFabric = &JointFabricOptions{}
		}
		if wifi {
			f.opts.WiFiNetwork = &WiFiNetwork{SSID: "a", Credentials: "b"}
		}
		if threadNet {
			f.opts.ThreadNetwork = &ThreadNetwork{OperationalDataset: []byte{1}}
		}
		var ran []Step
		f.opts.Progress = func(_ context.Context, s Step) {
			if s.Phase == StepStarted {
				ran = append(ran, s)
			}
		}
		f.initializeSteps()
		for i := range f.steps {
			f.steps[i].run = func(context.Context) (stepResult, error) { return stepSuccess, nil }
		}
		if err := f.execute(t.Context()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		at := map[string]int{}
		for i, s := range ran {
			at[s.Name] = i
			if i == 0 {
				continue
			}
			if p := ran[i-1]; p.Number > s.Number || p.Number == s.Number && p.Sub >= s.Sub {
				t.Errorf("%s: %d.%d %s runs after %d.%d %s", name, s.Number, s.Sub, s.Name, p.Number, p.Sub, p.Name)
			}
		}
		want := 11
		for step, on := range map[string]bool{
			StepJointFabric: joint, "NetworkCommissioning.Validate": ble || wifi || threadNet,
			"NetworkCommissioning.Wifi": wifi, "NetworkCommissioning.Thread": threadNet,
		} {
			if on {
				want++
			}
			if _, has := at[step]; has != on {
				t.Errorf("%s: %s runs %v, want %v", name, step, has, on)
			}
		}
		if len(ran) != want {
			t.Errorf("%s: %d steps ran, want %d", name, len(ran), want)
		}
		if joint && (at[StepJointFabric] != at["OperationalCredentials.DeviceAttestation"]+1 || at[StepJointFabric] != at["OperationalCredentials.Certificates"]-1) {
			t.Errorf("%s: the order %v", name, at)
		}
	}
}

// TestJCMTrustFailureExpiresFailsafeAndSendsNoAddNOC: a refused trust
// verification disarms the device and ends the flow: the certificates step,
// which asks for the CSR and sends AddNOC, does not run.
func TestJCMTrustFailureExpiresFailsafeAndSendsNoAddNOC(t *testing.T) {
	t.Parallel()
	failsafe := &failsafeDevice{info: gencomm.BasicCommissioningInfo{FailSafeExpiryLengthSeconds: 60, MaxCumulativeFailsafeSeconds: 900}}
	admin := &jfbDevice{f: newJFBFabric(t)}
	var mu sync.Mutex
	var commands []datatype.CommandID
	reads := 0
	f, _ := newTestFlow(t, func(req imRequest) (uint8, []byte, bool) {
		if req.opcode == im.OpcodeReadRequest {
			mu.Lock()
			reads++
			first := reads == 1 // the arm's read of BasicCommissioningInfo
			mu.Unlock()
			if first {
				return failsafe.handle(req)
			}
			return admin.handle(req)
		}
		path, _, err := decodeInvoke(req.payload)
		if err != nil {
			return 0, nil, false
		}
		mu.Lock()
		commands = append(commands, path.Command)
		mu.Unlock()
		if path.Cluster == gencomm.ClusterID {
			return failsafe.handle(req)
		}
		return admin.handle(req)
	})
	admin.challenge = func() []byte { return f.challenge }
	f.opts.JointFabric = &JointFabricOptions{TrustAnchors: jcm.SelfAnchored, Consent: func(context.Context, jcm.Info) (bool, error) { return false, nil }}
	f.initializeSteps()
	f.steps = slices.DeleteFunc(f.steps, func(s step) bool {
		return s.name != "GeneralCommissioning.ArmFailsafe" && s.name != StepJointFabric && s.name != "OperationalCredentials.Certificates"
	})
	err := f.execute(t.Context())
	if want := (jcm.Failure{Stage: jcm.StageAskingUserForConsent, Result: jcm.UserDeniedConsent}); !errors.Is(err, ErrJointFabric) || !errors.Is(err, want) {
		t.Errorf("error %v, want %v", err, want)
	}
	if got := failsafe.armed(); len(got) < 2 || got[0] != 60 || got[len(got)-1] != 0 || slices.Index(got, 0) != len(got)-1 {
		t.Errorf("ArmFailSafe %v, want the last one and only it to disarm", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(commands, opcredsdef.CmdCsrRequest) || slices.Contains(commands, opcredsdef.CmdAddNoc) || !slices.Contains(commands, opcredsdef.CmdSignVidVerificationRequest) {
		t.Errorf("commands %v", commands)
	}
}
