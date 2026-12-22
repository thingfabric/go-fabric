// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"fmt"
	"strings"
	"testing"

	fixedlabeldef "thingfabric.dev/go-fabric/cluster/spec/fixedlabel"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/device"
	epmem "thingfabric.dev/go-fabric/endpoint/memstore"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// TestKeptElsewhereNotRestoredOverTheConfiguration: a stored value of an
// attribute in keptElsewhere — FixedLabel's LabelList — does not replace
// the configured one at the start, while a stored OnOff of the same
// device, which the persister keeps, is restored (PR D #51,
// notes/parity/by_design.md BD-Matter-NonVolatile-ConfigurationOverStore).
func TestKeptElsewhereNotRestoredOverTheConfiguration(t *testing.T) {
	t.Parallel()
	cfg := minimalConfig(nil)
	st := memstore.New()
	cfg.Store = node.StorePorts{Credentials: st, Endpoints: epmem.New()}
	stored := []fixedlabeldef.LabelStruct{{Label: "room", Value: "attic"}}
	if err := st.SetSettings(t.Context(), map[store.SettingKey]string{
		store.Setting(fmt.Sprintf("nonvolatile.light.%04x.%04x", fixedlabeldef.ClusterID, fixedlabeldef.AttrLabelList)): nvStoredTLV(t, stored),
		store.Setting(fmt.Sprintf("nonvolatile.light.%04x.%04x", onoffdef.ClusterID, onoffdef.AttrOnOff)):               nvStoredTLV(t, true),
	}); err != nil {
		t.Fatal(err)
	}
	configured := []fixedlabeldef.LabelStruct{{Label: "room", Value: "hall"}}
	n, ep := nvRun(t, cfg, nvCase{key: "light", build: nvDevice(device.NewOnOffLight, fixedlabeldef.Declare{Initial: fixedlabeldef.Patch{LabelList: &configured}})})
	if got := dispatchRead(t, n, attrPath(ep, onoffdef.ClusterID, onoffdef.AttrOnOff)); got != "true" {
		t.Fatalf("OnOff %s, want the stored true", got)
	}
	if got := dispatchRead(t, n, attrPath(ep, fixedlabeldef.ClusterID, fixedlabeldef.AttrLabelList)); !strings.Contains(got, "hall") || strings.Contains(got, "attic") {
		t.Errorf("LabelList %s, want the configured hall, not the stored attic", got)
	}
}
