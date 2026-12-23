// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

package main

// The host ports of the Joint Fabric servers: the Datastore's sync to
// the member nodes and its persistence, the Administrator's ICAC CSR and
// its reach back to the commissioner that announces itself.
// cluster/jointfabric names each by alias. The module holds the tables,
// the refresh, the commands' rules and the trust verification; the
// host's admin application reaches the nodes and holds the administrator
// key.
var jointFabricPorts = map[string]portSet{
	"JointFabricDatastore": {chip: "2025 Project CHIP Authors", ports: []portDecl{{
		name: "DatastoreSync",
		doc: []string{
			"DatastoreSync carries the datastore's entries to the member nodes",
			"and fetches their lists — connectedhomeip's",
			"JointFabricDatastore::Delegate (JointFabricDatastore.h:305-441 at",
			"043d5633). For one node the datastore makes one call at a time, in",
			"the order the administrator changed the entries; calls for different",
			"nodes run side by side, and none holds the datastore's lock. A call",
			"must not change the same node's entries through the datastore: it",
			"would wait for itself.",
			"",
			"SyncEndpointGroupID and SyncNodeKeySet bring one entry to the node:",
			"DeletePending removes it, any other state adds it or writes its new",
			"value. SyncNodeKeySet writes the key set the datastore holds under",
			"the entry's id (Datastore.GroupKeySetList); SyncGroupKeySet carries",
			"the key set itself.",
			"",
			"SyncBindings and SyncACLs write the node's whole list,",
			"SyncEndpointBindings one endpoint's, an empty list included. A",
			"node's entries have no list id, so the datastore reads the list,",
			"edits one entry in by its value and writes the list back; the",
			"delegate's writes of one binding and of one ACL entry",
			"(JointFabricDatastore.h:336-342, :370-376 at 043d5633) have no counterpart",
			"here. A fetched entry needs no list id and goes back as fetched.",
			"",
			"An error is recorded on the entry as CommitFailed: the FailureCode is",
			"the IM status the error names (contract.StatusError), TIMEOUT for a",
			"deadline, else FAILURE. The next RefreshNode sends the entry again,",
			"or drops it for CONSTRAINT_ERROR and RESOURCE_EXHAUSTED, so an error",
			"should name the status the node answered. A Fetch that fails fails",
			"the sync it is for, and ends a refresh except of an endpoint's groups",
			"or bindings.",
		},
		field: "Sync",
		methods: []string{
			"SyncEndpointGroupID(ctx context.Context, nodeID datatype.NodeID, entry DatastoreEndpointGroupIDEntryStruct) error",
			"SyncNodeKeySet(ctx context.Context, nodeID datatype.NodeID, entry DatastoreNodeKeySetEntryStruct) error",
			"SyncBindings(ctx context.Context, nodeID datatype.NodeID, entries []DatastoreEndpointBindingEntryStruct) error",
			"SyncEndpointBindings(ctx context.Context, nodeID datatype.NodeID, endpointID datatype.EndpointNumber, entries []DatastoreEndpointBindingEntryStruct) error",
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
			"connectedhomeip keeps all but the node list, which it stores",
			"(JointFabricDatastore.h:884-893, JointFabricDatastore.cpp:216-227 at",
			"043d5633).",
		},
		field: "Store",
		methods: []string{
			"GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error)",
			"SetSetting(ctx context.Context, key store.SettingKey, value string) error",
		},
	}}, imports: []string{"thingfabric.dev/go-fabric/store"}},
	"JointFabricAdministrator": {chip: "2025 Project CHIP Authors", ports: []portDecl{{
		name: "AdministratorPort",
		doc: []string{
			"AdministratorPort is the administrator application's key: IcacCsr",
			"returns the PKCS#10 CSR of the key the administrator's ICAC will",
			"certify — connectedhomeip's JointFabricAdministrator::Delegate",
			"GetIcacCsr (JointFabricAdministrator.h:40 at 043d5633). The",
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
			"VendorIDVerificationFailed (jointfabric.AdministratorConfig.TrustAnchors).",
			"jcm.SelfAnchored, the commissioner's",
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
