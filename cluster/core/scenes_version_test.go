// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core_test

import (
	"context"
	"testing"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/modeselect"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	msdef "thingfabric.dev/go-fabric/cluster/spec/modeselect"
	scenesdef "thingfabric.dev/go-fabric/cluster/spec/scenesmanagement"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// sceneModes is a device with the modes 1, 4 and 8.
type sceneModes struct {
	mode    uint8
	changes int
}

func (*sceneModes) ModeDescription(context.Context) string      { return "Programme" }
func (*sceneModes) ModeNamespace(context.Context) (uint8, bool) { return 0, false }
func (m *sceneModes) CurrentMode(context.Context) uint8         { return m.mode }
func (m *sceneModes) ChangeToMode(_ context.Context, n uint8) error {
	m.mode, m.changes = n, m.changes+1
	return nil
}

func (*sceneModes) SupportedModes(context.Context) []msdef.ModeOptionStruct {
	return []msdef.ModeOptionStruct{{Label: "one", Mode: 1}, {Label: "four", Mode: 4}, {Label: "eight", Mode: 8}}
}

// versionScenes is a hue light and a ModeSelect with their endpoint's scenes.
type versionScenes struct {
	*core.ScenesManagement
	state *core.ScenesState
	light *light.ColorControlServer
	modes *sceneModes
	mode  *modeselect.Server
	table []byte // as stored
}

func newVersionScenes(t *testing.T, line string, table []byte) *versionScenes {
	t.Helper()
	p, r := versiontest.Of(line), &versionScenes{modes: &sceneModes{mode: 4}, table: table}
	hs := ccdef.EnhancedColorModeCurrentHueAndCurrentSaturation
	var err error
	if r.light, err = light.New(light.Config{
		Version: p, Features: ccdef.FeatureHueSaturation | ccdef.FeatureEnhancedHue,
		InitialColorMode: &hs, InitialHue: 100, InitialEnhancedHue: 100 << 8, InitialSaturation: 200,
	}); err != nil {
		t.Fatal(err)
	}
	if r.mode, err = modeselect.New(modeselect.Config{Version: p, Source: r.modes}); err != nil {
		t.Fatal(err)
	}
	r.state = mustNew(core.NewScenesState(core.ScenesStateConfig{
		Version: p,
		Load:    func(context.Context) ([]byte, error) { return r.table, nil },
		Save:    func(_ context.Context, b []byte) error { r.table = b; return nil },
	}))
	if r.ScenesManagement, err = core.NewScenesManagement(core.ScenesConfig{
		Version: p, State: r.state,
		Siblings:    func() []contract.ClusterServer { return []contract.ClusterServer{r.light, r.mode} },
		ListFabrics: func(context.Context) ([]datatype.FabricIndex, error) { return []datatype.FabricIndex{1}, nil },
	}); err != nil {
		t.Fatal(err)
	}
	r.light.SetScenes(r)
	r.mode.SetScenes(r)
	return r
}

// stored are the values ViewScene answers for scene 1, by cluster.
func (r *versionScenes) stored(t *testing.T) map[datatype.ClusterID]map[datatype.AttributeID]uint64 {
	t.Helper()
	v := invoke(t, r.ScenesManagement, scenesdef.CmdViewScene, scenesdef.ViewSceneRequest{SceneId: 1}).(scenesdef.ViewSceneResponse)
	if v.Status != contract.StatusSuccess {
		t.Fatalf("ViewScene: %v", v.Status)
	}
	out := map[datatype.ClusterID]map[datatype.AttributeID]uint64{}
	for _, set := range *v.ExtensionFieldSetStructs {
		out[set.ClusterId] = map[datatype.AttributeID]uint64{}
		for _, p := range set.AttributeValueList {
			if p.ValueUnsigned8 != nil {
				out[set.ClusterId][p.AttributeId] = uint64(*p.ValueUnsigned8)
			} else {
				out[set.ClusterId][p.AttributeId] = uint64(*p.ValueUnsigned16)
			}
		}
	}
	return out
}

func (r *versionScenes) valid(t *testing.T) bool {
	t.Helper()
	v, ok := r.MatterRead(fabric1, scenesdef.AttrFabricSceneInfo)
	info, _ := v.([]scenesdef.SceneInfoStruct)
	if !ok || len(info) != 1 {
		t.Fatalf("FabricSceneInfo: %+v, %t", v, ok)
	}
	return info[0].SceneValid
}

func (r *versionScenes) hue(t *testing.T) (hue, saturation uint8) {
	t.Helper()
	read := func(id datatype.AttributeID) uint8 {
		v, ok := r.light.MatterRead(t.Context(), id)
		n, isNumber := v.(uint8)
		if !ok || !isNumber {
			t.Fatalf("attribute 0x%04X: %T %v", id, v, v)
		}
		return n
	}
	return read(ccdef.AttrCurrentHue), read(ccdef.AttrCurrentSaturation)
}

// TestScenesOfTheVersion stores a scene, takes the light and the device
// elsewhere and recalls it. At 1.7 the scene holds CurrentHue beside
// EnhancedCurrentHue and ModeSelect's CurrentMode, and brings all three back
// (BD-Matter-Preview17-ColorScenes, BD-Matter-Preview17-ModeSelectScenes); at
// 1.6 it holds neither, the hue and the mode stay where they are, and a mode
// change leaves the scene valid.
func TestScenesOfTheVersion(t *testing.T) {
	t.Parallel()
	for _, line := range []string{versiontest.Current, "1.7"} {
		next := line == "1.7"
		r := newVersionScenes(t, line, nil)
		invoke(t, r.ScenesManagement, scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1})
		got := r.stored(t)
		hue, hasHue := got[ccdef.ClusterID][ccdef.AttrCurrentHue]
		mode, hasMode := got[msdef.ClusterID][msdef.AttrCurrentMode]
		if hasHue != next || hasMode != next || next && (hue != 100 || mode != 4) {
			t.Errorf("Matter %s stored %v", line, got)
		}
		if ehue := got[ccdef.ClusterID][ccdef.AttrEnhancedCurrentHue]; ehue != 100<<8 {
			t.Errorf("Matter %s stored the enhanced hue %d", line, ehue)
		}

		if _, err := r.mode.MatterInvoke(fabric1, msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 4}); err != nil {
			t.Fatal(err)
		}
		if !r.valid(t) {
			t.Errorf("Matter %s: a change to the current mode ended the scene", line)
		}
		if _, err := r.mode.MatterInvoke(fabric1, msdef.CmdChangeToMode, msdef.ChangeToModeRequest{NewMode: 8}); err != nil {
			t.Fatal(err)
		}
		if r.valid(t) == next {
			t.Errorf("Matter %s: scene valid %t after another mode", line, !next)
		}
		if _, err := r.light.MatterInvoke(fabric1, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 20, Saturation: 30}); err != nil {
			t.Fatal(err)
		}

		invoke(t, r.ScenesManagement, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1})
		wantHue, wantMode := uint8(20), uint8(8)
		if next {
			wantHue, wantMode = 100, 4
		}
		if hue, sat := r.hue(t); hue != wantHue || sat != 200 {
			t.Errorf("Matter %s recalled hue %d, saturation %d; want %d, 200", line, hue, sat, wantHue)
		}
		if r.modes.mode != wantMode {
			t.Errorf("Matter %s recalled mode %d, want %d", line, r.modes.mode, wantMode)
		}
		if !r.valid(t) {
			t.Errorf("Matter %s: the recalled scene is not valid", line)
		}
	}
}

// TestAddSceneOfTheVersion: AddScene takes the values the version stores. At
// 1.6 CurrentHue is no scene-able attribute, INVALID_COMMAND, and ModeSelect
// takes no part, so its set is passed over; at 1.7 both are stored, the mode
// as it was sent, and the recall takes the closest supported one.
func TestAddSceneOfTheVersion(t *testing.T) {
	t.Parallel()
	pair := func(id datatype.AttributeID, v uint8) scenesdef.AttributeValuePairStruct {
		return scenesdef.AttributeValuePairStruct{AttributeId: id, ValueUnsigned8: &v}
	}
	add := func(r *versionScenes, sets ...scenesdef.ExtensionFieldSetStruct) contract.Status {
		return invoke(t, r.ScenesManagement, scenesdef.CmdAddScene, scenesdef.AddSceneRequest{SceneId: 1, ExtensionFieldSetStructs: sets}).(scenesdef.AddSceneResponse).Status
	}
	color := scenesdef.ExtensionFieldSetStruct{ClusterId: ccdef.ClusterID, AttributeValueList: []scenesdef.AttributeValuePairStruct{
		pair(ccdef.AttrCurrentHue, 60), pair(ccdef.AttrCurrentSaturation, 70), pair(ccdef.AttrEnhancedColorMode, 0),
	}}
	mode := scenesdef.ExtensionFieldSetStruct{ClusterId: msdef.ClusterID, AttributeValueList: []scenesdef.AttributeValuePairStruct{pair(msdef.AttrCurrentMode, 6)}}
	now, next := newVersionScenes(t, versiontest.Current, nil), newVersionScenes(t, "1.7", nil)

	if got := add(now, color); got != contract.StatusInvalidCommand {
		t.Errorf("Matter 1.6, CurrentHue: %v, want INVALID_COMMAND", got)
	}
	if got := add(now, mode); got != contract.StatusSuccess || len(now.stored(t)) != 0 {
		t.Errorf("Matter 1.6, ModeSelect: %v, stored %v; want success and nothing", got, now.stored(t))
	}
	if got := add(next, color, mode); got != contract.StatusSuccess {
		t.Fatalf("Matter 1.7: %v", got)
	}
	if got := next.stored(t); got[msdef.ClusterID][msdef.AttrCurrentMode] != 6 || got[ccdef.ClusterID][ccdef.AttrCurrentHue] != 60 {
		t.Errorf("Matter 1.7 stored %v", got)
	}
	next.modes.mode = 1
	invoke(t, next.ScenesManagement, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1})
	if hue, sat := next.hue(t); hue != 60 || sat != 70 || next.modes.mode != 4 {
		t.Errorf("Matter 1.7 recalled hue %d, saturation %d, mode %d; want 60, 70, 4 (6 is as far from 8)", hue, sat, next.modes.mode)
	}

	// A scene without CurrentHue, as one stored at 1.6, moves the saturation
	// alone at 1.7 too.
	color.AttributeValueList = color.AttributeValueList[1:]
	if got := add(next, color); got != contract.StatusSuccess {
		t.Fatal(got)
	}
	if _, err := next.light.MatterInvoke(fabric1, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 20, Saturation: 30}); err != nil {
		t.Fatal(err)
	}
	invoke(t, next.ScenesManagement, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1})
	if hue, sat := next.hue(t); hue != 20 || sat != 70 {
		t.Errorf("Matter 1.7, a scene without CurrentHue: hue %d, saturation %d; want 20, 70", hue, sat)
	}
}

// TestAStoredTableOfTheNextVersion: a node that goes back from 1.7 to 1.6
// loads the table it stored, and what is no scene-able attribute at 1.6 is
// neither answered nor recalled.
func TestAStoredTableOfTheNextVersion(t *testing.T) {
	t.Parallel()
	next := newVersionScenes(t, "1.7", nil)
	invoke(t, next.ScenesManagement, scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1})
	now := newVersionScenes(t, versiontest.Current, next.table)
	if got := now.stored(t); len(got[ccdef.ClusterID]) == 0 || len(got[msdef.ClusterID]) != 0 {
		t.Errorf("Matter 1.6 answers %v", got)
	}
	now.modes.mode = 8
	if _, err := now.light.MatterInvoke(fabric1, ccdef.CmdMoveToHueAndSaturation, ccdef.MoveToHueAndSaturationRequest{Hue: 20, Saturation: 30}); err != nil {
		t.Fatal(err)
	}
	invoke(t, now.ScenesManagement, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1})
	if hue, sat := now.hue(t); hue != 20 || sat != 200 || now.modes.mode != 8 || now.modes.changes != 0 {
		t.Errorf("Matter 1.6 recalled hue %d, saturation %d, mode %d; want 20, 200 and the mode left alone", hue, sat, now.modes.mode)
	}
}

// hostHueLight is a host's own ColorControl server in the hue and saturation
// mode, without an apply function; it records its MoveToHueAndSaturation.
type hostHueLight struct {
	sceneColor
	move ccdef.MoveToHueAndSaturationRequest
}

func (h *hostHueLight) MatterRead(ctx context.Context, a datatype.AttributeID) (any, bool) {
	if a == ccdef.AttrCurrentHue {
		return uint8(90), true
	}
	return h.sceneColor.MatterRead(ctx, a)
}

func (h *hostHueLight) MatterDescribe() contract.ClusterDescription {
	d := h.sceneColor.MatterDescribe()
	d.Attributes = append(d.Attributes, ccdef.AttrCurrentHue)
	return d
}

func (h *hostHueLight) MatterInvoke(_ context.Context, _ datatype.CommandID, f any) (any, error) {
	h.move, _ = f.(ccdef.MoveToHueAndSaturationRequest)
	return nil, nil
}

// TestSceneOfAHostsOwnHueLight: a host's own server, recalled through its
// commands, gets the scene's CurrentHue at 1.7 and the enhanced hue's upper
// octet at 1.6, where the scene has no other.
func TestSceneOfAHostsOwnHueLight(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]uint8{versiontest.Current: 0x20, "1.7": 90} {
		p, light := versiontest.Of(line), &hostHueLight{}
		s, err := core.NewScenesManagement(core.ScenesConfig{
			Version: p, State: mustNew(core.NewScenesState(core.ScenesStateConfig{Version: p})),
			Siblings: func() []contract.ClusterServer { return []contract.ClusterServer{light} },
		})
		if err != nil {
			t.Fatal(err)
		}
		invoke(t, s, scenesdef.CmdStoreScene, scenesdef.StoreSceneRequest{SceneId: 1})
		invoke(t, s, scenesdef.CmdRecallScene, scenesdef.RecallSceneRequest{SceneId: 1})
		if light.move.Hue != want || light.move.Saturation != 100 {
			t.Errorf("Matter %s: hue %d, saturation %d; want %d, 100", line, light.move.Hue, light.move.Saturation, want)
		}
	}
}
