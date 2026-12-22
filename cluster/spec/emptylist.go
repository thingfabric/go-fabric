// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package spec

// EmptyListDefault is the default of an element whose stated default is
// the empty list ("default": []). The attribute state ignores it — a list
// attribute starts absent, as before — and specserver.Elements.PatchDefaults gives
// a struct field that states it an empty list of its own.
type EmptyListDefault struct{}
