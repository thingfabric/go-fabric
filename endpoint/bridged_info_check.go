// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/schema"
)

// checkBridgedInfo holds what a [Spec] that serves BridgedDeviceBasicInformation
// states of its bridged device — the stated Patch and its own VendorName —
// to the generated definition's constraint, the check a controller's write
// of the attribute meets (specserver.CheckWrite: a string's length in UTF-8
// bytes, spec.StringLength, as matter.js's constraint.ts:203-206 at
// 2fc8945be, and its codepoints against cpMax). A value
// beyond it refuses the assembly, naming the endpoint and the attribute:
// the assembler serves a stated value as stated, never cut. device.New refuses
// the same values earlier, so a device of package device never reaches this
// refusal. A part serves no BridgedDeviceBasicInformation and is not checked;
// nor is a Spec with no Source, Measurement or PowerSource, which the assembler
// refuses as one that would serve nothing.
func checkBridgedInfo(p *schema.VersionProfile, s *Spec, part bool) error {
	if !servesBridgedInfo(s, part) {
		return nil
	}
	key := "<no key>"
	if s.StableKey != nil {
		key = s.StableKey.String()
	}
	st := s.BridgedBasicInformation
	if st.VendorId != nil {
		if err := mattercore.CheckBridgedVendorID(*st.VendorId, true); err != nil {
			return fmt.Errorf("endpoint: %s: %w", key, err)
		}
	}
	if st.ProductId != nil {
		if err := mattercore.CheckBridgedProductID(*st.ProductId, true); err != nil {
			return fmt.Errorf("endpoint: %s: %w", key, err)
		}
	}
	if st.UniqueId != nil {
		if err := mattercore.CheckBridgedUniqueID(*st.UniqueId, true); err != nil {
			return fmt.Errorf("endpoint: %s: %w", key, err)
		}
	}
	values, def := st.AttributeValues(), bdbidef.Definition(p)
	if _, stated := values[bdbidef.AttrVendorName]; !stated && s.VendorName != "" {
		values[bdbidef.AttrVendorName] = s.VendorName
	}
	for _, id := range slices.Sorted(maps.Keys(values)) {
		if err := specserver.CheckWrite(def, 0, id, values[id], nil); err != nil {
			return fmt.Errorf("endpoint: %s: BridgedDeviceBasicInformation %s (0x%04X): %w",
				key, def.Attribute(id).Name, id, err)
		}
	}
	return nil
}

// ErrUniqueIDShared is the refusal of an assembly in which the UniqueID one
// bridged endpoint states ([Spec.BridgedBasicInformation]) is also another's,
// stated or derived from its StableKey: a controller tells the bridged
// devices of a node apart by it. matter.js refuses it as far as the uniqueId
// names the endpoint, which it does where the host gave the endpoint no id
// (packages/node/src/node/server/ServerEndpointInitializer.ts:86-98,
// packages/node/src/endpoint/properties/EndpointContainer.ts:150-155 at
// 2fc8945be).
var ErrUniqueIDShared = errors.New("endpoint: two bridged endpoints share a UniqueID")

// uniqueIDHolder is the bridged endpoint that serves a UniqueID: its key,
// and whether the host stated the value.
type uniqueIDHolder struct {
	key    SourceKey
	stated bool
}

// claimUniqueID enters the UniqueID s's endpoint serves into the assembly
// and refuses one that is taken ([ErrUniqueIDShared]). Two derived values are
// not compared: they are equal only for keys of one rendering, which share
// more than the UniqueID.
func (r *assemblyRun) claimUniqueID(salt [16]byte, s *Spec) error {
	stated := s.BridgedBasicInformation.UniqueId
	uid := s.UniqueID(salt)
	if held, taken := r.uniqueIDs[uid]; taken && (held.stated || stated != nil) {
		return fmt.Errorf("%w: %s and %s: %q", ErrUniqueIDShared, held.key, s.StableKey, uid)
	}
	r.uniqueIDs[uid] = uniqueIDHolder{key: s.StableKey, stated: stated != nil}
	return nil
}

// servesBridgedInfo reports whether the endpoint s assembles to serves
// BridgedDeviceBasicInformation: a bridged endpoint, not a part, with a
// cluster surface of its own (ClusterServers mounts the server after the
// source's, the measurement's or the battery's servers, and serves nothing
// without any of them).
func servesBridgedInfo(s *Spec, part bool) bool {
	return !part && (s.Source != nil || s.Measurement != nil || s.PowerSource != nil)
}

// checkIdentifyType refuses a [Spec.IdentifyType] outside
// IdentifyTypeEnum, naming the endpoint: the Identify server would not
// serve it (cluster/core NewIdentify). device.New refuses the same value
// earlier.
func checkIdentifyType(s *Spec) error {
	if s.IdentifyType <= identifydef.IdentifyTypeActuator {
		return nil
	}
	return fmt.Errorf("endpoint: %s: IdentifyType %d is not an IdentifyTypeEnum value", keyName(s), s.IdentifyType)
}

// checkTags refuses [Spec.Tags] the endpoint's Descriptor would not serve
// (cluster/core CheckTagList), naming the endpoint. device.New refuses them
// earlier.
func checkTags(s *Spec) error {
	if err := mattercore.CheckTagList(s.Tags); err != nil {
		return fmt.Errorf("endpoint: %s: %w", keyName(s), err)
	}
	return nil
}

// keyName is s's stable key for an error.
func keyName(s *Spec) string {
	if s.StableKey == nil {
		return "<no key>"
	}
	return s.StableKey.String()
}
