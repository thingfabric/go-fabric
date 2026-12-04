// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 SukramJ.

package modeselect

// DataVersionOf is the server's internal data version, the cadence the
// tests pin; no production reader remains since MatterDataVersion went
// (#682).
func DataVersionOf(s *Server) uint32 { return s.tracker().Current() }
