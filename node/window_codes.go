// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

// WindowCodes are the pairing codes of the commissioning window open now —
// what [Node.WindowCodes] returns: the codes a commissioner pairs with
// while that window is open. They carry the window's passcode, so they are
// as secret as [SetupPayload].Passcode: show them to the user who
// commissions, do not log them.
type WindowCodes struct {
	// Generation is the window's [WindowSnapshot].Generation: a host that
	// shows the codes compares it with the next snapshot's to know they
	// still pair.
	Generation uint64
	// Kind is the window's kind: [WindowOwn], [WindowBasic] or
	// [WindowAdministratorBasic].
	Kind WindowKind
	// Discriminator is the window's discriminator, the one its
	// commissionable record carries.
	Discriminator uint16
	// QR is the QR code payload ("MT:…") and Manual the manual pairing
	// code, encoded as [Node.PairingCodesFor] encodes them.
	QR, Manual string
}

// pairingCodePair is one window's QR payload and manual code.
type pairingCodePair struct{ qr, manual string }

// WindowCodes returns the pairing codes of the window open now, with that
// window's generation, so every surface of a host names one set of codes —
// the ones that pair now:
//
//   - the node's own window ([WindowOwn]) and an administrator's basic
//     window ([WindowAdministratorBasic], opened over the node's own
//     passcode): the configured codes, [Node.SetupPayload]'s;
//   - a window [Node.OpenBasicWindow] opened ([WindowBasic]): the codes of
//     the credentials it was given, [Node.PairingCodesFor]'s;
//   - an administrator's enhanced window ([WindowEnhanced]): false — the
//     node holds only its verifier, never its passcode;
//   - no window open: false.
//
// The kind, the generation and the codes describe one window: a basic
// window replaced while they are read is read again. The codes stay out of
// [WindowSnapshot] and OnWindowTransition, which a host logs.
//
// A host extension beside [Node.OpenBasicWindow]: matter.js's pairing
// codes are its CommissioningServer's for the node's own passcode
// (packages/node/src/behavior/system/commissioning/CommissioningServer.ts
// :424-457 at effbe2151), and its commissioning window holds no passcode of
// its own (packages/protocol/src/protocol/DeviceCommissioner.ts:289-297),
// so it has no codes for a window opened with other credentials
// (go-fabric#665).
func (n *Node) WindowCodes() (WindowCodes, bool) {
	win := n.br.CommissioningWindow()
	if n.window == nil || win == nil {
		return WindowCodes{}, false
	}
	var (
		snap  WindowSnapshot
		basic *basicWindow
	)
	for {
		snap = n.window.snapshot(win)
		basic = n.window.basicOf(snap.Generation)
		if win.Snapshot().Generation == snap.Generation {
			break
		}
	}
	out := WindowCodes{Generation: snap.Generation, Kind: snap.Kind}
	switch snap.Kind {
	case WindowBasic:
		if basic == nil {
			return WindowCodes{}, false
		}
		out.Discriminator, out.QR, out.Manual = basic.discriminator, basic.codes.qr, basic.codes.manual
	case WindowOwn, WindowAdministratorBasic:
		p, err := n.SetupPayload()
		if err != nil {
			return WindowCodes{}, false
		}
		out.Discriminator, out.QR, out.Manual = p.Discriminator, p.QR, p.Manual
	default:
		return WindowCodes{}, false
	}
	return out, true
}
