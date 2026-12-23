// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"fmt"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/secure/setup"
)

// NewCommissioningCredentials draws a fresh commissioning secret: a random
// passcode from the valid set (bridge.RandomPasscode, never on the
// trivially-guessable list), a random 12-bit discriminator
// (bridge.RandomDiscriminator), a random salt of [PBKDFSaltMax] bytes
// (bridge.RandomSalt) and [PBKDFIterationsMin] PBKDF iterations — values
// [Config.Validate] accepts. LocationCapability is left at its zero value,
// IndoorOutdoor ([Commissioning].LocationCapability). A host that has no
// configured secret uses it for
// [Config].Commissioning, or copies its fields into the
// [WindowCredentials] of one [Node.OpenBasicWindow]; it persists the
// result itself when the node's own window must keep its pairing code
// across restarts.
func NewCommissioningCredentials() (Commissioning, error) {
	passcode, err := bridge.RandomPasscode()
	if err != nil {
		return Commissioning{}, fmt.Errorf("node: commissioning credentials: %w", err)
	}
	discriminator, err := bridge.RandomDiscriminator()
	if err != nil {
		return Commissioning{}, fmt.Errorf("node: commissioning credentials: %w", err)
	}
	salt, err := bridge.RandomSalt()
	if err != nil {
		return Commissioning{}, fmt.Errorf("node: commissioning credentials: %w", err)
	}
	return Commissioning{
		Passcode:        passcode,
		Discriminator:   discriminator,
		PBKDFIterations: PBKDFIterationsMin,
		Salt:            salt,
	}, nil
}

// NewWindowCredentials draws fresh credentials for one
// [Node.OpenBasicWindow] window that stays open for timeout (0 is the
// node's own window default): a random 12-bit discriminator, a random
// passcode that passes [ValidateSetupPIN], a random 32-byte salt and
// [PBKDFIterationsMin] PBKDF iterations — NewCommissioningCredentials()
// .WindowCredentials(timeout). A host that serves "open a window with a
// fresh code" draws them here instead of re-implementing the passcode
// rule; [Node.PairingCodesFor] encodes their codes.
//
// Mirrors matter.js PaseClient.generateRandomPasscode and
// generateRandomDiscriminator (packages/protocol/src/session/pase/
// PaseClient.ts:55-71 at effbe2151; the rule is PairingCodeSchema.ts:
// 171-178 isValidPasscode) and the random 32-byte salt and 1000
// iterations of CommissioningClient.openEnhancedCommissioningWindow
// (packages/node/src/behavior/system/commissioning/
// CommissioningClient.ts:615-618), which draws the same for a window it opens
// on a peer.
func NewWindowCredentials(timeout time.Duration) (WindowCredentials, error) {
	c, err := NewCommissioningCredentials()
	if err != nil {
		return WindowCredentials{}, err
	}
	return c.WindowCredentials(timeout), nil
}

// WindowCredentials are c's secret as the credentials of one
// [Node.OpenBasicWindow] window that stays open for timeout (0 is the
// node's own window default) — a fresh window secret is
// NewCommissioningCredentials().WindowCredentials(timeout).
func (c Commissioning) WindowCredentials(timeout time.Duration) WindowCredentials {
	return WindowCredentials{
		Discriminator:   c.Discriminator,
		Passcode:        c.Passcode,
		PBKDFIterations: c.PBKDFIterations,
		Salt:            append([]byte(nil), c.Salt...),
		Timeout:         timeout,
	}
}

// PairingCodesFor returns the QR code payload and the manual pairing code
// of a window the host opens with its own credentials
// ([Node.OpenBasicWindow]): creds' passcode and discriminator under the
// node's vendor and product, on-network discovery and, with a BLE radio
// (Network.GATT), BLE discovery — what [Node.SetupPayload] returns for the
// configured secret.
func (n *Node) PairingCodesFor(creds WindowCredentials) (qr, manual string, err error) {
	return pairingCodes(n.cfg.ProductDescription, creds.Discriminator, creds.Passcode, n.cfg.Network.hasBLE(), n.cfg.Commissioning.Flow)
}

// pairingCodes encodes one passcode and discriminator as the QR payload
// and the manual code. The QR code's discovery capabilities are on-network
// and, for a node with a BLE radio, BLE — matter.js's
// discoveryCapabilities, whose `ble` follows `network.ble` and whose
// `onIpNetwork` defaults to true (NetworkServer.ts:36-51 at effbe2151),
// encoded into every QR code (CommissioningServer.ts:430-443). The manual
// code carries none. The flow ([Commissioning].Flow) goes into the QR
// code, and a flow other than Standard takes the long manual code with
// the vendor and product id (CommissioningServer.ts:438, :446-454 at
// effbe2151).
func pairingCodes(pd ProductDescription, discriminator uint16, passcode uint32, ble bool, flow CommissioningFlow) (qr, manual string, err error) {
	caps := setup.DiscoveryOnIP
	if ble {
		caps |= setup.DiscoveryBLE
	}
	qr, err = setup.QRCode(setup.Payload{
		VendorID:      pd.VendorID,
		ProductID:     pd.ProductID,
		Discriminator: discriminator,
		Passcode:      passcode,
		DiscoveryCaps: caps,
		CustomFlow:    uint8(flow),
	})
	if err != nil {
		return "", "", fmt.Errorf("node: qr payload: %w", err)
	}
	if flow == FlowStandard {
		manual, err = setup.ManualCode(discriminator, passcode)
	} else {
		manual, err = setup.ManualCodeLong(discriminator, passcode, pd.VendorID, pd.ProductID)
	}
	if err != nil {
		return "", "", fmt.Errorf("node: manual code: %w", err)
	}
	return qr, manual, nil
}
