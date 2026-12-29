// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package interaction

import (
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestWriteValueRefusesANonEncodable: the client's writer refuses a
// value that is not a spec.Encodable instead of leaving the
// AttributeDataIB without its Data, and the request fails to encode, so
// there is nothing to send.
func TestWriteValueRefusesANonEncodable(t *testing.T) {
	t.Parallel()
	req := im.WriteRequest{Writes: []im.AttributeWrite{{
		Path:  im.ConcreteAttributePath{Endpoint: 1, Cluster: 6, Attribute: 0x4003, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		Value: im.AttributeValue{Value: struct{ A int }{1}},
	}}}
	if _, err := encodeWrite(req, versiontest.IM(), im.RequestEncoding{}); !errors.Is(err, im.ErrUnencodableValue) {
		t.Fatalf("encodeWrite = %v, want ErrUnencodableValue", err)
	}
	if n := writeSize(req, im.RequestEncoding{}); n != 0 {
		t.Errorf("writeSize of an unencodable request = %d, want 0", n)
	}
}
