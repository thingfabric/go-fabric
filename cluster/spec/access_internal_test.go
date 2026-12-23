// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package spec

import (
	"testing"

	"thingfabric.dev/go-fabric/datatype"
)

// TestAccessEnumsReadAsTheSnapshot (#40): spec.RW and spec.FabricAccess
// print the snapshot's letters, the zero values print nothing, and only
// the two scopings scope an element to a fabric.
func TestAccessEnumsReadAsTheSnapshot(t *testing.T) {
	t.Parallel()
	for rw, want := range map[RW]string{
		RWUnstated: "", RWRead: "R", RWWrite: "W", RWReadWrite: "RW", RWReadOptionalWrite: "R[W]", RW(9): "",
	} {
		if got := rw.String(); got != want {
			t.Errorf("RW(%d).String() = %q, want %q", rw, got, want)
		}
	}
	for f, want := range map[FabricAccess]string{FabricUnaware: "", FabricScoped: "F", FabricSensitive: "S", FabricAccess(9): ""} {
		if got := f.String(); got != want {
			t.Errorf("FabricAccess(%d).String() = %q, want %q", f, got, want)
		}
		if got := f.IsScoped(); got != (want != "") {
			t.Errorf("FabricAccess(%d).IsScoped() = %v", f, got)
		}
	}
	if (Access{}).ReadPrivilege() != datatype.PrivilegeView || (Access{}).WritePrivilege() != datatype.PrivilegeOperate {
		t.Error("an unstated privilege is not View to read and Operate to write")
	}
	if (Access{Read: datatype.PrivilegeManage, Write: datatype.PrivilegeAdminister}).WritePrivilege() != datatype.PrivilegeAdminister {
		t.Error("a stated write privilege is not answered")
	}
}
