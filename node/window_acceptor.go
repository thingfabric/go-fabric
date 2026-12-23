// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"
	"log/slog"
	"sync"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/secure/spake2"
)

// windowPASE is the PASE acceptor of one commissioning window. The window
// attaches it as it opens and closes it with itself, so it holds no more
// than its credentials.
type windowPASE struct {
	*bridge.PerExchangePaseProvider
	// basic is set on the acceptor of a [Node.OpenBasicWindow] window.
	basic *basicWindow
}

// basicWindow is what a [Node.OpenBasicWindow] window has of its own: the
// discriminator it is advertised under, and its QR payload and manual code
// ([Node.WindowCodes]), encoded from its credentials at the open.
type basicWindow struct {
	host *commissioningHost
	// generation names the window ([bridge.WindowState].Generation), set
	// before the window is known.
	generation    uint64
	discriminator uint16
	codes         pairingCodePair
}

// Opened implements [bridge.PaseAcceptor]: a basic window is known by the time
// its open is told.
func (p *windowPASE) Opened(generation uint64) {
	p.PerExchangePaseProvider.Opened(generation)
	if p.basic != nil {
		p.basic.generation = generation
		p.basic.host.basic.Store(p.basic)
	}
}

// basicOf returns the basic window generation names, nil when that window is
// none.
func (h *commissioningHost) basicOf(generation uint64) *basicWindow {
	if b := h.basic.Load(); b != nil && b.generation == generation {
		return b
	}
	return nil
}

// dropBasic forgets the basic window that is not open in st, the state a
// transition left: its codes go with it, as its credentials went with its
// acceptor.
func (h *commissioningHost) dropBasic(st bridge.WindowState) {
	b := h.basic.Load()
	if b != nil && (b.generation < st.Generation || (b.generation == st.Generation && !st.Open)) {
		h.basic.CompareAndSwap(b, nil)
	}
}

// PaseAcceptor implements [bridge.PaseAcceptorSource]: PASE runs against the
// verifier an administrator supplied, or against the configured passcode. The
// verifier's length is Matter §11.19.8.1's.
func (h *commissioningHost) PaseAcceptor(opening bridge.WindowOpening) (bridge.PaseAcceptor, error) {
	v := opening.Verifier
	if v == nil {
		creds, err := h.configuredCredentials()
		if err != nil {
			return nil, err
		}
		return h.newWindowPASE(creds, nil), nil
	}
	const want = spake2.VerifierW0Size + spake2.VerifierLSize
	if len(v.Value) != want {
		return nil, fmt.Errorf("node: PAKE passcode verifier is %d bytes, want %d", len(v.Value), want)
	}
	vc, err := spake2.NewVerifierFromValue(v.Value[:spake2.VerifierW0Size], v.Value[spake2.VerifierW0Size:])
	if err != nil {
		return nil, fmt.Errorf("PAKE passcode verifier: %w", err)
	}
	return h.newWindowPASE(suppliedCredentials(vc, int(v.Iterations), v.Salt), nil), nil
}

// paseCredentials are a window's SPAKE2+ verifier and the PBKDF parameters its
// PBKDFParamResponse names.
type paseCredentials struct {
	verifier   func() (*spake2.VerifierContext, error)
	iterations int
	salt       []byte
}

// suppliedCredentials are credentials whose verifier is known already.
func suppliedCredentials(vc *spake2.VerifierContext, iterations int, salt []byte) paseCredentials {
	return paseCredentials{
		verifier:   func() (*spake2.VerifierContext, error) { return vc, nil },
		iterations: iterations, salt: salt,
	}
}

// configuredCredentials are the configured passcode under a fresh 32-byte
// salt, for one window — the node's own or an administrator's basic one —
// as matter.js draws one for the PASE server of every window it opens with the
// node's passcode
// (packages/protocol/src/protocol/DeviceCommissioner.ts:129-136 at effbe2151);
// nothing stores it, a commissioner learns it from the PBKDFParamResponse of
// the window it uses (review II, decision 251). connectedhomeip answers every
// basic window with the provisioned salt
// (src/app/server/CommissioningWindowManager.cpp:343-346 at 043d5633); the
// node follows matter.js.
//
// The verifier is derived once, on the first pairing: a window nobody pairs
// with costs no PBKDF.
func (h *commissioningHost) configuredCredentials() (paseCredentials, error) {
	if !setup.IsValidSetupPIN(h.passcode) {
		return paseCredentials{}, errSetupPIN
	}
	salt, err := bridge.RandomSalt()
	if err != nil {
		return paseCredentials{}, err
	}
	return paseCredentials{
		verifier: sync.OnceValues(func() (*spake2.VerifierContext, error) {
			vc, err := spake2.NewVerifierContext(h.passcode, salt, h.iterations)
			if err != nil {
				return nil, fmt.Errorf("spake2 verifier context: %w", err)
			}
			return vc, nil
		}),
		iterations: h.iterations, salt: salt,
	}, nil
}

// newWindowPASE is the acceptor of one window over creds; basic is set for a
// [Node.OpenBasicWindow] window.
func (h *commissioningHost) newWindowPASE(creds paseCredentials, basic *basicWindow) *windowPASE {
	provider := bridge.NewPerExchangePaseProvider(func() *bridge.PaseAdapter {
		vc, err := creds.verifier()
		if err != nil {
			h.logger.Warn("pase.window.build_failed", slog.Any("err", err))
			return nil
		}
		adapter, err := buildPaseAdapterFromContext(h.life, h.sessions, h.root, vc, creds.salt, creds.iterations, h.responderParams)
		if err != nil {
			h.logger.Warn("pase.window.build_failed", slog.Any("err", err))
			return nil
		}
		return adapter
	})
	provider.SetClock(h.br.Clock())
	return &windowPASE{PerExchangePaseProvider: provider, basic: basic}
}
