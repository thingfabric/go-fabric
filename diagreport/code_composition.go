// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

// The composition codes of the device side
// (notes/reads/2026-12-14-fact-composition-command-report.md §A.5 and
// §E): whether a composition change reached each fabric, whether its
// controller used it, and the identity faults of the bridged devices.
const (
	CodeCompositionNotDelivered    Code = "composition-not-delivered"
	CodeCompositionDeliveredUnused Code = "composition-delivered-unused"
	CodeCompositionInUse           Code = "composition-in-use"
	CodeStaleEndpointUse           Code = "stale-endpoint-use"
	CodeEndpointReused             Code = "endpoint-reused"
	CodeUniqueIDChanged            Code = "unique-id-changed"
	CodeStaleName                  Code = "stale-name"
	CodeReachableFlapping          Code = "reachable-flapping"
)

// The composition report's guided steps.
var (
	hintOpenEcosystemApp = StepHint{"open-ecosystem-app", "Open the ecosystem's app or restart its hub: a controller learns the change when it subscribes again; the reachability report of the fabric says whether it is reachable."}
	hintUnassignedRoom   = StepHint{"unassigned-room", "Look for the device in the app's default or unassigned room; check that the ecosystem supports its device type."}
	hintNothing          = StepHint{"nothing", "Nothing to do."}
	hintRemoveStale      = StepHint{"remove-stale", "Restart the controller; if the removed device still shows, remove it in the ecosystem's app."}
	hintEndpointReused   = StepHint{"endpoint-reused", "An endpoint number now names another device: a controller may show the old device's name and room on it until it reads it again. Check the host's device keys and its endpoint store; remove and add the device in the app if it shows wrong."}
	hintUniqueIDChanged  = StepHint{"unique-id-changed", "The device kept its host key but got a new UniqueID: controllers may treat it as a new device and show a duplicate. Check that the host persists the UniqueID; remove the duplicate in the app."}
	hintRenameInApp      = StepHint{"rename-in-app", "Rename the device in the ecosystem's app: a label a controller wrote outlives the host's name, and ecosystems may keep names of their own."}
	hintHostReachability = StepHint{"host-reachability", "The host reports the device unreachable and reachable again in quick succession: check the host's link to the device (the host's section says why it reports it)."}
)

// compLikely are the composition verdicts stated as likely: each rests
// on what a closed controller's app does with a delivered change, which
// the trees do not show (fact note §E.3).
var compLikely = map[Code]bool{CodeCompositionDeliveredUnused: true, CodeStaleEndpointUse: true}

// compCatalogue holds the composition codes' responsibility, sentence
// and steps; [Describe] reads it after the pairing and reachability
// catalogues.
var compCatalogue = map[Code]entry{
	CodeCompositionNotDelivered: {
		responsibility: ResponsibilityEnvironment, shared: ResponsibilityOpen,
		summary: "A composition change did not reach a fabric's controllers: no subscription acknowledged it.",
		steps:   []StepHint{hintOpenEcosystemApp},
	},
	CodeCompositionDeliveredUnused: {
		responsibility: ResponsibilityOpen,
		summary:        "Likely: the change reached the controller, which has not used the new endpoint since; what the ecosystem shows is its own decision.",
		steps:          []StepHint{hintUnassignedRoom, hintRestartHub},
	},
	CodeCompositionInUse: {
		responsibility: ResponsibilityNone, summary: "The change reached the controllers and they use the new endpoint.",
		steps: []StepHint{hintNothing},
	},
	CodeStaleEndpointUse: {
		responsibility: ResponsibilityOpen,
		summary:        "Likely: a controller still uses an endpoint whose removal it acknowledged; its cache was not pruned.",
		steps:          []StepHint{hintRemoveStale},
	},
	CodeEndpointReused: {
		responsibility: ResponsibilityHost, summary: "An endpoint number now names another device than before.",
		steps: []StepHint{hintEndpointReused},
	},
	CodeUniqueIDChanged: {
		responsibility: ResponsibilityHost, summary: "A bridged device kept its host key and got a new UniqueID.",
		steps: []StepHint{hintUniqueIDChanged},
	},
	CodeStaleName: {
		responsibility: ResponsibilityUser, summary: "The name this device serves is not the host's: a controller wrote the label, and a written label outlives the host's name.",
		steps: []StepHint{hintRenameInApp},
	},
	CodeReachableFlapping: {
		responsibility: ResponsibilityHost, shared: ResponsibilityDevice,
		summary: "A bridged device changes between reachable and unreachable repeatedly.",
		steps:   []StepHint{hintHostReachability},
	},
}

// CompositionCodes are the codes the composition classifier returns.
func CompositionCodes() []Code {
	return []Code{
		CodeCompositionNotDelivered, CodeCompositionDeliveredUnused, CodeCompositionInUse, CodeStaleEndpointUse,
		CodeEndpointReused, CodeUniqueIDChanged, CodeStaleName, CodeReachableFlapping,
	}
}
