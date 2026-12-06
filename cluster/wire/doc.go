// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

// Package wire holds the codec glue between the Interaction Model and the
// cluster servers (appcodec.go: the attribute-value and command-fields
// writers and readers a client or a bridge plugs into im) and the
// AdministratorCommissioning server (admincommissioning.go).
//
// The application clusters' request, response, attribute and event types
// are the generated ones of cluster/spec/<cluster>; their identifiers,
// enums and payload structs no longer have a second copy here (E8).
package wire
