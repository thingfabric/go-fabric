// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/datatype"
)

// otaU5BDXAdmits reports whether the provider's BDX responder accepts a
// receiver-driven transfer of designator from the test requestor: an
// accepted one is ended again (the scope disabled by force).
func otaU5BDXAdmits(t *testing.T, f *otaFixture, designator bdx.FileDesignator) bool {
	t.Helper()
	req, resp := newOTAPipe()
	init, _ := bdx.Init{TransferControl: bdx.TransferControl{ReceiverDrive: true}, MaxBlockSize: 1024, FileDesignator: designator}.Encode()
	peer := bdx.Peer{FabricIndex: datatype.FabricIndex(otaTestFabric), NodeID: datatype.NodeID(otaTestPeerNode), SessionID: 7}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.bdx.HandleExchange(context.Background(), peer,
			bdx.Message{ProtocolID: bdx.ProtocolID, Opcode: uint8(bdx.MessageReceiveInit), Payload: init}, resp)
	}()
	m := bdx.NewMessenger(req, nil, 5*time.Second)
	_, _, err := m.Next(context.Background(), bdx.MessageReceiveAccept)
	if err == nil {
		_ = f.bdx.DisablePeerForScope(bdx.Peer{FabricIndex: peer.FabricIndex, NodeID: peer.NodeID}, otaScope, true)
	}
	<-done
	return err == nil
}

// TestParityMatterJS_OTAProviderDownloadProtocolAnswers ports
// packages/node/test/behaviors/ota/OtaTest.ts at effbe2151, it "answers
// ${what}" (its four rows): the QueryImage answer for the protocols the
// requestor supports and the HTTPS URI of the update, whether the
// requestor is enabled for BDX, and whether the attempt is answered.
func TestParityMatterJS_OTAProviderDownloadProtocolAnswers(t *testing.T) {
	t.Parallel()
	const uri = "https://example.com/ota.bin"
	bdxSync, https := provdef.DownloadProtocolBdxSynchronous, provdef.DownloadProtocolHttps
	for _, tc := range []struct {
		what      string
		protocols []provdef.DownloadProtocolEnum
		httpsURI  string
		status    provdef.StatusEnum
		transfer  string
	}{
		{"DownloadProtocolNotSupported to a requestor without BDX when the update has no HTTPS URI", []provdef.DownloadProtocolEnum{https}, "", provdef.StatusDownloadProtocolNotSupported, "none"},
		{"DownloadProtocolNotSupported to a requestor without BDX and HTTPS when the update has an HTTPS URI", []provdef.DownloadProtocolEnum{}, uri, provdef.StatusDownloadProtocolNotSupported, "none"},
		{"the HTTPS URI to a requestor without BDX, without a BDX registration", []provdef.DownloadProtocolEnum{https}, uri, provdef.StatusUpdateAvailable, "https"},
		{"a BDX URI to a requestor with BDX and HTTPS when the update has an HTTPS URI", []provdef.DownloadProtocolEnum{bdxSync, https}, uri, provdef.StatusUpdateAvailable, "bdx"},
	} {
		t.Run("answers "+tc.what, func(t *testing.T) {
			t.Parallel()
			f := newOTAFixture(t, nil)
			f.src.img.HTTPSURI = tc.httpsURI
			req := bdxQuery()
			req.ProtocolsSupported = tc.protocols
			r := f.query(t, 7, req)

			transfer := "none"
			if r.ImageUri != nil {
				switch {
				case strings.HasPrefix(*r.ImageUri, "bdx://"):
					transfer = "bdx"
				case tc.httpsURI != "" && *r.ImageUri == tc.httpsURI:
					transfer = "https"
				}
			}
			if r.Status != tc.status || transfer != tc.transfer {
				t.Fatalf("answer: status %v transfer %q, want %v %q", r.Status, transfer, tc.status, tc.transfer)
			}

			m := f.p.mgr.(*otaStandaloneManager)
			m.mu.Lock()
			all := m.set.All()
			answered := make([]bool, 0, len(all))
			for _, a := range all {
				answered = append(answered, a.Answered())
			}
			m.mu.Unlock()
			if tc.transfer == "none" {
				if len(answered) != 0 {
					t.Fatalf("attempts %v without an offer, want none", answered)
				}
			} else if len(answered) != 1 || !answered[0] {
				t.Fatalf("answered attempts %v, want [true]", answered)
			}

			// The designator the offer names, else the image's own.
			designator := f.src.img.FileDesignator
			if transfer == "bdx" {
				fd, _, err := bdx.ParseBdxURI(*r.ImageUri)
				if err != nil {
					t.Fatal(err)
				}
				designator = fd
			}
			if got, want := otaU5BDXAdmits(t, f, designator), tc.transfer == "bdx"; got != want {
				t.Fatalf("the requestor enabled for BDX: %v, want %v", got, want)
			}
		})
	}
}
