// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package operational

import (
	"testing"
	"time"

	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/tlv"
	"thingfabric.dev/go-fabric/transport/mrp"
)

// TestEntryKeepsPeerTransportParameters: the peer's effective transports
// and TCP message bound from its SessionParameters are kept on the entry
// for the TCP sender, as matter.js keeps maxTcpMessageSize on the Session
// (Session.ts:87, :119); unset they read as zero.
func TestEntryKeepsPeerTransportParameters(t *testing.T) {
	t.Parallel()
	e := &Entry{}
	if tr, mx := e.PeerTransportParameters(); tr != 0 || mx != 0 {
		t.Fatalf("fresh entry states %d/%d", tr, mx)
	}
	e.setPeerParameters(&sessionparams.Parameters{SpecificationVersion: sessionparams.MinTCPSpecificationVersion, SupportedTransports: 1 << 2, MaxTCPMessageSize: 64000})
	if tr, mx := e.PeerTransportParameters(); tr != 1<<2 || mx != 64000 {
		t.Fatalf("got %d/%d", tr, mx)
	}
}

// TestOpenPathsRecordThePeerParameters: every open path takes the peer's
// SessionParameters and the entry it returns — the one already in the table
// — carries them; a nil set records nothing. The parameters are an argument
// of the install, not a setter called on an entry other goroutines may
// already hold.
func TestOpenPathsRecordThePeerParameters(t *testing.T) {
	t.Parallel()
	peer := &sessionparams.Parameters{
		SessionIdleInterval:    4000,
		SessionActiveInterval:  900,
		SessionActiveThreshold: 3000,
		SpecificationVersion:   sessionparams.MinTCPSpecificationVersion,
		SupportedTransports:    sessionparams.TransportTCPServer,
		MaxTCPMessageSize:      32000,
	}
	opens := map[string]func(m *Manager, s Stake, p *sessionparams.Parameters) (*Entry, error){
		"OpenEstablishing": func(m *Manager, s Stake, p *sessionparams.Parameters) (*Entry, error) {
			return m.OpenEstablishing(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1), PeerParameters: p})
		},
		"OpenFromSigmaAsInitiator": func(m *Manager, s Stake, p *sessionparams.Parameters) (*Entry, error) {
			return m.OpenFromSigmaAsInitiator(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1), PeerParameters: p})
		},
		"OpenFromPase": func(m *Manager, s Stake, p *sessionparams.Parameters) (*Entry, error) {
			return m.OpenFromPase(s, PASESession{PeerSessionID: 0x2000, SharedSecret: []byte("shared-secret"), PeerParameters: p})
		},
	}
	for name, open := range opens {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			s, err := m.AllocateStake()
			if err != nil {
				t.Fatal(err)
			}
			e, err := open(m, s, peer)
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.Get(e.SessionID())
			if err != nil || got != e {
				t.Fatalf("Get(%d) = %p, %v; want the opened entry", e.SessionID(), got, err)
			}
			if idle, active, threshold := got.PeerMRPIntervals(); idle != 4000 || active != 900 || threshold != 3000 {
				t.Errorf("PeerMRPIntervals = %d/%d/%d, want 4000/900/3000", idle, active, threshold)
			}
			if tr, mx := got.PeerTransportParameters(); tr != sessionparams.TransportTCPServer || mx != 32000 {
				t.Errorf("PeerTransportParameters = %d/%d, want %d/32000", tr, mx, sessionparams.TransportTCPServer)
			}

			s2, err := m.AllocateStake()
			if err != nil {
				t.Fatal(err)
			}
			bare, err := open(m, s2, nil)
			if err != nil {
				t.Fatal(err)
			}
			if idle, active, threshold := bare.PeerMRPIntervals(); idle != 0 || active != 0 || threshold != 0 {
				t.Errorf("no parameters: PeerMRPIntervals = %d/%d/%d, want zero", idle, active, threshold)
			}
			if tr, mx := bare.PeerTransportParameters(); tr != 0 || mx != 0 {
				t.Errorf("no parameters: PeerTransportParameters = %d/%d, want zero", tr, mx)
			}
		})
	}
}

// TestEntryAttestationChallengeIsACopy: the accessor hands out a copy,
// so a caller cannot rewrite the challenge a later attestation or CSR
// request is signed over.
func TestEntryAttestationChallengeIsACopy(t *testing.T) {
	t.Parallel()
	m := NewManager()
	s, err := m.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	e, err := m.OpenFromPase(s, PASESession{PeerSessionID: 0x2000, SharedSecret: []byte("shared-secret")})
	if err != nil {
		t.Fatal(err)
	}
	got := e.AttestationChallenge()
	if len(got) != 16 {
		t.Fatalf("AttestationChallenge len = %d, want 16", len(got))
	}
	want := append([]byte(nil), got...)
	got[0] ^= 0xff
	if again := e.AttestationChallenge(); again[0] != want[0] {
		t.Fatal("writing the returned slice rewrote the entry's challenge")
	}
	if (&Entry{}).AttestationChallenge() != nil {
		t.Fatal("an entry without a challenge returned one")
	}
}

// TestInitiatorFallsBackToKnownParameters: a field the responder's
// Sigma2 or Sigma2Resume leaves out takes what the initiator knew of the
// peer before the answer — the resumption record's — and the spec
// default only where neither states it, the overlay
// client/handshake/case.go builds; PeerMRPIntervals stays what the peer
// stated.
func TestInitiatorFallsBackToKnownParameters(t *testing.T) {
	t.Parallel()
	known := &sessionparams.Parameters{SessionIdleInterval: 4321, SessionActiveInterval: 765, SessionActiveThreshold: 2345}
	cases := []struct {
		name                     string
		peer                     *sessionparams.Parameters
		idle, active, threshold  time.Duration
		reportedIdle, reportedAc uint32
	}{
		{"no peer parameters", nil, 4321 * time.Millisecond, 765 * time.Millisecond, 2345 * time.Millisecond, 0, 0},
		{"peer states the idle interval", &sessionparams.Parameters{SessionIdleInterval: 1500}, 1500 * time.Millisecond, 765 * time.Millisecond, 2345 * time.Millisecond, 1500, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := NewManager()
			s, err := m.AllocateStake()
			if err != nil {
				t.Fatal(err)
			}
			e, err := m.OpenFromSigmaAsInitiator(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1), PeerParameters: tc.peer, KnownParameters: known})
			if err != nil {
				t.Fatal(err)
			}
			schedule := e.PeerMRPSchedule()
			idle, active, threshold := schedule.Idle, schedule.Active, schedule.Threshold
			if idle != tc.idle || active != tc.active || threshold != tc.threshold {
				t.Errorf("PeerMRPSchedule = %v/%v/%v, want %v/%v/%v", idle, active, threshold, tc.idle, tc.active, tc.threshold)
			}
			if ri, ra, _ := e.PeerMRPIntervals(); ri != tc.reportedIdle || ra != tc.reportedAc {
				t.Errorf("PeerMRPIntervals = %d/%d, want the stated %d/%d", ri, ra, tc.reportedIdle, tc.reportedAc)
			}
		})
	}
	t.Run("nothing known", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		s, err := m.AllocateStake()
		if err != nil {
			t.Fatal(err)
		}
		e, err := m.OpenFromSigmaAsInitiator(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1)})
		if err != nil {
			t.Fatal(err)
		}
		schedule := e.PeerMRPSchedule()
		idle, active, threshold := schedule.Idle, schedule.Active, schedule.Threshold
		if idle != mrp.SessionIdleIntervalDefault || active != mrp.SessionActiveIntervalDefault || threshold != mrp.SessionActiveThresholdDefault {
			t.Errorf("PeerMRPSchedule = %v/%v/%v, want the spec defaults", idle, active, threshold)
		}
	})
	// The bridge's composed timing (record → TXT) may know some intervals
	// only: a field it leaves zero is the spec default.
	t.Run("partly known", func(t *testing.T) {
		t.Parallel()
		m := NewManager()
		s, err := m.AllocateStake()
		if err != nil {
			t.Fatal(err)
		}
		e, err := m.OpenFromSigmaAsInitiator(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1), KnownParameters: &sessionparams.Parameters{SessionIdleInterval: 5000}})
		if err != nil {
			t.Fatal(err)
		}
		schedule := e.PeerMRPSchedule()
		idle, active, threshold := schedule.Idle, schedule.Active, schedule.Threshold
		if idle != 5*time.Second || active != mrp.SessionActiveIntervalDefault || threshold != mrp.SessionActiveThresholdDefault {
			t.Errorf("PeerMRPSchedule = %v/%v/%v, want 5s and the spec defaults", idle, active, threshold)
		}
	})
}

// TestSentZeroIntervalsScheduleTheDefaults runs
// BD-Matter-SessionIntervalZeroIsUnstated through to the schedule:
// SessionParameters that state the idle interval, the active interval and
// the active threshold as 0 open a session whose PeerMRPSchedule is the
// spec defaults, as one whose peer stated none
// (secure/sessionparams:TestSessionIntervalZeroIsUnstatedDivergence holds
// the decoding).
func TestSentZeroIntervalsScheduleTheDefaults(t *testing.T) {
	t.Parallel()
	dec := tlv.NewDecoder([]byte{
		0x15,                               // anonymous structure
		0x26, 0x01, 0x00, 0x00, 0x00, 0x00, // [1] idle interval 0
		0x26, 0x02, 0x00, 0x00, 0x00, 0x00, // [2] active interval 0
		0x25, 0x03, 0x00, 0x00, // [3] active threshold 0
		0x18,
	})
	if _, err := dec.Next(); err != nil {
		t.Fatal(err)
	}
	zeros, err := sessionparams.DecodeFields(dec)
	if err != nil {
		t.Fatal(err)
	}
	m := NewManager()
	s, err := m.AllocateStake()
	if err != nil {
		t.Fatal(err)
	}
	e, err := m.OpenFromSigmaAsInitiator(s, CASESession{FabricIndex: 1, LocalNodeID: 0x10, PeerNodeID: 0x20, PeerSessionID: 0x2000, Keys: closeParityKeys(1), PeerParameters: &zeros})
	if err != nil {
		t.Fatal(err)
	}
	schedule := e.PeerMRPSchedule()
	idle, active, threshold := schedule.Idle, schedule.Active, schedule.Threshold
	if idle != mrp.SessionIdleIntervalDefault || active != mrp.SessionActiveIntervalDefault || threshold != mrp.SessionActiveThresholdDefault {
		t.Errorf("PeerMRPSchedule = %v/%v/%v for intervals sent as 0, want the spec defaults", idle, active, threshold)
	}
}
