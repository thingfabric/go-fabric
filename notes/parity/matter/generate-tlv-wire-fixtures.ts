// Writes tlv/testdata/tlv-wire-fixtures.json, whole: the bytes the go-fabric
// TLV encoder is held to (tlv/parity_matterjs_test.go). README.md has the
// command.
//
// Each fixture names a call of the Go encoder and the bytes matter.js's
// TlvCodec (writeTag, writePrimitive) writes for the same element. The element
// width is given here, as matter.js's codec takes it from its caller; the Go
// encoder chooses it by the call the description names.
//
// Plain JavaScript in a .ts file, as its neighbours, so a Node without type
// stripping runs it too.
const path = require("path");

const matterJsRoot = process.env.MATTERJS_DIR ?? path.resolve(__dirname, "../../../../matter.js");
const { TlvType, TlvByteArrayWriter } = require(path.join(matterJsRoot, "node_modules/@matter/types/dist/cjs/tlv/index.js"));

const ANON = {};
const ctx = id => ({ id });

const toHex = b => Array.from(b, x => x.toString(16).padStart(2, "0")).join("");

// The length code of a width in bytes (TlvLength).
const lengthOf = width => ({ 1: 0, 2: 1, 4: 2, 8: 3 })[width];

function encode(typeLength, tag, value) {
    const writer = new TlvByteArrayWriter();
    writer.writeTag(typeLength, tag);
    // Null, Boolean and the containers are whole in their control byte.
    if (value !== undefined) {
        writer.writePrimitive(typeLength, value);
    }
    return toHex(writer.toByteArray());
}

const sized = type => (width, tag, value) =>
    encode({ type, length: lengthOf(width) }, tag, value);
const uint = sized(TlvType.UnsignedInt);
const int = sized(TlvType.SignedInt);
const float = sized(TlvType.Float);
const utf8 = sized(TlvType.Utf8String);
const octets = (width, tag, value) =>
    sized(TlvType.ByteString)(width, tag, new Uint8Array(value));
const container = (type, content = "") =>
    encode({ type }, ANON) + content + encode({ type: TlvType.EndOfContainer }, ANON);

// The two implicit_* fixtures are written by hand: matter.js's writeTag has no
// branch for the implicit-profile tag controls.
// [label, description, bytesHex]
const fixtures = [
    [
        "uint_anon_0",
        "PutUint(AnonymousTag, 0) → TypeUnsignedInt1, control=0x04, payload=00",
        uint(1, ANON, 0),
    ],
    [
        "uint_anon_255",
        "PutUint(AnonymousTag, 0xFF) → TypeUnsignedInt1, control=0x04, payload=FF",
        uint(1, ANON, 0xff),
    ],
    [
        "uint_anon_256",
        "PutUint(AnonymousTag, 0x0100) → TypeUnsignedInt2, control=0x05, payload=00 01 (LE)",
        uint(2, ANON, 0x0100),
    ],
    [
        "uint_anon_65535",
        "PutUint(AnonymousTag, 0xFFFF) → TypeUnsignedInt2, control=0x05, payload=FF FF",
        uint(2, ANON, 0xffff),
    ],
    [
        "uint_anon_65536",
        "PutUint(AnonymousTag, 0x10000) → TypeUnsignedInt4, control=0x06, payload=00 00 01 00 (LE)",
        uint(4, ANON, 0x10000),
    ],
    [
        "uint_anon_specversion",
        "PutUint(AnonymousTag, 0x01050100) — Matter SpecificationVersion field",
        uint(4, ANON, 0x01050100),
    ],
    [
        "uint_anon_max32",
        "PutUint(AnonymousTag, 0xFFFFFFFF) → TypeUnsignedInt4 boundary",
        uint(4, ANON, 0xffffffff),
    ],
    [
        "uint64_anon_2_to_32",
        "PutUint64(AnonymousTag, 4294967296) → TypeUnsignedInt8 — least value that needs 8 bytes",
        uint(8, ANON, 0x100000000n),
    ],
    [
        "uint16_explicit_1",
        "PutUint16(AnonymousTag, 1) — explicit 2-byte width regardless of magnitude",
        uint(2, ANON, 1),
    ],
    [
        "uint32_explicit_1",
        "PutUint32(AnonymousTag, 1) — explicit 4-byte width regardless of magnitude",
        uint(4, ANON, 1),
    ],
    [
        "uint64_explicit_1",
        "PutUint64(AnonymousTag, 1) — smallest-fit encoding: value 1 fits in 1 byte (TypeUnsignedInt1). Mirrors matter.js TlvCodec.ts:encodeUnsignedInt magnitude-driven width selection.",
        uint(1, ANON, 1),
    ],
    [
        "int_anon_minus1",
        "PutInt(AnonymousTag, -1) → TypeSignedInt1, payload=FF (two's complement)",
        int(1, ANON, -1),
    ],
    [
        "int_anon_minus128",
        "PutInt(AnonymousTag, -128) → TypeSignedInt1, payload=80",
        int(1, ANON, -128),
    ],
    [
        "int_anon_minus129",
        "PutInt(AnonymousTag, -129) → TypeSignedInt2",
        int(2, ANON, -129),
    ],
    [
        "bool_anon_true",
        "PutBool(AnonymousTag, true) → control=0x09",
        encode({ type: TlvType.Boolean, value: true }, ANON),
    ],
    [
        "bool_anon_false",
        "PutBool(AnonymousTag, false) → control=0x08",
        encode({ type: TlvType.Boolean, value: false }, ANON),
    ],
    [
        "null_anon",
        "PutNull(AnonymousTag) → TypeNull, control=0x14",
        encode({ type: TlvType.Null }, ANON),
    ],
    [
        "utf8_anon_empty",
        "PutUTF8(AnonymousTag, '') → length-prefixed empty string, control=0x0C 00",
        utf8(1, ANON, ""),
    ],
    [
        "utf8_anon_go-fabric",
        "PutUTF8(AnonymousTag, 'go-fabric')",
        utf8(1, ANON, "go-fabric"),
    ],
    [
        "octets_anon_empty",
        "PutOctets(AnonymousTag, []) → empty length-prefixed octet string",
        octets(1, ANON, []),
    ],
    [
        "octets_anon_3bytes",
        "PutOctets(AnonymousTag, 0x010203)",
        octets(1, ANON, [1, 2, 3]),
    ],
    [
        "uint_ctx0_1",
        "PutUint(ContextTag(0), 1) — single-octet context tag, payload=01",
        uint(1, ctx(0), 1),
    ],
    [
        "uint_ctx7_42",
        "PutUint(ContextTag(7), 42) — single-octet context tag form",
        uint(1, ctx(7), 42),
    ],
    [
        "int16_explicit_minus1",
        "PutInt16(AnonymousTag, -1) → TypeSignedInt2, control=0x01, payload=FFFF (LE two's-complement)",
        int(2, ANON, -1),
    ],
    [
        "int32_explicit_minus1",
        "PutInt32(AnonymousTag, -1) → TypeSignedInt4, control=0x02, payload=FFFFFFFF (LE two's-complement)",
        int(4, ANON, -1),
    ],
    [
        "int64_explicit_minus1",
        "PutInt64(AnonymousTag, -1) → TypeSignedInt8, control=0x03, payload=FFFFFFFFFFFFFFFF (LE two's-complement)",
        int(8, ANON, -1n),
    ],
    [
        "float32_anon_1",
        "PutFloat32(AnonymousTag, 1.0) → TypeFloat4, control=0x0A, IEEE-754 LE 0x3F800000",
        float(4, ANON, 1),
    ],
    [
        "float64_anon_1",
        "PutFloat64(AnonymousTag, 1.0) → TypeFloat8, control=0x0B, IEEE-754 LE 0x3FF0000000000000",
        float(8, ANON, 1),
    ],
    [
        "struct_empty",
        "StartStruct(AnonymousTag) + EndContainer → TypeStructure(0x15) + TypeEndContainer(0x18)",
        container(TlvType.Structure),
    ],
    [
        "array_one_anon_uint8",
        "StartArray(AnonymousTag) + PutUint(AnonymousTag, 42) + EndContainer → 0x16 0x04 0x2A 0x18",
        container(TlvType.Array, uint(1, ANON, 42)),
    ],
    [
        "list_empty",
        "StartList(AnonymousTag) + EndContainer → TypeList(0x17) + TypeEndContainer(0x18)",
        container(TlvType.List),
    ],
    [
        "common_tag_0001_uint8_42",
        "PutUint(CommonTag(0x0001), 42) → TagKindCommonProfile2(2), control=0x44, tag=0100 (LE uint16), value=2A",
        uint(1, { profile: 0, id: 1 }, 42),
    ],
    [
        "null_ctx0",
        "PutNull(ContextTag(0)) → TypeNull(0x14) with context tag 0: control=0x34, tag=0x00",
        encode({ type: TlvType.Null }, ctx(0)),
    ],
    [
        "decoder_roundtrip_uint_ctx1",
        "PutUint(ContextTag(1), 0xFF) encode then decode roundtrip — control=0x24, tag=01, value=FF",
        uint(1, ctx(1), 0xff),
    ],
    [
        "decoder_roundtrip_int16_ctx2",
        "PutInt16(ContextTag(2), -100) → control=0x21, tag=02, value=9cff (LE two's-complement of -100)",
        int(2, ctx(2), -100),
    ],
    [
        "fq6_profile_12345678_id_abcd_uint8_42",
        "FullyQualifiedTag(profile=0x12345678,id=0xABCD) PutUint(_, 42) → control=0xC4, profile uint32 LE + id uint16 LE — verified against matter.js TlvCodec.writeTag (FullyQualified48)",
        uint(1, { profile: 0x12345678, id: 0xabcd }, 42),
    ],
    [
        "fq8_profile_12345678_id_deadbeef_uint8_42",
        "FullyQualifiedTag(profile=0x12345678,id=0xDEADBEEF) PutUint(_, 42) → control=0xE4, profile uint32 LE + id uint32 LE — verified against matter.js TlvCodec.writeTag (FullyQualified64)",
        uint(1, { profile: 0x12345678, id: 0xdeadbeef }, 42),
    ],
    [
        "implicit2_id_1234_uint8_42",
        "ImplicitTag(0x1234) PutUint(_, 42) → control=0x84, id uint16 LE (0x1234), value 0x2A. matter.js encoder does not emit (TlvCodec.writeTag has no ImplicitProfile branch); spec-derived bytes per Matter Core §A.7.2.",
        "8434122a",
    ],
    [
        "implicit4_id_12345678_uint8_42",
        "ImplicitTag(0x12345678) PutUint(_, 42) → control=0xA4, id uint32 LE (0x12345678), value 0x2A. matter.js encoder does not emit (TlvCodec.writeTag has no ImplicitProfile branch); spec-derived bytes per Matter Core §A.7.2.",
        "a4785634122a",
    ],
    [
        "utf8_anon_len300",
        "PutUTF8(AnonymousTag, 'a' x 300) — exercises the 2-byte-length prefix (TypeUtf8Str2, control 0x0D), length 300 = 0x012C LE, body 300 'a' bytes. Verified against matter.js TlvCodec.",
        utf8(2, ANON, "a".repeat(300)),
    ],
    [
        "uint8_ctx0_FF_nullable_sentinel",
        "PutUint(ContextTag(0), 0xFF) — locks the matter.js encoding for the uint8 nullable sentinel (the value chosen by Matter as 'null' for nullable uint8 attributes). control=0x24, tag=0x00, value=0xFF.",
        uint(1, ctx(0), 0xff),
    ],
    [
        "uint16_ctx0_FFFF_nullable_sentinel",
        "PutUint(ContextTag(0), 0xFFFF) — locks the matter.js encoding for the uint16 nullable sentinel. control=0x25, tag=0x00, value=FF FF.",
        uint(2, ctx(0), 0xffff),
    ],
    [
        "float32_ctx0_1",
        "PutFloat32(ContextTag(0), 1.0) — locks float32 with a context tag. control=(TagKindContext<<5)|TypeFloat4=0x2A, tag=0x00, IEEE-754 LE 0x3F800000. Mirrors matter.js TlvCodec.writeTag ContextTag + writeFloat.",
        float(4, ctx(0), 1),
    ],
    [
        "float64_ctx1_1",
        "PutFloat64(ContextTag(1), 1.0) — locks float64 with a context tag. control=(TagKindContext<<5)|TypeFloat8=0x2B, tag=0x01, IEEE-754 LE 0x3FF0000000000000. Mirrors matter.js TlvCodec.writeTag ContextTag + writeDouble.",
        float(8, ctx(1), 1),
    ],
    [
        "int_anon_0",
        "PutInt(AnonymousTag, 0) — int8 auto-width, smallest signed magnitude. control=TypeSignedInt1=0x00, payload=0x00.",
        int(1, ANON, 0),
    ],
    [
        "int_anon_42",
        "PutInt(AnonymousTag, 42) — int8 auto-width, positive mid-range. control=TypeSignedInt1=0x00, payload=0x2A.",
        int(1, ANON, 42),
    ],
    [
        "int_anon_127",
        "PutInt(AnonymousTag, 127) — int8 auto-width, signed int8 maximum. control=TypeSignedInt1=0x00, payload=0x7F.",
        int(1, ANON, 127),
    ],
    [
        "int8_ctx0_nullable_sentinel",
        "PutInt(ContextTag(0), -128) — int8 nullable sentinel per Matter §6.6.4.5 Table 26. control=(TagKindContext<<5)|TypeSignedInt1=0x20, tag=0x00, payload=0x80 (two's-complement). PutInt8Bounded must REJECT this value.",
        int(1, ctx(0), -128),
    ],
    [
        "int16_ctx0_nullable_sentinel",
        "PutInt16(ContextTag(0), -32768) — int16 nullable sentinel per Matter §6.6.4.5 Table 26. control=(TagKindContext<<5)|TypeSignedInt2=0x21, tag=0x00, payload=0x00 0x80 (LE two's-complement). PutInt16Bounded must REJECT this value.",
        int(2, ctx(0), -32768),
    ],
    [
        "int32_ctx0_nullable_sentinel",
        "PutInt32(ContextTag(0), -2147483648) — int32 nullable sentinel per Matter §6.6.4.5 Table 26. control=(TagKindContext<<5)|TypeSignedInt4=0x22, tag=0x00, payload=0x00 0x00 0x00 0x80 (LE two's-complement). PutInt32Bounded must REJECT this value.",
        int(4, ctx(0), -2147483648),
    ],
];

console.log(
    JSON.stringify(
        fixtures.map(([label, description, bytesHex]) => ({ label, description, bytesHex })),
        null,
        2,
    ),
);
