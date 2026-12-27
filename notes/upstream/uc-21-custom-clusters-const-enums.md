# UC-21: The `const enum` values of the custom clusters are not in the model

**Target:** matterjs-server. **Read at:** matterjs-server `9df552b`. Back to the [register](README.md).

Files: `packages/custom-clusters/src/clusters/ikea.ts`, `tcl.ts`, `yeelight.ts`.

- **Verdict:** present at `9df552b`.
- **Evidence:** eight enumerations are `const enum` declarations beside attributes and
  fields of the plain type `enum8` or `uint8` (`IkeaCalibrationStatus` and `IkeaCalibrationError`, `ikea.ts:9-19`; `TclMode`, `tcl.ts:17`;
  `YeelightRotationAngle` to `YeelightGifTransferStatus`, `yeelight.ts:44-84`). TypeScript removes such a declaration, so the model holds the type
  without its values. The Aqara, Heiman and Zimi files declare theirs with
  `enumeration(…)`, whose values are in the model (`CoordinateReverseEnum`, `aqara.ts:59`).
- **Effect:** what is generated from the model — here `parity/custom.json` and
  the packages below `cluster/custom` — has the numbers without the names.
- **Suggestion:** `enumeration(…)` in the three files as well. The comment of `TclMode` (`tcl.ts:14`)
  gives the wire form as the reason for the `const enum`; an `enumeration` of `enum8` is encoded in one byte too:
  matter.js maps every model of the metatype enum to `TlvEnum()` (`packages/types/src/tlv/TlvOfModel.ts:221-224` at `2fc8945be`), which writes
  the length the value needs (`TlvNumber.ts:118-121`, `:289-291`, `:303`; `TlvCodec.ts:117-127`, one byte up to 255).
- **Evidence kind:** code reading and an extraction run of the model.
- **Duplicates:** not searched.
- **Source spots:** `BD-matterjs-server-CustomClusters` in `notes/parity/by_design.md`.
