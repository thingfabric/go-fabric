// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package mdns_test

import (
	"errors"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
)

// TestPairingInstructionsParity holds
// [mdns.CommissionableServiceConfig.Validate] against matter.js
// #validatePairingInstructions
// (packages/protocol/src/advertisement/mdns/CommissionableMdnsAdvertisement.ts
// :106-135 at effbe2151), one case per throw and the accepted shapes
// between them. The bits are PairingHintBitmap's
// (packages/protocol/src/advertisement/PairingHintBitmap.ts at effbe2151):
// powerCycle 0, customInstruction 4, deviceManual 5, pressResetButton 6,
// pressResetButtonForNumberOfSeconds 8, pressSetupButtonForNumberOfSeconds
// 15. The throw for a hint object with every flag false
// (CommissionableMdnsAdvertisement.ts:110-112) has no form in Go, where Hints 0
// means "no hint given".
func TestPairingInstructionsParity(t *testing.T) {
	t.Parallel()
	const (
		powerCycle          mdns.PairingHints = 1 << 0
		customInstruction   mdns.PairingHints = 1 << 4
		deviceManual        mdns.PairingHints = 1 << 5
		pressResetButton    mdns.PairingHints = 1 << 6
		pressResetForNSecs  mdns.PairingHints = 1 << 8
		pressSetupForNSecs  mdns.PairingHints = 1 << 15
		noInstructionNeeded                   = powerCycle | deviceManual | pressResetButton
	)
	for _, tc := range []struct {
		name        string
		hint        mdns.PairingHints
		instruction string
		wantErr     string // empty: accepted
	}{
		// CommissionableMdnsAdvertisement.ts:131-133 — `else if (pairingInstructions)`: no hint at all.
		{"instruction without a hint", 0, "5", "a pairing instruction without a pairing hint"},
		{"neither", 0, "", ""},
		// CommissionableMdnsAdvertisement.ts:118-121 — more than one hint that requires an instruction.
		{"two hints requiring instructions", customInstruction | pressResetForNSecs, "5", "at most one pairing hint may need a pairing instruction, 2 do"},
		{"two hints requiring instructions, the top bit one of them", pressSetupForNSecs | pressResetForNSecs, "5", "at most one pairing hint may need a pairing instruction, 2 do"},
		// CommissionableMdnsAdvertisement.ts:122-125 — one such hint and no instruction.
		{"hint requiring instructions without one", powerCycle | pressResetForNSecs, "", "the pairing hint needs a pairing instruction"},
		// CommissionableMdnsAdvertisement.ts:126-129 — an instruction and no hint that requires one.
		{"instruction without a hint requiring one", noInstructionNeeded, "5", "a pairing instruction, and no pairing hint needs one"},
		{"one hint requiring instructions, with it", powerCycle | pressResetForNSecs, "5", ""},
		{"custom instruction, with it", customInstruction, "Hold the button", ""},
		{"hints that need no instruction", noInstructionNeeded, "", ""},
		{"the default hint", mdns.PairingHintsDefault, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := commissionableCfg()
			cfg.Hints, cfg.PairingInstruction = tc.hint, tc.instruction
			err := cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, mdns.ErrInvalidService) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate = %v, want ErrInvalidService with %q", err, tc.wantErr)
			}
		})
	}
}
