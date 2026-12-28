// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package bridge

import (
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/transport/message"
)

// TestLoggedRequest: a request is named in a log by its peer, session, exchange
// and message counter; one of another stack's session has no counter, which
// that stack does not hand on, rather than a 0.
func TestLoggedRequest(t *testing.T) {
	t.Parallel()
	subject := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 2, NodeID: 0x55}
	rx := inbound{hdr: &message.Header{SessionID: 7, MessageCounter: 0x101}, proto: message.ProtocolHeader{ExchangeID: 9}}
	r := rx.logged(subject)
	if r.FabricIndex != 2 || r.NodeID != 0x55 || r.SessionID != 7 || r.ExchangeID != 9 || r.MessageID == nil || *r.MessageID != 0x101 {
		t.Errorf("request %+v", r)
	}
	rx.src = &foreignRoute{}
	if r := rx.logged(subject); r.MessageID != nil {
		t.Errorf("message counter %d on another stack's session", *r.MessageID)
	}
}
