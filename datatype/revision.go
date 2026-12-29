// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package datatype

// InteractionModelRevision is the revision of the Interaction Model a
// message states (Matter §10.2.2.2, the field every Interaction Model
// message carries under tag 0xFF). It belongs to the Matter version a node
// or a controller was built at, so every encoder takes it as an argument.
// 0 is no revision: an encoder refuses it.
type InteractionModelRevision uint8
