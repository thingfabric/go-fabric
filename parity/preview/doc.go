// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package preview holds the definitions of a Matter version matter.js does
// not model yet, as an overlay on the matter.js snapshot (ADR 0039 decisions
// 7 and 8), and merges the two: [Snapshot] returns a snapshot of the preview
// version in the form of parity/schema.json, which the generators and the
// cross-check read like the base.
//
// Four files per version:
//
//   - <version>.json, the overlay [Overlay]: written by script/zapextract
//     (make generate-preview-overlay) from connectedhomeip's ZAP XML, never by
//     hand. It holds whole elements in the shape of the base, and for each the
//     source of every aspect that is not the base's.
//   - <version>.fills.json, [Fill] entries: a value the ZAP XML does not carry,
//     with the line of the Apache-2.0 file that shows it.
//   - <version>.gaps.json, [Lists]: what the overlay does not state. A gap
//     keeps the base's value, a withheld element, cluster or device type is
//     absent, each with a reason. The rejected values of the XML are not taken
//     over.
//   - <version>.stamps.json, [Stamps]: the ZAP files that do not carry the
//     expected specification stamp, each with a reason.
//
// No description or summary text of any source stands in them.
//
// The package is for the module's generators and tests. Like the preview
// itself it carries no promise of stability, and it goes when matter.js models
// the version.
package preview
