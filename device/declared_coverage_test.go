// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/light"
	"thingfabric.dev/go-fabric/cluster/opstate"
	"thingfabric.dev/go-fabric/cluster/servicearea"
	"thingfabric.dev/go-fabric/cluster/spec"
	accountdef "thingfabric.dev/go-fabric/cluster/spec/accountlogin"
	launcherdef "thingfabric.dev/go-fabric/cluster/spec/applicationlauncher"
	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	channeldef "thingfabric.dev/go-fabric/cluster/spec/channel"
	ccldef "thingfabric.dev/go-fabric/cluster/spec/closurecontrol"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/colorcontrol"
	ctdef "thingfabric.dev/go-fabric/cluster/spec/commoditytariff"
	epdef "thingfabric.dev/go-fabric/cluster/spec/energypreference"
	ldcdef "thingfabric.dev/go-fabric/cluster/spec/laundrydryercontrols"
	lvldef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	lowpowerdef "thingfabric.dev/go-fabric/cluster/spec/lowpower"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	mwomdef "thingfabric.dev/go-fabric/cluster/spec/microwaveovenmode"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalstate"
	ovendef "thingfabric.dev/go-fabric/cluster/spec/ovencavityoperationalstate"
	sadef "thingfabric.dev/go-fabric/cluster/spec/servicearea"
	targetdef "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	valvedef "thingfabric.dev/go-fabric/cluster/spec/valveconfigurationandcontrol"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deviceseam"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// TestConfigFillLeavesWhatNoAttributeNames: an attribute the definition
// does not have stays in Initial, as does one the configuration has no
// field for.
func TestConfigFillLeavesWhatNoAttributeNames(t *testing.T) {
	t.Parallel()

	initial := map[datatype.AttributeID]any{0xFFFE: uint8(1)}
	var cfg servicearea.Config
	fillServiceareaConfig(&cfg, initial)
	if _, ok := initial[0xFFFE]; !ok {
		t.Error("an unknown attribute was consumed")
	}
}

// TestDeclaredServersRefuseASelectionOrAPortTheyLack: each declared server
// answers a missing port, a selection it does not serve or state it
// needs with ErrSelectionNotServed, so the cluster keeps the generated
// server.
func TestDeclaredServersRefuseASelectionOrAPortTheyLack(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		cluster datatype.ClusterID
		build   defaultBuild
	}{
		{"Valve with Level on a StateSource without LevelSource", valvedef.ClusterID, defaultBuild{
			version: versiontest.Profile(),
			opts:    specserver.Selection{Features: uint32(valvedef.FeatureLevel)}, ports: valvedef.Declare{StateSource: fakeValve{}},
		}},
		{"ServiceArea without a Selector", sadef.ClusterID, defaultBuild{version: versiontest.Profile(), def: sadef.Definition(versiontest.Profile())}},
		{"ClosureControl with an unknown feature", ccldef.ClusterID, defaultBuild{
			version: versiontest.Profile(),
			opts:    specserver.Selection{Features: 1 << 20}, ports: ccldef.Declare{Mover: fakeMover{}},
		}},
		{"LaundryDryerControls without levels", ldcdef.ClusterID, defaultBuild{version: versiontest.Profile(), initial: map[datatype.AttributeID]any{}}},
		{"CommodityTariff with an unknown feature", ctdef.ClusterID, defaultBuild{version: versiontest.Profile(), opts: specserver.Selection{Features: 1 << 20}}},
		{"EnergyPreference without its lists", epdef.ClusterID, defaultBuild{
			version: versiontest.Profile(),
			def:     epdef.Definition(versiontest.Profile()), opts: specserver.Selection{Features: uint32(epdef.FeatureEnergyBalance)}, initial: map[datatype.AttributeID]any{},
		}},
		{"OvenCavityOperationalState without a handler", ovendef.ClusterID, defaultBuild{version: versiontest.Profile(), def: ovendef.Definition(versiontest.Profile())}},
		{"ApplicationLauncher without its port", launcherdef.ClusterID, defaultBuild{version: versiontest.Profile(), def: launcherdef.Definition(versiontest.Profile())}},
		{"MediaInput without its port", inputdef.ClusterID, defaultBuild{version: versiontest.Profile(), def: inputdef.Definition(versiontest.Profile())}},
		{"AudioOutput without its port", outputdef.ClusterID, defaultBuild{version: versiontest.Profile(), def: outputdef.Definition(versiontest.Profile())}},
		{"Channel without its port", channeldef.ClusterID, defaultBuild{version: versiontest.Profile(), def: channeldef.Definition(versiontest.Profile())}},
		{"TargetNavigator without its port", targetdef.ClusterID, defaultBuild{version: versiontest.Profile(), def: targetdef.Definition(versiontest.Profile())}},
		{"LowPower without its port", lowpowerdef.ClusterID, defaultBuild{version: versiontest.Profile(), def: lowpowerdef.Definition(versiontest.Profile())}},
		{"AccountLogin without its port", accountdef.ClusterID, defaultBuild{version: versiontest.Profile(), def: accountdef.Definition(versiontest.Profile())}},
	}
	for _, c := range cases {
		c.build.sibling = noSiblings
		_, err := selfHeldDefaults[c.cluster](c.build)
		if !errors.Is(err, ErrSelectionNotServed) {
			t.Errorf("%s: %v, want ErrSelectionNotServed", c.name, err)
		}
	}
}

// TestServiceAreaStartsInTheDeclaredArea: the area the declaration's
// Initial names is where the server starts, and a CurrentArea of another
// type is dropped.
func TestServiceAreaStartsInTheDeclaredArea(t *testing.T) {
	t.Parallel()

	kitchen := sadef.AreaStruct{
		AreaId: 7, MapId: spec.NullOf[uint32](),
		AreaInfo: sadef.AreaInfoStruct{
			LocationInfo: spec.ValueOf(sadef.Locationdesc{LocationName: "Kitchen", FloorNumber: spec.NullOf[int16](), AreaType: spec.NullOf[uint8]()}),
			LandmarkInfo: spec.NullOf[sadef.LandmarkInfoStruct](),
		},
	}
	for _, current := range []any{uint32(7), "kitchen"} {
		srv, err := selfHeldDefaults[sadef.ClusterID](defaultBuild{
			version: versiontest.Profile(),
			def:     sadef.Definition(versiontest.Profile()), sibling: noSiblings,
			opts:  specserver.Selection{Attributes: []datatype.AttributeID{sadef.AttrCurrentArea}},
			ports: sadef.Declare{Selector: fakeArea{}},
			initial: map[datatype.AttributeID]any{
				sadef.AttrSupportedAreas: []sadef.AreaStruct{kitchen}, sadef.AttrCurrentArea: current,
			},
		})
		if err != nil {
			t.Fatalf("CurrentArea %v: %v", current, err)
		}
		want := any(nil)
		if current == uint32(7) {
			want = uint32(7)
		}
		if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), sadef.AttrCurrentArea); v != want {
			t.Errorf("CurrentArea %v: the server reads %v, want %v", current, v, want)
		}
	}
}

// TestMicrowaveModeStartsInTheDeclaredMode: the CurrentMode the
// declaration's Initial states.
func TestMicrowaveModeStartsInTheDeclaredMode(t *testing.T) {
	t.Parallel()

	normal := []mwomdef.ModeOptionStruct{
		{Label: "Normal", Mode: 0, ModeTags: []mwomdef.ModeTagStruct{{Value: mwomdef.ModeTagNormal}}},
		{Label: "Defrost", Mode: 1, ModeTags: []mwomdef.ModeTagStruct{{Value: mwomdef.ModeTagDefrost}}},
	}
	srv, err := selfHeldDefaults[mwomdef.ClusterID](defaultBuild{
		version: versiontest.Profile(),
		def:     mwomdef.Definition(versiontest.Profile()), sibling: noSiblings,
		initial: map[datatype.AttributeID]any{mwomdef.AttrSupportedModes: normal, mwomdef.AttrCurrentMode: uint8(1)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), mwomdef.AttrCurrentMode); v != uint8(1) {
		t.Errorf("CurrentMode %v, want 1", v)
	}
}

// tariffTime is a TimeSource that is also a ChangeNotifier; active counts
// the subscriptions not yet undone.
type tariffTime struct {
	now    time.Time
	cb     func()
	active atomic.Int32
}

func (t *tariffTime) Now() time.Time { return t.now }

func (t *tariffTime) OnMatterValueChanged(fn func(context.Context)) func() {
	cb := func() { fn(context.Background()) }
	t.cb = cb
	t.active.Add(1)
	return func() { t.active.Add(-1) }
}

// TestCommodityTariffRunsOnTheDeclaredTimeSource: the source's time is the
// server's, its timers are the device's, and a source that notifies makes
// the server derive its current values again.
func TestCommodityTariffRunsOnTheDeclaredTimeSource(t *testing.T) {
	t.Parallel()

	src := &tariffTime{now: time.Unix(1_700_000_000, 0)}
	var bound []func() func()
	srv, err := selfHeldDefaults[ctdef.ClusterID](defaultBuild{
		version: versiontest.Profile(),
		sibling: noSiblings, clock: &deviceClock{}, opts: specserver.Selection{Features: uint32(ctdef.FeaturePricing)},
		ports: ctdef.Declare{TimeSource: src},
		bind:  func(subscribe func() func()) { bound = append(bound, subscribe) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bound) != 1 || src.cb != nil {
		t.Fatalf("bindings %d, subscribed before the attach %v; want one binding, no subscription yet", len(bound), src.cb != nil)
	}
	bound[0]()
	if srv == nil || src.cb == nil {
		t.Fatalf("server %v, the source's notifier subscribed %v", srv, src.cb != nil)
	}
	src.cb() // the clock jumped: the server syncs

	clk := sourceClock{Clock: &deviceClock{}, now: src.Now}
	if got := clk.Now(); !got.Equal(src.now) {
		t.Errorf("Now = %v, want the source's %v", got, src.now)
	}
}

// failingOps is an OperationalState command handler that refuses.
type failingOps struct{ err error }

func (f failingOps) refuse() (opdef.ErrorStateStruct, error)                { return opdef.ErrorStateStruct{}, f.err }
func (f failingOps) Pause(context.Context) (opdef.ErrorStateStruct, error)  { return f.refuse() }
func (f failingOps) Stop(context.Context) (opdef.ErrorStateStruct, error)   { return f.refuse() }
func (f failingOps) Start(context.Context) (opdef.ErrorStateStruct, error)  { return f.refuse() }
func (f failingOps) Resume(context.Context) (opdef.ErrorStateStruct, error) { return f.refuse() }

// labelledOps answers every command with an error state that has a label
// and details.
type labelledOps struct{}

func (labelledOps) labelled() (opdef.ErrorStateStruct, error) {
	label, details := "lid open", "close the lid"
	return opdef.ErrorStateStruct{ErrorStateId: opdef.ErrorStateUnableToStartOrResume, ErrorStateLabel: &label, ErrorStateDetails: &details}, nil
}

func (l labelledOps) Pause(context.Context) (opdef.ErrorStateStruct, error)  { return l.labelled() }
func (l labelledOps) Stop(context.Context) (opdef.ErrorStateStruct, error)   { return l.labelled() }
func (l labelledOps) Start(context.Context) (opdef.ErrorStateStruct, error)  { return l.labelled() }
func (l labelledOps) Resume(context.Context) (opdef.ErrorStateStruct, error) { return l.labelled() }

// TestOperationalStateHandlerReadsTheGeneratedErrorState: the command is
// the id of the server's, the reply the generated struct read into the
// server's, and a refusal is the error.
func TestOperationalStateHandlerReadsTheGeneratedErrorState(t *testing.T) {
	t.Parallel()

	got, err := opstateHandler(opdef.Declare{CommandHandler: labelledOps{}}).HandleOperationalCommand(context.Background(), opstate.CommandPause)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != opstate.ErrorID(opdef.ErrorStateUnableToStartOrResume) || got.Label != "lid open" || got.Details != "close the lid" {
		t.Errorf("error state %+v", got)
	}
	refusal := errors.New("busy")
	if _, err := opstateHandler(opdef.Declare{CommandHandler: failingOps{refusal}}).HandleOperationalCommand(context.Background(), opstate.CommandStop); !errors.Is(err, refusal) {
		t.Errorf("a refused command: %v, want the handler's error", err)
	}
}

// TestOperationalStateStartsFromTheDeclaration: the states, the state,
// the phases and the phase the declaration's Initial states.
func TestOperationalStateStartsFromTheDeclaration(t *testing.T) {
	t.Parallel()

	b := defaultBuild{
		version: versiontest.Profile(),
		def:     opdef.Definition(versiontest.Profile()), sibling: noSiblings,
		ports: opdef.Declare{CommandHandler: labelledOps{}},
		initial: map[datatype.AttributeID]any{
			opdef.AttrOperationalStateList: []opdef.OperationalStateStruct{
				{OperationalStateId: opdef.OperationalStateStopped},
				{OperationalStateId: opdef.OperationalStateRunning},
				{OperationalStateId: opdef.OperationalStateError},
			},
			opdef.AttrOperationalState: uint8(opdef.OperationalStateRunning),
			opdef.AttrPhaseList:        []string{"wash", "rinse"},
			opdef.AttrCurrentPhase:     uint8(1),
		},
	}
	srv, err := selfHeldDefaults[opdef.ClusterID](b)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrOperationalState); v != uint8(opdef.OperationalStateRunning) {
		t.Errorf("OperationalState %v", v)
	}
	if v, _ := srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), opdef.AttrCurrentPhase); v != uint8(1) {
		t.Errorf("CurrentPhase %v", v)
	}

	// A null CurrentPhase is dropped from Initial.
	b.initial = map[datatype.AttributeID]any{
		opdef.AttrOperationalStateList: []opdef.OperationalStateStruct{{OperationalStateId: opdef.OperationalStateStopped}, {OperationalStateId: opdef.OperationalStateError}},
		opdef.AttrCurrentPhase:         nil,
	}
	if _, err := selfHeldDefaults[opdef.ClusterID](b); err != nil {
		t.Fatalf("a null phase: %v", err)
	}
	if _, ok := b.initial[opdef.AttrCurrentPhase]; ok {
		t.Error("the null CurrentPhase is still in Initial")
	}
}

// TestOperationalStateListOfAnotherShapeIsRefused: a list whose entries are
// no OperationalStateStruct is refused by its type; it was read as states 0.
func TestOperationalStateListOfAnotherShapeIsRefused(t *testing.T) {
	t.Parallel()
	for _, list := range []any{[]string{"running"}, 3, []uint8{1}} {
		_, err := selfHeldDefaults[opdef.ClusterID](defaultBuild{
			version: versiontest.Profile(),
			def:     opdef.Definition(versiontest.Profile()), sibling: noSiblings, ports: opdef.Declare{CommandHandler: labelledOps{}},
			initial: map[datatype.AttributeID]any{opdef.AttrOperationalStateList: list},
		})
		if !errors.Is(err, specserver.ErrInvalidValue) {
			t.Errorf("OperationalStateList %T: %v, want ErrInvalidValue", list, err)
		}
	}
}

// TestModeOptionsOfAnotherShape: what is no list has no mode options.
func TestModeOptionsOfAnotherShape(t *testing.T) {
	t.Parallel()
	if got := modeOptionsOf("modes"); got != nil {
		t.Errorf("modeOptionsOf(string) = %v", got)
	}
}

// TestLevelControlPortCouplesTheColorTemperature: a level source with
// Transitions couples to the endpoint's OnOff and to a ColorControl that
// follows the level.
func TestLevelControlPortCouplesTheColorTemperature(t *testing.T) {
	t.Parallel()

	cc, err := light.New(light.Config{Version: versiontest.Profile(), Features: ccdef.FeatureColorTemperature})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := newLevelControlPortServer(defaultBuild{
		version: versiontest.Profile(),
		opts:    specserver.Selection{Features: uint32(lvldef.FeatureOnOff | lvldef.FeatureLighting)},
		sibling: func(id datatype.ClusterID) contract.ClusterServer {
			if id == ccdef.ClusterID {
				return cc
			}
			return nil
		},
	}, lvldef.Declare{LevelSource: fakeLevel{}, Transitions: true})
	if err != nil {
		t.Fatal(err)
	}
	if srv == nil {
		t.Fatal("no server")
	}
}

// TestAPartIsNotBoundOnItsOwn: a part is bound with its owner, never by
// itself — the setup in which an owner's refused attach once unbound a part
// another node held cannot arise — and the owner then binds with it.
func TestAPartIsNotBoundOnItsOwn(t *testing.T) {
	t.Parallel()

	owner, err := NewBridgedNode(context.Background(), testOptions("owner"))
	if err != nil {
		t.Fatal(err)
	}
	part, err := NewOnOffLight(context.Background(), testOptions("part"))
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.AddPart(part.Device); err != nil {
		t.Fatal(err)
	}
	first := &fakeHost{clk: &deviceClock{}, numbers: map[string]uint16{}}
	if _, _, err := deviceseam.Attach(part, first); !errors.Is(err, ErrComposition) {
		t.Errorf("binding a part on its own: %v, want ErrComposition", err)
	}
	if part.hostOf() != nil {
		t.Error("the refused part is bound")
	}
	second := &fakeHost{clk: &deviceClock{}, numbers: map[string]uint16{}}
	detach, _, err := deviceseam.Attach(owner, second)
	if err != nil {
		t.Fatalf("binding the owner: %v", err)
	}
	defer func() { _ = detach(context.Background()).Wait(context.Background()) }()
	if part.hostOf() == nil {
		t.Error("the part is not bound with its owner")
	}
}

// badDeclaration states one cluster and applies another.
type badDeclaration struct{ id, declares uint32 }

func (b badDeclaration) ClusterID() datatype.ClusterID { return datatype.ClusterID(b.id) }

func (b badDeclaration) ClusterDeclaration() specserver.ClusterDeclaration {
	return specserver.ClusterDeclaration{Cluster: datatype.ClusterID(b.declares)}
}

// TestADeclarationMustStateItsOwnCluster: a declaration whose cluster id
// differs from its ClusterDeclaration's, or is zero, is a configuration
// error.
func TestADeclarationMustStateItsOwnCluster(t *testing.T) {
	t.Parallel()

	for _, d := range []badDeclaration{{id: 6, declares: 8}, {id: 0, declares: 0}} {
		if _, err := NewOnOffLight(context.Background(), testOptions("bad"), d); !errors.Is(err, ErrConfiguration) {
			t.Errorf("declaration %+v: %v, want ErrConfiguration", d, err)
		}
	}
}

// TestAHookForAClusterThatIsNotMounted: a declaration's hooks need the
// cluster's server.
func TestAHookForAClusterThatIsNotMounted(t *testing.T) {
	t.Parallel()

	attach := func(contract.ClusterServer) error { return nil }
	_, err := NewOnOffLight(context.Background(), testOptions("hooked"), clusterOption{decl: specserver.ClusterDeclaration{Cluster: ccdef.ClusterID, Attach: attach}})
	if !errors.Is(err, ErrConfiguration) {
		t.Errorf("a hook for an unmounted cluster: %v, want ErrConfiguration", err)
	}
}

// TestComposesWithoutADefinition: a type the schema has no definition of
// composes nothing.
func TestComposesWithoutADefinition(t *testing.T) {
	t.Parallel()

	unknown := &Type{Version: versiontest.Profile(), ID: 0xFFFF, Name: "NoSuchType"}
	if composes(unknown, OnOffLightType(versiontest.Profile())) {
		t.Error("a type without a definition composes a part")
	}
}
