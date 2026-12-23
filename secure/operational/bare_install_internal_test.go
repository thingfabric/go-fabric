// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package operational

import "thingfabric.dev/go-fabric/datatype"

// openBare installs c under id, whoever holds it, as sessionseam.OpenAt does,
// established or still establishing.
func openBare(m *Manager, id datatype.SessionID, c CASESession, initiator, establishing bool) (*Entry, error) {
	e, err := m.caseEntry(c, initiator)
	if err != nil {
		return nil, err
	}
	e.establishing = establishing
	return m.install(e, id, nil)
}

// openBarePASE is openBare for a commissioning session.
func openBarePASE(m *Manager, id datatype.SessionID, c PASESession) (*Entry, error) {
	e, err := m.paseEntry(c, make([]byte, paseKeyMaterial))
	if err != nil {
		return nil, err
	}
	return m.install(e, id, nil)
}
