// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"errors"
	"fmt"

	mattercore "thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	gkmdef "thingfabric.dev/go-fabric/cluster/spec/groupkeymanagement"
	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/cluster/wire"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// attributeValueReader is the [im.AttributeValueReader] the bridge
// plugs into [im.UnmarshalWriteRequestTLV]. It dispatches on
// (path.Cluster, path.Attribute) and converts the TLV element tree
// into the cluster-native Go value the cluster server expects in
// [contract.ClusterServer.MatterWrite].
//
// Observed with Apple Home (docs/matter-ecosystem-observations.md): after
// CommissioningComplete it writes `AccessControl.ACL` (cluster 0x001F,
// attribute 0x0000) to add its HomePod / Apple TV controllers as Administer
// subjects. Without this decoder the value does not reach the AccessControl
// cluster server and no WriteResponse is sent; the write timed out after 10 s
// and the fabric was removed with RemoveFabric.
//
// A list or a struct decodes by the attribute's registered definition
// ([definedValue]), as matter.js decodes each value with the attribute's own
// TlvSchema (packages/protocol/src/action/server/AttributeWriteResponse.ts:436,
// :455, #decodeWithSchema :477 at effbe2151). One without a decoder — a
// read-only list such as OperationalCredentials.TrustedRootCertificates — is
// read through and refused by the dispatcher or as undecodable.
//
// A list-append write (null ListIndex) carries one entry; its value is a
// one-element list for the dispatcher to append (endpoint.TopologyDispatcher.Write).
// A controller writes a list too large for one message as a replace followed by
// such appends (Matter §10.6.4.3.1).
func attributeValueReader(path im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	if path.Cluster == otadef.ClusterID && path.Attribute == otadef.AttrDefaultOtaProviders && el.IsContainer {
		// Its own decoder: it takes an entry without its FabricIndex, and
		// answers a wrong type CONSTRAINT_ERROR.
		v, err := mattercore.DecodeDefaultOTAProvidersWrite(dec, el, path.ListAppend)
		return im.AttributeValue{Value: v}, err
	}
	if v, ok, err := definedValue(path, el, dec); ok {
		return v, err
	}
	if path.ListAppend {
		v, err := primitiveAttributeValue(el, dec)
		if err != nil || im.IsUndecodable(v) {
			return v, err
		}
		return im.AttributeValue{Value: []any{v.Value}}, nil
	}
	if v, over := overlongBeforeIS1(path, el); over {
		return v, nil
	}
	if wrong := scalarOfAnotherType(path, el); wrong != nil {
		// A value, not a decode error: the interaction ends where it
		// would be written (im.UndecodableValue).
		return im.AttributeValue{Value: im.UndecodableValue{Err: wrong}}, nil //nolint:nilerr // the refusal travels as the value
	}
	return primitiveAttributeValue(el, dec)
}

// scalarOfAnotherType is the refusal of a scalar written with another TLV
// type than its attribute's — a string, a boolean, a float or a signed
// integer to an unsigned attribute, and the reverse — by the attribute's
// definition and the strict decoders (class [spec.ErrWrongType]); nil for
// a value of the right type (its range is the definition's check on the
// path), a null to a nullable attribute ([nullToNonNullableScalar]), a container (decoded above or
// refused by [primitiveAttributeValue]) and an attribute no registered
// definition types. matter.js decodes a written value strictly — the
// integer relaxation is the client's alone — and throws for another type,
// which ends the write interaction (owner decision 161; TlvNumber.ts:124-131,
// TlvString.ts:67, TlvBoolean.ts:23 at effbe2151, fable-read-6a-gate re-read §2).
func scalarOfAnotherType(path im.ConcreteAttributePath, el tlv.Element) error {
	if el.IsContainer {
		return nil
	}
	def := spec.Lookup(path.Cluster)
	if def == nil {
		return nil
	}
	a := def.Attribute(path.Attribute)
	if a == nil {
		return nil
	}
	if el.IsNull {
		return nullToNonNullableScalar(def, a)
	}
	n := spec.Node{El: el}
	var err error
	switch a.Type.Kind {
	case spec.KindBool:
		_, err = spec.DecodeBool(n)
	case spec.KindUint, spec.KindEnum, spec.KindBitmap:
		_, err = spec.DecodeUint[uint64](64)(n)
	case spec.KindInt:
		_, err = spec.DecodeInt[int64](64)(n)
	case spec.KindFloat32, spec.KindFloat64:
		_, err = spec.DecodeFloat64(n)
	case spec.KindString:
		_, err = spec.DecodeString(n)
	case spec.KindBytes:
		_, err = spec.DecodeBytes(n)
	default:
		return nil
	}
	if errors.Is(err, spec.ErrWrongType) {
		return fmt.Errorf("%s.%s: %w", def.Name, a.Name, err)
	}
	return nil
}

// nullToNonNullableScalar is the refusal of a null written to a scalar
// attribute that is not nullable (owner decision 170, R4-1): matter.js
// decodes the write with the attribute's TLV schema, which is nullable
// only when the attribute is (packages/types/src/tlv/TlvOfModel.ts:234-236,
// :242-244 at effbe2151), and its number, boolean and string codecs throw
// on another TLV type (TlvNumber.ts:124-131, TlvBoolean.ts:22-23,
// TlvString.ts:66-67) before any validation — a throw that is no status
// ends the write interaction with FAILURE
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:436,
// :463-471; fable-6a-w3 H3). It was answered CONSTRAINT_ERROR on its
// path. A null to a nullable attribute, and to a list or a struct, is the
// definition's check on the path.
func nullToNonNullableScalar(def *spec.Cluster, a *spec.Attribute) error {
	if a.Quality.Nullable {
		return nil
	}
	switch a.Type.Kind {
	case spec.KindBool, spec.KindUint, spec.KindEnum, spec.KindBitmap, spec.KindInt,
		spec.KindFloat32, spec.KindFloat64, spec.KindString, spec.KindBytes:
		return fmt.Errorf("%s.%s: null to an attribute that is not nullable: %w", def.Name, a.Name, spec.ErrWrongType)
	case spec.KindAny, spec.KindStruct, spec.KindList:
		// A list or a struct: the definition's check on the path.
	}
	return nil
}

// overlongBeforeIS1 refuses a character string the decoder cut at its
// first IS1 when the string as it arrived exceeds the attribute's maximum
// length: matter.js decodes a write with the attribute's TlvString, which
// checks the string's UTF-8 byte length (`byteLengthOf(value) >
// this.maxLength`) before it slices at the IS1
// (packages/types/src/tlv/TlvString.ts:66-79, the check :72-73, at
// effbe2151) and answers the
// ValidationOutOfBoundsError CONSTRAINT_ERROR. The value is an
// [undecodedValue], which the server's write check answers
// CONSTRAINT_ERROR. Attributes of a cluster no registered definition
// describes, and strings that fit, pass through truncated.
func overlongBeforeIS1(path im.ConcreteAttributePath, el tlv.Element) (im.AttributeValue, bool) {
	if el.RawLength == 0 || el.Type < tlv.TypeUTF8Str1 || el.Type > tlv.TypeUTF8Str8 {
		return im.AttributeValue{}, false
	}
	def := spec.Lookup(path.Cluster)
	if def == nil {
		return im.AttributeValue{}, false
	}
	a := def.Attribute(path.Attribute)
	if a == nil || !a.Constraint.Max.IsInt() || int64(el.RawLength) <= a.Constraint.Max.Int {
		return im.AttributeValue{}, false
	}
	return im.AttributeValue{Value: undecodedValue{fmt.Errorf("bridge: %s: %s is %d long before its IS1, max %d",
		def.Name, a.Name, el.RawLength, a.Constraint.Max.Int)}}, true
}

// undecodedValue stands in for a write value of the attribute's type its
// generated decoder refused for another reason than the type — a label
// longer than its "max 16", a struct missing a mandatory field. It is
// neither a list nor a struct with the attribute's fields, so the
// definition's check answers it CONSTRAINT_ERROR on its path
// (specserver.CheckWrite, specserver.Elements.ValidateWrite), and the rest of the
// write request goes on. A value of another type than the attribute's is
// an [im.UndecodableValue] instead ([refusedValue], owner decision 161):
// matter.js AttributeWriteResponse.ts:436, :455, :463-470 and
// InteractionMessenger.ts:439-473: a value the attribute's schema cannot
// decode (TlvNumber.ts:124-131, TlvObject.ts:205-207) is not a per-path
// status; the write interaction is answered StatusResponse FAILURE.
type undecodedValue struct{ err error }

// refusedValue is the write value of a decode the definition refused. An
// element of another type than the attribute's — a list element that is
// not a structure, a string where a number belongs: the decoder's refusals
// of class [spec.ErrWrongType] — is an [im.UndecodableValue], which ends the write
// interaction with FAILURE (owner decision 161, R2-P6-wire-1703). Every
// other refusal — a value outside its constraint, a struct missing a
// mandatory field (node:TestUserLabelServerParity pins CONSTRAINT_ERROR
// for it), a string that is not UTF-8 — is an [undecodedValue], answered
// CONSTRAINT_ERROR on its path.
func refusedValue(def *spec.Cluster, err error) any {
	if errors.Is(err, spec.ErrWrongType) {
		return im.UndecodableValue{Err: fmt.Errorf("%s: %w", def.Name, err)}
	}
	return undecodedValue{err}
}

// definedValue decodes a structured value, or the entry of a list-append write,
// with the attribute's generated decoder; ok is false, and nothing is read, for
// a scalar, for a null entry, and for an attribute no registered definition
// decodes so.
//
// An entry goes through the decoder of the whole list as its only element, so
// it comes out in the type a replace of the list stored, which the dispatcher's
// append requires, and an entry the list's entry type refuses is refused — a
// scalar in a list of structures as another type, which ends the write
// interaction (owner decision 161). matter.js decodes an ADD with the list
// schema's elementSchema and pushes it
// (packages/protocol/src/action/server/AttributeWriteResponse.ts:446-460 at
// effbe2151); the schema's error is no status and is rethrown (:463-471).
func definedValue(path im.ConcreteAttributePath, el tlv.Element, dec *tlv.Decoder) (v im.AttributeValue, ok bool, err error) {
	def := spec.Lookup(path.Cluster)
	if def == nil || el.IsNull || !el.IsContainer && !path.ListAppend {
		return v, false, nil
	}
	attr := def.Attribute(path.Attribute)
	if attr == nil || attr.Decode == nil || path.ListAppend && attr.Type.Kind != spec.KindList {
		return v, false, nil
	}
	n := spec.Node{El: el}
	if el.IsContainer {
		n, err = spec.ReadContainer(dec, el)
		if errors.Is(err, spec.ErrArrayElementTag) {
			// A value its schema does not decode, read through to its end:
			// undecodable, the write interaction ends with FAILURE (owner
			// decision 161), as matter.js's TlvArray throws for an array
			// element with a tag (packages/types/src/tlv/TlvArray.ts:78 at
			// effbe2151, the class of G3).
			return im.AttributeValue{Value: im.UndecodableValue{Err: fmt.Errorf("%s: %w", def.Name, err)}}, true, nil
		}
		if err != nil {
			return v, true, fmt.Errorf("%s: %w", def.Name, err)
		}
	}
	if path.ListAppend {
		n = spec.Node{El: tlv.Element{Type: tlv.TypeArray, IsContainer: true}, Children: []spec.Node{n}}
	}
	if attr.Access.Fabric == spec.FabricScoped {
		stampFabricPlaceholder(&n)
	}
	decoded, refused := attr.Decode(n)
	if refused != nil {
		return im.AttributeValue{Value: refusedValue(def, refused)}, true, nil
	}
	return im.AttributeValue{Value: plainList(decoded)}, true, nil
}

// plainList is a decoded list as the cluster/core servers hold it: AccessControl
// its entries and extensions, GroupKeyManagement its GroupKeyMap and Binding its
// targets take and return a plain slice, and an append needs the type of the
// server's own list. Any other value stays as it was decoded.
func plainList(v any) any {
	switch l := v.(type) {
	case spec.List[acldef.AccessControlEntryStruct]:
		return []acldef.AccessControlEntryStruct(l)
	case spec.List[acldef.AccessControlExtensionStruct]:
		return []acldef.AccessControlExtensionStruct(l)
	case spec.List[gkmdef.GroupKeyMapStruct]:
		return []gkmdef.GroupKeyMapStruct(l)
	case spec.List[bindingdef.TargetStruct]:
		return []bindingdef.TargetStruct(l)
	}
	return v
}

// primitiveAttributeValue extracts a primitive Go value from a
// non-container TLV element. A container is drained and answered with an
// [undecodedValue]: without a cluster-aware decoder the bridge cannot
// surface its structure, and a value that is neither null nor anything
// was a written null to the dispatcher — a structure written to a
// nullable scalar cleared it with Success (R2-P6-wire-0442). The write
// interaction ends there with FAILURE ([im.UndecodableValue], owner
// decision 161).
func primitiveAttributeValue(el tlv.Element, dec *tlv.Decoder) (im.AttributeValue, error) {
	if el.IsNull {
		return im.AttributeValue{IsNull: true}, nil
	}
	if el.IsContainer {
		if err := wire.DrainContainer(dec); err != nil {
			return im.AttributeValue{}, err
		}
		return im.AttributeValue{Value: im.UndecodableValue{Err: fmt.Errorf("bridge: a %s written where the attribute has no structured decoder", containerKind(el))}}, nil
	}
	switch el.Type {
	case tlv.TypeBoolTrue:
		return im.AttributeValue{Value: true}, nil
	case tlv.TypeBoolFalse:
		return im.AttributeValue{Value: false}, nil
	case tlv.TypeUTF8Str1, tlv.TypeUTF8Str2, tlv.TypeUTF8Str4, tlv.TypeUTF8Str8:
		// UTF-8 strings are decoded into el.String (octet strings use
		// el.Octets); reading el.Octets here dropped every UTF-8 attribute
		// write — e.g. a NodeLabel — to the empty string.
		return im.AttributeValue{Value: el.String}, nil
	case tlv.TypeOctetStr1, tlv.TypeOctetStr2, tlv.TypeOctetStr4, tlv.TypeOctetStr8:
		return im.AttributeValue{Value: append([]byte(nil), el.Octets...)}, nil
	case tlv.TypeSignedInt1, tlv.TypeSignedInt2, tlv.TypeSignedInt4, tlv.TypeSignedInt8:
		// Signed integers carry their sign-extended value in el.Int.
		// Returning el.Uint (the old fall-through) dropped every signed
		// attribute write — e.g. a Thermostat setpoint — to 0, because the
		// decoder only fills el.Int for signed types. The cluster server
		// narrows int64 to its native width.
		return im.AttributeValue{Value: el.Int}, nil
	case tlv.TypeFloat4, tlv.TypeFloat8:
		return im.AttributeValue{Value: el.Float}, nil
	default:
		// Unsigned integers / enums surface as uint64; the cluster server
		// narrows to its native width (e.g. enum8 SystemMode → uint8).
		return im.AttributeValue{Value: el.Uint}, nil
	}
}

// stampFabricPlaceholder sets the FabricIndex field (context tag 254) of
// every struct in a fabric-scoped list write to 1 before the generated
// decoder judges it. A writer's fabric index is noise the server replaces
// with the accessing fabric — matter.js AttributeWriteResponse.ts:477-484
// (#decodeWithSchema injects it into the decoded value) — but the
// generated decoder requires 1..254, so a client that encodes 0 (the
// generated encoders do) would be refused at the codec.
func stampFabricPlaceholder(n *spec.Node) {
	fabricTag := tlv.ContextTag(254)
	placeholder := spec.Node{El: tlv.Element{Tag: fabricTag, Type: tlv.TypeUnsignedInt1, Uint: 1}}
	for i := range n.Children {
		entry := &n.Children[i]
		if !entry.El.IsContainer {
			continue
		}
		found := false
		for j := range entry.Children {
			if entry.Children[j].El.Tag == fabricTag {
				entry.Children[j] = placeholder
				found = true
			}
		}
		if !found {
			entry.Children = append(entry.Children, placeholder)
		}
	}
}

// containerKind names el's container type for an error text.
func containerKind(el tlv.Element) string {
	switch el.Type {
	case tlv.TypeStructure:
		return "structure"
	case tlv.TypeArray:
		return "array"
	default:
		return "list"
	}
}
