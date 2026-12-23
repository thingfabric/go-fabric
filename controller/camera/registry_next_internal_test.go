// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import "testing"

// TestSessionEndsOnce holds [lifecycle.next]: whose end is told, when, and
// that nothing follows it.
func TestSessionEndsOnce(t *testing.T) {
	t.Parallel()
	asked := stoppedBy("x")
	camera := sessionEnd{cause: endPeer}
	type step struct {
		what happening
		end  sessionEnd
	}
	for name, c := range map[string]struct {
		start phase
		steps []step
		told  int // the step that tells the end, -1 for none
		cause sessionEndCause
	}{
		"the camera's End":                       {phaseOpen, []step{{cameraEnds, camera}, {ends, asked}}, 0, endPeer},
		"asked and obeyed":                       {phaseOpen, []step{{endSent, asked}, {endDone, asked}, {cameraEnds, camera}}, 1, endOtherConnection},
		"asked, with the camera's End between":   {phaseOpen, []step{{endSent, asked}, {cameraEnds, camera}, {endDone, asked}}, 2, endOtherConnection},
		"the camera had ended it before":         {phaseOpen, []step{{endSent, asked}, {cameraEnds, camera}, {endUnknown, asked}}, 2, endPeer},
		"the camera forgot it without a word":    {phaseOpen, []step{{endSent, asked}, {endUnknown, asked}}, 1, endOtherConnection},
		"no answer":                              {phaseOpen, []step{{endSent, asked}, {endFailed, asked}}, -1, ""},
		"no answer, but the camera's End":        {phaseOpen, []step{{endSent, asked}, {cameraEnds, camera}, {endFailed, asked}}, 2, endPeer},
		"the End waits for the second answer":    {phaseOpen, []step{{endSent, asked}, {endSent, asked}, {cameraEnds, camera}, {endFailed, asked}, {endFailed, asked}}, 4, endPeer},
		"the first word of the camera counts":    {phaseOpen, []step{{endSent, asked}, {cameraEnds, camera}, {cameraEnds, sessionEnd{cause: endCameraDropped}}, {endFailed, asked}}, 3, endPeer},
		"never open, ended by somebody":          {phaseStarting, []step{{endSent, asked}, {endDone, asked}}, 1, endOtherConnection},
		"never open, released by the controller": {phaseStarting, []step{{endSent, asked}, {endDone, sessionEnd{cause: endReleased}}}, -1, ""},
		"never open, unknown to the camera":      {phaseStarting, []step{{endSent, asked}, {endUnknown, asked}}, -1, ""},
		"never open, ended here":                 {phaseStarting, []step{{ends, asked}, {cameraEnds, camera}}, -1, ""},
		"never open, ended by the camera":        {phaseStarting, []step{{cameraEnds, camera}}, -1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := &lifecycle{phase: c.start}
			for i, st := range c.steps {
				told := s.next(st.what, st.end)
				switch {
				case (told != nil) != (i == c.told):
					t.Fatalf("step %d tells %+v, want the end told at step %d", i, told, c.told)
				case told != nil && told.cause != c.cause:
					t.Fatalf("told %s, want %s", told.cause, c.cause)
				}
			}
		})
	}
}
