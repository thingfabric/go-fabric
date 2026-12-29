// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"slices"
	"testing"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestTagsAndLabelsOfServers: a Descriptor with the TagList feature
// enabled gives BridgedDevice its tags, one without gives none; a
// FixedLabel server its entries. The endpoint publishes its servers as the
// root does, the one place a Descriptor is not built per read.
func TestTagsAndLabelsOfServers(t *testing.T) {
	tag := descdef.Semtag{MfgCode: spec.NullOf[datatype.VendorID](), NamespaceId: 0x07, Tag: 0x02}
	tagged, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0100, Revision: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tagged.EnableTagList(tag); err != nil {
		t.Fatal(err)
	}
	plain, err := core.NewDescriptor(core.DescriptorConfig{Version: versiontest.Profile(), DeviceTypes: []descdef.DeviceTypeStruct{{DeviceType: 0x0100, Revision: 3}}})
	if err != nil {
		t.Fatal(err)
	}
	fixed, err := core.NewFixedLabel(core.FixedLabelConfig{Version: versiontest.Profile(), Labels: []fixedlabeldef.LabelStruct{{Label: "room", Value: "hall"}}})
	if err != nil {
		t.Fatal(err)
	}
	ep := &endpoint.Endpoint{Version: versiontest.Profile(), ID: 0}
	ep.PublishClusterServers([]contract.ClusterServer{tagged, fixed})
	tags, labels := tagsAndLabels(ep)
	if len(tags) != 1 || tags[0].NamespaceId != tag.NamespaceId || tags[0].Tag != tag.Tag {
		t.Errorf("tags = %+v", tags)
	}
	if !slices.Equal(labels, []Label{{Label: "room", Value: "hall"}}) {
		t.Errorf("labels = %+v", labels)
	}
	ep.PublishClusterServers([]contract.ClusterServer{plain})
	if tags, labels := tagsAndLabels(ep); tags != nil || labels != nil {
		t.Errorf("without TagList and labels: %+v, %+v", tags, labels)
	}
}
