// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

// The host ports of the Joint Fabric servers (brief 26-D): the
// Datastore's sync to the member nodes and its persistence, the
// Administrator's ICAC CSR and its reach back to the commissioner that
// announces itself. cluster/jointfabric names each by alias. The module
// holds the tables, the refresh, the commands' rules and the trust
// verification; the host's admin application reaches the nodes and holds
// the administrator key.
var jointFabricPorts = map[string]portSet{
	"JointFabricDatastore": {ports: []portDecl{{
		name: "DatastoreSync",
		doc: []string{
			"DatastoreSync carries the datastore's entries to the member nodes",
			"and fetches their lists for a refresh — connectedhomeip's",
			"JointFabricDatastore::Delegate (JointFabricDatastore.h:166-285 at",
			"6170af84). Each Sync writes one entry (an entry whose StatusEntry",
			"is DeletePending removes it; a zero entry with only the ids set",
			"removes it too) or, for the bindings and the ACLs, the node's whole",
			"list; SyncBindings may mark an entry of the list CommitFailed with",
			"its FailureCode in place. SyncEndpointBindings writes one endpoint's",
			"whole binding list, an empty list included — the delegate's",
			"SyncNode(nodeId, endpointId, bindingEntries) (JointFabricDatastore.h:196-203",
			"at 6170af84), which chip's jf-admin-app writes as the endpoint's",
			"Binding attribute (examples/jf-admin-app/linux/JFADatastoreSync.cpp:1759-1779,",
			":661-685 at 6170af84). A binding's add or removal reaches the node",
			"through it: the datastore fetches the endpoint's current bindings",
			"(FetchEndpointBindingList), appends the entry or removes the entries",
			"whose target matches the removed one, and writes the list — the",
			"merge jf-admin-app's delegate does with one entry (:1706-1757 at",
			"6170af84); the delegate's single-entry overload",
			"(JointFabricDatastore.h:189-194 at 6170af84) has no counterpart here,",
			"as the datastore merges itself. An error leaves the entry as it was",
			"(Pending or DeletePending) for the next RefreshNode. Each Fetch",
			"reads the node's current list; an error ends the refresh with the",
			"node Pending. The datastore calls it outside its lock.",
		},
		field: "Sync",
		methods: []string{
			"SyncEndpointGroupID(ctx context.Context, nodeID datatype.NodeID, entry DatastoreEndpointGroupIDEntryStruct) error",
			"SyncNodeKeySet(ctx context.Context, nodeID datatype.NodeID, entry DatastoreNodeKeySetEntryStruct) error",
			"SyncBindings(ctx context.Context, nodeID datatype.NodeID, entries []DatastoreEndpointBindingEntryStruct) error",
			"SyncEndpointBindings(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, entries []DatastoreEndpointBindingEntryStruct) error",
			"SyncACL(ctx context.Context, nodeID datatype.NodeID, entry DatastoreACLEntryStruct) error",
			"SyncACLs(ctx context.Context, nodeID datatype.NodeID, entries []DatastoreACLEntryStruct) error",
			"SyncGroupKeySet(ctx context.Context, nodeID datatype.NodeID, keySet DatastoreGroupKeySetStruct) error",
			"FetchEndpointList(ctx context.Context, nodeID datatype.NodeID) ([]DatastoreEndpointEntryStruct, error)",
			"FetchEndpointGroupList(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber) ([]DatastoreGroupInformationEntryStruct, error)",
			"FetchEndpointBindingList(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber) ([]DatastoreEndpointBindingEntryStruct, error)",
			"FetchGroupKeySetList(ctx context.Context, nodeID datatype.NodeID) ([]uint16, error)",
			"FetchGroupKeySet(ctx context.Context, nodeID datatype.NodeID, groupKeySetID uint16) (DatastoreGroupKeySetStruct, error)",
			"FetchACLList(ctx context.Context, nodeID datatype.NodeID) ([]DatastoreACLEntryStruct, error)",
		},
	}, {
		name: "DatastoreStore",
		doc: []string{
			"DatastoreStore persists the datastore's tables as one settings",
			"record under the device's StableKey; the node's store",
			"(node.Node.Store) is one. Without one the tables stay in memory, as",
			"connectedhomeip keeps them (JointFabricDatastore.h:562, \"TODO:",
			"Persist these members\").",
		},
		field: "Store",
		methods: []string{
			"GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error)",
			"SetSetting(ctx context.Context, key store.SettingKey, value string) error",
		},
	}}, imports: []string{"thingfabric.dev/go-fabric/store"}},
	"JointFabricAdministrator": {ports: []portDecl{{
		name: "AdministratorPort",
		doc: []string{
			"AdministratorPort is the administrator application's key: IcacCsr",
			"returns the PKCS#10 CSR of the key the administrator's ICAC will",
			"certify — connectedhomeip's JointFabricAdministrator::Delegate",
			"GetIcacCsr (JointFabricAdministrator.h:34-41 at 6170af84). The",
			"server answers ICACCSRRequest with it and checks AddICAC's public",
			"key against it.",
		},
		methods: []string{
			"IcacCsr(ctx context.Context) ([]byte, error)",
		},
	}, {
		name: "CommissionerReach",
		doc: []string{
			"CommissionerReach reads the administrator data of the commissioner",
			"that invoked AnnounceJointFabricAdministrator and has it sign the",
			"Vendor ID Verification — connectedhomeip's JCMCommissionee reads over",
			"the invoking session (JCMCommissionee.cpp:46-69, :304-329 at",
			"043d5633). peer names the commissioner: the invoking session's",
			"fabric and node; the reads are not fabric-filtered. ctx is the",
			"invoke's context, which the fail-safe's expiry cancels. Without one",
			"AnnounceJointFabricAdministrator fails; a node mounts its own",
			"(node.Node's client stack) when the declaration has none.",
		},
		methods: []string{
			"ReadAdministratorFabricIndex(ctx context.Context, peer Peer, endpointID datatype.EndpointNumber) (fabricIndex datatype.FabricIndex, null bool, err error)",
			"ReadFabrics(ctx context.Context, peer Peer) ([]operationalcredentials.FabricDescriptorStruct, error)",
			"ReadTrustedRootCertificates(ctx context.Context, peer Peer) ([][]byte, error)",
			"ReadNOCs(ctx context.Context, peer Peer) ([]operationalcredentials.NOCStruct, error)",
			"SignVIDVerification(ctx context.Context, peer Peer, fabricIndex datatype.FabricIndex, clientChallenge []byte) (resp operationalcredentials.SignVidVerificationResponse, attestationChallenge []byte, err error)",
		},
	}, {
		name: "TrustAnchors",
		doc: []string{
			"TrustAnchors finds the globally trusted root of a vendor (the DCL's",
			"Operational Trust Anchors) for the Vendor ID Verification of a",
			"joint commissioning: the root of vendorID whose subject key id is",
			"subjectKeyID. ctx is the verification's; an error, or no port, fails",
			"the verification closed and the joint commissioning answers",
			"VendorIDVerificationFailed (jointfabric.AdministratorConfig.TrustAnchors,",
			"owner decisions 190 and 235). jcm.SelfAnchored, the commissioner's",
			"own RCAC, verifies nothing about the vendor: a host that opts into",
			"it, for tests or a self-minted fabric, implements this port by",
			"calling it with the ctx it is given.",
		},
		methods: []string{
			"LookupTrustAnchor(ctx context.Context, vendorID datatype.VendorID, subjectKeyID []byte) (globallyTrustedRoot []byte, err error)",
		},
	}}, types: []string{
		"// Peer is the commissioner a CommissionerReach reaches: the fabric",
		"// index and the node id of the session that invoked",
		"// AnnounceJointFabricAdministrator.",
		"type Peer struct {",
		"\tFabricIndex datatype.FabricIndex",
		"\tNodeID      datatype.NodeID",
		"}",
	}, imports: []string{"thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"}},
}

func init() {
	mergePorts(ports, jointFabricPorts, "ports_jointfabric.go")
}
