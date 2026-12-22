// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import "thingfabric.dev/go-fabric/contract"

// Tracer is the port [Config].Tracer takes ([contract.Tracer]): the host's
// tracing library, which receives the node's spans. A host's
// implementation imports contract only; node/tracing/logtrace is the
// stdlib implementation the module ships. Nil traces nothing.
type Tracer = contract.Tracer
