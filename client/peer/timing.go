// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package peer

import "time"

// Timing are the parameters that pace the connection process and the
// address monitor of a peer — matter.js PeerTimingParameters
// (packages/protocol/src/peer/PeerTimingParameters.ts:21-135 at
// 2fc8945be). A zero field is unset: [DefaultTiming] or the base of [Merge]
// supplies it. So is a negative one, but for ProvenAddressRetention: no
// other parameter gives a negative value a meaning, and a negative pause
// would make the connection process retry at once — after a peer's
// refusal, a tight loop of handshakes.
type Timing struct {
	// DefaultConnectionTimeout bounds [Peer.Connect] when the caller sets no
	// timeout.
	DefaultConnectionTimeout time.Duration
	// MaxDelayBetweenInitialContactRetries caps the backoff between two
	// transmissions of the first CASE message, and is how long one such
	// message is repeated before a fresh one takes its place
	// (initialContactSchedule).
	MaxDelayBetweenInitialContactRetries time.Duration
	// DelayBeforeNextAddress is the time from the start of the attempt at one
	// address to that at the next; the earlier attempt goes on. The next one
	// starts sooner when the earlier attempt ended: it failed without reaching
	// the node, or its address was withdrawn.
	DelayBeforeNextAddress time.Duration
	// DelayAfterNetworkError is the pause at an address after an error that
	// may pass: the peer was not reached, or fell silent.
	DelayAfterNetworkError time.Duration
	// DelayAfterPeerError is the pause after the peer refused the session.
	DelayAfterPeerError time.Duration
	// DelayAfterUnhandledError is the pause after any other error.
	DelayAfterUnhandledError time.Duration
	// KickThrottleInterval is the shortest interval between two kicks that
	// reach the attempts.
	KickThrottleInterval time.Duration
	// KickMinRetransmissions is how often Sigma1 must have been repeated at
	// an address, over all its exchanges, before a kick may restart the
	// attempt there.
	KickMinRetransmissions int
	// KickMinRestartSaving is the least a restart must shorten the wait for
	// the next retransmission to be worth it.
	KickMinRestartSaving time.Duration
	// KickRestartCooldown is the shortest interval between two kick-triggered
	// restarts, per trigger.
	KickRestartCooldown KickRestartCooldown
	// AddressChangeStabilizationDelay is the quiet time after an address
	// change before the session's address is checked, and before a stale
	// fallback address is retired.
	AddressChangeStabilizationDelay time.Duration
	// AddressChangeProbeCooldown bounds the growing interval between
	// address-change probes.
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

// maxInitialContactRetryInterval is the default
// MaxDelayBetweenInitialContactRetries, which another default is half of.
const maxInitialContactRetryInterval = 2 * time.Minute

// DefaultTiming is the timing where the host sets none: matter.js's values
// (packages/protocol/src/peer/PeerTimingParameters.ts:186-211 at 2fc8945be),
// and 10 minutes for this module's ProvenAddressRetention.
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

// Merge is base with the fields over sets; of a group each field counts for
// itself. A negative field of over is unset as a zero one is ([Timing]),
// except ProvenAddressRetention.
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
