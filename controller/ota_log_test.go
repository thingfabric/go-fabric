// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
)

// TestOTAPushIsLogged: a pushed update can be followed in the controller's
// debug log. The served QueryImage, the provider's two lines of it and the
// served answer name one session, exchange and message; every message of the
// download names one other exchange; the token's fingerprint is the same in the
// offer, the apply and the notification. No line has the image's data.
func TestOTAPushIsLogged(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	r.run(t, func(ctx context.Context) error {
		_, err := r.c.SoftwareUpdates().AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	r.eventually(t, "the update done", r.updateDone)
	log := r.logText()

	ids := regexp.MustCompile(` (fabric_index=\d+ node_id=\d+ session_id=\d+ exchange_id=\d+(?: message_id=\d+)?) (.*)`)
	// lines are the ids and the rest of every line of event that has part.
	lines := func(event, part string) (id, rest []string) {
		for l := range strings.SplitSeq(log, "\n") {
			if _, after, ok := strings.Cut(l, "msg="+event+" "); ok && strings.Contains(after, part) {
				m := ids.FindStringSubmatch(" " + after)
				if m == nil {
					t.Fatalf("no ids in %q", l)
				}
				id, rest = append(id, m[1]), append(rest, m[2])
			}
		}
		return id, rest
	}
	query, _ := lines("ota.provider.query_image", "")
	answer, offer := lines("ota.provider.query_image_response", "token_id=")
	if len(offer) != 1 || !slices.Contains(query, answer[0]) || !strings.Contains(answer[0], "message_id=") {
		t.Fatalf("queries %q, offers %q %q", query, answer, offer)
	}
	for _, event := range []string{"matter.controller.interaction.server.invoke", "matter.controller.interaction.server.invoke_response"} {
		if id, _ := lines(event, "cluster=41 "); !slices.Contains(id, answer[0]) {
			t.Errorf("%s: %q, want one with %q", event, id, answer[0])
		}
	}
	token := regexp.MustCompile(`token_id=\w+`).FindString(offer[0])
	for _, event := range []string{"ota.provider.apply_update_request", "ota.provider.notify_update_applied"} {
		if id, _ := lines(event, token+" "); len(id) != 1 {
			t.Errorf("%s with %s: %d lines, want 1", event, token, len(id))
		}
	}
	if want := fmt.Sprintf("msg=controller.serve.endpoints endpoints=2 camera=false ota=true ota_endpoint=%d\n", controller.OTAProviderEndpoint); !strings.Contains(log, want) {
		t.Errorf("no %q", want)
	}
	transfer, messages := lines("bdx.message", "")
	if len(messages) < 5 || !strings.Contains(messages[0], "type=ReceiveInit ") || !strings.Contains(messages[1], "type=ReceiveAccept ") ||
		!strings.Contains(messages[len(messages)-1], "type=BlockAckEof ") || len(slices.Compact(transfer)) != 1 {
		t.Errorf("the download's lines are not one exchange from Init to BlockAckEof: %q", messages)
	}
	if strings.Contains(log, "Z\xa5Z\xa5") || strings.Contains(log, `Z\xa5Z`) || strings.Contains(strings.ToLower(log), "5aa55aa5") || strings.Contains(log, "90 165 90") {
		t.Error("the image's data is in the log")
	}
}
