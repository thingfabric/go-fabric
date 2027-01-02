// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package device

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	booleanstatedef "thingfabric.dev/go-fabric/cluster/spec/booleanstate"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	powersourcedef "thingfabric.dev/go-fabric/cluster/spec/powersource"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/internal/deviceseam"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/surface"
)

// Errors New and AddPart wrap.
var (
	// ErrConfiguration: a device the device type or the host's options do
	// not allow.
	ErrConfiguration = errors.New("device: configuration refused")
	// ErrNoDefaultServer: a cluster the device mounts that has no default
	// server here; the host supplies one as the cluster's declared
	// HostServer (<cluster>def.Declare).
	ErrNoDefaultServer = errors.New("device: no default server")
	// ErrComposition: a part the device type does not compose.
	ErrComposition = errors.New("device: composition refused")
)

// Device is one endpoint of a generated device type with its cluster
// servers: matter.js's Endpoint of a MutableEndpoint type
// (packages/node/src/endpoint/Endpoint.ts). It is the endpoint's
// [contract.EndpointSource]; [Device.Spec] hands it to the endpoint
// assembler.
type Device struct {
	// bridgedInfo is what the host declared of the device's
	// BridgedDeviceBasicInformation ([endpoint.Spec.BridgedBasicInformation]).
	bridgedInfo bdbidef.Patch
	// identifyType is the declared IdentifyType ([endpoint.Spec.IdentifyType]).
	identifyType identifydef.IdentifyTypeEnum
	// version is the Matter version the device is built at, that of
	// [Options].Surface.
	version *schema.VersionProfile
	typ     *Type
	opts    Options
	servers []contract.ClusterServer
	// source is what Spec hands the assembler: the device itself, or the
	// device with the host's change notifier ([WithChangeNotifier]).
	source contract.EndpointSource
	// optIn are the assembler's optional clusters the host opted into
	// (the Groups or ScenesManagement declaration).
	optIn []datatype.ClusterID
	// clients are the client clusters the host declared beyond the type's
	// mandatory ones ([WithClientClusters]).
	clients []datatype.ClusterID
	// measured is what the [Measurement] declarations resolved to: the
	// sources Spec hands the assembler and the clusters they serve.
	measured measured
	// bridgedPowerSource is true when the device mounts PowerSource
	// through the BridgedNode rule ([withBridgedPowerSource]): it is a
	// bridged node's, so the device is no part ([Device.AddPart]).
	bridgedPowerSource bool
	// clock is the time source of the servers the device built; queue
	// runs the device's asynchronous callbacks; reachable is what
	// [Device.SetReachable] set. reachMu orders SetReachable's change
	// and the queue of its notifications (reachPending), which one call at
	// a time (reachPublishing) delivers outside the lock, so two
	// concurrent calls tell the host in the order they changed the state;
	// the availability probe reads reachable without it.
	clock           *deviceClock
	queue           *queue
	reachable       atomic.Bool
	reachMu         sync.Mutex
	reachPending    []bool
	reachPublishing bool

	// hosted are the clusters whose server the host supplied (a declared
	// HostServer); ports the host ports each declaration carries, by
	// cluster ([Device.HoldsAttribute]). Both are set once, at New.
	hosted map[datatype.ClusterID]bool
	ports  map[datatype.ClusterID]any

	// bindings are the subscriptions the device's servers hold on host
	// ports (defaultBuild.bind), set once at New. life serialises start,
	// stop and subscribe; running is whether the device runs on a node
	// (its queue), subscribed whether the bindings are subscribed, and
	// unbind undoes them.
	bindings   []func() func()
	life       sync.Mutex
	running    bool
	subscribed bool
	unbind     []func()

	// owner is the device d is a part of ([Device.AddPart]), nil for a
	// device the host adds itself; written under composeMu.
	owner atomic.Pointer[Device]

	// mu guards parts, host and the host statements of opts (Name,
	// Rename, Update); parts change only
	// under composeMu too.
	mu    sync.Mutex
	parts []*Device
	host  deviceseam.Host

	// identify holds the host's Identify and TriggerEffect handlers
	// ([Device.Identify]); never mounted.
	identify *specserver.Server

	// report is the surface report compose and New computed (Surface).
	report surface.Report
}

// Compile-time assertion.
var _ contract.EndpointSource = (*Device)(nil)

// assemblerMounted are the clusters the endpoint assembler mounts on every
// endpoint whose device type asks for them, so the device layer never
// mounts them a second time: Descriptor and BridgedDeviceBasicInformation
// on every bridged endpoint, Identify on every bridged endpoint and on a
// part whose device type mandates it, Groups and ScenesManagement where the
// device type mandates them or allows them and the host opts in
// (its declaration → [endpoint.Spec.OptIn]) — a Groups or ScenesManagement
// server the source supplies is replaced by the stack's
// (endpoint/materialize.go ClusterServers, partClusterServers,
// mountGroups, mountScenes).
var assemblerMounted = map[datatype.ClusterID]string{
	0x001D: "Descriptor",
	0x0039: "BridgedDeviceBasicInformation",
	0x0003: "Identify",
	0x0004: "Groups",
	0x0062: "ScenesManagement",
}

// New returns a device of type t: every server cluster the type mandates,
// and every optional one the host opted in, with its default server or the
// one the host supplied. It refuses what it can judge without a topology —
// a feature selection the cluster or the device type does not allow, a
// cluster the type does not allow, a mandatory cluster without a server —
// and names the schema requirement. The rest of device-type conformance is
// the assembler's ([endpoint.ValidateDeviceTypes], ADR 0016).
//
// The declarations name what the host states beyond the type: a cluster's
// <cluster>def.Declare, or the kit's own options. Every hook a declaration
// carries (OnWrite, Handle…) is installed on its cluster's server, the
// kit's or the host's.
//
// t is of the Matter version of [Options].Surface: New refuses a type of
// another version, and one without ([Type.Version]).
//
// Under [Options].Surface New first rejects a level the policies do not
// know (surface.Policies.Validate). When the specification level does not
// know the type or a cluster the type mandates, or a declaration selects a
// feature the module withholds in the Matter version (spec.ErrFeatureWithheld),
// New returns the device
// together with a *surface.WithheldError (errors.Is surface.ErrWithheld):
// the device serves nothing, its Surface() reports the decisions and the
// withheld elements, and node.Aggregator.Add of it records it as withheld
// and returns the same error. A level is an operator's setting; the host
// decides what to show.
//
// New reads the servers it built: the attributes a value is required of
// and the ones that start at their select default are read through each
// server's MatterRead. A kit server backed by a declared host port (a
// valve's or a fan's state source, …) answers that read from the port, so
// a port the host declares is called from New and must answer then,
// without blocking.
//
// Mirrors matter.js's construction of an Endpoint from its generated
// MutableEndpoint type (packages/node/src/devices/dimmable-light.ts:103-116,
// packages/node/src/endpoint/Endpoint.ts:600-641 at 2fc8945be).
func New(ctx context.Context, t *Type, opts Options, decls ...Declaration) (*Device, error) {
	if t == nil {
		return nil, fmt.Errorf("%w: no device type", ErrConfiguration)
	}
	// The device keeps a copy: a later change of the Type the host passed
	// in changes nothing here.
	t = t.clone()
	if opts.StableKey == nil {
		return nil, fmt.Errorf("%w: %s needs a StableKey", ErrConfiguration, t.Name)
	}
	if err := opts.Surface.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", t.Name, err)
	}
	s := newSettings()
	version, err := opts.Surface.Version.Profile()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", t.Name, err)
	}
	if err := version.Holds(t.Version); err != nil {
		return nil, fmt.Errorf("%w: device type %s: %w", ErrConfiguration, t.Name, err)
	}
	s.version = version
	if opts.StableKey != nil {
		s.key = opts.StableKey.String()
	}
	s.logger = opts.Logger
	if s.logger == nil {
		s.logger = slog.Default()
	}
	for _, decl := range decls {
		if err := s.declare(decl); err != nil {
			return nil, fmt.Errorf("%s: %w", t.Name, err)
		}
	}
	if err := checkBridgedInfoOptions(version, opts, s.bridgedInfo); err != nil {
		return nil, fmt.Errorf("%s: %w", t.Name, err)
	}
	s.clock = &deviceClock{}
	return buildDevice(ctx, t, opts, s)
}

// definitions are the cluster definitions of the device's Matter version.
func (d *Device) definitions() *spec.Definitions {
	return spec.DefinitionsOf(d.version)
}

// checkedOptions is opts as the device keeps it: named, checked, with its
// slices its own.
func checkedOptions(t *Type, opts Options, version *schema.VersionProfile, bridgedPowerSource bool) (Options, error) {
	opts.Name = endpoint.ComposeNodeLabel(version, opts.Name, "")
	for _, id := range opts.DeviceTypes {
		if _, ok := version.DeviceTypeRevision(id); !ok {
			return opts, fmt.Errorf("device: %s: Options.DeviceTypes: device type 0x%04X is not in Matter %s", t.Name, uint32(id), version.Line())
		}
	}
	if err := core.CheckTagList(opts.Tags); err != nil {
		return opts, fmt.Errorf("%w: Options.Tags: %w", ErrConfiguration, err)
	}
	opts.DeviceTypes = slices.Clone(opts.DeviceTypes)
	opts.Tags = slices.Clone(opts.Tags)
	if bridgedPowerSource && !slices.Contains(opts.Conditions, ConditionBridgedPowerSourceInfo) {
		opts.Conditions = append(slices.Clone(opts.Conditions), ConditionBridgedPowerSourceInfo)
	}
	return opts, nil
}

// buildDevice is New's construction once the declarations are collected; t is
// the device's own copy.
func buildDevice(ctx context.Context, t *Type, opts Options, s *settings) (*Device, error) {
	clk, _ := s.clock.(*deviceClock)
	// The Base device type's optional clusters (FixedLabel, UserLabel)
	// are the type's too when a declaration names them (base.go); eff is
	// the type the servers are built from, t stays the device's type.
	eff := withBaseOptional(t, s)
	eff, bridgedPS := withBridgedPowerSource(eff, s)
	absent := s.dropForeign(eff, endpoint.RenderSourceKey(opts.StableKey))
	if held := s.withheldFeatures(endpoint.RenderSourceKey(opts.StableKey)); len(held) > 0 {
		d, err := withheldDevice(t, opts, s.version, append(absent, held...))
		return d, fmt.Errorf("%w: %w", err, spec.ErrFeatureWithheld)
	}
	if err := checkOptedClusters(eff, s); err != nil {
		return nil, err
	}
	m, err := resolveMeasurements(t, s)
	if err != nil {
		return nil, err
	}
	if opts, err = checkedOptions(t, opts, s.version, bridgedPS); err != nil {
		return nil, err
	}
	d := &Device{
		version: s.version, typ: t, opts: opts, clients: slices.Clone(s.clients), measured: m,
		clock: clk, queue: newQueue(clk, s.logger), bridgedPowerSource: bridgedPS,
	}
	if s.bridgedInfo != nil {
		d.bridgedInfo = *s.bridgedInfo
	}
	d.identifyType = s.identifyType
	d.reachable.Store(true)
	for id := range optInMounted {
		if s.at(id).optIn {
			d.optIn = append(d.optIn, id)
		}
	}
	slices.Sort(d.optIn)
	d.source = d
	s.self = d.EndpointNumber
	if s.notifier != nil {
		d.source = &notifyingSource{Device: d, notifier: s.notifier}
	}
	// The servers are decided by the surface policies and built from what
	// they keep (compose, surface.go): the defaults in [buildOrder] — a
	// default that couples to the endpoint's other servers after them —
	// mounted in the type's order.
	for id := range m.ids {
		s.at(id).measured = true
	}
	d.servers, d.report, err = compose(ctx, eff, s, opts)
	d.report.Decisions = append(absent, d.report.Decisions...)
	if err != nil {
		if errors.Is(err, surface.ErrWithheld) {
			// The level withheld the device: it serves nothing and
			// reports its decisions; node.Aggregator.Add of it records
			// it and returns the same error.
			return d, err
		}
		return nil, err
	}
	if err := d.attachHooks(s); err != nil {
		return nil, err
	}
	if err := d.checkDeclaredCommands(s); err != nil {
		return nil, err
	}
	d.hosted = make(map[datatype.ClusterID]bool, len(s.serverOrder))
	for _, id := range s.serverOrder {
		d.hosted[id] = true
	}
	// An attribute matter.js requires a value of when the server
	// initialises, which neither the model nor the kit gives one, is the
	// host's to state.
	if refused := d.refusedInitial(ctx); len(refused) > 0 && !s.skipInitialCheck {
		return nil, initialError(t, refused)
	}

	d.ports = map[datatype.ClusterID]any{}
	for id, c := range s.clusters {
		if c.ports != nil {
			d.ports[id] = c.ports
		}
	}
	d.bindings = s.bindings
	if d.identify, err = newIdentifyHandlers(s); err != nil {
		return nil, fmt.Errorf("%s: %w", t.Name, err)
	}
	d.report.Effective = d.effective()
	d.report.Decisions = append(d.report.Decisions, opts.Surface.ServerInternal(d.report.Effective.Endpoints[0], s.candidates)...)
	d.subscribe() // the device is built: nothing after this refuses it
	return d, nil
}

// withMandatedElements adds the attributes, commands and events the
// device type's requirement mandates to opts.
func withMandatedElements(r *ClusterRequirement, opts specserver.Selection) specserver.Selection {
	for _, e := range r.Elements {
		if e.Presence != PresenceMandatory {
			continue
		}
		switch e.Element {
		case schema.RequirementAttribute:
			opts.Attributes = append(opts.Attributes, datatype.AttributeID(e.ID))
		case schema.RequirementCommand:
			opts.Commands = append(opts.Commands, datatype.CommandID(e.ID))
		case schema.RequirementEvent:
			opts.Events = append(opts.Events, datatype.EventID(e.ID))
		default:
		}
	}
	return opts
}

// identifyClusterID is Identify (identify.element.ts, 0x0003).
const identifyClusterID datatype.ClusterID = 0x0003

// attachHooks installs every declaration's hooks on its cluster's server,
// in cluster order.
func (d *Device) attachHooks(s *settings) error {
	for _, id := range s.ids() {
		hooks := s.at(id).attach
		if len(hooks) == 0 {
			continue
		}
		srv := d.Server(id)
		if srv == nil {
			return fmt.Errorf("%w: %s: cluster 0x%04X is declared but not mounted", ErrConfiguration, d.typ.Name, id)
		}
		for _, attach := range hooks {
			if err := withoutForeign(attach(srv), d.version.Foreign(id)); err != nil {
				return fmt.Errorf("%w: %s: %w", ErrConfiguration, d.typ.Name, err)
			}
		}
	}
	return nil
}

// notifyingSource is a device whose host model notifies its changes
// ([WithChangeNotifier]): the endpoint source the bridge subscribes to.
type notifyingSource struct {
	*Device
	notifier contract.ChangeNotifier
}

// OnMatterValueChanged implements [contract.ChangeNotifier]; cb gets the
// ctx the host's notifier hands it.
func (n *notifyingSource) OnMatterValueChanged(cb func(ctx context.Context)) (unsubscribe func()) {
	return n.notifier.OnMatterValueChanged(cb)
}

// checkOptedClusters refuses an option for a cluster the device type does
// not allow as a server — a host's server (a declared HostServer)
// excepted — or one the assembler mounts itself.
func checkOptedClusters(t *Type, s *settings) error {
	ids := s.ids()
	for _, id := range ids {
		if s.at(id).elements.Features != 0 {
			return fmt.Errorf("%w: %s: elements for cluster 0x%04X state features; select them as the declaration's Features", ErrConfiguration, t.Name, id)
		}
	}
	for _, id := range ids {
		c := s.at(id)
		if !c.optIn && c.server == nil && c.initial == nil && !selects(c.elements) {
			continue
		}
		if name, ok := assemblerMounted[id]; ok && (!optInMounted[id] || !c.onlyOptIn()) {
			return fmt.Errorf("%w: %s: the endpoint assembler mounts %s (0x%04X) itself", ErrConfiguration, t.Name, name, id)
		}
		if _, ok := t.Server(id); !ok && !c.onlyHostServer() {
			return fmt.Errorf("%w: %s has no server cluster requirement for cluster 0x%04X", ErrConfiguration, t.Name, id)
		}
	}
	for _, id := range ids {
		c := s.at(id)
		switch {
		case c.server == nil:
		case c.features != nil:
			return fmt.Errorf("%w: %s: Features for cluster 0x%04X, whose server the host supplies (HostServer)", ErrConfiguration, t.Name, id)
		case selects(c.elements):
			return fmt.Errorf("%w: %s: elements for cluster 0x%04X, whose server the host supplies (HostServer)", ErrConfiguration, t.Name, id)
		case c.initial != nil:
			return fmt.Errorf("%w: %s: Initial for cluster 0x%04X, whose server the host supplies (HostServer)", ErrConfiguration, t.Name, id)
		}
	}
	return nil
}

// optInMounted are the assembler's clusters a device opts into with
// its declaration where its type lists them as optional: the assembler then
// mounts the stack's server ([endpoint.Spec.OptIn]).
var optInMounted = map[datatype.ClusterID]bool{
	0x0004: true, // Groups
	0x0062: true, // ScenesManagement
}

// defaultServer builds the default server of one cluster — its self-held
// server ([selfHeldDefaults]) or the generated one — with the mandated (or
// the host's) features, the elements the device type makes mandatory, and
// the defaults it states as initial values: matter.js's
// `BaseServer.with(features).alter(...)` of the generated device file
// (ClusterRequirements.ts:137-208, RequirementGenerator.ts:253-296).
// sibling returns the device's servers built before it.
func defaultServer(ctx context.Context, t *Type, r *ClusterRequirement, s *settings, sibling func(datatype.ClusterID) contract.ClusterServer) (contract.ClusterServer, error) {
	def := r.Definition
	if def == nil {
		return nil, fmt.Errorf("%w: %s requires %s (0x%04X, conformance %q) and no generated definition is committed for it",
			ErrNoDefaultServer, t.Name, r.Name, r.ID, r.Conformance)
	}
	// The default selection is the device type's mandated features and the
	// features the cluster itself marks mandatory ("M"), which
	// spec.CheckFeatures demands of every selection — EnergyEvse's PREF
	// — and the ones matter.js's default server enables
	// ([serverEnabledFeatures]).
	c := s.at(r.ID)
	features, err := selection(t, r, s)
	if err != nil {
		return nil, err
	}
	if err := spec.CheckFeatures(def, features); err != nil {
		// RequirementGenerator.ts:188-199, EndpointFile.ts:144-158: a
		// cluster whose mandated features are no legal selection is not
		// mounted by default; the application must choose its features.
		return nil, fmt.Errorf("%w: %s %s needs a feature selection (the declaration's Features): %w", ErrConfiguration, t.Name, r.Name, err)
	}
	opts := specserver.Selection{Features: features}
	for _, extra := range []specserver.Selection{c.elements, c.implied} {
		opts.Attributes = append(opts.Attributes, extra.Attributes...)
		opts.Commands = append(opts.Commands, extra.Commands...)
		opts.Events = append(opts.Events, extra.Events...)
	}
	opts = withMandatedElements(r, opts)
	// Without the elements the surface policies removed (compose).
	opts = s.cut.trim(r.ID, opts)
	inst, err := specserver.NewElements(def, opts)
	if err != nil {
		return nil, fmt.Errorf("%w: %s %s: %w", ErrConfiguration, t.Name, r.Name, err)
	}
	initial := map[datatype.AttributeID]any{}
	for _, e := range r.Elements {
		if e.Element != schema.RequirementAttribute || !e.HasDefault || !inst.Serves(datatype.AttributeID(e.ID)) {
			continue
		}
		if v, ok := typedDefault(def.Attribute(datatype.AttributeID(e.ID)), e.Default); ok {
			initial[datatype.AttributeID(e.ID)] = v
		}
	}
	maps.Copy(initial, s.cut.initial(r.ID, c.initial))
	if factory, held := selfHeldDefaults[r.ID]; held {
		// The self-held server consumes the values it takes; a server
		// that then declines the selection leaves the generated one the
		// whole Initial (the media and camera kit servers dropped it before).
		heldInitial := maps.Clone(initial)
		var bindings []func() func()
		srv, err := factory(defaultBuild{
			ctx: ctx, version: s.version, def: def, opts: opts, clock: s.clock, sibling: sibling, deviceType: t.ID, key: s.key, logger: s.logger,
			ports: c.ports, transitions: c.transitions, initial: heldInitial,
			bind: func(subscribe func() func()) { bindings = append(bindings, subscribe) },
		})
		if err == nil {
			err = checkSelection(ctx, r.Name, srv, opts)
		}
		if err == nil {
			err = applyInitial(ctx, r.Name, srv, heldInitial)
		}
		switch {
		case err == nil:
			fillSelectDefaults(ctx, def, srv)
			s.bindings = append(s.bindings, bindings...)
			return srv, nil
		case !errors.Is(err, ErrSelectionNotServed):
			return nil, fmt.Errorf("%w: %s %s: %w", ErrConfiguration, t.Name, r.Name, err)
		case c.kitOnly || c.features != nil && !errors.Is(err, errNoPort):
			// The host declared the cluster — a port, or features the
			// kit's server takes without one — and so asked for the
			// self-held server.
			return nil, fmt.Errorf("%s %s: %w", t.Name, r.Name, err)
		}
		// The device type's default selection the self-held server does
		// not serve keeps the generated server (by_design
		// BD-Matter-SelfHeldDefault-SelectionNotServed).
		s.logger.Info("device.default_server.generated",
			slog.String("device_type", t.Name), slog.String("cluster", r.Name),
			slog.String("features", fmt.Sprintf("0x%X", opts.Features)), slog.String("reason", err.Error()))
	}
	// The generated default is matter.js's generated behavior: its
	// commands are unimplemented until the host registers handlers
	// (ValidatedElements.ts:341-343, :361-368 at 2fc8945be). Its state
	// starts where matter.js's does: the default server's initialize
	// values, then SelectDefaultValue for what is still unset
	// (defaults_fallback.go).
	srv, err := specserver.New(def, opts, generatedConfig(r.ID, features, initial, s.self))
	switch {
	case errors.Is(err, specserver.ErrFabricScoped):
		return nil, fmt.Errorf("%w: %s %s: %w: supply its server as the declaration's HostServer", ErrNoDefaultServer, t.Name, r.Name, err)
	case err != nil:
		return nil, fmt.Errorf("%w: %s %s: %w", ErrConfiguration, t.Name, r.Name, err)
	}
	fillSelectDefaults(ctx, def, srv)
	c.generated = srv
	return srv, nil
}

// checkDeclaredCommands refuses a device whose declaration names an
// optional command (the Declare's Commands, or the elements a declaration
// states) for a cluster the generated
// default server serves, and that command ends without a handler once the
// declarations' hooks are attached (attachHooks): the generated server is
// the generated behavior, which leaves a command without a handler out of
// AcceptedCommandList, so the declaration would have no effect and nothing
// would say so. It is the rule specserver.New applies outside the
// generated behavior ([specserver.ErrMissingHandler]). A kit server carries its
// declared commands out through its port, and a host's own server
// (HostServer) is the host's to keep: neither is checked. A command the
// conformance makes mandatory is the generated behavior's unimplemented
// one ([specserver.Server.UnimplementedMandatoryCommands]), reported by the
// device-type validator, not here.
func (d *Device) checkDeclaredCommands(s *settings) error {
	var missing []error
	for _, id := range s.ids() {
		c := s.at(id)
		srv := c.generated
		if srv == nil || d.Server(id) != contract.ClusterServer(srv) {
			continue
		}
		stubs := srv.UnimplementedMandatoryCommands()
		// A generated Declare's commands are its implied elements; a
		// declaration of elements alone states them in elements.
		declared := slices.Concat(c.implied.Commands, c.elements.Commands)
		slices.Sort(declared)
		for _, cmd := range slices.Compact(declared) {
			if !srv.Elements.Accepts(cmd) || srv.Handles(cmd) || slices.Contains(stubs, cmd) {
				continue
			}
			name := fmt.Sprintf("0x%02X", cmd)
			if def := srv.Definition().Command(cmd, spec.Request); def != nil {
				name = fmt.Sprintf("%s (0x%02X)", def.Name, cmd)
			}
			missing = append(missing, fmt.Errorf("%w: %s %s: the declaration selects command %s and nothing handles it; set its Handle field, or leave it out of Commands",
				ErrConfiguration, d.typ.Name, srv.Definition().Name, name))
		}
	}
	return errors.Join(missing...)
}

// selection is the feature selection of r's default server: the device
// type's mandated features and the cluster's own "M" ones, or the host's
// selection, which must hold the type's — without the bits the surface
// policies removed (compose).
func selection(t *Type, r *ClusterRequirement, s *settings) (uint32, error) {
	features := defaultSelection(r)
	if selected := s.at(r.ID).features; selected != nil {
		sel := *selected
		if missing := r.Features &^ sel; missing != 0 {
			return 0, fmt.Errorf("%w: %s requires %s feature %s (conformance M); the selection 0x%X leaves it out",
				ErrConfiguration, t.Name, r.Name, strings.Join(featureNames(r, missing), ", "), sel)
		}
		features = sel
	}
	return features &^ s.cut.features[r.ID], nil
}

// generatedConfig is the configuration of the generated server of cluster
// id: its Initial with the default server's initialize values
// ([initializeDefaults]), unimplemented commands until the host handles
// them, and a PowerSource's own additions ([powerSource]).
func generatedConfig(id datatype.ClusterID, features uint32, initial map[datatype.AttributeID]any, self func() (datatype.EndpointNumber, bool)) specserver.Config {
	if init, ok := initializeDefaults[id]; ok {
		init(features, initial)
	}
	cfg := specserver.Config{Initial: initial, Unimplemented: true}
	if id == powersourcedef.ClusterID {
		powerSource(&cfg, features, self)
	}
	return cfg
}

// powerSource is the generated PowerSource's configuration beyond its
// definition: matter.js's initialize defaults ([powerSourceDefaults]) and,
// unless the declaration names its endpoints, the device's own endpoint as
// EndpointList ([ownEndpointList]).
func powerSource(cfg *specserver.Config, features uint32, self func() (datatype.EndpointNumber, bool)) {
	powerSourceDefaults(features, cfg.Initial)
	if _, declared := cfg.Initial[powersourcedef.AttrEndpointList]; !declared && self != nil {
		cfg.Source = ownEndpointList{self}
	}
}

// powerSourceDefaults fills what matter.js's PowerSourceServer.initialize
// sets when the state leaves it unset (packages/node/src/behaviors/power-source/PowerSourceServer.ts:36-62
// at 2fc8945be): Status Unspecified; Description "Mains power" with WIRED,
// else "Battery power" with BAT; with BAT, BatChargeLevel Ok and
// BatReplaceability Unspecified; with WIRED, WiredCurrentType AC.
func powerSourceDefaults(features uint32, initial map[datatype.AttributeID]any) {
	set := func(id datatype.AttributeID, v any) {
		if _, ok := initial[id]; !ok {
			initial[id] = v
		}
	}
	wired := features&uint32(powersourcedef.FeatureWired) != 0
	battery := features&uint32(powersourcedef.FeatureBattery) != 0
	set(powersourcedef.AttrStatus, powersourcedef.PowerSourceStatusUnspecified)
	switch {
	case wired:
		set(powersourcedef.AttrDescription, "Mains power")
	case battery:
		set(powersourcedef.AttrDescription, "Battery power")
	}
	if battery {
		set(powersourcedef.AttrBatChargeLevel, powersourcedef.BatChargeLevelOk)
		set(powersourcedef.AttrBatReplaceability, powersourcedef.BatReplaceabilityUnspecified)
	}
	if wired {
		set(powersourcedef.AttrWiredCurrentType, powersourcedef.WiredCurrentTypeAc)
	}
}

// ownEndpointList answers a default PowerSource's EndpointList with the
// device's own endpoint once the node assembled it, empty before: the
// endpoints a bridged device's power source feeds are its own, unless the
// declaration's Initial names them. matter.js's PowerSourceServer sets no
// EndpointList (packages/node/src/behaviors/power-source/PowerSourceServer.ts:21-63
// at 2fc8945be), and the model makes EndpointList mandatory
// (power-source-cluster.element.ts:130 at 2fc8945be), so the application
// fills it; the kit fills it as the measurement-projected server does
// (cluster/measurement SetEndpoint).
type ownEndpointList struct {
	self func() (datatype.EndpointNumber, bool)
}

// MatterAttribute implements [specserver.Source].
func (o ownEndpointList) MatterAttribute(_ context.Context, attrID datatype.AttributeID) (any, bool) {
	if attrID != powersourcedef.AttrEndpointList {
		return nil, false
	}
	if n, ok := o.self(); ok {
		return []datatype.EndpointNumber{n}, true
	}
	return []datatype.EndpointNumber{}, true
}

// serverEnabledFeatures are the features matter.js's default server of a
// cluster enables as its own implementation decision, beyond the ones the
// conformance mandates: BooleanStateServer enables ChangeEvent, so
// StateChange is served and emitted as it was before Matter 1.6 gated it
// behind the feature (packages/node/src/behaviors/boolean-state/
// BooleanStateServer.ts:11-13 at 2fc8945be; the INTENTIONALLY_ENABLED
// table of packages/node/test/behavior/cluster/ClusterBehaviorFeaturesTest.ts:28-38).
// They join the default selection only: a host's selection replaces it.
var serverEnabledFeatures = map[datatype.ClusterID]uint32{
	booleanstatedef.ClusterID: uint32(booleanstatedef.FeatureChangeEvent),
}

// defaultSelection is the feature selection of r's default server when
// the host selects none: the device type's mandated features, the
// cluster's own "M" ones and the ones matter.js's default server enables
// ([serverEnabledFeatures]).
func defaultSelection(r *ClusterRequirement) uint32 {
	return r.Features | clusterMandatedFeatures(r.Definition) | serverEnabledFeatures[r.ID]
}

// clusterMandatedFeatures is the FeatureMap of the features whose own
// conformance is "M".
func clusterMandatedFeatures(def *spec.Cluster) uint32 {
	var mask uint32
	for i := range def.Features {
		if def.Features[i].Conformance.Op == schema.ConfMandatory {
			mask |= def.Features[i].Mask()
		}
	}
	return mask
}

// typedDefault converts a numeric default the device type states into the
// Go type of the attribute's kind, as the generated server stores it.
func typedDefault(a *spec.Attribute, v float64) (any, bool) {
	if a == nil {
		return nil, false
	}
	switch a.Type.Kind {
	case spec.KindUint, spec.KindEnum, spec.KindBitmap:
		if v < 0 {
			return nil, false
		}
		return uint64(v), true
	case spec.KindInt:
		return int64(v), true
	case spec.KindFloat32, spec.KindFloat64:
		return v, true
	default:
		return nil, false
	}
}

// featureNames names the bits of mask among the requirement's mandated
// features.
func featureNames(r *ClusterRequirement, mask uint32) []string {
	var out []string
	for _, name := range r.FeatureNames {
		if r.Definition == nil {
			out = append(out, name)
			continue
		}
		if f := r.Definition.Feature(name); f != nil && mask&f.Mask() != 0 {
			out = append(out, name)
		}
	}
	return out
}

// Type returns the device's type, a copy: modifying it changes neither
// the device nor the registry ([Type]).
func (d *Device) Type() *Type { return d.typ.clone() }

// Server returns the device's server for clusterID, or nil when it mounts
// none — a cluster served from a [Measurement] source included, whose
// servers the assembler builds.
func (d *Device) Server(clusterID datatype.ClusterID) contract.ClusterServer {
	for _, srv := range d.servers {
		if srv.MatterDescribe().ID == clusterID {
			return srv
		}
	}
	return nil
}

// Servers returns the device's servers in the device type's requirement
// order. The slice is fresh.
func (d *Device) Servers() []contract.ClusterServer { return slices.Clone(d.servers) }

// MatterDeviceType implements [contract.EndpointSource].
func (d *Device) MatterDeviceType() datatype.DeviceTypeID { return d.typ.ID }

// MatterClusterServers implements [contract.EndpointSource]: the device's
// servers, without the ones the assembler mounts.
func (d *Device) MatterClusterServers() []contract.ClusterServer { return d.Servers() }

// AddPart makes p a part of the device — matter.js's `endpoint.parts.add`
// (packages/node/src/endpoint/properties/Parts.ts:37-73). matter.js
// validates an insertion for endpoint-number identity only
// (Parts.ts:195-213) and leaves composition to device-type validation;
// the device layer refuses here what it can judge without a topology: a
// part whose device type the device type does not name as a component
// (its deviceType requirements, schema.VersionProfile.DeviceTypeDefinitionOf, through its
// base types), except under a BridgedNode, whose "Separate Endpoints"
// pattern hosts any application device type on descendants
// (packages/node/src/endpoints/bridged-node.ts:39-73 at 2fc8945be).
//
// A part of another device moves while it is bound to no running node:
// it leaves its former owner's parts — and that owner's node, which has
// not started — and is bound with d to d's node, or waits unbound until d
// is added. The bookkeeping mirrors matter.js's owner setter, which
// removes the endpoint from its former owner's container before it adds
// it to the new one (packages/node/src/endpoint/Endpoint.ts:710-729 at
// 2fc8945be); matter.js completes that move only while the endpoint is not
// initialised. A part bound to a running node is refused with
// [ErrComposition] and stays with its former owner, nothing moved: matter.js
// refuses the move of a live endpoint too — the add starts its
// construction (Parts.ts:64-70), which an active one refuses
// (packages/general/src/util/Construction.ts:284-287) — and Go keeps the
// state clean where matter.js's owner setter leaves the endpoint without
// an owner (packages/node/src/endpoint/Endpoint.ts:723-727). The node counts as running from before its first
// snapshot (deviceseam.Composing), so no move lands between that snapshot and the node's start. Every refusal comes
// before the move, so a refused AddPart leaves p with its former owner, as
// matter.js's parts.add checks before it adds (Parts.ts:45-59); nothing
// after the move can fail, so p is never half-owned. A device a node holds
// as a bridged device is the Aggregator's, which AddPart does not change:
// it is refused with [ErrAddedElsewhere] (node.Aggregator.Remove it
// first). A part already d's is left as it is. What p's queue holds runs on,
// also after the move.
//
// On a device a node holds, a part whose key — or a key of one of its
// parts — another endpoint of that node serves is refused with the node's
// node.ErrDuplicateKey, nothing moved: the node would assemble two Specs
// under one key, and every later change of its set would fail until the
// host removed one (as an Add of the key is refused). The check and the
// move are one step against the node's set.
func (d *Device) AddPart(p *Device) error { return d.addParts(p) }

// errRebound is addParts' retry: the device was bound or unbound between
// reading its node and the move.
var errRebound = errors.New("device: rebound during AddPart")

// addParts is [Device.AddPart] for several parts, all or none: every
// refusal is checked for every part before any moves, under one hold of
// composeMu, so a refused call leaves each part with its former owner. A
// generated composite constructor adds its components with it
// (one AddPart per component moved the earlier components into a device
// the constructor then discarded).
//
//nolint:contextcheck // no caller's context ends the queued callbacks of a part that moved
func (d *Device) addParts(parts ...*Device) error {
	if err := d.partTypeRefusal(parts); err != nil {
		return err
	}
	var (
		moves []partMove
		h     deviceseam.Host
	)
	for {
		via := d.hostOf()
		// The check and the move are one step under composeMu; on a bound
		// device inside the node's AdmitParts, which checks the keys
		// against the node's set (check nil: unbound).
		section := func(check func(endpoint.SourceKey) error) error {
			var err error
			moves, h, err = d.composeLocked(parts, via, check)
			return err
		}
		var err error
		if via == nil {
			err = section(nil)
		} else {
			err = via.AdmitParts(section)
		}
		if errors.Is(err, errRebound) {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	for _, m := range moves {
		if m.bound {
			for _, x := range m.tree {
				// What its queue holds runs on, ahead of what the new owner's
				// node brings.
				x.stop(context.Background())
			}
		}
		if h != nil {
			for _, x := range m.tree {
				x.start()
			}
		}
	}
	return nil
}

// partTypeRefusal is the refusal of parts that reads no device tree: a
// nil part, a bridged power source, a device type d does not compose.
func (d *Device) partTypeRefusal(parts []*Device) error {
	for _, p := range parts {
		if p == nil {
			return fmt.Errorf("%w: %s: nil part", ErrComposition, d.typ.Name)
		}
		if p.bridgedPowerSource {
			return fmt.Errorf("%w: %s: the part %s declares PowerSource, which BridgedNode allows on a bridged device under BridgedPowerSourceInfo; a part is no bridged node",
				ErrComposition, d.typ.Name, p.typ.Name)
		}
		if !composes(d.typ, p.typ) {
			return fmt.Errorf("%w: %s (%s) states no component device type %s; its parts must be device types its requirements name",
				ErrComposition, d.typ.Name, d.typ.Classification, p.typ.Name)
		}
	}
	return nil
}

// partMove is one part's tree moved into a device, and whether it was
// bound to a node before.
type partMove struct {
	tree  []*Device
	bound bool
}

// composeLocked takes composeMu and, when d is still bound to via, runs
// every refusal of parts and then moves them into d; it returns the moves
// and the node d is bound to. check (nil on an unbound d) is the node's
// refusal of a key it serves already. errRebound: d's node changed since
// via was read.
func (d *Device) composeLocked(parts []*Device, via deviceseam.Host, check func(endpoint.SourceKey) error) ([]partMove, deviceseam.Host, error) {
	composeMu.Lock()
	defer composeMu.Unlock()
	if d.hostOf() != via {
		return nil, nil, errRebound
	}
	for _, p := range parts {
		if err := d.moveRefusalLocked(p); err != nil {
			return nil, nil, err
		}
	}
	if check != nil {
		if err := d.keyRefusalLocked(parts, via, check); err != nil {
			return nil, nil, err
		}
	}
	var (
		moves []partMove
		h     deviceseam.Host
	)
	for _, p := range parts {
		former := p.owner.Load()
		if former == d {
			continue
		}
		// The move (packages/node/src/endpoint/Endpoint.ts:710-722 at 2fc8945be): out of the former owner, then in.
		var formerHost deviceseam.Host
		if former != nil {
			former.mu.Lock()
			former.parts = slices.DeleteFunc(former.parts, func(x *Device) bool { return x == p })
			formerHost = former.host
			former.mu.Unlock()
		}
		p.owner.Store(d)
		d.mu.Lock()
		d.parts = append(d.parts, p)
		h = d.host
		d.mu.Unlock()
		// A tree a node holds changed: its node reads the tree's keys
		// again (deviceseam.Host.StructureMoved, issue #694).
		if formerHost != nil {
			formerHost.StructureMoved()
		}
		if h != nil && h != formerHost {
			h.StructureMoved()
		}
		tree := p.treeLocked()
		bound := p.hostOf() != nil
		for _, x := range tree {
			x.setHost(h)
		}
		moves = append(moves, partMove{tree, bound})
	}
	return moves, h, nil
}

// keyRefusalLocked is check's refusal of a key of a part's tree that
// d's node, via, serves already; a part of d's already, or one via
// holds, serves its keys as itself. composeMu is held.
func (d *Device) keyRefusalLocked(parts []*Device, via deviceseam.Host, check func(endpoint.SourceKey) error) error {
	for _, p := range parts {
		if p.owner.Load() == d || p.hostOf() == via {
			continue
		}
		for _, x := range p.treeLocked() {
			if x.opts.StableKey == nil {
				continue
			}
			if err := check(x.opts.StableKey); err != nil {
				return fmt.Errorf("%s: the part %s: %w", d.typ.Name, x.opts.StableKey, err)
			}
		}
	}
	return nil
}

// moveRefusalLocked is the refusal of moving p into d that reads the
// device trees, nil when p may move (or is d's already); composeMu held.
func (d *Device) moveRefusalLocked(p *Device) error {
	if p == d || p.contains(d) {
		return fmt.Errorf("%w: %s: a part may not contain its owner", ErrComposition, d.typ.Name)
	}
	former := p.owner.Load()
	if former == d {
		return nil
	}
	if former == nil && p.hostOf() != nil {
		return fmt.Errorf("%w: %s is a bridged device of a node; remove it from the Aggregator before it becomes a part", ErrAddedElsewhere, p.opts.StableKey)
	}
	if h := p.hostOf(); h != nil && h.Running() {
		return fmt.Errorf("%w: %s is a part on a running node and does not move; move it before the node starts, or remove its owner first",
			ErrComposition, p.opts.StableKey)
	}
	return nil
}

// contains reports whether d is p or has p among its descendants.
func (d *Device) contains(p *Device) bool {
	if d == p {
		return true
	}
	for _, c := range d.Parts() {
		if c.contains(p) {
			return true
		}
	}
	return false
}

// bridgedNodeName is the device type whose composition hosts any device
// type on its parts.
const bridgedNodeName = "BridgedNode"

// composes reports whether owner's device type, or a type it derives from,
// names part's device type in a deviceType requirement.
func composes(owner, part *Type) bool {
	if owner.Name == bridgedNodeName && part.Classification != schema.DeviceClassNode {
		return true
	}
	seen := map[string]bool{}
	for t := owner; t != nil && !seen[t.Name]; t = typesAt(owner.Version).byName[t.Base] {
		seen[t.Name] = true
		dt, ok := owner.Version.DeviceTypeDefinitionOf(t.ID)
		if !ok {
			continue
		}
		for i := range dt.Requirements {
			r := &dt.Requirements[i]
			if r.Element == schema.RequirementDeviceType && r.Referent.Resolved && r.Referent.ID == uint32(part.ID) &&
				r.Conformance.Op != schema.ConfDisallowed {
				return true
			}
		}
	}
	return false
}

// Parts returns the device's parts in the order they were added. The
// slice is fresh.
func (d *Device) Parts() []*Device {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.parts)
}

// Spec converts the device into the endpoint assembler's input: the
// Options mapped onto [endpoint.Spec], the device itself as its
// [contract.EndpointSource], and its parts, recursively, as
// [endpoint.Spec.Parts].
func (d *Device) Spec() endpoint.Spec {
	d.mu.Lock()
	name := d.opts.Name
	d.mu.Unlock()
	// A declared NodeLabel is the name while no Rename gave another
	// (Options.Name is refused beside it).
	if name == "" && d.bridgedInfo.NodeLabel != nil {
		name = endpoint.ComposeNodeLabel(d.version, *d.bridgedInfo.NodeLabel, "")
	}
	s := endpoint.Spec{
		BridgedBasicInformation: copyPatch(d.bridgedInfo),
		IdentifyType:            d.identifyType,
		StableKey:               d.opts.StableKey,
		DeviceKey:               d.opts.DeviceKey,
		DeviceType:              d.typ.ID,
		VendorName:              d.opts.Vendor,
		FriendlyName:            name,
		Availability:            d.available,
		DeviceGate:              d.opts.DeviceGate,
		Source:                  d.source,
		DeviceConditions:        slices.Clone(d.opts.Conditions),
		DeviceTypes:             d.deviceTypes(),
		Tags:                    slices.Clone(d.opts.Tags),
		ClientClusters:          d.clientClusters(),
		OptIn:                   slices.Clone(d.optIn),
		Measurement:             d.measured.source,
		PowerSource:             d.measured.battery,
	}
	for _, p := range d.Parts() {
		s.Parts = append(s.Parts, p.Spec())
	}
	return s
}

// deviceTypes are [Options].DeviceTypes as [endpoint.Spec.DeviceTypes].
func (d *Device) deviceTypes() []datatype.DeviceTypeID {
	if len(d.opts.DeviceTypes) == 0 {
		return nil
	}
	return slices.Clone(d.opts.DeviceTypes)
}

// clientClusters are the client clusters the device type mandates — what
// matter.js's MutableEndpoint registers into the type
// (packages/node/src/endpoint/type/MutableEndpoint.ts:53-61) and its
// DescriptorServer lists as ClientList (DescriptorServer.ts:289-295) —
// followed by those the host declared ([WithClientClusters],
// MutableEndpoint.ts:123-129), each once.
func (d *Device) clientClusters() []datatype.ClusterID {
	var out []datatype.ClusterID
	for _, r := range d.typ.Clients {
		if r.Mandatory {
			out = append(out, r.ID)
		}
	}
	for _, id := range d.clients {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}
