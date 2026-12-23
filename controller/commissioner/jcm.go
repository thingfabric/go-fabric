// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/controller/jcm/DeviceCommissioner.cpp (connectedhomeip) — pin lifts are followed function by function.

package commissioner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/client/jcm"
	"thingfabric.dev/go-fabric/cluster/spec"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcredsdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// Joint Commissioning (JCM): the device is itself the administrator of a Joint
// Fabric, and the commissioner checks that administrator before it issues the
// device's NOC: where its AdministratorFabricIndex points, the root, the NOC
// and the ICAC of that fabric, the administrator CAT, the vendor id; last the
// host's consent. A port of connectedhomeip src/controller/jcm
// (DeviceCommissioner.cpp, AutoCommissioner.{h,cpp}) at 043d5633; matter.js's
// commissioning flow has no such step (ControllerCommissioningFlow.ts:565-685
// at effbe2151). client/jcm has what both roles share: the run of the stages
// and the Vendor ID Verification.

// JointFabricOptions turns on Joint Commissioning ([Options].JointFabric).
type JointFabricOptions struct {
	// Consent is asked, once the administrator and its vendor id verified,
	// whether to commission it onto the fabric. false ends the
	// commissioning with UserDeniedConsent, an error with InternalError and
	// that error as the cause, a nil Consent with
	// TrustVerificationDelegateNotSet (DeviceCommissioner.cpp:63-73 and
	// DeviceCommissioner.cpp:430-441 at 043d5633).
	//
	// It may take as long as a person needs: the flow extends the
	// fail-safe before the call and keeps re-arming it while Consent runs
	// (every [BTPIdleAliveInterval], or half the device's fail-safe when
	// that is shorter).
	//
	// Consent must return when ctx ends. ctx ends with Commission's, whose
	// error is then the stage's cause, and when the fail-safe can be kept
	// no longer (the device's cumulative limit, a re-arm that failed), with
	// that as the cause. The stage fails at once either way: a Consent that
	// does not return runs on by itself, and its answer is dropped and
	// logged (review II, R2-P6-fsm-1860, owner decision 215).
	Consent func(ctx context.Context, info jcm.Info) (bool, error)
	// TrustAnchors finds the globally trusted root of the administrator's
	// vendor (the DCL's Operational Trust Anchors). nil fails the Vendor ID
	// Verification (VENDOR_ID_VERIFICATION_FAILED, cause
	// [jcm.ErrNoTrustAnchor]) and Consent is not asked: a missing port
	// must not turn the verification into the device vouching for itself.
	// [jcm.SelfAnchored] is that vouching as an explicit opt-in — the
	// administrator's own RCAC, connectedhomeip's example placeholder
	// (examples/jf-control-app/commands/pairing/PairingCommand.cpp:1346-1357
	// at 043d5633) — for tests and the example controller (review II,
	// R2-P6-sec-1850, owner decision 190).
	TrustAnchors jcm.TrustAnchorLookup
	// Progress hears each stage of the trust verification as it ends, with
	// its result: StageIdle at the start, the stages up to the one that
	// failed, StageComplete when none did ([jcm.Run]). ctx is the Joint
	// Commissioning's without its cancellation.
	Progress func(ctx context.Context, stage jcm.Stage, result jcm.Result)
}

// ErrJointFabric is a Joint Commissioning that failed: the
// administrator's information did not parse, or a trust verification
// stage failed (a [jcm.Failure] in its chain).
var ErrJointFabric = errors.New("commissioner: joint commissioning failed")

// StepJointFabric is the JCM step's name; it runs as 10.2, after
// "OperationalCredentials.DeviceAttestation" 10.1 and before
// "OperationalCredentials.Certificates" 11.1, where connectedhomeip runs
// kJCMTrustVerification after kAttestationRevocationCheck and before
// kSendOpCertSigningRequest (src/controller/AutoCommissioner.cpp:534-543 at
// 043d5633).
const StepJointFabric = "JointFabric.TrustVerification"

// adminCATIdentifier is the upper half of an administrator CAT
// (src/lib/core/CASEAuthTag.h:35 at 043d5633, kAdminCATIdentifier).
const adminCATIdentifier uint16 = 0xFFFF

// jcmReadPaths are the attributes the step reads: AdministratorFabricIndex of
// every endpoint, and the root's Fabrics, NOCs and TrustedRootCertificates
// (src/controller/jcm/AutoCommissioner.h:56-66 at 043d5633).
func jcmReadPaths() []im.ConcreteAttributePath {
	return []im.ConcreteAttributePath{
		{Cluster: jfadef.ClusterID, Attribute: jfadef.AttrAdministratorFabricIndex, HasCluster: true, HasAttribute: true},
		rootAttr(opCredsCluster, opcredsdef.AttrFabrics),
		rootAttr(opCredsCluster, opcredsdef.AttrNocs),
		rootAttr(opCredsCluster, opcredsdef.AttrTrustedRootCertificates),
	}
}

// jointFabricTrustVerification is the JCM step: it reads the device's
// administrator information unfiltered, takes from it what the trust
// verification needs, and runs that. A report that lacks something and a
// verification that fails are [ErrJointFabric], which ends the commissioning
// before the device gets a NOC.
func (f *flow) jointFabricTrustVerification(ctx context.Context) (stepResult, error) {
	ia := f.interaction()
	report, err := ia.Read(ctx, interaction.ReadRequest{Attributes: jcmReadPaths(), NoFabricFilter: true})
	if err != nil {
		return 0, f.channelLoss(ia, err)
	}
	t := &jcmTrust{opts: f.opts.JointFabric, info: jcm.NewInfo(), signer: flowSigner{f}, keepArmed: f.keepFailsafeArmed, log: f.log}
	if err := t.parse(report); err != nil {
		return 0, newError(ErrJointFabric, err.Error(), err)
	}
	if err := t.run(ctx); err != nil {
		message := err.Error()
		var failure jcm.Failure
		if errors.As(err, &failure) {
			message = failure.Error()
		}
		return 0, newError(ErrJointFabric, message, err)
	}
	return stepSuccess, nil
}

// jcmTrust is the commissioner's trust verification of one device.
type jcmTrust struct {
	opts   *JointFabricOptions
	info   jcm.Info
	signer jcm.Signer
	// keepArmed keeps the fail-safe armed while Consent runs; stop ends
	// that, and lapsed receives the cause when the fail-safe can be kept
	// no longer (the cumulative limit, a failed re-arm). nil keeps nothing
	// armed (a test of the stages).
	keepArmed func(ctx context.Context) (stop func(), lapsed <-chan error, err error)
	// log receives a reported value skipped for its shape; nil discards.
	log *slog.Logger
}

// errJCMParse is a device whose report does not say who its administrator is.
var errJCMParse = errors.New("commissioner: the device's administrator information is incomplete")

// logger is t.log, or a discarding one.
func (t *jcmTrust) logger() *slog.Logger {
	if t.log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return t.log
}

// parse takes the administrator information from the report: the endpoint and
// its index, then that fabric's credentials, then its root
// (DeviceCommissioner.cpp:330-365 at 043d5633, ParseExtraCommissioningInfo).
// A value of another shape than its attribute's counts as absent
// (reportedValue, F-db021da0-15), and one the trust cannot do without is then
// refused by name.
func (t *jcmTrust) parse(r *interaction.Report) error {
	if err := t.parseAdminFabricIndexAndEndpointID(r); err != nil {
		return err
	}
	if err := t.parseOperationalCredentials(r); err != nil {
		return err
	}
	return t.parseTrustedRoot(r)
}

// parseAdminFabricIndexAndEndpointID takes the AdministratorFabricIndex and the
// endpoint it is on, the last one where several have it; an index that is null
// or 0 is refused (DeviceCommissioner.cpp:87-136 at 043d5633,
// ParseAdminFabricIndexAndEndpointId). An index that does not decode is passed
// over for the next endpoint's; connectedhomeip ends the parse there
// (DeviceCommissioner.cpp:97 at 043d5633).
func (t *jcmTrust) parseAdminFabricIndexAndEndpointID(r *interaction.Report) error {
	for i := range r.Attributes {
		a := &r.Attributes[i]
		if a.Path.Cluster != jfadef.ClusterID || a.Path.Attribute != jfadef.AttrAdministratorFabricIndex {
			continue
		}
		idx, isNull, ok := reportedUint[datatype.FabricIndex](t.logger(), "AdministratorFabricIndex", 8, a.Value)
		if !ok {
			continue
		}
		if isNull || idx == 0 {
			return fmt.Errorf("%w: AdministratorFabricIndex is null", errJCMParse)
		}
		t.info.AdminFabricIndex, t.info.AdminEndpointID = idx, a.Path.Endpoint
	}
	if t.info.AdminFabricIndex == 0 || t.info.AdminEndpointID == jcm.InvalidEndpointID {
		return fmt.Errorf("%w: no JointFabricAdministrator with an AdministratorFabricIndex", errJCMParse)
	}
	return nil
}

// parseOperationalCredentials takes the administrator fabric's root public
// key, vendor id and fabric id from Fabrics, and its NOC and ICAC from NOCs. A
// fabric without an ICAC is refused, and so is a VID Verification Statement on
// any entry up to the administrator's; the entries after it are not read
// (DeviceCommissioner.cpp:138-256 at 043d5633, ParseOperationalCredentials).
func (t *jcmTrust) parseOperationalCredentials(r *interaction.Report) error {
	log := t.logger()
	fabricDef := opcredsdef.FabricDescriptorStructDef
	v, ok := r.Value(rootEndpoint, opCredsCluster, opcredsdef.AttrFabrics)
	var fabrics []map[uint32]any
	if ok {
		fabrics, ok = reportedStructList(log, "Fabrics", fabricDef, v)
	}
	if ok {
		found := false
		for _, fd := range fabrics {
			if vvs, has := field(fabricDef, fd, "VidVerificationStatement"); has && vvs != nil {
				return fmt.Errorf("%w: this commissioner takes no fabric that has a VID Verification Statement", errJCMParse)
			}
			if idx, has := fieldUint[datatype.FabricIndex](fabricDef, fd, "FabricIndex"); has && idx == t.info.AdminFabricIndex {
				rootKey, _ := fieldBytes(fabricDef, fd, "RootPublicKey")
				if len(rootKey) != 65 {
					return fmt.Errorf("%w: root public key of %d bytes", errJCMParse, len(rootKey))
				}
				t.info.RootPublicKey = slices.Clone(rootKey)
				t.info.AdminVendorID, _ = fieldUint[datatype.VendorID](fabricDef, fd, "VendorId")
				t.info.AdminFabricID, _ = fieldUint[datatype.FabricID](fabricDef, fd, "FabricId")
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("%w: no fabric %d", errJCMParse, t.info.AdminFabricIndex)
		}
	}
	nocDef := opcredsdef.NOCStructDef
	v, ok = r.Value(rootEndpoint, opCredsCluster, opcredsdef.AttrNocs)
	var nocs []map[uint32]any
	if ok {
		nocs, ok = reportedStructList(log, "NOCs", nocDef, v)
	}
	if ok {
		for _, n := range nocs {
			if idx, has := fieldUint[datatype.FabricIndex](nocDef, n, "FabricIndex"); !has || idx != t.info.AdminFabricIndex {
				continue
			}
			noc, _ := fieldBytes(nocDef, n, "Noc")
			t.info.AdminNOC = slices.Clone(noc)
			icac, has := field(nocDef, n, "Icac")
			if has && icac == nil {
				return fmt.Errorf("%w: the administrator fabric has no ICAC", errJCMParse)
			}
			b, _ := icac.([]byte)
			t.info.AdminICAC = slices.Clone(b)
			break
		}
	}
	switch {
	case len(t.info.RootPublicKey) == 0:
		return fmt.Errorf("%w: no root public key", errJCMParse)
	case len(t.info.AdminNOC) == 0:
		return fmt.Errorf("%w: no NOC", errJCMParse)
	case len(t.info.AdminICAC) == 0:
		return fmt.Errorf("%w: no ICAC", errJCMParse)
	}
	return nil
}

// parseTrustedRoot takes the trusted root whose public key is the administrator
// fabric's; without one the index is forgotten as well
// (DeviceCommissioner.cpp:258-328 at 043d5633, ParseTrustedRoot).
func (t *jcmTrust) parseTrustedRoot(r *interaction.Report) error {
	v, ok := r.Value(rootEndpoint, opCredsCluster, opcredsdef.AttrTrustedRootCertificates)
	var roots []any
	if ok {
		var list any
		list, ok = reportedValue(t.logger(), "TrustedRootCertificates", spec.Type{Kind: spec.KindList, Entry: &spec.Field{Type: spec.Type{Kind: spec.KindBytes}}}, v)
		roots, _ = list.([]any)
	}
	if ok {
		for _, entry := range roots {
			root, _ := entry.([]byte)
			c, err := mattercert.Decode(root)
			if err != nil {
				return fmt.Errorf("%w: trusted root: %w", errJCMParse, err)
			}
			if len(root) > 0 && bytes.Equal(c.PublicKey, t.info.RootPublicKey) {
				t.info.AdminRCAC = slices.Clone(root)
				break
			}
		}
	}
	if len(t.info.AdminRCAC) == 0 {
		t.info.AdminFabricIndex = 0
		return fmt.Errorf("%w: no trusted root of the administrator fabric", errJCMParse)
	}
	return nil
}

// run verifies the administrator parse found: its own information, its vendor
// id, the host's consent, in connectedhomeip's order
// (DeviceCommissioner.cpp:476-501 at 043d5633, GetNextTrustVerificationStage).
// The error is [jcm.Run]'s.
func (t *jcmTrust) run(ctx context.Context) error {
	return jcm.Run(ctx, []jcm.Step{
		{Stage: jcm.StageVerifyingAdministratorInformation, Do: t.verifyAdministratorInformation},
		{Stage: jcm.StagePerformingVendorIDVerification, Do: t.performVendorIDVerification},
		{Stage: jcm.StageAskingUserForConsent, Do: t.askUserForConsent},
	}, func(s jcm.Stage, r jcm.Result) {
		if t.opts.Progress != nil {
			t.opts.Progress(context.WithoutCancel(ctx), s, r)
		}
	})
}

// verifyAdministratorInformation checks the endpoint, the fabric index and that
// the NOC carries an administrator CAT, in that order
// (DeviceCommissioner.cpp:367-398 at 043d5633, VerifyAdministratorInformation).
func (t *jcmTrust) verifyAdministratorInformation(context.Context) (jcm.Result, error) {
	switch {
	case t.info.AdminEndpointID == jcm.InvalidEndpointID:
		return jcm.InvalidAdministratorEndpointID, nil
	case t.info.AdminFabricIndex == 0:
		return jcm.InvalidAdministratorFabricIndex, nil
	}
	noc, err := mattercert.Decode(t.info.AdminNOC)
	if err != nil || !slices.ContainsFunc(noc.Subject.CASEAuthTags(), func(c uint32) bool { return c>>16 == uint32(adminCATIdentifier) }) {
		return jcm.InvalidAdministratorCAT, nil //nolint:nilerr // the result says what the NOC lacks, whether it decodes or not
	}
	return jcm.Success, nil
}

// performVendorIDVerification verifies the administrator fabric's vendor id
// (DeviceCommissioner.cpp:416-428 at 043d5633,
// PerformVendorIDVerificationProcedure). Without a trust anchor lookup it
// fails closed, before the device is asked to sign (R2-P6-sec-1850).
func (t *jcmTrust) performVendorIDVerification(ctx context.Context) (jcm.Result, error) {
	if t.opts.TrustAnchors == nil {
		return jcm.VendorIDVerificationFailed, jcm.ErrNoTrustAnchor
	}
	if err := jcm.VerifyVendorID(ctx, t.signer, &t.info, t.opts.TrustAnchors, nil); err != nil {
		return jcm.VendorIDVerificationFailed, err
	}
	return jcm.Success, nil
}

// consentAnswer is what the host's Consent returned.
type consentAnswer struct {
	ok  bool
	err error
}

// result is what the answer makes of the stage.
func (a consentAnswer) result() (jcm.Result, error) {
	switch {
	case a.err != nil:
		return jcm.InternalError, a.err
	case !a.ok:
		return jcm.UserDeniedConsent, nil
	}
	return jcm.Success, nil
}

// askUserForConsent asks the host (DeviceCommissioner.cpp:430-441 at 043d5633,
// AskUserForConsent) with the fail-safe kept armed. It ends with the first of
// the host's answer, the end of ctx and the end of the fail-safe: a fail-safe
// that can be kept no longer fails this stage, not a later step.
//
// Consent runs on a goroutine, so that the stage ends at once even when it does
// not; its context ends with the stage, and an answer after that is logged and
// dropped.
func (t *jcmTrust) askUserForConsent(ctx context.Context) (jcm.Result, error) {
	if t.opts.Consent == nil {
		return jcm.TrustVerificationDelegateNotSet, nil
	}
	var lapsed <-chan error
	if t.keepArmed != nil {
		stop, l, err := t.keepArmed(ctx)
		if err != nil {
			return jcm.InternalError, err
		}
		defer stop()
		lapsed = l
	}
	asked, end := context.WithCancel(ctx)
	defer end()
	answered := make(chan consentAnswer)
	go func() {
		ok, err := t.opts.Consent(asked, t.info)
		answer := consentAnswer{ok, err}
		select {
		case answered <- answer:
		case <-asked.Done():
			late, _ := answer.result()
			t.logger().InfoContext(asked, "matter.controller.commissioning.consent_dropped", slog.String("result", late.String()), slog.Any("err", err))
		}
	}()
	select {
	case a := <-answered:
		return a.result()
	case <-ctx.Done():
		return jcm.InternalError, ctx.Err()
	case err := <-lapsed:
		return jcm.InternalError, err
	}
}

// flowSigner sends SignVIDVerificationRequest over the commissioning session,
// whose attestation challenge the flow holds.
type flowSigner struct{ f *flow }

// SignVIDVerification implements [jcm.Signer].
func (s flowSigner) SignVIDVerification(ctx context.Context, fabricIndex datatype.FabricIndex, challenge []byte) (opcredsdef.SignVidVerificationResponse, []byte, error) {
	res, err := s.f.invoke(ctx, opcredsdef.SignVidVerificationRequestRequest{FabricIndex: fabricIndex, ClientChallenge: challenge}, false)
	if err != nil {
		return opcredsdef.SignVidVerificationResponse{}, nil, err
	}
	var resp opcredsdef.SignVidVerificationResponse
	if err := response(res, "SignVIDVerificationResponse", func(n spec.Node) (err error) {
		resp, err = spec.DecodeStruct[opcredsdef.SignVidVerificationResponse](n)
		return err
	}); err != nil {
		return opcredsdef.SignVidVerificationResponse{}, nil, err
	}
	return resp, s.f.challenge, nil
}

// keepFailsafeArmed keeps the fail-safe armed while the host's Consent
// runs: the fail-safe extended first, as the network scan does
// (ensureFailsafeTimerFor), then re-armed periodically by the re-arm timer
// of a BLE commissioning (armInterval: every BTPIdleAliveInterval or half
// the default fail-safe, up to the cumulative limit). On BLE that timer
// runs already and stays after the wait; on IP stop ends it and awaits a
// re-arm in flight. lapsed says why the timer ended on its own. A flow
// that holds no fail-safe (none armed yet — the flow arms at 7.1, before
// this step) keeps nothing (review II, R2-P6-fsm-1860, Fable read F5, F6).
func (f *flow) keepFailsafeArmed(ctx context.Context) (stop func(), lapsed <-chan error, err error) {
	if end, _ := f.failsafeTimes(); end.IsZero() {
		return func() {}, nil, nil
	}
	if err := f.ensureFailsafeTimerFor(ctx, f.defaultFailSafe); err != nil {
		return nil, nil, err
	}
	if ai := f.currentArmInterval(); ai != nil {
		return func() {}, ai.lapsed, nil
	}
	ai := f.startArmInterval(ctx)
	return f.stopArmInterval, ai.lapsed, nil
}
