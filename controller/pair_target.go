// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"fmt"
	"net/netip"
	"strconv"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/diagreport"
)

// PairTarget is what [Controller.Pair] commissions: how the device is
// found and where its setup passcode comes from. [ByCode], [ByPasscode]
// and [Discovered] make one; the zero value names no device and is
// [ErrConfiguration]. A target holds a secret, the passcode or the code
// that carries it: formatting one with fmt or a logger shows neither.
type PairTarget struct {
	// entry names the target in the attempt's report
	// (diagreport.Input.Entry).
	entry string
	// request makes the pairing's request; a closure, so that no format
	// verb reaches the secret in it.
	request func() (pairRequest, error)
}

// The targets' names in a report ([diagreport.Input].Entry).
const (
	entryCode       = "pair"
	entryPasscode   = "pair-passcode"
	entryDiscovered = "pair-discovered"
)

// ByCode is the device an onboarding code names: a QR code ("MT:…") or a
// manual pairing code. It is searched for by the code's discriminator, over
// DNS-SD and, with [PairOptions].BLE, over BLE where a QR code's discovery
// capabilities name it or the code names none (a manual code); a device
// that advertises another vendor or product than the code's is passed over.
// Every device that answers is tried at once and the first to accept the
// code's passcode is commissioned. A code [ParsePairingCode] refuses is
// [ErrPairingCode].
func ByCode(code string) PairTarget {
	return PairTarget{entry: entryCode, request: func() (pairRequest, error) {
		pc, err := ParsePairingCode(code)
		if err != nil {
			return pairRequest{}, err
		}
		var caps *discovery.Capabilities
		if !pc.Manual {
			cc := discovery.CapabilitiesOf(pc.Capabilities)
			caps = &cc
		}
		return pairRequest{
			start: codeStart(pc), input: codeInput(pc), passcode: pc.Passcode, code: code,
			reach: reachSearched,
			search: pairSearch{
				id: pc.Identifier(), caps: caps,
				identity: discovery.Identity{VendorID: pc.VendorID, ProductID: pc.ProductID},
			},
		}, nil
	}}
}

// ByPasscode is the device that id selects and whose setup passcode is
// passcode, for a host that has the passcode and no onboarding code. id is
// any identifier [Controller.Discover] takes. The search is ByCode's, on
// every transport the pairing has: DNS-SD, and BLE with [PairOptions].BLE —
// where an instance id and a device type select nothing, as a BLE
// advertisement carries neither. Every device id selects gets the passcode
// tried on it, and the first to accept it is commissioned: devices that
// share a discriminator are told apart by it. A device that refuses it
// has counted one of the failed attempts after which it closes its
// commissioning window, 20 in matter.js (MAX_FAILED_COMMISSIONING_ATTEMPTS,
// packages/protocol/src/protocol/DeviceCommissioner.ts:44 at 2fc8945be), so
// an identifier is best as narrow as the host can make it; [discovery.AnyCommissionable], the zero id, tries every
// device in reach.
//
// A passcode [ValidatePasscode] refuses is [ErrConfiguration] before
// anything is sent. With [PairOptions].Address nothing is searched for and
// id is not checked, as a code's discriminator is not. There is no
// onboarding code, so [Config].KeepOnboardingCodes keeps none.
//
// Mirrors matter.js Peers.commission() with an identifier and a passcode
// (packages/node/src/node/client/Peers.ts:217-219 at 2fc8945be), which
// CommissioningDiscovery runs
// (packages/node/src/behavior/system/controller/discovery/CommissioningDiscovery.ts:24-92
// at 2fc8945be) on every scanner of the ScannerSet when no
// discoveryCapabilities are stated
// (packages/node/src/behavior/system/controller/discovery/Discovery.ts:277-280
// at 2fc8945be).
func ByPasscode(id DiscoveryIdentifier, passcode uint32) PairTarget {
	return PairTarget{entry: entryPasscode, request: func() (pairRequest, error) {
		return pairRequest{
			start: identifierStart(id), input: identifierInput(id), passcode: passcode,
			reach: func(opts PairOptions) (*client.Device, error) {
				if err := ValidatePasscode(passcode); err != nil {
					return nil, err
				}
				return reachSearched(opts)
			},
			search: pairSearch{id: id},
		}, nil
	}}
}

// Discovered is dev, a commissionable device a discovery found
// ([Controller.Discover], client.Registry.ForDevice's input), with its
// setup passcode: it is dialled at its addresses without a search, as
// [PairOptions].Address is, and "Discovery" 2.1 is reported as skipped. No
// other device is tried when it refuses the passcode; [ByPasscode] searches
// for the one that takes it. There is no onboarding code, so
// [Config].KeepOnboardingCodes keeps none.
//
// dev names how the device is reached, so [PairOptions].BLE and
// [PairOptions].Address are [ErrConfiguration], and so are a dev without
// an address, an address without IP or port, and a passcode
// [ValidatePasscode] refuses.
func Discovered(dev client.Device, passcode uint32) PairTarget {
	return PairTarget{entry: entryDiscovered, request: func() (pairRequest, error) {
		return pairRequest{
			start: deviceStart(dev), input: deviceInput(dev), passcode: passcode,
			reach: func(opts PairOptions) (*client.Device, error) {
				switch {
				case opts.BLE != nil:
					return nil, fmt.Errorf("%w: a discovered device is reached at its addresses, not over PairOptions.BLE", ErrConfiguration)
				case opts.Address != nil:
					return nil, fmt.Errorf("%w: a discovered device is reached at its addresses, not at PairOptions.Address", ErrConfiguration)
				case len(dev.Addresses) == 0:
					return nil, fmt.Errorf("%w: the discovered device has no address", ErrConfiguration)
				}
				if err := ValidatePasscode(passcode); err != nil {
					return nil, err
				}
				for _, a := range dev.Addresses {
					if !a.IP.IsValid() || a.Port == 0 {
						return nil, fmt.Errorf("%w: the discovered device's address %v has no IP or no port", ErrConfiguration, netip.AddrPortFrom(a.IP, a.Port))
					}
				}
				return &dev, nil
			},
		}, nil
	}}
}

// pairRequest is what a [PairTarget] hands the pairing pipeline
// ([Controller.runPairing]): the trace's start detail and the report's
// input, the passcode, the onboarding code ("" for none), the target's own
// option checks returning the device to commission when it is known (nil to
// search), and the search.
type pairRequest struct {
	start    map[string]string
	input    func(*diagreport.Input)
	passcode uint32
	code     string
	reach    func(PairOptions) (*client.Device, error)
	search   pairSearch
}

// pairSearch is what a pairing searches for.
type pairSearch struct {
	id discovery.Identifier
	// caps are the transports the device is expected on; nil is every one
	// the pairing has.
	caps *discovery.Capabilities
	// identity is the vendor and product the onboarding code names; a
	// device that advertises another is passed over. Zero names none.
	identity discovery.Identity
}

// reachSearched is how a target that names a device to search for reaches
// it: at [PairOptions].Address when set, else by the search.
func reachSearched(opts PairOptions) (*client.Device, error) {
	if opts.BLE != nil && opts.Address != nil {
		return nil, fmt.Errorf("%w: PairOptions.BLE and Address name two ways to reach the device", ErrConfiguration)
	}
	var known *client.Device
	if opts.Address != nil {
		d, err := DeviceAt(opts.Address)
		if err != nil {
			return nil, err
		}
		known = &d
	}
	if opts.BLE != nil && opts.WiFi == nil && opts.Thread == nil {
		return nil, fmt.Errorf("%w: pairing over BLE needs PairOptions.WiFi or Thread: a device on BLE has no network yet", ErrConfiguration)
	}
	return known, nil
}

// The kinds of an identifier in the trace and in a report
// ([diagreport.Input].Identifier).
const (
	identifierAny                = "any"
	identifierInstance           = "instance"
	identifierLongDiscriminator  = "long-discriminator"
	identifierShortDiscriminator = "short-discriminator"
	identifierVendor             = "vendor"
	identifierProduct            = "product"
	identifierDeviceType         = "device-type"
)

// identifierInput is the input of a pairing by id: its kind and its values.
func identifierInput(id DiscoveryIdentifier) func(*diagreport.Input) {
	return func(in *diagreport.Input) {
		c := id.Criteria()
		in.Identifier = identifierAny
		switch {
		case c.InstanceID != nil:
			in.Identifier, in.Instance = identifierInstance, *c.InstanceID
		case c.LongDiscriminator != nil:
			in.Identifier, in.Discriminator = identifierLongDiscriminator, c.LongDiscriminator
		case c.ShortDiscriminator != nil:
			d := uint16(*c.ShortDiscriminator)
			in.Identifier, in.Discriminator, in.ShortDiscriminator = identifierShortDiscriminator, &d, true
		case c.VendorID != nil:
			v := uint16(*c.VendorID)
			in.Identifier, in.VendorID, in.ProductID = identifierVendor, &v, c.ProductID
		case c.ProductID != nil:
			in.Identifier, in.ProductID = identifierProduct, c.ProductID
		case c.DeviceType != nil:
			t := uint32(*c.DeviceType)
			in.Identifier, in.DeviceType = identifierDeviceType, &t
		}
	}
}

// identifierStart is the detail of "Pairing started." for a pairing by id:
// what [identifierInput] puts into the report.
func identifierStart(id DiscoveryIdentifier) map[string]string {
	var in diagreport.Input
	identifierInput(id)(&in)
	detail := map[string]string{"identifier": in.Identifier}
	if in.Instance != "" {
		detail["instance"] = in.Instance
	}
	if in.Discriminator != nil {
		detail["discriminator"] = strconv.Itoa(int(*in.Discriminator))
	}
	if in.VendorID != nil {
		detail["vendor_id"] = strconv.Itoa(int(*in.VendorID))
	}
	if in.ProductID != nil {
		detail["product_id"] = strconv.Itoa(int(*in.ProductID))
	}
	if in.DeviceType != nil {
		detail["device_type"] = strconv.FormatUint(uint64(*in.DeviceType), 10)
	}
	return detail
}
