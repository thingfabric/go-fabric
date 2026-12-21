// GKM-MAX64 probe: what KeySetWrite's handler receives for a wire EpochStartTime1 = 0xFFFFFFFFFFFFFFFF.
const path = require("path");
const root = "/Users/markus/Documents/GitHub/matter.js";
const mod = (n) => require(path.join(root, "node_modules/@matter", n, "dist/cjs/index.js"));
const general = mod("general"), model = mod("model"), types = mod("types");
general.Logger.level = "error";
const gkm = model.GroupKeyManagement;
const cmd = gkm.commands.find((c) => c.name === "KeySetWrite");
const st = gkm.datatypes.find((d) => d.name === "GroupKeySetStruct");
const ids = Object.fromEntries(st.children.map((c) => [c.name, c.id]));
console.log("field ids from model:", JSON.stringify(ids), "request field id:", cmd.children.map((c) => [c.name, c.id]));
const reqId = cmd.children.find((c) => c.name === "GroupKeySet").id;
const MAX = BigInt("0xffffffffffffffff");
// wire schema: same ids, epoch fields as plain uint64 (wire value, no epoch offset)
const { TlvObject, TlvField, TlvNullable, TlvUInt16, TlvUInt8, TlvUInt64, TlvByteString, TlvEnum } = types;
const wireSet = TlvObject({
  id: TlvField(ids.GroupKeySetId, TlvUInt16),
  pol: TlvField(ids.GroupKeySecurityPolicy, TlvUInt8),
  k0: TlvField(ids.EpochKey0, TlvNullable(TlvByteString)),
  t0: TlvField(ids.EpochStartTime0, TlvNullable(TlvUInt64)),
  k1: TlvField(ids.EpochKey1, TlvNullable(TlvByteString)),
  t1: TlvField(ids.EpochStartTime1, TlvUInt64),
  k2: TlvField(ids.EpochKey2, TlvNullable(TlvByteString)),
  t2: TlvField(ids.EpochStartTime2, TlvNullable(TlvUInt64)),
});
const wire = TlvObject({ s: TlvField(reqId, wireSet) });
const key = new Uint8Array(16).fill(0xa5);
const bytes = wire.encode({ s: { id: 1, pol: 0, k0: key, t0: 1n, k1: key, t1: MAX, k2: null, t2: null } });
console.log("wire hex:", Buffer.from(bytes).toString("hex"));
const schema = types.TlvOfModel(cmd);
let dec;
try { dec = schema.decode(bytes); } catch (e) { console.log("decode threw:", e.constructor.name, e.message); process.exit(0); }
const t1 = dec.groupKeySet.epochStartTime1;
console.log("decoded epochStartTime1:", String(t1), typeof t1);
console.log("MATTER_EPOCH_OFFSET_US:", String(types.MATTER_EPOCH_OFFSET_US));
console.log("=== MAX_64BIT_TIME:", t1 === MAX);
try { schema.validate(dec); console.log("validate: ok"); } catch (e) { console.log("validate threw:", e.constructor.name, e.message); }
