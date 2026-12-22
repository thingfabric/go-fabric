// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/setup"
)

// ErrPairingCode is a pairing code [ParsePairingCode] refuses; [Controller.Pair]
// wraps it the same way. The wrapped error names the rule the code breaks
// in matter.js's words (PairingCodeSchema.ts).
var ErrPairingCode = errors.New("controller: pairing code")

// PairingCode is a decoded onboarding payload: a QR code ("MT:…") or a
// manual pairing code (11 or 21 digits) — matter.js's QrCodeData and
// ManualPairingData (packages/types/src/schema/PairingCodeSchema.ts:106-116,
// :409-421 at effbe2151).
type PairingCode struct {
	// Manual is true for a manual pairing code, false for a QR code.
	Manual bool
	// Version is the QR payload's format version (0 in Matter 1.x); 0 for
	// a manual code.
	Version uint8
	// VendorID and ProductID are the code's vendor and product; 0 is
	// unspecified, as an 11-digit manual code always is.
	VendorID  datatype.VendorID
	ProductID uint16
	// Flow is the QR payload's commissioning flow: 0 Standard, 1 User
	// Action Required, 2 Custom; 0 for a manual code, which carries none.
	Flow uint8
	// Capabilities is the QR payload's discovery capabilities bitmap: bit
	// 0 SoftAP, bit 1 BLE, bit 2 on the IP network; 0 for a manual code.
	Capabilities uint8
	// Discriminator is the 12-bit long discriminator of a QR code, or the
	// 4-bit short discriminator of a manual code.
	Discriminator uint16
	// Passcode is the 27-bit setup passcode.
	Passcode uint32
	// HasExtra reports a QR payload with optional TLV data after its
	// header (a serial number, PBKDF parameters, vendor elements).
	HasExtra bool
}

// ValidatePasscode refuses a setup passcode [Controller.PairDiscovered]
// would refuse, with the same error — [ErrConfiguration], the value left
// out, as the passcode is the secret — so that a host refuses a request's
// passcode before it searches for the device, as it refuses a pairing
// code with [ParsePairingCode]. The rule is [setup.IsValidPasscode]'s:
// 1 to 99999998 and none of the trivial codes (go-fabric#679).
func ValidatePasscode(passcode uint32) error {
	if !setup.IsValidPasscode(passcode) {
		return fmt.Errorf("%w: invalid passcode", ErrConfiguration)
	}
	return nil
}

// ParsePairingCode decodes a QR code ("MT:…", one payload) or a manual
// pairing code (11 or 21 digits; other characters are ignored), with
// matter.js's validation: QrPairingCodeCodec.decode and
// ManualPairingCodeCodec.decode (PairingCodeSchema.ts:330-345, :461-493 at
// effbe2151), each validating the passcode and the vendor and product
// identity. A code it refuses is [ErrPairingCode].
func ParsePairingCode(code string) (PairingCode, error) {
	code = strings.TrimSpace(code)
	if strings.HasPrefix(code, "MT:") {
		p, err := setup.DecodeQRCode(code)
		if err != nil {
			return PairingCode{}, fmt.Errorf("%w: %w", ErrPairingCode, err)
		}
		return PairingCode{
			Version: p.Version, VendorID: p.VendorID, ProductID: p.ProductID, Flow: p.CustomFlow,
			Capabilities: uint8(p.DiscoveryCaps), Discriminator: p.Discriminator, Passcode: p.Passcode, HasExtra: p.Extra != nil,
		}, nil
	}
	m, err := setup.DecodeManualCode(code)
	if err != nil {
		return PairingCode{}, fmt.Errorf("%w: %w", ErrPairingCode, err)
	}
	return PairingCode{
		Manual: true, VendorID: m.VendorID, ProductID: m.ProductID,
		Discriminator: uint16(m.ShortDiscriminator), Passcode: m.Passcode,
	}, nil
}

// Identifier is the DNS-SD (or BLE) selector of the device the code names:
// its long discriminator for a QR code, its short one for a manual code —
// the identifier matter.js's commissionNode discovers by
// (CommissioningController.ts:465-503 at effbe2151).
func (p PairingCode) Identifier() DiscoveryIdentifier {
	if p.Manual {
		return discovery.ByShortDiscriminator(uint8(p.Discriminator)) //nolint:gosec // a manual code's 4-bit discriminator
	}
	return discovery.ByLongDiscriminator(p.Discriminator)
}

// DefaultDiscoveryTimeout bounds [Controller.Discover] when its timeout is
// 0 — matter.js discoverCommissionableDevices' Minutes(15)
// (CommissioningController.ts:918-922 at effbe2151).
const DefaultDiscoveryTimeout = 15 * time.Minute

// Discover searches DNS-SD for the commissionable devices id selects
// until timeout passes on the controller's clock (0 is
// [DefaultDiscoveryTimeout]) or ctx ends, and returns every device found,
// each once, in the order they answered — matter.js
// CommissioningController.discoverCommissionableDevices
// (CommissioningController.ts:918-931, runDiscoverCommissionableDevices
// :84-116 at effbe2151; a ContinuousDiscovery, Peers.discover,
// packages/node/src/node/client/Peers.ts:210-212). The end of the
// search's time or of ctx is no error; a closed controller is.
func (c *Controller) Discover(ctx context.Context, id DiscoveryIdentifier, timeout time.Duration) ([]client.Device, error) {
	return c.DiscoverWith(ctx, id, timeout, DiscoverOptions{})
}

// DiscoverOptions are the options of [Controller.DiscoverWith].
type DiscoverOptions struct {
	// First ends the search at the first device id selects that DNS-SD
	// reports with an address, and returns that device alone — matter.js
	// Peers.locate, whose InstanceDiscovery takes the first node found as
	// its result and stops (packages/node/src/node/client/Peers.ts:195-200,
	// packages/node/src/behavior/system/controller/discovery/
	// InstanceDiscovery.ts:25-31 at effbe2151), as commissionNode's
	// discovery by identifier stops at the first device
	// (CommissioningController.ts:465-503). None before timeout is an
	// empty result, as for a full search.
	First bool
}

// DiscoverWith is [Controller.Discover] with options: with
// [DiscoverOptions].First it returns as soon as the first matching device
// answers instead of when the timeout passes. The search is a
// discovery.FindAll session (matter.js ContinuousDiscovery), with First a
// discovery.FindInstance one (InstanceDiscovery); a device is reported
// once it has an address.
func (c *Controller) DiscoverWith(ctx context.Context, id DiscoveryIdentifier, timeout time.Duration, opts DiscoverOptions) ([]client.Device, error) {
	st, ok := c.open()
	if !ok || st.names == nil {
		return nil, ErrClosed
	}
	if timeout <= 0 {
		timeout = DefaultDiscoveryTimeout
	}
	sc := discovery.NewScanner(st.names)
	defer sc.Close()
	transports := []discovery.Transport{discovery.IPTransport(sc)}
	so := discovery.SessionOptions{Identifier: id, Timeout: timeout, Clock: c.clock, Logger: c.log}
	// The end of ctx is the end of the search, no error: the outcome of a
	// cancelled session is the cancellation, so the session runs on a
	// context of its own that ctx stops.
	sctx := context.WithoutCancel(ctx)
	if opts.First {
		s := discovery.FindInstance(sctx, transports, so)
		stop := context.AfterFunc(ctx, s.Stop)
		defer stop()
		cand, err := s.Wait(sctx)
		switch {
		case err == nil:
			return []client.Device{cand.Device}, nil
		case errors.Is(err, discovery.ErrDeviceNotDiscovered):
			return []client.Device{}, nil
		}
		return []client.Device{}, err
	}
	var mu sync.Mutex
	found := []client.Device{}
	s := discovery.FindAll(sctx, transports, so, func(_ context.Context, cand discovery.Candidate) {
		mu.Lock()
		found = append(found, cand.Device)
		mu.Unlock()
	})
	stop := context.AfterFunc(ctx, s.Stop)
	defer stop()
	_, err := s.Wait(sctx)
	mu.Lock()
	defer mu.Unlock()
	return found, err
}
