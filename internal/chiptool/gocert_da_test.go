// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2022 Project CHIP Authors, Apache-2.0.

//go:build chiptool

package chiptool

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	gocontroller "thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/secure/setup"
)

// TC-DA-1.4 and 1.8: the DUT refuses, or commissions, a device that
// presents each of chip's certificate sets for a commissioner under test. The
// device is chip's all-clusters app, which loads any set it is given
// (--dac_provider); matter.js runs both cases on that app only (flavors
// ["chip-local"], TC-DA-1.4.test.ts:466, TC-DA-1.8.test.ts:208 at 2fc8945be),
// and this module's daemon checks the chain it serves.

func init() {
	registerGoCert(caseDA14)
	registerGoCert(caseDA18)
	registerGoCert(caseDA16)
}

// certificateSet is a vector of chip's credentials/development/commissioner_dut
// with the product id in its DAC and the check the DUT has to refuse it for,
// "" for one it commissions. The check shows that the refusal is about the
// vector: an app that cannot load a set presents its default certificates.
type certificateSet struct {
	name      string
	productID int
	refusal   attestation.Check
}

// refusedSets are TC-DA-1.4's (CERTIFICATE_SETS, TC-DA-1.4.test.ts:44-170), in
// the plan's order.
var refusedSets = []certificateSet{
	{"invalid_paa", 32768, attestation.PaaNotTrusted},
	{"struct_cd_authorized_paa_list_count0", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_authorized_paa_list_count10_invalid", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_authorized_paa_list_count3_invalid", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_cert_id_len_wrong", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_cert_id_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_cert_type_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_cert_type_wrong", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_cms_digest_algo_sha1", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_cms_econtent_type_msac", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_cms_sig_algo_ecdsa_with_sha1", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_cms_signature", 32768, attestation.CertificationDeclarationSignatureInvalid},
	{"struct_cd_cms_v2", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_dac_origin_vid_missing_pid_present", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_dac_origin_vid_pid_present_pid_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_dac_origin_vid_pid_present_vid_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_dac_origin_vid_present_pid_missing", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_device_type_id_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_format_version_2", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_format_version_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_pid_array_count0", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_pid_array_count01_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_pid_array_count100_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_pid_array_count10_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_pid_array_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_security_info_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_security_level_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_signer_info_digest_algo_sha1", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_signer_info_skid_invalid", 32768, attestation.CdSignerUnknown},
	{"struct_cd_signer_info_v2", 32768, attestation.CertificationDeclarationFormatInvalid},
	{"struct_cd_version_number_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_cd_vid_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_cd_vid_missing", 32768, attestation.CertificationDeclarationUnparseable},
	{"struct_dac_cert_version_v2", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_akid_missing", 32768, attestation.CertificateUnparseable},
	{"struct_dac_ext_basic_ca_missing", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_ca_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_critical_missing", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_critical_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_missing", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_pathlen0", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_pathlen1", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_pathlen2", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_basic_pathlen_presence_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_key_usage_critical_missing", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_key_usage_critical_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_key_usage_crl_sign_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_key_usage_dig_sig_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_key_usage_key_cert_sign_wrong", 32768, attestation.DacFormatInvalid},
	{"struct_dac_ext_key_usage_missing", 32768, attestation.CertificateUnparseable},
	{"struct_dac_ext_skid_missing", 32768, attestation.CertificateUnparseable},
	{"struct_dac_sig_algo_ecdsa_with_sha1", 32768, attestation.CertificateChainInvalid},
	{"struct_dac_sig_curve_secp256k1", 32768, attestation.CertificateUnparseable},
	{"struct_dac_subject_pid_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_dac_subject_vid_mismatch", 32768, attestation.VendorIDMismatch},
	{"struct_dac_valid_in_future", 32768, attestation.CertificateExpired},
	{"struct_dac_valid_in_past", 32768, attestation.CertificateExpired},
	{"struct_dac_vidpid_fallback_encoding_06", 177, attestation.CertificateUnparseable},
	{"struct_dac_vidpid_fallback_encoding_07", 177, attestation.CertificateUnparseable},
	{"struct_dac_vidpid_fallback_encoding_08", 177, attestation.CertificateUnparseable},
	{"struct_dac_vidpid_fallback_encoding_09", 177, attestation.CertificateUnparseable},
	{"struct_dac_vidpid_fallback_encoding_10", 177, attestation.CertificateUnparseable},
	{"struct_dac_vidpid_fallback_encoding_12", 177, attestation.CertificateUnparseable},
	{"struct_dac_vidpid_fallback_encoding_13", 177, attestation.VendorIDMismatch},
	{"struct_dac_vidpid_fallback_encoding_14", 177, attestation.VendorIDMismatch},
	{"struct_dac_vidpid_fallback_encoding_16", 177, attestation.VendorIDMismatch},
	{"struct_dac_vidpid_fallback_encoding_17", 177, attestation.VendorIDMismatch},
	{"struct_dac_vidpid_fallback_encoding_19", 177, attestation.CertificateUnparseable},
	{"struct_pai_cert_version_v2", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_akid_missing", 32768, attestation.CertificateUnparseable},
	{"struct_pai_ext_basic_ca_missing", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_ca_wrong", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_critical_missing", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_critical_wrong", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_missing", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_pathlen1", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_pathlen2", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_basic_pathlen_presence_wrong", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_key_usage_critical_missing", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_key_usage_critical_wrong", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_key_usage_crl_sign_wrong", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_key_usage_key_cert_sign_wrong", 32768, attestation.PaiFormatInvalid},
	{"struct_pai_ext_key_usage_missing", 32768, attestation.CertificateUnparseable},
	{"struct_pai_ext_skid_missing", 32768, attestation.CertificateUnparseable},
	{"struct_pai_sig_algo_ecdsa_with_sha1", 32768, attestation.CertificateChainInvalid},
	{"struct_pai_sig_curve_secp256k1", 32768, attestation.CertificateUnparseable},
	{"struct_pai_subject_pid_mismatch", 32768, attestation.CertificationDeclarationFieldMismatch},
	{"struct_pai_subject_vid_mismatch", 32768, attestation.VendorIDMismatch},
	{"struct_pai_valid_in_future", 32768, attestation.CertificateExpired},
	{"struct_pai_valid_in_past", 32768, attestation.CertificateExpired},
	{"struct_pai_vidpid_fallback_encoding_06", 177, attestation.CertificateUnparseable},
	{"struct_pai_vidpid_fallback_encoding_07", 177, attestation.CertificateUnparseable},
	{"struct_pai_vidpid_fallback_encoding_08", 177, attestation.CertificateUnparseable},
	{"struct_pai_vidpid_fallback_encoding_09", 177, attestation.CertificateUnparseable},
	{"struct_pai_vidpid_fallback_encoding_10", 177, attestation.CertificateUnparseable},
	{"struct_pai_vidpid_fallback_encoding_12", 177, attestation.CertificateUnparseable},
	{"struct_pai_vidpid_fallback_encoding_13", 177, attestation.VendorIDMismatch},
	{"struct_pai_vidpid_fallback_encoding_14", 177, attestation.VendorIDMismatch},
	{"struct_pai_vidpid_fallback_encoding_16", 177, attestation.VendorIDMismatch},
	{"struct_pai_vidpid_fallback_encoding_17", 177, attestation.VendorIDMismatch},
	{"struct_pai_vidpid_fallback_encoding_19", 177, attestation.CertificateUnparseable},
}

// commissionedSets are TC-DA-1.8's (CERTIFICATE_SETS, TC-DA-1.8.test.ts:21-69).
var commissionedSets = []certificateSet{
	{"struct_cd_authorized_paa_list_count10_valid", 32768, ""},
	{"struct_cd_authorized_paa_list_count1_valid", 32768, ""},
	{"struct_cd_authorized_paa_list_count2_valid", 32768, ""},
	{"struct_cd_authorized_paa_list_missing", 32768, ""},
	{"struct_cd_cms_digest_algo_sha256", 32768, ""},
	{"struct_cd_cms_econtent_type_pkcs7_data", 32768, ""},
	{"struct_cd_cms_sig_algo_ecdsa_with_sha256", 32768, ""},
	{"struct_cd_cms_v3", 32768, ""},
	{"struct_cd_dac_origin_vid_pid_missing", 32768, ""},
	{"struct_cd_dac_origin_vid_pid_present_match", 32768, ""},
	{"struct_cd_format_version_1", 32768, ""},
	{"struct_cd_origin_pid_vid_correct", 32768, ""},
	{"struct_cd_pid_array_count01_valid", 32768, ""},
	{"struct_cd_pid_array_count100_valid", 32768, ""},
	{"struct_cd_pid_array_count10_valid", 32768, ""},
	{"struct_cd_signer_info_skid_valid", 32768, ""},
	{"struct_cd_version_number_match", 32768, ""},
	{"struct_dac_cert_version_v3", 32768, ""},
	{"struct_dac_ext_authority_info_access_present", 32768, ""},
	{"struct_dac_ext_extended_key_usage_present", 32768, ""},
	{"struct_dac_ext_subject_alt_name_present", 32768, ""},
	{"struct_dac_sig_algo_ecdsa_with_sha256", 32768, ""},
	{"struct_dac_sig_curve_prime256v1", 32768, ""},
	{"struct_dac_vidpid_fallback_encoding_01", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_02", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_03", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_04", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_05", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_11", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_15", 177, ""},
	{"struct_dac_vidpid_fallback_encoding_18", 1, ""},
	{"struct_pai_cert_version_v3", 32768, ""},
	{"struct_pai_ext_authority_info_access_present", 32768, ""},
	{"struct_pai_ext_basic_pathlen0", 32768, ""},
	{"struct_pai_ext_extended_key_usage_present", 32768, ""},
	{"struct_pai_ext_key_usage_dig_sig_wrong", 32768, ""},
	{"struct_pai_ext_subject_alt_name_present", 32768, ""},
	{"struct_pai_sig_algo_ecdsa_with_sha256", 32768, ""},
	{"struct_pai_sig_curve_prime256v1", 32768, ""},
	{"struct_pai_vidpid_fallback_encoding_01", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_02", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_03", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_04", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_05", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_11", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_15", 177, ""},
	{"struct_pai_vidpid_fallback_encoding_18", 1, ""},
}

const (
	daVectors = "/credentials/development/commissioner_dut"
	// daUnsignable is the set whose DAC key is not on P-256: the app cannot
	// sign an AttestationResponse with it and answers the request with an
	// error, so the DUT gets nothing to judge (TH_CANNOT_SIGN,
	// TC-DA-1.4.test.ts:172-178).
	daUnsignable    = "struct_dac_sig_curve_secp256k1"
	daDiscriminator = 3738
	daPasscode      = 20203738
	// daCommission bounds one vector (COMMISSIONING_TIMEOUT,
	// TC-DA-1.4.test.ts:200, TC-DA-1.8.test.ts:75).
	daCommission = time.Minute
	daReady      = "Server initialization complete" // SERVER_READY, TC-DA-1.4.test.ts:181
	daUnsigned   = "OpCreds: Failed AttestationRequest request"
	dacType      = 1 // the CertificateType of a DAC, §11.18.6.3
)

// reProviderNotLoaded is what the app logs before it presents its default
// certificates (PROVIDER_NOT_LOADED, TC-DA-1.4.test.ts:184).
var reProviderNotLoaded = regexp.MustCompile(`Error (?:opening|parsing) json file`)

// daRun is a case's DUT and the app it commissions.
type daRun struct {
	ctrl *gocontroller.Controller
	node *client.Node
	app  *thApp
	// record are the findings of step 1's commissioning.
	record *attestationRecord
}

// thApp is a chip app running in the harness container.
type thApp struct {
	h     *harness
	bin   string
	cmd   *exec.Cmd
	out   syncBuffer
	ended chan struct{}
}

// appStateFiles are where a chip app on Linux keeps its factory data, its
// configuration and its counters (src/platform/Linux/CHIPLinuxStorage.h:40-68 at
// 043d5633). The paths are compiled in, and --KVS moves none of them.
var appStateFiles = []string{"/tmp/chip_factory.ini", "/tmp/chip_config.ini", "/tmp/chip_counters.ini"}

// clearAppState makes the next app of the container factory-new. An app keeps
// the product id of its --product-id in the factory file
// (examples/platform/linux/CommissionableInit.cpp:197-200 at 043d5633), and the
// next one, started without the flag, would report that id beside certificates
// for another product; no commissioner then accepts it. matter.js deletes the
// files before each case (packages/testing/src/chip/cert/chip-app-subject.ts:407,
// clearChipLocalPlatformState :429-441 at 2fc8945be).
func clearAppState(ctx context.Context, h *harness) error {
	if _, err := h.exec(ctx, append([]string{"rm", "-f"}, appStateFiles...)...); err != nil {
		return fmt.Errorf("clear the state an earlier app left in the container: %w", err)
	}
	return nil
}

// startTHApp starts an app of the image factory-new and waits until it serves.
func startTHApp(th *goTH, bin string, args ...string) (*thApp, error) {
	h, err := startHarness()
	if err != nil {
		return nil, err
	}
	if err := clearAppState(th.ctx, h); err != nil {
		return nil, err
	}
	a := &thApp{h: h, bin: bin, ended: make(chan struct{})}
	kvs := newCaseWork(th.t, h) + "/kvs"
	argv := append([]string{"exec", h.container, bin, "--KVS", kvs}, args...)
	a.cmd = exec.CommandContext(th.ctx, "docker", argv...) //nolint:gosec // the suite's own argv
	a.cmd.Stdout, a.cmd.Stderr = &a.out, &a.out
	if err := a.cmd.Start(); err != nil {
		return nil, err
	}
	go func() { _ = a.cmd.Wait(); close(a.ended) }()
	if !waitFor(th.ctx, 30*time.Second, func() bool {
		select {
		case <-a.ended:
			return true
		default:
			return strings.Contains(a.out.String(), daReady)
		}
	}) || !strings.Contains(a.out.String(), daReady) {
		a.stop()
		return nil, fmt.Errorf("%s logged no %q; its last lines:\n%s", bin, daReady, a.out.tail(20))
	}
	return a, nil
}

// stop ends the app: killing `docker exec` does not reach it.
func (a *thApp) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = a.h.exec(ctx, "pkill", "-f", a.bin+" ")
	select {
	case <-a.ended:
	case <-ctx.Done():
	}
}

func (r *daRun) finalize(*goTH) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if r.node != nil {
		_ = r.ctrl.Registry().Decommission(ctx, r.node)
	}
	if r.app != nil {
		r.app.stop()
	}
}

// startApp replaces the app by a factory-new one, with a certificate set or
// with its default certificates, and holds it to have loaded the set; flags
// are further ones of the app.
func (r *daRun) startApp(th *goTH, set *certificateSet, flags ...string) (err error) {
	if r.app != nil {
		r.app.stop()
		r.app = nil
	}
	args := []string{"--discriminator", strconv.Itoa(daDiscriminator), "--passcode", strconv.Itoa(daPasscode), "--secured-device-port", strconv.Itoa(matterPort)}
	if set != nil {
		args = append(args, "--dac_provider", daVectors+"/"+set.name+"/test_case_vector.json", "--product-id", strconv.Itoa(set.productID))
	}
	if r.app, err = startTHApp(th, "/bin/chip-all-clusters-app", append(args, flags...)...); err != nil {
		return err
	}
	if line := reProviderNotLoaded.FindString(r.app.out.String()); line != "" {
		return fmt.Errorf("the TH fell back to its default certificates: %s", line)
	}
	return nil
}

// pair has the DUT commission the app, and returns the record of its
// attestation.
func (r *daRun) pair(th *goTH) (*client.Node, *attestationRecord, error) {
	if r.ctrl == nil {
		c, err := th.controller("dut")
		if err != nil {
			return nil, nil, err
		}
		r.ctrl = c
	}
	code, err := setup.ManualCode(daDiscriminator, daPasscode)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(th.ctx, daCommission)
	defer cancel()
	rec := &attestationRecord{}
	n, err := r.ctrl.Pair(ctx, gocontroller.ByCode(code), gocontroller.PairOptions{AutoSubscribe: client.AutoSubscribeOff, OnAttestationFailure: rec.policy()})
	return n, rec, err
}

func (r *daRun) remove(th *goTH, n *client.Node) error {
	ctx, cancel := context.WithTimeout(th.ctx, 30*time.Second)
	defer cancel()
	if err := r.ctrl.Registry().Decommission(ctx, n); err != nil {
		return fmt.Errorf("the DUT could not remove the TH: %w", err)
	}
	return nil
}

// each runs every set and names all that failed, so that one run tells which
// checks are missing.
func (r *daRun) each(th *goTH, sets []certificateSet, judge func(set *certificateSet) (string, error)) error {
	var failed []string
	reasons := map[string]int{}
	for i := range sets {
		set := &sets[i]
		err := r.startApp(th, set)
		var how string
		if err == nil {
			how, err = judge(set)
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %v", set.name, err))
			th.t.Logf("%s: FAIL — %v", set.name, err)
			continue
		}
		reasons[how]++
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d certificate sets:\n%s", len(failed), len(sets), strings.Join(failed, "\n"))
	}
	th.note("%d certificate sets: %v", len(sets), reasons)
	return nil
}

// refuses holds the DUT to refuse a set for the check of its row
// (refuseVector, TC-DA-1.4.test.ts:339-428).
func (r *daRun) refuses(th *goTH) func(*certificateSet) (string, error) {
	return func(set *certificateSet) (string, error) {
		n, rec, err := r.pair(th)
		if err == nil {
			if rerr := r.remove(th, n); rerr != nil {
				return "", errors.Join(errors.New("the DUT commissioned the TH"), rerr)
			}
			return "", errors.New("the DUT commissioned the TH")
		}
		if errors.Is(err, commissioner.ErrAttestationRejected) {
			for _, f := range rec.errors() {
				if f.Check == set.refusal {
					return string(set.refusal), nil
				}
			}
			return "", fmt.Errorf("refused, but not as %s: %v", set.refusal, rec.errors())
		}
		if set.name == daUnsignable && waitFor(th.ctx, 5*time.Second, func() bool { return strings.Contains(r.app.out.String(), daUnsigned) }) {
			return "the TH could not sign", nil
		}
		return "", fmt.Errorf("the commissioning failed, but not by its attestation: %w", err)
	}
}

// commissions holds the DUT to commission a set, and the TH to have presented
// that set's DAC (commissionVector, TC-DA-1.8.test.ts:141-190).
func (r *daRun) commissions(th *goTH) func(*certificateSet) (string, error) {
	return func(set *certificateSet) (string, error) {
		n, rec, err := r.pair(th)
		if err != nil {
			return "", fmt.Errorf("the DUT did not commission the TH: %w (%v)", err, rec.errors())
		}
		presented := r.presents(th, n, set)
		return "commissioned", errors.Join(presented, r.remove(th, n))
	}
}

func (r *daRun) presents(th *goTH, n *client.Node, set *certificateSet) error {
	data, err := r.app.h.exec(th.ctx, "cat", daVectors+"/"+set.name+"/test_case_vector.json")
	if err != nil {
		return err
	}
	var vector struct {
		DAC string `json:"dac_cert"`
	}
	if err := json.Unmarshal([]byte(data), &vector); err != nil || vector.DAC == "" {
		return fmt.Errorf("the vector names no dac_cert: %w", err)
	}
	res, err := th.invoke(n, cmdPath(0, opdef.ClusterID, opdef.CmdCertificateChainRequest), opdef.CertificateChainRequestRequest{CertificateType: dacType}, false, client.InvokeOptions{})
	if err != nil {
		return err
	}
	var resp opdef.CertificateChainResponse
	if err := resp.DecodeTLV(res.Fields); err != nil {
		return err
	}
	if got := hex.EncodeToString(resp.Certificate); !strings.EqualFold(got, vector.DAC) {
		return fmt.Errorf("the TH presented another DAC: %s", got)
	}
	return nil
}

// caseDA14 mirrors TC-DA-1.4 (certTest, TC-DA-1.4.test.ts:458).
func caseDA14() goCertCase {
	r := &daRun{}
	return goCertCase{
		tc: "TC-DA-1.4", line: 458, role: roleDUT, noDaemon: true, image: true, pics: []string{"MCORE.ROLE.COMMISSIONER"}, finalize: r.finalize,
		steps: []goStep{
			{n: "1", line: 468, title: "Start the commissioning process of TH on DUT", run: func(th *goTH) (err error) {
				if err := r.startApp(th, nil); err != nil {
					return err
				}
				r.node, r.record, err = r.pair(th)
				if err == nil {
					th.note("the DUT commissioned the TH presenting its default certificates")
				}
				return err
			}},
			{n: "2", line: 469, title: "DUT generates 32-byte AttestationNonce", run: r.nonce},
			{n: "3", line: 470, title: "DUT sends AttestationRequest with AttestationNonce to the TH", run: r.nonce},
			{n: "4", line: 471, title: "DUT indicates that the commissionee is not yet certified", run: func(th *goTH) error {
				if r.record == nil {
					return errors.New("step 1 commissioned nothing")
				}
				for _, f := range r.record.all() {
					if f.Check == attestation.CertificationTypeTest {
						th.note("the DUT's host is told: %s %s: %s", f.Level, f.Check, f.Message)
						return nil
					}
				}
				return fmt.Errorf("the DUT reported no %s, but %v", attestation.CertificationTypeTest, r.record.all())
			}},
			{n: "5", line: 482, title: "Factory reset TH so that it is commissionable again", run: func(th *goTH) error {
				if r.node == nil {
					return errors.New("step 1 commissioned nothing")
				}
				n := r.node
				r.node = nil
				return r.remove(th, n)
			}},
			{n: "6", line: 487, title: "The DUT refuses the TH with each certificate set of the TC-DA-1.4 table", run: func(th *goTH) error {
				return r.each(th, refusedSets, r.refuses(th))
			}},
		},
	}
}

// caseDA18 mirrors TC-DA-1.8 (certTest, TC-DA-1.8.test.ts:200).
func caseDA18() goCertCase {
	r := &daRun{}
	return goCertCase{
		tc: "TC-DA-1.8", line: 200, role: roleDUT, noDaemon: true, image: true, pics: []string{"MCORE.ROLE.COMMISSIONER"}, finalize: r.finalize,
		steps: []goStep{{n: "1", line: 209, title: "The DUT commissions the TH with each certificate set of the TC-DA-1.8 table", run: func(th *goTH) error {
			return r.each(th, commissionedSets, r.commissions(th))
		}}},
	}
}

var (
	// reAppNonce is the app's dump of a command's first field, up to its
	// size, where that is an octet string.
	reAppNonce = regexp.MustCompile(`(?s)0x0 = \[(.*?)\] \((\d+) bytes\)`)
	reAppBytes = regexp.MustCompile(`0x[0-9a-f]{2}\b`)
)

// nonce holds the AttestationNonce the TH received to 32 bytes.
func (r *daRun) nonce(th *goTH) error { return r.nonceOf(th, "AttestationRequest") }

// nonceOf holds the nonce of the last command of that name the TH received to
// 32 bytes. The app prints the request it decoded before the line of its handler
// (tc-da-support.ts:46-70).
func (r *daRun) nonceOf(th *goTH, command string) error {
	if r.app == nil {
		return errors.New("step 1 started no TH")
	}
	log := stripANSI(r.app.out.String())
	at := regexp.MustCompile(`OpCreds: Received an? ` + command + ` command`).FindStringIndex(log)
	if at == nil {
		return fmt.Errorf("the TH logged no %s", command)
	}
	before := log[:at[0]]
	all := reAppNonce.FindAllStringSubmatch(before, -1)
	if len(all) == 0 {
		return fmt.Errorf("the TH logged no octet string before its %s", command)
	}
	last := all[len(all)-1]
	if n := len(reAppBytes.FindAllString(last[1], -1)); last[2] != strconv.Itoa(attestationNonceLength) || n != attestationNonceLength {
		return fmt.Errorf("the TH received an %s with a nonce of %s bytes (%d printed), %d expected", command, last[2], n, attestationNonceLength)
	}
	th.note("the %s the TH received has a nonce of %s bytes", command, last[2])
	return nil
}

// csrFault is a fault the TH puts into its CSRResponse, and the check the DUT
// refuses it for.
type csrFault struct {
	flag    string
	refusal attestation.NOCSRCheck
}

// refusesCSR holds the DUT to refuse a TH with the fault, on the CSRResponse
// alone: the attestation before it was good.
func (r *daRun) refusesCSR(f csrFault) func(*goTH) error {
	return func(th *goTH) error {
		if err := r.startApp(th, nil, f.flag); err != nil {
			return err
		}
		n, _, err := r.pair(th)
		if err == nil {
			return errors.Join(errors.New("the DUT commissioned the TH"), r.remove(th, n))
		}
		var refused *attestation.NOCSRError
		if !errors.As(err, &refused) {
			return fmt.Errorf("the commissioning failed, but not by the CSRResponse: %w", err)
		}
		if refused.Check != f.refusal {
			return fmt.Errorf("refused as %s, want %s", refused.Check, f.refusal)
		}
		if log := stripANSI(r.app.out.String()); strings.Contains(log, "OpCreds: Received an AddNOC command") {
			return errors.New("the TH received an AddNOC after the CSRResponse the DUT refused")
		}
		th.note("refused as %s: %s; the TH received no AddNOC. The case file states no pass criterion for this step: a refusal before AddNOC is what is held here", refused.Check, refused.Message)
		return nil
	}
}

// caseDA16 is chip's TC-DA-1.6, whose steps an operator performs
// (src/app/tests/suites/certification/Test_TC_DA_1_6.yaml:18-353 at
// connectedhomeip 043d5633); it has no step 4. The TH is its all-clusters app,
// which puts each fault of step 6 into the CSRResponse on a switch
// (kOptionCSRResponseCSRNonceTooLong,
// examples/platform/linux/Options.cpp:237-239 there). The app changes the
// elements after they were signed and sends the signature as it was
// (EncodeResponseCommandPayload,
// examples/platform/linux/testing/CustomCSRResponse.cpp:148-164 there), so in
// both nonce faults the DUT reports the signature, which
// attestation.ValidateNOCSR checks before it looks at the nonce.
func caseDA16() goCertCase {
	r := &daRun{}
	return goCertCase{
		tc: "TC-DA-1.6", origin: chipYAML("Test_TC_DA_1_6.yaml"), role: roleDUT, noDaemon: true, image: true, pics: []string{"MCORE.ROLE.COMMISSIONER"}, finalize: r.finalize,
		steps: []goStep{
			{n: "1", title: "DUT completes the attestation procedure", run: func(th *goTH) (err error) {
				if err := r.startApp(th, nil); err != nil {
					return err
				}
				r.node, r.record, err = r.pair(th)
				if err == nil {
					th.note("the DUT commissioned the TH")
				}
				return err
			}},
			{n: "2", title: "DUT sends a CSRRequest with a 32-byte CSRNonce", run: func(th *goTH) error { return r.nonceOf(th, "CSRRequest") }},
			{n: "3", title: "TH answers with invalid NOCSR information", run: func(*goTH) error { return goSkip("the file refers to step 6 for the faults") }},
			{n: "5", title: "Factory reset of the TH", run: func(th *goTH) error {
				if r.node == nil {
					return errors.New("step 1 commissioned nothing")
				}
				n := r.node
				r.node = nil
				return r.remove(th, n)
			}},
			{n: "6.1", title: "The TH's CSRNonce is longer than 32 bytes", run: r.refusesCSR(csrFault{"--cert_error_csr_nonce_too_long", attestation.NOCSRAttestationSignatureInvalid})},
			{n: "6.2", title: "The TH's CSRNonce is not the one of the request", run: r.refusesCSR(csrFault{"--cert_error_csr_nonce_invalid", attestation.NOCSRAttestationSignatureInvalid})},
			{n: "6.3", title: "The TH's NOCSRElements are longer than RESP_MAX", run: r.refusesCSR(csrFault{"--cert_error_nocsrelements_too_long", attestation.NOCSRElementsTooLong})},
		},
	}
}
