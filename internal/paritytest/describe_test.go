// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package paritytest_test

import (
	"slices"
	"testing"

	doorlockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/paritytest"
)

// TestDescribeStatesEveryElementOfTheDefinition: a registered cluster's
// description lists its attributes without the globals, its requests and
// its events, plus the extra attributes; a vendor cluster lists the extra
// attributes alone.
func TestDescribeStatesEveryElementOfTheDefinition(t *testing.T) {
	t.Parallel()
	d := paritytest.Describe(onoffdef.ClusterID, 0x7FF0)
	if d.ID != onoffdef.ClusterID || !slices.Contains(d.Attributes, onoffdef.AttrOnOff) || !slices.Contains(d.Attributes, 0x7FF0) {
		t.Errorf("OnOff attributes %v", d.Attributes)
	}
	if slices.ContainsFunc(d.Attributes, func(id datatype.AttributeID) bool { return id >= 0xFFF8 }) {
		t.Errorf("OnOff attributes %v list a global", d.Attributes)
	}
	if !slices.Contains(d.AcceptedCommands, onoffdef.CmdToggle) {
		t.Errorf("OnOff accepted commands %v", d.AcceptedCommands)
	}
	l := paritytest.Describe(doorlockdef.ClusterID)
	if !slices.Contains(l.GeneratedCommands, doorlockdef.CmdGetUserResponse) || slices.Contains(l.AcceptedCommands, doorlockdef.CmdGetUserResponse) {
		t.Errorf("DoorLock commands: accepted %v, generated %v", l.AcceptedCommands, l.GeneratedCommands)
	}
	if !slices.Contains(l.Events, doorlockdef.EventDoorLockAlarm) {
		t.Errorf("DoorLock events %v", l.Events)
	}
	v := paritytest.Describe(0xFFF1_0001, 2, 1, 2)
	if !slices.Equal(v.Attributes, []datatype.AttributeID{1, 2}) || v.AcceptedCommands != nil {
		t.Errorf("vendor cluster %+v", v)
	}
}
