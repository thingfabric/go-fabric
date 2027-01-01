// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
)

// Advertise is the commissioner record a controller publishes over DNS-SD
// (`_matterd._udp`, Matter §4.3.3), so a device that offers
// commissioner discovery (user-directed commissioning) finds it: matter.js's
// ServiceDescription.Commissioner (packages/protocol/src/advertisement/
// ServiceDescription.ts:93-109 at 2fc8945be), broadcast by its
// CommissionerMdnsAdvertisement (packages/protocol/src/advertisement/mdns/
// CommissionerMdnsAdvertisement.ts:21-76). matter.js advertises it only
// when the program asks; so does [Config].Advertise.
type Advertise struct {
	// Name is the DN TXT key (the device name a device shows); "" omits it.
	Name string
	// DeviceType is the commissioner's device type (DT and `_T<type>`);
	// 0 omits both, as matter.js's optional deviceType.
	DeviceType datatype.DeviceTypeID
	// VendorID and ProductID are the VP TXT key and the `_V<vendor>`
	// subtype; a VendorID of 0 is our fabric's vendor ID.
	VendorID  datatype.VendorID
	ProductID uint16
	// PrivacyMasked omits VP and `_V<vendor>`, matter.js's
	// omitPrivateDetails (packages/protocol/src/advertisement/
	// Advertisement.ts:189-191).
	PrivacyMasked bool
}

// advertise publishes the commissioner record of a on the controller's UDP
// port, through adv (mdns.NewResponder when nil, then closed by
// [Controller.Close]). The instance id is 8 random bytes, as matter.js's
// MdnsAdvertiser.createInstanceId (MdnsAdvertiser.ts:102-104).
func (c *Controller) advertise(ctx context.Context, a Advertise, adv Advertiser, vendor datatype.VendorID) error {
	adv = c.openAdvertiser(adv)
	if a.VendorID == 0 {
		a.VendorID = vendor
	}
	cfg := mdns.CommissionerServiceConfig{
		DeviceName: a.Name, DeviceTypeID: a.DeviceType, VendorID: a.VendorID, ProductID: a.ProductID,
		PrivacyMasked: a.PrivacyMasked, Port: uint16(c.udp.LocalAddr().Port), //nolint:gosec // G115: a UDP port
	}
	_, _ = rand.Read(cfg.InstanceID[:])
	svc := mdns.BuildCommissionerService(cfg)
	if err := adv.Publish(ctx, svc, mdns.EventStartup); err != nil {
		return fmt.Errorf("controller: commissioner advertisement: %w", err)
	}
	c.unadvertise = func(ctx context.Context) error {
		return adv.Withdraw(ctx, svc.InstanceName, mdns.ServiceTypeCommissioner)
	}
	return nil
}

// openAdvertiser is the controller's advertiser: adv when given, else a
// responder of its own that Close closes (mdns.NewResponder), on the interfaces
// the controller is held to ([Config].Interfaces); opened once for every record the controller publishes.
func (c *Controller) openAdvertiser(adv Advertiser) Advertiser {
	if c.adv != nil {
		return c.adv
	}
	if adv == nil {
		r := mdns.NewResponder()
		r.SetLogger(c.log)
		if len(c.interfaces) > 0 {
			r.InterfaceFilter = func(name string) bool { return !slices.Contains(c.interfaces, name) }
		}
		adv = r
		c.advOwn = true
	}
	c.adv = adv
	return adv
}
