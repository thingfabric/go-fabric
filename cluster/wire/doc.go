// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package wire holds the codec glue between the Interaction Model and the
// cluster servers (appcodec.go: the attribute-value and command-fields
// writers and readers a client or a bridge plugs into im).
//
// The application clusters' request, response, attribute and event types
// are the generated ones of cluster/spec/<cluster>; their identifiers,
// enums and payload structs no longer have a second copy here (E8).
package wire
