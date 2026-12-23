// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/secure/aesccm"
	"thingfabric.dev/go-fabric/tlv"
)

// member is one context-tagged element of a hand-made message.
type rawMember struct {
	tag   uint8
	text  string // set: a UTF-8 string
	bytes int    // else an octet string of this length, or, when 0, a uint
}

func messageOf(t *testing.T, members []rawMember) []byte {
	t.Helper()
	enc := tlv.NewEncoder()
	enc.StartStruct(tlv.AnonymousTag())
	for _, m := range members {
		switch {
		case m.text != "":
			enc.PutUTF8(tlv.ContextTag(m.tag), m.text)
		case m.bytes > 0:
			enc.PutOctets(tlv.ContextTag(m.tag), make([]byte, m.bytes))
		default:
			enc.PutUint(tlv.ContextTag(m.tag), 1)
		}
	}
	if err := enc.EndContainer(); err != nil {
		t.Fatal(err)
	}
	b, err := enc.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestSigma2OctetMembersRefuseAnotherType: an octet-string member of Sigma2
// or Sigma2_Resume sent as a UTF-8 string of the right length refuses the
// message, as one of another length does.
func TestSigma2OctetMembersRefuseAnotherType(t *testing.T) {
	t.Parallel()
	sigma2 := []rawMember{{tag: 1, bytes: RandomSize}, {tag: 2}, {tag: 3, bytes: EphPubKeySize}, {tag: 4, bytes: 40}}
	resume := []rawMember{{tag: 1, bytes: ResumptionIDSize}, {tag: 2, bytes: aesccm.TagSize}, {tag: 3}}
	for name, tc := range map[string]struct {
		members []rawMember
		decode  func([]byte) error
		octets  []int
	}{
		"Sigma2":        {sigma2, func(b []byte) error { _, err := UnmarshalSigma2(b); return err }, []int{0, 2, 3}},
		"Sigma2_Resume": {resume, func(b []byte) error { _, err := UnmarshalSigma2Resume(b); return err }, []int{0, 1}},
	} {
		if err := tc.decode(messageOf(t, tc.members)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, at := range tc.octets {
			changed := append([]rawMember(nil), tc.members...)
			changed[at].text = strings.Repeat("x", changed[at].bytes)
			if err := tc.decode(messageOf(t, changed)); !errors.Is(err, ErrSessionState) {
				t.Errorf("%s: tag %d as a string of the right length: %v, want ErrSessionState", name, changed[at].tag, err)
			}
		}
	}
}

// TestInitiatorFailedStepIsTheLast: whichever way a step refuses the
// responder's answer, the handshake is over and the ephemeral private key is
// gone.
func TestInitiatorFailedStepIsTheLast(t *testing.T) {
	t.Parallel()
	garbage := []byte{0x15, 0x18}
	wrongMIC := messageOf(t, []rawMember{{tag: 1, bytes: ResumptionIDSize}, {tag: 2, bytes: aesccm.TagSize}, {tag: 3}})
	record := &ResumptionRecord{SharedSecret: make([]byte, sharedSecretSize), ResumptionID: make([]byte, ResumptionIDSize)}
	sigma2 := func(raw []byte) func(*Initiator) error {
		return func(i *Initiator) error { _, err := i.ProcessSigma2Bytes(raw); return err }
	}
	resume := func(raw []byte) func(*Initiator) error {
		return func(i *Initiator) error { return i.ProcessSigma2Resume(raw) }
	}
	for name, tc := range map[string]struct {
		record *ResumptionRecord
		step   func(*Initiator) error
	}{
		"an undecodable Sigma2":          {step: sigma2(garbage)},
		"a Sigma2 with no point":         {step: sigma2(messageOf(t, []rawMember{{tag: 1, bytes: RandomSize}, {tag: 2}, {tag: 3, bytes: EphPubKeySize}, {tag: 4, bytes: 40}}))},
		"a Sigma2_Resume nobody asked":   {step: resume(wrongMIC)},
		"an undecodable Sigma2_Resume":   {record: record, step: resume(garbage)},
		"a Sigma2_Resume of a wrong MIC": {record: record, step: resume(wrongMIC)},
	} {
		i := startedInitiator(t, tc.record)
		if err := tc.step(i); err == nil {
			t.Fatalf("%s: accepted", name)
		}
		if i.ephPriv != nil {
			t.Errorf("%s: the ephemeral private key is still held", name)
		}
		if err := sigma2(garbage)(i); !errors.Is(err, ErrSessionState) {
			t.Errorf("%s: the next Sigma2 = %v, want ErrSessionState", name, err)
		}
		if err := resume(wrongMIC)(i); !errors.Is(err, ErrSessionState) {
			t.Errorf("%s: the next Sigma2_Resume = %v, want ErrSessionState", name, err)
		}
	}
}

// startedInitiator is an initiator that has sent its Sigma1, with record to
// resume from when it is not nil.
func startedInitiator(t *testing.T, record *ResumptionRecord) *Initiator {
	t.Helper()
	i, err := NewPeerInitiator(InitiatorConfig{
		Identity: newTestIdentity(t, 0xAAAA, 1, fabricIPK()), Verifier: testVerifier{}, SessionID: 0x1001,
		PeerNodeID: 0xBBBB, RootPublicKey: make([]byte, 65), Resumption: record,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := i.GenerateSigma1(); err != nil {
		t.Fatal(err)
	}
	return i
}
