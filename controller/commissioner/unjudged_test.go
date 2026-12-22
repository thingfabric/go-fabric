// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package commissioner

import "thingfabric.dev/go-fabric/controller/attestation"

// unjudged accepts the test devices, whose test certificates are findings.
var unjudged = attestation.Policy{On: attestation.AcceptUnjudged}
