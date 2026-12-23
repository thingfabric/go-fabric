// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package jcm_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
)

// report is one call of Run's progress.
type report struct {
	stage  jcm.Stage
	result jcm.Result
}

// TestRun: the steps run in the order given with the caller's context, the
// first that does not succeed is the last to run and to be reported, and its
// stage, result and cause are the error.
func TestRun(t *testing.T) {
	boom := errors.New("boom")
	type key struct{}
	stages := []jcm.Stage{jcm.StageStoringEndpointID, jcm.StageAskingUserForConsent, jcm.StageVerifyingAdministratorInformation}
	for name, c := range map[string]struct {
		fail   int // the step that does not succeed, -1 for none
		result jcm.Result
		cause  error
		want   jcm.Result
	}{
		"success":               {-1, jcm.Success, nil, jcm.Success},
		"the first fails":       {0, jcm.InvalidAdministratorEndpointID, nil, jcm.InvalidAdministratorEndpointID},
		"one between, a cause":  {1, jcm.UserDeniedConsent, boom, jcm.UserDeniedConsent},
		"the last fails":        {2, jcm.InvalidAdministratorCAT, nil, jcm.InvalidAdministratorCAT},
		"success with an error": {1, jcm.Success, boom, jcm.InternalError},
	} {
		t.Run(name, func(t *testing.T) {
			var ran []jcm.Stage
			steps := make([]jcm.Step, len(stages))
			for i, s := range stages {
				steps[i] = jcm.Step{Stage: s, Do: func(ctx context.Context) (jcm.Result, error) {
					if ctx.Value(key{}) != name {
						t.Error("the step runs on another context")
					}
					ran = append(ran, s)
					if i == c.fail {
						return c.result, c.cause
					}
					return jcm.Success, nil
				}}
			}
			var heard []report
			err := jcm.Run(context.WithValue(t.Context(), key{}, name), steps, func(s jcm.Stage, r jcm.Result) {
				if s != jcm.StageComplete && len(heard) != len(ran) {
					t.Errorf("%s reported after %d steps ran", s, len(ran))
				}
				heard = append(heard, report{s, r})
			})

			count := len(stages)
			if c.fail >= 0 {
				count = c.fail + 1
			}
			want := []report{{jcm.StageIdle, jcm.Success}}
			for _, s := range stages[:count] {
				want = append(want, report{s, jcm.Success})
			}
			if c.fail < 0 {
				want = append(want, report{jcm.StageComplete, jcm.Success})
			} else {
				want[count].result = c.want
			}
			if !slices.Equal(ran, stages[:count]) || !slices.Equal(heard, want) {
				t.Errorf("ran %v, heard %v; want %v, %v", ran, heard, stages[:count], want)
			}
			if c.fail < 0 {
				if err != nil {
					t.Errorf("error %v", err)
				}
				return
			}
			var f jcm.Failure
			if !errors.As(err, &f) || f != (jcm.Failure{Stage: stages[c.fail], Result: c.want}) || c.cause != nil && !errors.Is(err, c.cause) {
				t.Errorf("error %v", err)
			}
			// Without a listener the outcome is the same.
			ran = nil
			if again := jcm.Run(context.WithValue(t.Context(), key{}, name), steps, nil); again == nil || again.Error() != err.Error() {
				t.Errorf("without progress: %v, want %v", again, err)
			}
		})
	}
}

// TestRunWithoutSteps: no steps are no verification.
func TestRunWithoutSteps(t *testing.T) {
	for _, steps := range [][]jcm.Step{nil, {}} {
		var heard []report
		err := jcm.Run(t.Context(), steps, func(s jcm.Stage, r jcm.Result) { heard = append(heard, report{s, r}) })
		want := jcm.Failure{Stage: jcm.StageError, Result: jcm.InternalError}
		if !errors.Is(err, want) || !slices.Equal(heard, []report{{jcm.StageIdle, jcm.Success}, {jcm.StageError, jcm.InternalError}}) {
			t.Errorf("error %v, heard %v; want %v", err, heard, want)
		}
	}
}

// TestFailureText is a failure's text.
func TestFailureText(t *testing.T) {
	f := jcm.Failure{Stage: jcm.StageAskingUserForConsent, Result: jcm.UserDeniedConsent}
	if f.Error() != "jcm: trust verification failed at ASKING_USER_FOR_CONSENT: USER_DENIED_CONSENT" {
		t.Errorf("Failure = %q", f.Error())
	}
}
