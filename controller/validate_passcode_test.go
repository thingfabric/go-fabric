// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/secure/setup"
)

// TestValidatePasscodeAgreesWithSetup (go-fabric#679): the facade's check
// agrees with setup.IsValidPasscode over its parity vectors
// (secure/setup TestIsValidPasscodeParityMatterJS): a passcode it refuses
// is ErrConfiguration, and the error does not carry the passcode.
func TestValidatePasscodeAgreesWithSetup(t *testing.T) {
	t.Parallel()
	for _, passcode := range []uint32{
		1, 99999998, 20202021, // the range bounds and the test passcode
		0, 99999999, 100000000, // out of range
		11111111, 22222222, 33333333, 44444444, 55555555, 66666666, 77777777, 88888888, 12345678, 87654321, // the trivial codes
	} {
		err := controller.ValidatePasscode(passcode)
		if valid := setup.IsValidPasscode(passcode); (err == nil) != valid {
			t.Errorf("ValidatePasscode(%d) = %v, setup.IsValidPasscode = %v", passcode, err, valid)
		}
		if err == nil {
			continue
		}
		if !errors.Is(err, controller.ErrConfiguration) {
			t.Errorf("ValidatePasscode(%d) = %v, want ErrConfiguration", passcode, err)
		}
		if passcode != 0 && strings.Contains(err.Error(), strconv.FormatUint(uint64(passcode), 10)) {
			t.Errorf("ValidatePasscode(%d) = %q carries the passcode", passcode, err)
		}
	}
}
