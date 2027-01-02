// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package client

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/tlv"
)

// The node's commissioning record — matter.js CommissioningClient.State's
// nonvolatile fields (behavior/system/commissioning/CommissioningClient.ts:1067-1236
// at 2fc8945be) — is the node's entry [entryRecord], one field each.
const (
	recPeerAddress uint32 = 0
	// recRetiredCATs held the configured CATs until the
	// db021da0 lift: a CASE session's CATs are the peer's NOC's since
	// (CaseClient.ts:399-404 at 2fc8945be), so a stored value is read and
	// ignored, and the next save clears it.
	recRetiredCATs               uint32 = 1
	recAddresses                 uint32 = 2
	recHostname                  uint32 = 3
	recDiscoveredAt              uint32 = 4
	recCommissionedAt            uint32 = 5
	recFabricIndexOnPeer         uint32 = 6
	recTTL                       uint32 = 7
	recDeviceIdentifier          uint32 = 8
	recDiscriminator             uint32 = 9
	recCommissioningMode         uint32 = 10
	recVendorID                  uint32 = 11
	recProductID                 uint32 = 12
	recDeviceType                uint32 = 13
	recDeviceName                uint32 = 14
	recReportedSessionParameters uint32 = 15
	recTCPUnsupported            uint32 = 16
	recRotatingIdentifier        uint32 = 17
	recPairingHint               uint32 = 18
	recPairingInstructions       uint32 = 19
	recAdvertisedIntervals       uint32 = 20
	recTCPSupport                uint32 = 21
	recLongIdleTimeOperatingMode uint32 = 22
	recOperationalHost           uint32 = 23 // this module's (issue 478): peer.Descriptor.OperationalHost; matter.js has no such field
	recAttestedProduct           uint32 = 24 // Record.AttestedVendorID/AttestedProductID
	recLeaving                   uint32 = 25 // this module's: Record.leaving
	recCommissioning             uint32 = 26 // this module's: Record.commissioning
	recordFields                        = 27
)

// Record is a node's commissioning record: who the node is on our fabric,
// where it was found and what it announced. It is matter.js
// CommissioningClient.State's nonvolatile part (CommissioningClient.ts:1067-1236);
// onlineAt and offlineAt (:1110-1120) are not persisted there and not kept
// here. A zero value is unknown.
type Record struct {
	// PeerAddress is our fabric index and the node's node id; nil while
	// the node is not commissioned.
	PeerAddress *PeerAddress
	// Addresses are the node's known network addresses; nil when the node
	// has not been located.
	Addresses []NetworkAddress
	// Hostname is the host the commissionable advertisement's SRV record
	// named.
	Hostname string
	// OperationalHost is the operational SRV target that owned the
	// node's address (Addresses' first) when it was last reached —
	// peer.Descriptor.OperationalHost, saved and restored with the peer;
	// empty when unknown, and in a record stored before it existed. Not
	// Hostname, the commissionable advertisement's host. This module's:
	// matter.js keeps the operational address only.
	OperationalHost string
	// DiscoveredAt is when the node was discovered; stored in
	// milliseconds.
	DiscoveredAt time.Time
	// CommissionedAt is when the node was commissioned, zero when it is
	// not; stored in milliseconds.
	CommissionedAt time.Time
	// FabricIndexOnPeer is the fabric index the node assigned us, 0 when
	// unknown — not PeerAddress.FabricIndex, which is ours.
	FabricIndexOnPeer datatype.FabricIndex
	// TTL is the discovery record's time to live, 0 when unknown; stored in
	// seconds. An unknown TTL expires after [DefaultTTL]
	// (Peers.ts:1014-1021).
	TTL time.Duration
	// DeviceIdentifier is the commissionable instance id.
	DeviceIdentifier string
	// Discriminator is the long discriminator, nil when unknown.
	Discriminator *uint16
	// CommissioningMode is the last known commissioning mode.
	CommissioningMode uint8
	// VendorID and ProductID are the announced ids, nil when unknown or
	// announced as 0 (RemoteDescriptor.ts:230-237 at
	// 2fc8945be).
	VendorID  *datatype.VendorID
	ProductID *uint16
	// AttestedVendorID and AttestedProductID are the attested ids: the
	// BasicInformation VendorID and ProductID the node reported when it
	// was commissioned, which device attestation validated against the
	// node's Certification Declaration (the declaration's vendor_id is
	// that VendorID and its product_id_array holds that ProductID). They
	// are set together or not at all, and only when the DAC chain was
	// verified up to a production root, the declaration is not the Matter
	// test CD signer's and no error finding stands; nil when unknown — a node
	// commissioned before the field existed, one whose attestation ran
	// without a trust store, failed or had an error finding the policy
	// accepted, one not commissioned (a decommission clears them). They are not the announced VendorID and ProductID
	// above, and not the DAC's ids, which a white-label product's
	// declaration may name as dac_origin_vendor_id/product_id instead.
	// It serves the OTA provider's identity check (controller/softwareupdate).
	AttestedVendorID  *datatype.VendorID
	AttestedProductID *uint16
	// DeviceType is the announced device type, nil when unknown.
	DeviceType *datatype.DeviceTypeID
	// DeviceName is the announced device name.
	DeviceName string
	// RotatingIdentifier is the announced rotating id.
	RotatingIdentifier string
	// PairingHint is the announced pairing hint, nil when unknown.
	PairingHint *uint32
	// PairingInstructions are the announced pairing instructions.
	PairingInstructions string
	// ReportedSessionParameters are those of the newest session with the
	// node, nil before one.
	ReportedSessionParameters *SessionParameters
	// AdvertisedIntervals are the SII, SAI and SAT the node announced, nil
	// when it announced none.
	AdvertisedIntervals *AdvertisedIntervals
	// TCPUnsupported: the last TCP session told us that the node runs no TCP
	// server. It is the peer descriptor's flag
	// (CommissioningClient.ts:1218-1223, CommissioningClient.ts:854 at
	// 2fc8945be).
	TCPUnsupported bool
	// TCPSupport is the announced transports bitmap (T), nil when unknown.
	TCPSupport *SupportedTransports
	// LongIdleTimeOperatingMode is the announced ICD mode, nil when
	// unknown.
	LongIdleTimeOperatingMode *bool
	// leaving is stored before a decommission tells the device to remove
	// our fabric, and when the device reports that it left: a removal
	// began, its end is unknown ([Node.DecommissionUnfinished]).
	leaving bool
	// commissioning is stored before a commissioning tells the device that it
	// is complete, and cleared with the device's answer: it may be on our
	// fabric at PeerAddress, and nobody knows
	// ([Node.CommissioningUnfinished]).
	commissioning bool
}

// decommissioned clears what the record holds of the commissioning — not
// the addresses (CommissioningClient.ts:475-479 at 2fc8945be).
func (r *Record) decommissioned() {
	r.PeerAddress = nil
	r.CommissionedAt = time.Time{}
	r.FabricIndexOnPeer = 0
	r.AttestedVendorID, r.AttestedProductID = nil, nil
	r.ReportedSessionParameters = nil
	r.TCPUnsupported = false
	r.leaving, r.commissioning = false, false
}

// AdvertisedIntervals are the session intervals a node announces in DNS-SD
// — CommissioningClient.AdvertisedIntervals (CommissioningClient.ts:976-985).
// A nil field was not announced.
type AdvertisedIntervals struct {
	IdleInterval, ActiveInterval, ActiveThreshold *time.Duration
}

// NetworkAddress is one network address of a node with its lifespan —
// CommissioningClient.NetworkAddress (CommissioningClient.ts:1023-1060) for
// UDP, the only transport here.
type NetworkAddress struct {
	IP   netip.Addr
	Port uint16
	// TTL is the address record's time to live, 0 when unknown: it then
	// expires after [DefaultTTL] (Peers.ts:1014-1021).
	TTL time.Duration
	// DiscoveredAt is when the address was discovered; zero never expires
	// (Peers.ts:1017-1020).
	DiscoveredAt time.Time
}

// UDPAddr is the address as a *net.UDPAddr.
func (a NetworkAddress) UDPAddr() *net.UDPAddr {
	return net.UDPAddrFromAddrPort(netip.AddrPortFrom(a.IP, a.Port))
}

// String formats the address as host:port, IPv6 in brackets.
func (a NetworkAddress) String() string { return netip.AddrPortFrom(a.IP, a.Port).String() }

// clone deep-copies r.
func (r Record) clone() Record {
	c := r
	if r.PeerAddress != nil {
		a := *r.PeerAddress
		c.PeerAddress = &a
	}
	c.Addresses = slices.Clone(r.Addresses)
	c.Discriminator = clonePtr(r.Discriminator)
	c.VendorID, c.ProductID = clonePtr(r.VendorID), clonePtr(r.ProductID)
	c.AttestedVendorID, c.AttestedProductID = clonePtr(r.AttestedVendorID), clonePtr(r.AttestedProductID)
	c.DeviceType = clonePtr(r.DeviceType)
	c.PairingHint = clonePtr(r.PairingHint)
	c.ReportedSessionParameters = clonePtr(r.ReportedSessionParameters)
	c.TCPSupport = clonePtr(r.TCPSupport)
	c.LongIdleTimeOperatingMode = clonePtr(r.LongIdleTimeOperatingMode)
	if r.AdvertisedIntervals != nil {
		ai := AdvertisedIntervals{
			IdleInterval:    clonePtr(r.AdvertisedIntervals.IdleInterval),
			ActiveInterval:  clonePtr(r.AdvertisedIntervals.ActiveInterval),
			ActiveThreshold: clonePtr(r.AdvertisedIntervals.ActiveThreshold),
		}
		c.AdvertisedIntervals = &ai
	}
	return c
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// encode is the record's stored form: every field's id, nil for an
// absent one so a Save deletes what the record no longer holds.
func (r Record) encode() (entryFields, error) {
	out := make(entryFields, recordFields)
	for id := range uint32(recordFields) {
		out[id] = nil
	}
	put := func(id uint32, f func(e *tlv.Encoder)) error {
		e := tlv.NewEncoder()
		f(e)
		b, err := e.Bytes()
		if err != nil {
			return fmt.Errorf("record field %d: %w", id, err)
		}
		out[id] = b
		return nil
	}
	anon := tlv.AnonymousTag()
	var puts []func() error
	add := func(cond bool, id uint32, f func(e *tlv.Encoder)) {
		if cond {
			puts = append(puts, func() error { return put(id, f) })
		}
	}
	add(r.PeerAddress != nil, recPeerAddress, func(e *tlv.Encoder) {
		e.StartStruct(anon)
		e.PutUint(tlv.ContextTag(0), uint64(r.PeerAddress.FabricIndex))
		e.PutUint(tlv.ContextTag(1), uint64(r.PeerAddress.NodeID))
		_ = e.EndContainer()
	})
	add(r.Addresses != nil, recAddresses, func(e *tlv.Encoder) {
		e.StartArray(anon)
		for _, a := range r.Addresses {
			e.StartStruct(anon)
			e.PutUTF8(tlv.ContextTag(0), a.IP.String())
			e.PutUint(tlv.ContextTag(1), uint64(a.Port))
			if a.TTL > 0 {
				e.PutUint(tlv.ContextTag(2), uint64(a.TTL/time.Second)) //nolint:gosec // a positive TTL
			}
			if !a.DiscoveredAt.IsZero() {
				e.PutUint(tlv.ContextTag(3), uint64(a.DiscoveredAt.UnixMilli())) //nolint:gosec // a discovery time is after the epoch
			}
			_ = e.EndContainer()
		}
		_ = e.EndContainer()
	})
	str := func(id uint32, s string) {
		add(s != "", id, func(e *tlv.Encoder) { e.PutUTF8(anon, s) })
	}
	millis := func(id uint32, t time.Time) {
		add(!t.IsZero(), id, func(e *tlv.Encoder) { e.PutUint(anon, uint64(t.UnixMilli())) }) //nolint:gosec // a record time is after the epoch
	}
	str(recHostname, r.Hostname)
	str(recOperationalHost, r.OperationalHost)
	millis(recDiscoveredAt, r.DiscoveredAt)
	millis(recCommissionedAt, r.CommissionedAt)
	add(r.FabricIndexOnPeer != 0, recFabricIndexOnPeer, func(e *tlv.Encoder) { e.PutUint(anon, uint64(r.FabricIndexOnPeer)) })
	add(r.TTL > 0, recTTL, func(e *tlv.Encoder) { e.PutUint(anon, uint64(r.TTL/time.Second)) }) //nolint:gosec // a positive TTL
	str(recDeviceIdentifier, r.DeviceIdentifier)
	add(r.Discriminator != nil, recDiscriminator, func(e *tlv.Encoder) { e.PutUint(anon, uint64(*r.Discriminator)) })
	add(r.CommissioningMode != 0, recCommissioningMode, func(e *tlv.Encoder) { e.PutUint(anon, uint64(r.CommissioningMode)) })
	add(r.VendorID != nil, recVendorID, func(e *tlv.Encoder) { e.PutUint(anon, uint64(*r.VendorID)) })
	add(r.ProductID != nil, recProductID, func(e *tlv.Encoder) { e.PutUint(anon, uint64(*r.ProductID)) })
	add(r.AttestedVendorID != nil && r.AttestedProductID != nil, recAttestedProduct, func(e *tlv.Encoder) {
		e.StartStruct(anon)
		e.PutUint(tlv.ContextTag(0), uint64(*r.AttestedVendorID))
		e.PutUint(tlv.ContextTag(1), uint64(*r.AttestedProductID))
		_ = e.EndContainer()
	})
	add(r.DeviceType != nil, recDeviceType, func(e *tlv.Encoder) { e.PutUint(anon, uint64(*r.DeviceType)) })
	str(recDeviceName, r.DeviceName)
	add(r.ReportedSessionParameters != nil, recReportedSessionParameters, func(e *tlv.Encoder) { r.ReportedSessionParameters.Encode(e, anon) })
	add(r.TCPUnsupported, recTCPUnsupported, func(e *tlv.Encoder) { e.PutBool(anon, true) })
	add(r.leaving, recLeaving, func(e *tlv.Encoder) { e.PutBool(anon, true) })
	add(r.commissioning, recCommissioning, func(e *tlv.Encoder) { e.PutBool(anon, true) })
	str(recRotatingIdentifier, r.RotatingIdentifier)
	add(r.PairingHint != nil, recPairingHint, func(e *tlv.Encoder) { e.PutUint(anon, uint64(*r.PairingHint)) })
	str(recPairingInstructions, r.PairingInstructions)
	add(r.AdvertisedIntervals != nil, recAdvertisedIntervals, func(e *tlv.Encoder) {
		e.StartStruct(anon)
		for i, d := range []*time.Duration{r.AdvertisedIntervals.IdleInterval, r.AdvertisedIntervals.ActiveInterval, r.AdvertisedIntervals.ActiveThreshold} {
			if d != nil {
				e.PutUint(tlv.ContextTag(uint8(i+1)), uint64(d.Milliseconds())) //nolint:gosec // TXTData bounds the intervals
			}
		}
		_ = e.EndContainer()
	})
	add(r.TCPSupport != nil, recTCPSupport, func(e *tlv.Encoder) { e.PutUint(anon, uint64(encodeTransports(*r.TCPSupport))) })
	add(r.LongIdleTimeOperatingMode != nil, recLongIdleTimeOperatingMode, func(e *tlv.Encoder) { e.PutBool(anon, *r.LongIdleTimeOperatingMode) })
	for _, p := range puts {
		if err := p(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// encodeTransports is SupportedTransportsSchema.encode: bit 1 TCP client,
// bit 2 TCP server (SupportedTransports).
func encodeTransports(t SupportedTransports) uint8 {
	var v uint8
	if t.TCPClient {
		v |= 1 << 1
	}
	if t.TCPServer {
		v |= 1 << 2
	}
	return v
}

// decodeRecord reads a stored record; an absent field keeps its zero
// value.
func decodeRecord(values entryFields) (Record, error) {
	var r Record
	for id, b := range values {
		if b == nil {
			continue
		}
		if id == recReportedSessionParameters {
			p, err := decodeSessionParameters(b)
			if err != nil {
				return r, fmt.Errorf("record field %d: %w", id, err)
			}
			r.ReportedSessionParameters = &p
			continue
		}
		n, err := decodeValue(b)
		if err != nil {
			return r, fmt.Errorf("record field %d: %w", id, err)
		}
		if err := r.decodeField(id, n); err != nil {
			return r, fmt.Errorf("record field %d: %w", id, err)
		}
	}
	return r, nil
}

// stringField is the record's string field of id, nil for another id.
func (r *Record) stringField(id uint32) *string {
	switch id {
	case recHostname:
		return &r.Hostname
	case recOperationalHost:
		return &r.OperationalHost
	case recDeviceIdentifier:
		return &r.DeviceIdentifier
	case recDeviceName:
		return &r.DeviceName
	case recRotatingIdentifier:
		return &r.RotatingIdentifier
	case recPairingInstructions:
		return &r.PairingInstructions
	}
	return nil
}

func (r *Record) decodeField(id uint32, n spec.Node) error {
	if dst := r.stringField(id); dst != nil {
		v, err := spec.DecodeString(n)
		*dst = v
		return err
	}
	var err error
	millis := func(dst *time.Time) {
		var ms uint64
		if ms, err = spec.DecodeUint[uint64](64)(n); err == nil {
			*dst = time.UnixMilli(int64(ms)) //nolint:gosec // stored by encode
		}
	}
	switch id {
	case recPeerAddress:
		var a PeerAddress
		err = spec.DecodeFields(n, "peerAddress",
			spec.Bind(0, "fabricIndex", true, &a.FabricIndex, spec.DecodeUint[datatype.FabricIndex](8)),
			spec.Bind(1, "nodeId", true, &a.NodeID, spec.DecodeUint[datatype.NodeID](64)))
		r.PeerAddress = &a
	case recRetiredCATs:
		// A record stored before the db021da0 lift: the field is ignored.
	case recAddresses:
		r.Addresses, err = spec.DecodeList(decodeNetworkAddress)(n)
		if r.Addresses == nil {
			r.Addresses = []NetworkAddress{}
		}
	case recDiscoveredAt:
		millis(&r.DiscoveredAt)
	case recCommissionedAt:
		millis(&r.CommissionedAt)
	case recFabricIndexOnPeer:
		r.FabricIndexOnPeer, err = spec.DecodeUint[datatype.FabricIndex](8)(n)
	case recTTL:
		var s uint64
		s, err = spec.DecodeUint[uint64](32)(n)
		r.TTL = time.Duration(s) * time.Second //nolint:gosec // 32 bits of seconds
	case recDiscriminator:
		r.Discriminator, err = decodePtr(n, spec.DecodeUint[uint16](16))
	case recCommissioningMode:
		r.CommissioningMode, err = spec.DecodeUint[uint8](8)(n)
	case recVendorID:
		r.VendorID, err = decodePtr(n, spec.DecodeUint[datatype.VendorID](16))
	case recProductID:
		r.ProductID, err = decodePtr(n, spec.DecodeUint[uint16](16))
	case recDeviceType:
		r.DeviceType, err = decodePtr(n, spec.DecodeUint[datatype.DeviceTypeID](32))
	case recAttestedProduct:
		var (
			vid datatype.VendorID
			pid uint16
		)
		err = spec.DecodeFields(n, "attestedProduct",
			spec.Bind(0, "vendorId", true, &vid, spec.DecodeUint[datatype.VendorID](16)),
			spec.Bind(1, "productId", true, &pid, spec.DecodeUint[uint16](16)))
		if err == nil {
			r.AttestedVendorID, r.AttestedProductID = &vid, &pid
		}
	case recTCPUnsupported, recLeaving, recCommissioning:
		err = r.decodeFlag(id, n)
	case recPairingHint:
		r.PairingHint, err = decodePtr(n, spec.DecodeUint[uint32](32))
	case recAdvertisedIntervals:
		var ai AdvertisedIntervals
		err = spec.DecodeFields(n, "advertisedIntervals",
			spec.Bind(1, "idleInterval", false, &ai.IdleInterval, spec.DecodeOptional(decodeMillis)),
			spec.Bind(2, "activeInterval", false, &ai.ActiveInterval, spec.DecodeOptional(decodeMillis)),
			spec.Bind(3, "activeThreshold", false, &ai.ActiveThreshold, spec.DecodeOptional(decodeMillis)))
		r.AdvertisedIntervals = &ai
	case recTCPSupport:
		var v uint8
		v, err = spec.DecodeUint[uint8](8)(n)
		r.TCPSupport = &SupportedTransports{TCPClient: v&(1<<1) != 0, TCPServer: v&(1<<2) != 0}
	case recLongIdleTimeOperatingMode:
		r.LongIdleTimeOperatingMode, err = decodePtr(n, spec.DecodeBool)
	}
	return err
}

// decodeFlag reads a field that is stored only while it is true.
func (r *Record) decodeFlag(id uint32, n spec.Node) error {
	v, err := spec.DecodeBool(n)
	switch id {
	case recLeaving:
		r.leaving = v
	case recCommissioning:
		r.commissioning = v
	default:
		r.TCPUnsupported = v
	}
	return err
}

func decodePtr[T any](n spec.Node, d spec.Decoder[T]) (*T, error) {
	v, err := d(n)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func decodeNetworkAddress(n spec.Node) (NetworkAddress, error) {
	var a NetworkAddress
	var ip string
	var ttl, at *uint64
	err := spec.DecodeFields(n, "networkAddress",
		spec.Bind(0, "ip", true, &ip, spec.DecodeString),
		spec.Bind(1, "port", true, &a.Port, spec.DecodeUint[uint16](16)),
		spec.Bind(2, "ttl", false, &ttl, spec.DecodeOptional(spec.DecodeUint[uint64](32))),
		spec.Bind(3, "discoveredAt", false, &at, spec.DecodeOptional(spec.DecodeUint[uint64](64))))
	if err != nil {
		return a, err
	}
	if a.IP, err = netip.ParseAddr(ip); err != nil {
		return a, err
	}
	if ttl != nil {
		a.TTL = time.Duration(*ttl) * time.Second //nolint:gosec // 32 bits of seconds
	}
	if at != nil {
		a.DiscoveredAt = time.UnixMilli(int64(*at)) //nolint:gosec // stored by encode
	}
	return a, nil
}

func decodeSessionParameters(b []byte) (SessionParameters, error) {
	dec := tlv.NewDecoder(b)
	el, err := dec.Next()
	if err != nil {
		return SessionParameters{}, err
	}
	if el.Type != tlv.TypeStructure {
		return SessionParameters{}, fmt.Errorf("client: session parameters: %v, want a structure", el.Type)
	}
	return sessionparams.DecodeFields(dec)
}

// applyTXT copies the discovery data into the record as matter.js
// RemoteDescriptor.toLongForm does with its short-form keys
// (behavior/system/commissioning/RemoteDescriptor.ts:230-250): the vendor
// and product only when VP is announced, 0 meaning unspecified (:230-237);
// every other key replaced, an absent one clearing what the record held
// (:239-250).
func (r *Record) applyTXT(t discovery.TXTData) {
	if t.VP != nil {
		vendor, product, _ := strings.Cut(*t.VP, "+")
		r.VendorID, r.ProductID = nonZeroID[datatype.VendorID](vendor), nonZeroID[uint16](product)
	}
	r.AdvertisedIntervals = advertisable(AdvertisedIntervals{IdleInterval: t.SII, ActiveInterval: t.SAI, ActiveThreshold: t.SAT})
	r.DeviceType = clonePtr(t.DT)
	r.DeviceName = deref(t.DN)
	r.RotatingIdentifier = deref(t.RI)
	r.PairingHint = clonePtr(t.PH)
	r.PairingInstructions = deref(t.PI)
	r.TCPSupport = clonePtr(t.T)
	r.LongIdleTimeOperatingMode = nil
	if t.ICD != nil {
		v := *t.ICD == 1
		r.LongIdleTimeOperatingMode = &v
	}
}

// txt is the record's discovery data in short form —
// RemoteDescriptor.fromLongForm's TXT keys (RemoteDescriptor.ts:91-143).
func (r Record) txt() discovery.TXTData {
	var t discovery.TXTData
	if r.VendorID != nil {
		vp := strconv.Itoa(int(*r.VendorID))
		if r.ProductID != nil {
			vp += "+" + strconv.Itoa(int(*r.ProductID))
		}
		t.VP = &vp
	}
	t.DT = clonePtr(r.DeviceType)
	t.DN = strPtr(r.DeviceName)
	t.RI = strPtr(r.RotatingIdentifier)
	if r.PairingHint != nil {
		t.PH = clonePtr(r.PairingHint)
		t.PI = strPtr(r.PairingInstructions)
	}
	if r.AdvertisedIntervals != nil {
		if ai := advertisable(*r.AdvertisedIntervals); ai != nil {
			t.SII, t.SAI, t.SAT = ai.IdleInterval, ai.ActiveInterval, ai.ActiveThreshold
		}
	}
	t.T = clonePtr(r.TCPSupport)
	if r.LongIdleTimeOperatingMode != nil {
		var icd uint8
		if *r.LongIdleTimeOperatingMode {
			icd = 1
		}
		t.ICD = &icd
	}
	return t
}

// The bounds of an interval DNS-SD advertises (Core § 4.3.4): matter.js
// SessionIntervals.maxAdvertisedInterval (one hour) for SII and SAI,
// maxActiveThreshold (65535 ms) for SAT (SessionIntervals.ts:57, :63).
const (
	maxAdvertisedInterval = time.Hour
	maxActiveThreshold    = 65535 * time.Millisecond
)

// advertisable are the intervals of ai a DNS-SD record has a form for, nil
// when that is none: SII and SAI in whole milliseconds up to an hour, SAT up
// to 65535 ms and not 0, which would read as no SAT. Mirrors matter.js
// SessionIntervals.advertisable
// (packages/protocol/src/session/SessionIntervals.ts:99-118 at 2fc8945be),
// applied into the long form and out of it (RemoteDescriptor.ts:119,
// RemoteDescriptor.ts:239-243).
func advertisable(ai AdvertisedIntervals) *AdvertisedIntervals {
	keep := func(v *time.Duration, lowest, highest time.Duration) *time.Duration {
		if v == nil || *v%time.Millisecond != 0 || *v < lowest || *v > highest {
			return nil
		}
		c := *v
		return &c
	}
	out := AdvertisedIntervals{
		IdleInterval:    keep(ai.IdleInterval, 0, maxAdvertisedInterval),
		ActiveInterval:  keep(ai.ActiveInterval, 0, maxAdvertisedInterval),
		ActiveThreshold: keep(ai.ActiveThreshold, time.Millisecond, maxActiveThreshold),
	}
	if out.IdleInterval == nil && out.ActiveInterval == nil && out.ActiveThreshold == nil {
		return nil
	}
	return &out
}

// device is the record as the commissioner's discovery data —
// RemoteDescriptor.fromLongForm (RemoteDescriptor.ts:52-165): the
// addresses, and the discriminator and commissioning mode only while the
// node is not operational (:145-162).
func (r Record) device() *Device {
	d := &Device{TXTData: r.txt(), InstanceID: r.DeviceIdentifier, Hostname: r.Hostname}
	for _, a := range r.Addresses {
		d.Addresses = append(d.Addresses, discovery.Address{IP: a.IP, Port: a.Port})
	}
	if r.PeerAddress == nil {
		if r.Discriminator != nil {
			d.D = *r.Discriminator
		}
		d.CM = r.CommissioningMode
	}
	return d
}

// applyDevice refreshes the record from a commissionable device the
// scanner found — RemoteDescriptor.toLongForm (RemoteDescriptor.ts:183-261)
// over the device: discovered now (:207-209); the TTL unknown, so it is
// [DefaultTTL] at expiry (Peers.ts:1014-1021) — as in matter.js, whose
// scanner states no TTL on a commissionable device or its addresses
// (CommissionableMdnsScanner.ts:469-495, IpService.ts:316 at 2fc8945be); the
// addresses only when there are any (RemoteDescriptor.ts:215-217), each
// discovered now; the instance id (:219-221), the host (:226-228), the TXT keys
// (applyTXT), the discriminator and commissioning mode (:252-258).
func (r *Record) applyDevice(d *Device, now time.Time) {
	r.DiscoveredAt = now
	r.TTL = 0
	if len(d.Addresses) > 0 {
		r.Addresses = make([]NetworkAddress, 0, len(d.Addresses))
		for _, a := range d.Addresses {
			r.Addresses = append(r.Addresses, NetworkAddress{IP: a.IP, Port: a.Port, DiscoveredAt: now})
		}
	}
	if d.InstanceID != "" {
		r.DeviceIdentifier = d.InstanceID
	}
	r.Hostname = d.Hostname
	r.applyTXT(d.TXTData)
	disc := d.D
	r.Discriminator = &disc
	r.CommissioningMode = d.CM
}

// applyPeer takes the peer's descriptor — CommissioningClient.#update
// (CommissioningClient.ts:846-866): the reported session parameters when
// the peer has any (:851-853); the TCP flag (:854); the discovery data as
// toLongForm takes it (:860, nothing without); the operational address as
// the one address, as matter.js does pending the TODO at :862 (:861-864).
// The CATs (:865) are not kept.
func (r *Record) applyPeer(d peer.Descriptor) {
	if d.ReportedSessionParameters != nil {
		p := *d.ReportedSessionParameters
		r.ReportedSessionParameters = &p
	}
	r.TCPUnsupported = d.TCPUnsupported
	if d.DiscoveryData != nil {
		r.applyTXT(*d.DiscoveryData)
	}
	if a := d.OperationalAddress; a != nil {
		ap := a.AddrPort()
		r.Addresses = []NetworkAddress{{IP: ap.Addr(), Port: ap.Port()}}
		// The proven host travels with the operational address; it is
		// this module's (peer.Descriptor.OperationalHost).
		r.OperationalHost = d.OperationalHost
	}
}

// knownDescriptor is the protocol peer the record describes —
// CommissioningClient.#bindPeer's addKnownPeer (CommissioningClient.ts:824-831):
// the first address as the operational one, the discovery data, the
// reported session parameters. The CATs it hands matter.js's legacy option
// are not kept: a session's CATs are the peer's NOC's (CaseClient.ts:399-404
// at 2fc8945be).
func (r Record) knownDescriptor() peer.Descriptor {
	d := peer.Descriptor{ReportedSessionParameters: clonePtr(r.ReportedSessionParameters), TCPUnsupported: r.TCPUnsupported, OperationalHost: r.OperationalHost}
	if r.PeerAddress != nil {
		d.Address = *r.PeerAddress
	}
	if len(r.Addresses) > 0 {
		d.OperationalAddress = r.Addresses[0].UDPAddr()
	}
	txt := r.txt()
	d.DiscoveryData = &txt
	return d
}

func nonZeroID[T ~uint16](s string) *T {
	v, err := strconv.ParseUint(s, 10, 16)
	if err != nil || v == 0 {
		return nil
	}
	id := T(v)
	return &id
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// addressList formats addresses for the change log.
func addressList(as []NetworkAddress) string {
	out := make([]string, 0, len(as))
	for _, a := range as {
		out = append(out, a.String())
	}
	return strings.Join(out, ", ")
}

// Record is a copy of the node's commissioning record.
func (n *Node) Record() Record {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.record.clone()
}

// PeerAddress is the node's address on our fabric: its record's, or, for
// a node that failed to load ([Node.LoadError]), the address its stored
// record names; ok is false when there is none — a node not commissioned,
// or a failed node whose stored record names no address. An address is
// not a commissioned node: ask [Node.IsCommissioned] for that.
//
// Mirrors matter.js packages/node/src/node/ClientNode.ts:388-421 at
// 2fc8945be (ClientNode.peerAddress): a loaded commissioning state is
// authoritative, set or cleared (:397-402); a state that did not load
// answers from storage (:408-418). Its cache (:404-406) answers a state
// unloaded after a load and repeats the storage answer (:412); a Node
// keeps a loaded record until Erase, and storedAddr is the stored answer.
func (n *Node) PeerAddress() (addr PeerAddress, ok bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	a := n.peerAddressLocked()
	if a == nil {
		return PeerAddress{}, false
	}
	return *a, true
}

func (n *Node) peerAddressLocked() *PeerAddress {
	if n.loadErr != nil {
		return n.storedAddr
	}
	return n.record.PeerAddress
}

// IsCommissioned reports whether the node is commissioned: it loaded and
// its record has a peer address. Mirrors matter.js
// packages/node/src/node/NodeLifecycle.ts:94-96 at 2fc8945be
// (lifecycle.isCommissioned): false at construction (:23), set by the
// initialized, commissioned and decommissioned events (:38-46), which the
// commissioning state emits, when the node's parts are ready, with whether
// it holds a peerAddress, and when the peerAddress changes
// (packages/node/src/behavior/system/commissioning/CommissioningClient.ts
// :193, :698-712, :762-771 at 2fc8945be). A node that failed to load is not
// commissioned, though [Node.PeerAddress] answers its stored address —
// PeersLoadFailureTest.ts:132-134 at 2fc8945be leaves such a peer out of
// peers.commissioned (the orphaned-fabric case).
func (n *Node) IsCommissioned() bool {
	_, ok := n.commissionedAddress()
	return ok
}

// commissionedAddress is the peer address of a commissioned node, false
// for any other ([Node.IsCommissioned]).
func (n *Node) commissionedAddress() (PeerAddress, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	if n.loadErr != nil || n.record.PeerAddress == nil {
		return PeerAddress{}, false
	}
	return *n.record.PeerAddress, true
}

// updateRecord is changeRecord with the wait for its save, within ctx. The
// change stays in effect also when the save fails, or its end was not seen:
// then the error is [ErrNotPersisted]. The write itself goes on when ctx
// ends.
func (n *Node) updateRecord(ctx context.Context, f func(r *Record)) error {
	if err := n.changeRecord(f).wait(ctx); err != nil {
		return fmt.Errorf("%w: record of node %q: %w", ErrNotPersisted, n.cfg.ID, err)
	}
	return nil
}

// noted is updateRecord for a note the store has to hold before what it is about
// begins: what the store did not take is [ErrStoreRefused], and the caller, which
// does not begin, takes the change back.
func (n *Node) noted(ctx context.Context, f func(r *Record)) error {
	return n.refused(n.changeRecord(f).wait(ctx))
}

// refused is err, of a write that comes before a change, as [ErrStoreRefused].
func (n *Node) refused(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: node %q: %w", ErrStoreRefused, n.cfg.ID, err)
}

// changeRecord changes the record under the lock and adds its save; the
// address-change lines of CommissioningClient.#operationalAddressesChanged
// (CommissioningClient.ts:725-760) are logged at Info. An erased node has no
// record: nothing changes.
func (n *Node) changeRecord(f func(r *Record)) *storeWrite {
	n.mu.Lock()
	if n.erased {
		n.mu.Unlock()
		return nil
	}
	before := n.record.Addresses
	f(&n.record)
	n.readdressedLocked()
	after := n.record.Addresses
	var addr string
	if n.record.PeerAddress != nil {
		addr = peerAddressString(*n.record.PeerAddress)
	}
	w := n.saveRecordLocked()
	n.mu.Unlock()
	switch {
	case after == nil && before != nil:
		n.log.Info("matter.controller.client.operational_address_cleared", slog.String("peer", addr))
	case after != nil && before == nil:
		n.log.Info("matter.controller.client.operational_address_set", slog.String("peer", addr), slog.String("to", addressList(after)))
	case after != nil && addressList(before) != addressList(after):
		n.log.Info("matter.controller.client.operational_address_changed", slog.String("peer", addr),
			slog.String("from", addressList(before)), slog.String("to", addressList(after)))
	}
	return w
}

// saveRecordLocked adds the write of the record. The caller holds n.mu (or
// owns n exclusively).
func (n *Node) saveRecordLocked() *storeWrite {
	values, err := n.record.encode()
	if err != nil {
		return notStored(err)
	}
	return n.entries.save(recordEntry, func(io context.Context) error {
		return n.store.SaveEntries(io, n.cfg.ID, map[store.SettingKey]entryFields{entryRecord: values})
	})
}

// warnUnsaved logs a failed save of a change no caller waits for: a
// reaction to the peer, a report or a load.
func (n *Node) warnUnsaved(err error) {
	if err != nil {
		n.log.Warn("matter.controller.client.store_write_failed", slog.Any("err", err))
	}
}

// peerAddressString formats a peer address as matter.js PeerAddress
// prints it (protocol/src/peer/PeerAddress.ts:59-62): "@<fabric index>:<node
// id>", both in hex.
func peerAddressString(a PeerAddress) string {
	return "@" + strconv.FormatUint(uint64(a.FabricIndex), 16) + ":" + strconv.FormatUint(uint64(a.NodeID), 16)
}
