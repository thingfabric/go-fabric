// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera

import (
	"sync"

	"thingfabric.dev/go-fabric/schema"
)

// model is what the camera clusters state about a request at one Matter
// version: a request is held to the model of the camera's own version
// ([client.Node.Version]).
type model struct {
	ranges cameraRanges
	ice    iceLimits
	// contracts are the provider commands' request fields, by command name.
	contracts map[string]*fieldsContract
}

// models are the models built so far, by profile.
var models sync.Map

// The served versions' models are built with the package, so a definition
// that states less than a check needs shows at the start and not at the
// first offer.
var _ = func() struct{} {
	for _, p := range schema.VersionProfiles() {
		modelAt(p)
	}
	return struct{}{}
}()

// modelAt is the model of p's version. It panics when the version's
// definitions lack an element a check needs.
func modelAt(p *schema.VersionProfile) *model {
	if m, ok := models.Load(p); ok {
		return m.(*model)
	}
	ice := iceLimitsAt(p)
	m, _ := models.LoadOrStore(p, &model{ranges: cameraRangesAt(p), ice: ice, contracts: providerContractsAt(p, &ice)})
	return m.(*model)
}
