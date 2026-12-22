// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

// attachSharedPaseHandler wires a provider that returns h for every
// handshake key, as [PaseHandlerProvider] allows: the same resets as any
// [Bridge.AttachPaseHandlerProvider].
func (b *Bridge) attachSharedPaseHandler(h PaseHandler) {
	b.AttachPaseHandlerProvider(func(HandshakeKey) PaseHandler { return h })
}

// attachSharedCaseHandler wires a provider that returns h for every
// handshake key, as [CaseHandlerProvider] allows — the shared-handler case
// the step values guard against ([caseStepTaken]). Nothing ends a record
// here: a test that needs its record to end uses a [PerExchangeCaseProvider]
// with [Bridge.ForgetSigma1Replied] as its eviction hook.
func (b *Bridge) attachSharedCaseHandler(h CaseHandler) {
	b.AttachCaseHandlerProvider(caseHandlerFunc(func(HandshakeKey) CaseHandler { return h }))
}
