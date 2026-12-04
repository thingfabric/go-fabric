// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package spec

// EmptyListDefault is the default of an element whose stated default is
// the empty list ("default": []). The attribute state ignores it — a list
// attribute starts absent, as before — and specserver.Elements.PatchDefaults gives
// a struct field that states it an empty list of its own.
type EmptyListDefault struct{}
