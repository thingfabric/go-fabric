// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import "time"

// Timing are the parameters that pace the connection process and the
// address monitor of a peer — matter.js PeerTimingParameters
// (packages/protocol/src/peer/PeerTimingParameters.ts:21-135 at
// effbe2151). A zero field is unset: [DefaultTiming] or the base of [Merge]
// supplies it. So is a negative one, but for ProvenAddressRetention: no
// other parameter gives a negative value a meaning, and a negative pause
// would make the connection process retry at once — after a peer's
// refusal, a tight loop of handshakes (review II, R2-P6-api-2155).
type Timing struct {
	// DefaultConnectionTimeout bounds [Peer.Connect] when the caller sets
	// no timeout (:22-28).
	DefaultConnectionTimeout time.Duration
	// MaxDelayBetweenInitialContactRetries caps the backoff between the
	// retransmissions of the first CASE message (:30-37).
	MaxDelayBetweenInitialContactRetries time.Duration
	// DelayBeforeNextAddress staggers the first attempts of two addresses
	// (:39-44).
	DelayBeforeNextAddress time.Duration
	// DelayAfterNetworkError is the pause after a transient error (:46-54).
	DelayAfterNetworkError time.Duration
	// DelayAfterPeerError is the pause after the peer refused the session
	// (:56-61).
	DelayAfterPeerError time.Duration
	// DelayAfterUnhandledError is the pause after any other error (:63-68).
	DelayAfterUnhandledError time.Duration
	// KickThrottleInterval is the shortest interval between two kicks that
	// reach the attempts (:70-76).
	KickThrottleInterval time.Duration
	// KickMinRetransmissions is the retransmissions an exchange must have
	// made before a kick may restart it (:78-84).
	KickMinRetransmissions int
	// KickMinRestartSaving is the least a restart must shorten the wait for
	// the next retransmission to be worth it (:86-94).
	KickMinRestartSaving time.Duration
	// KickRestartCooldown is the shortest interval between two
	// kick-triggered restarts, per trigger (:96-108).
	KickRestartCooldown KickRestartCooldown
	// AddressChangeStabilizationDelay is the quiet time after an address
	// change before the session's address is checked, and before a stale
	// fallback address is retired (:110-116).
	AddressChangeStabilizationDelay time.Duration
	// AddressChangeProbeCooldown bounds the growing interval between
	// address-change probes (:118-134).
	AddressChangeProbeCooldown ProbeCooldown
	// ProvenAddressRetention is how long a connection process goes on
	// attempting an address discovery stopped advertising: the last
	// addresses of the peer's proven host (Descriptor.OperationalHost) or
	// — no host learned — the stored operational address, which is
	// anchored while discovery advertises other addresses and not it. The
	// bound runs from the moment the address stopped being advertised —
	// for an anchored address, from when it was anchored. Until then the
	// retained addresses rank ahead of the other targets and their
	// attempts in flight go on. Each return ends the retention — the
	// address advertised again, or the proven host advertised with a fresh
	// set, which deletes a retained address it no longer carries — and a
	// later withdrawal starts a new one. At the bound the address is
	// handled as a deletion by discovery, which still keeps the operational
	// address as fallback while it is the only attempt. A negative value
	// retains nothing; the per-peer Busy hold and the fallback
	// retirement's ordering fix do not depend on it. This module's;
	// matter.js has no such parameter (issue 507).
	ProvenAddressRetention time.Duration
}

// KickRestartCooldown is the per-trigger restart cooldown of [Timing].
type KickRestartCooldown struct {
	// AddressChange follows a restart a DNS-SD address change triggered.
	AddressChange time.Duration
	// Connect follows a restart [Peer.Kick] triggered.
	Connect time.Duration
}

// ProbeCooldown is the Fibonacci range of the address-change probe
// cooldown.
type ProbeCooldown struct {
	// Min is the first two cooldowns.
	Min time.Duration
	// Max caps the cooldown.
	Max time.Duration
}

// maxInitialContactRetryInterval is PeerTimingParameters.ts:186.
const maxInitialContactRetryInterval = 2 * time.Minute

// DefaultTiming is matter.js PeerTimingParameters.defaults
// (PeerTimingParameters.ts:189-211), with this module's
// ProvenAddressRetention of 10 minutes.
func DefaultTiming() Timing {
	return Timing{
		DefaultConnectionTimeout:             90 * time.Second,
		MaxDelayBetweenInitialContactRetries: maxInitialContactRetryInterval,
		DelayBeforeNextAddress:               45 * time.Second,
		DelayAfterNetworkError:               15 * time.Second,
		DelayAfterPeerError:                  5 * time.Minute,
		DelayAfterUnhandledError:             2 * time.Minute,
		KickThrottleInterval:                 3 * time.Second,
		KickMinRetransmissions:               2,
		KickMinRestartSaving:                 maxInitialContactRetryInterval / 2,
		KickRestartCooldown:                  KickRestartCooldown{AddressChange: 30 * time.Minute, Connect: 10 * time.Minute},
		AddressChangeStabilizationDelay:      10 * time.Second,
		AddressChangeProbeCooldown:           ProbeCooldown{Min: 10 * time.Minute, Max: 24 * time.Hour},
		ProvenAddressRetention:               10 * time.Minute,
	}
}

// Merge layers the set fields of over onto base, the groups field-wise so
// one member of a group leaves its sibling alone — matter.js
// PeerTimingParameters.merge and applyOverrides
// (PeerTimingParameters.ts:179-184, :155-170).
// A negative field of over is unset as a zero one is ([Timing]), except
// ProvenAddressRetention.
func Merge(base, over Timing) Timing {
	set := func(dst *time.Duration, v time.Duration) {
		if v > 0 {
			*dst = v
		}
	}
	set(&base.DefaultConnectionTimeout, over.DefaultConnectionTimeout)
	set(&base.MaxDelayBetweenInitialContactRetries, over.MaxDelayBetweenInitialContactRetries)
	set(&base.DelayBeforeNextAddress, over.DelayBeforeNextAddress)
	set(&base.DelayAfterNetworkError, over.DelayAfterNetworkError)
	set(&base.DelayAfterPeerError, over.DelayAfterPeerError)
	set(&base.DelayAfterUnhandledError, over.DelayAfterUnhandledError)
	set(&base.KickThrottleInterval, over.KickThrottleInterval)
	if over.KickMinRetransmissions > 0 {
		base.KickMinRetransmissions = over.KickMinRetransmissions
	}
	set(&base.KickMinRestartSaving, over.KickMinRestartSaving)
	set(&base.KickRestartCooldown.AddressChange, over.KickRestartCooldown.AddressChange)
	set(&base.KickRestartCooldown.Connect, over.KickRestartCooldown.Connect)
	set(&base.AddressChangeStabilizationDelay, over.AddressChangeStabilizationDelay)
	set(&base.AddressChangeProbeCooldown.Min, over.AddressChangeProbeCooldown.Min)
	set(&base.AddressChangeProbeCooldown.Max, over.AddressChangeProbeCooldown.Max)
	if over.ProvenAddressRetention != 0 {
		base.ProvenAddressRetention = over.ProvenAddressRetention
	}
	return base
}
