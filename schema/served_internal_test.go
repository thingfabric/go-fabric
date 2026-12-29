// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package schema

// served is the version whose tables the tests of the lookups read: the first
// served one.
func served() *VersionProfile { return VersionProfiles()[0] }
