// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"thingfabric.dev/go-fabric/cluster/spec"
	otaprov "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	otareq "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	pushav "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	wrdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportrequestor"
	"thingfabric.dev/go-fabric/datatype"
)

// diagSecrets are the fields, by cluster and name at any depth of a
// payload, that a diagnostic report never keeps beside the ones matter.js
// marks isSecret ([spec.Field].Secret): values that authorise or describe
// a session but that the model leaves unmarked — the OTA update token
// and the vendor metadata blobs, an SDP (it carries the ICE credentials
// and the DTLS fingerprint), an ICE server's username, a push transport's
// user-defined metadata. They are redacted from the recorded payload
// summaries only; the wire and the module's logs are unchanged
// (notes/parity/by_design.md, BD-Matter-DiagnosticReport).
var diagSecrets = map[datatype.ClusterID]map[string]bool{
	otaprov.ClusterID: {"UpdateToken": true, "MetadataForProvider": true, "MetadataForRequestor": true},
	otareq.ClusterID:  {"MetadataForNode": true},
	wpdef.ClusterID:   {"Sdp": true, "Username": true},
	wrdef.ClusterID:   {"Sdp": true, "Username": true},
	pushav.ClusterID:  {"UserDefined": true},
}

// diagSecret is the predicate of [spec.RedactAlso] for cluster: nil for
// a cluster with no field on the list.
func diagSecret(cluster datatype.ClusterID) func(*spec.Field) bool {
	names := diagSecrets[cluster]
	if names == nil {
		return nil
	}
	return func(f *spec.Field) bool { return names[f.Name] }
}
