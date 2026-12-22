// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"

	descdef "thingfabric.dev/go-fabric/cluster/spec/descriptor"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	bdbidef "thingfabric.dev/go-fabric/cluster/spec/bridgeddevicebasicinformation"
	identifydef "thingfabric.dev/go-fabric/cluster/spec/identify"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/surface"
)

// Options is what the host states about one device beyond its type: the
// fields of [endpoint.Spec] the device layer passes through, as a matter.js
// host passes `id` and `bridgedDeviceBasicInformation` to `new Endpoint`
// (examples/device-bridge-onoff/src/BridgedDevicesNode.ts:77-122).
type Options struct {
	// StableKey identifies the device across reassemblies and restarts
	// ([endpoint.Spec.StableKey]); required, and unique per device and
	// per part.
	StableKey SourceKey
	// Name is the BridgedDeviceBasicInformation NodeLabel
	// ([endpoint.Spec.FriendlyName]); [Device.Rename] changes it.
	Name string
	// Vendor is the bridged device's manufacturer
	// ([endpoint.Spec.VendorName]).
	Vendor string
	// DeviceKey names the physical device this device is a function of
	// ([endpoint.Spec.DeviceKey], [KeyOf]): devices that share it are
	// one physical device, raised together by
	// node.Aggregator.IncreaseConfigurationVersions. It is opaque and
	// never reaches the wire. The zero value makes the device a physical
	// device of its own.
	DeviceKey Key
	// Logger receives the device kit's diagnostics — a default selection
	// that keeps the generated server, the Thread servers' logs; nil is
	// slog.Default() at the time of the call (ADR 0026 principle 9).
	Logger *slog.Logger
	// Conditions are the device-type conditions the host states for the
	// endpoint ([endpoint.Spec.DeviceConditions]).
	Conditions []string
	// DeviceTypes are further device types the endpoint lists in its
	// Descriptor DeviceTypeList after its own and before Bridged Node,
	// each once, with the revision the schema gives it
	// ([endpoint.Spec.DeviceTypes]) — matter.js's bridge test instance
	// lists Power Source on its composed device
	// (support/chip-testing/src/BridgeTestInstance.ts:323-335). A listed
	// device type's mandatory clusters are required of the endpoint as its
	// own type's are; an id the schema does not know is refused.
	DeviceTypes []datatype.DeviceTypeID
	// Tags are the semantic tags the endpoint's Descriptor serves in
	// TagList ([endpoint.Spec.Tags]); they tell sibling parts of one
	// device type apart (BridgeTestInstance.ts:306-317, CommonNumberTag).
	// Nil leaves the TagList feature off, the default.
	Tags []SemanticTag
	// Surface are the surface policies the device is composed under; the
	// zero value is no policy — the same form as node.Config.Surface,
	// which a node compares it with: it refuses a device composed under
	// policies other than its own (ADR 0025 principle 2).
	Surface surface.Policies
}

// The names below are the lower packages' own, re-exported so a host that
// declares a device through this package names [Options]' field types
// without importing cluster/spec/descriptor or endpoint, as node's facade
// does for its own (node/facade.go). Each is an alias, the same type as its
// original: a value passes between the two names unconverted.

// SemanticTag is one entry of a Descriptor's TagList, as [Options].Tags
// declares it ([descdef.Semtag]).
type SemanticTag = descdef.Semtag

// SourceKey is the type of [Options].StableKey ([endpoint.SourceKey]).
type SourceKey = endpoint.SourceKey

// Key is [endpoint.DeviceKey]: the opaque key of a physical device, the
// type of [Options].DeviceKey.
type Key = endpoint.DeviceKey

// KeyOf is [endpoint.DeviceKeyOf]: the [Key] of the host's comparable
// value k.
func KeyOf[K comparable](k K) Key { return endpoint.DeviceKeyOf(k) }

// StringKey is the [SourceKey] of a host whose device identity is one
// string ([endpoint.StringKey]).
type StringKey = endpoint.StringKey

// Declaration is one statement about a device beside its [Options], which
// [New], [FromSpec] and every generated constructor (NewDimmableLight, …)
// take: a cluster's declaration — <cluster>def.Declare of the generated
// cluster packages (cluster/spec/<cluster>, imported as <cluster>def), the
// one form of a cluster's initial state, feature selection, write veto,
// command handlers and host ports — or one of the kit's own options
// ([HostServer], [WithChangeNotifier], [WithClientClusters]). It is the
// Go form of what matter.js states on an endpoint type and its behaviors
// (`Endpoint.with(…)`, the behaviors' initial state, a behavior subclass
// overriding a command; packages/node/src/devices/on-off-light.ts:103-135,
// packages/node/src/endpoint/Endpoint.ts:596-637).
type Declaration interface {
	// ClusterID is the cluster declared; 0 for a statement about the
	// device as a whole.
	ClusterID() datatype.ClusterID
	// ClusterDeclaration is the declaration in the form the kit applies
	// it.
	ClusterDeclaration() specserver.ClusterDeclaration
}

// clusterOption is a per-cluster option of the kit's own ([HostServer], and
// the tests' untyped forms): a declaration that mounts the cluster when
// mount is set; undeclared marks [HostServer]'s mount (mountServer), which
// takes only a cluster without a generated declaration.
type clusterOption struct {
	decl       specserver.ClusterDeclaration
	mount      bool
	undeclared bool
}

func (o clusterOption) ClusterID() datatype.ClusterID                     { return o.decl.Cluster }
func (o clusterOption) ClusterDeclaration() specserver.ClusterDeclaration { return o.decl }

// deviceOption is an option about the device as a whole.
type deviceOption func(*settings)

func (deviceOption) ClusterID() datatype.ClusterID { return 0 }
func (deviceOption) ClusterDeclaration() specserver.ClusterDeclaration {
	return specserver.ClusterDeclaration{}
}

// settings is what the declarations of one New call collected.
type settings struct {
	// bridgedInfo is what a bridgeddevicebasicinformationdef Declare
	// states of the bridged device (declareBridgedBasicInformation).
	bridgedInfo *bdbidef.Patch
	// candidates are the surface candidates compose judged; New
	// records the server-internal elements against them.
	candidates []surface.Element
	// key is the device's StableKey ([defaultBuild] key).
	key string
	// logger is [Options].Logger, slog.Default() for nil.
	logger *slog.Logger
	// self is the device's endpoint number once assembled
	// ([Device.EndpointNumber]): a default PowerSource names it in its
	// EndpointList.
	self     func() (datatype.EndpointNumber, bool)
	features map[datatype.ClusterID]uint32
	optional map[datatype.ClusterID]bool
	servers  map[datatype.ClusterID]contract.ClusterServer
	// serverOrder is the order the host's servers were declared in; a host
	// server for a cluster the type does not list is mounted in it.
	serverOrder []datatype.ClusterID
	notifier    contract.ChangeNotifier
	initial     map[datatype.ClusterID]map[datatype.AttributeID]any
	elements    map[datatype.ClusterID]specserver.Selection
	// clients are the client clusters [WithClientClusters] declared, in
	// call order.
	clients []datatype.ClusterID
	// measurements are the [Measurement] sources, in call order.
	measurements []contract.MeasurementSource
	// clock is the device's clock, for the servers the device builds.
	clock clock.Clock
	// typed are the clusters a generated Declare declared; attach their
	// hooks once the server is built; ports and transitions what their
	// kit servers are built with.
	typed       map[datatype.ClusterID]bool
	implied     map[datatype.ClusterID]specserver.Selection
	attach      map[datatype.ClusterID][]func(contract.ClusterServer) error
	ports       map[datatype.ClusterID]any
	transitions map[datatype.ClusterID]bool
	// declared are the clusters whose declaration carries a port or a
	// feature selection: their self-held server is asked for.
	declared map[datatype.ClusterID]bool
	// identify are the hooks of an identifydef.Declare, installed on the
	// device's Identify handlers ([Device.Identify]).
	identify []func(contract.ClusterServer) error
	// identifyType is what an identifydef Declare's Initial states of
	// IdentifyType (declareIdentify); None when not stated.
	identifyType identifydef.IdentifyTypeEnum
	// measured are the clusters a measurement source projects, which the
	// assembler builds; cut is what the surface policies removed
	// (compose).
	measured map[datatype.ClusterID]bool
	cut      surfaceCut
	// bindings are the self-held servers' subscriptions on host ports
	// (defaultBuild.bind), the device's once New succeeds.
	bindings []func() func()
	// skipInitialCheck builds the device without New's refusal of an
	// attribute matter.js requires a value of ([Type.RequiredInitial]
	// measures them).
	skipInitialCheck bool
	// generated are the clusters served by the generated default server
	// (defaultServer's specserver.New, the generated behavior), whose
	// declared commands [Device.checkDeclaredCommands] holds to a handler.
	generated map[datatype.ClusterID]*specserver.Server
}

func newSettings() *settings {
	return &settings{
		features: map[datatype.ClusterID]uint32{}, optional: map[datatype.ClusterID]bool{},
		servers: map[datatype.ClusterID]contract.ClusterServer{}, initial: map[datatype.ClusterID]map[datatype.AttributeID]any{},
		elements: map[datatype.ClusterID]specserver.Selection{}, typed: map[datatype.ClusterID]bool{}, implied: map[datatype.ClusterID]specserver.Selection{},
		attach: map[datatype.ClusterID][]func(contract.ClusterServer) error{}, ports: map[datatype.ClusterID]any{},
		transitions: map[datatype.ClusterID]bool{}, declared: map[datatype.ClusterID]bool{},
		generated: map[datatype.ClusterID]*specserver.Server{},
	}
}

// declare collects one declaration. A cluster takes one generated
// Declare; the kit's per-cluster options accumulate as before.
func (s *settings) declare(d Declaration) error {
	if rv := reflect.ValueOf(d); rv.Kind() == reflect.Pointer && rv.IsNil() {
		// A typed nil *<cluster>def.Declare declares nothing; its value
		// methods would panic (R2-P6-err-2507).
		return fmt.Errorf("%w: a nil %T declares nothing", ErrConfiguration, d)
	}
	switch o := d.(type) {
	case nil:
		return nil
	case deviceOption:
		o(s)
		return nil
	case clusterOption:
		if o.undeclared {
			if o.decl.Server == nil {
				return fmt.Errorf("%w: HostServer(nil)", ErrConfiguration)
			}
			// Refused only for a cluster with a generated Declare
			// (hostServers): a definition-only cluster — AccessControl,
			// OperationalCredentials, GroupKeyManagement, whose servers
			// are hand-written (ADR 0013, amendment of 2026-10-25) — has
			// a definition but nothing to declare it through.
			if _, declarable := hostServers[o.decl.Cluster]; declarable {
				def := spec.Lookup(o.decl.Cluster)
				return fmt.Errorf("%w: a mounted server for %s (0x%04X): declare it, %sdef.Declare{HostServer: …} or device.HostServer(srv)",
					ErrConfiguration, def.Name, o.decl.Cluster, strings.ToLower(def.Name))
			}
			if err := checkServedIDs(o.decl.Server); err != nil {
				return fmt.Errorf("%w: HostServer for cluster 0x%08X: %w", ErrConfiguration, o.decl.Cluster, err)
			}
			// A cluster is declared once (R2-P6-err-2508): a second
			// server for it would replace the first.
			if _, dup := s.servers[o.decl.Cluster]; dup {
				return fmt.Errorf("%w: cluster 0x%08X is declared twice", ErrConfiguration, o.decl.Cluster)
			}
		}
		s.merge(o.decl, o.mount)
		return nil
	}
	decl := d.ClusterDeclaration()
	id := d.ClusterID()
	if decl.Cluster != id || id == 0 {
		return fmt.Errorf("%w: declaration %T states cluster 0x%04X, its ClusterDeclaration 0x%04X", ErrConfiguration, d, id, decl.Cluster)
	}
	if s.typed[id] {
		return fmt.Errorf("%w: cluster 0x%04X is declared twice", ErrConfiguration, id)
	}
	s.typed[id] = true
	if id == identifyClusterID {
		return s.declareIdentify(d, decl)
	}
	if id == bdbidef.ClusterID {
		return s.declareBridgedBasicInformation(d, decl)
	}
	if len(decl.Initial) == 0 {
		// An empty Initial states nothing: the declaration's hooks may
		// go on the host's server (HostServer).
		decl.Initial = nil
	}
	if decl.Server != nil && hasPorts(decl.Ports) {
		return fmt.Errorf("%w: cluster 0x%04X: a host port or kit setting and a HostServer, they are the kit's server's", ErrConfiguration, id)
	}
	if decl.Server != nil {
		// The host's server serves the declared cluster, and holds to the
		// IDs an undeclared HostServer is held to (R2-P6-err-2505): one
		// of another cluster would be mounted under id and leave the
		// declared cluster unserved.
		if got := decl.Server.MatterDescribe().ID; got != id {
			return fmt.Errorf("%w: cluster 0x%04X is declared with a HostServer of cluster 0x%04X", ErrConfiguration, id, got)
		}
		if err := checkServedIDs(decl.Server); err != nil {
			return fmt.Errorf("%w: HostServer for cluster 0x%04X: %w", ErrConfiguration, id, err)
		}
	}
	// An optional attribute the declaration gives a value is served, and
	// an optional command it has a handler for accepted
	// (ValidatedElements.ts:251-252, :270-278, :301-318): elements the
	// kit's server takes, which a host's server ignores.
	implied := decl.Elements
	implied.Attributes = append(implied.Attributes, slices.Sorted(maps.Keys(decl.Initial))...)
	s.implied[id] = implied
	decl.Elements = specserver.Selection{}
	// The host's server is mounted as such; the kit's is mounted by the
	// declaration.
	s.merge(decl, decl.Server == nil)
	return nil
}

// hasPorts reports whether a typed declaration carries something only
// the kit's server takes: a host port (a non-nil interface field other
// than its HostServer) or a kit setting (a non-zero plain field the
// device layer passes into the kit server's configuration, such as
// wpdef.Declare's MaxSessions). The generated Declare's own plain fields
// (script/clustergen/declare.go: Initial, Features, NoFeatures, Commands,
// Events, Transitions) are judged elsewhere and are not settings; its
// hooks are funcs. Issue #600: a setting beside a HostServer, or without
// its port, was accepted and ignored.
func hasPorts(typed any) bool {
	rv := reflect.ValueOf(typed)
	if rv.Kind() != reflect.Struct {
		return false
	}
	for i := range rv.NumField() {
		f := rv.Type().Field(i)
		switch {
		case f.Name == "HostServer" || declareField[f.Name]:
		case f.Type.Kind() == reflect.Interface:
			if !rv.Field(i).IsNil() {
				return true
			}
		case f.Type.Kind() != reflect.Func && !rv.Field(i).IsZero():
			return true
		}
	}
	return false
}

// declareField are the plain fields every generated Declare may carry
// (script/clustergen/declare.go, Declare's template): not kit settings.
var declareField = map[string]bool{
	"Initial": true, "Features": true, "NoFeatures": true,
	"Commands": true, "Events": true, "Transitions": true,
}

// merge folds one cluster declaration into the settings.
func (s *settings) merge(decl specserver.ClusterDeclaration, mount bool) {
	id := decl.Cluster
	if mount {
		s.optional[id] = true
	}
	if decl.HasFeatures {
		s.features[id] = decl.Features
		s.declared[id] = true
	}
	if hasPorts(decl.Ports) {
		s.declared[id] = true
	}
	if decl.Initial != nil {
		m := s.initial[id]
		if m == nil {
			m = map[datatype.AttributeID]any{}
			s.initial[id] = m
		}
		maps.Copy(m, decl.Initial)
	}
	if el := decl.Elements; len(el.Attributes)+len(el.Commands)+len(el.Events) > 0 || el.Features != 0 {
		e := s.elements[id]
		e.Features |= el.Features
		e.Attributes = append(e.Attributes, el.Attributes...)
		e.Commands = append(e.Commands, el.Commands...)
		e.Events = append(e.Events, el.Events...)
		s.elements[id] = e
	}
	if decl.Server != nil {
		if _, dup := s.servers[id]; !dup {
			s.serverOrder = append(s.serverOrder, id)
		}
		s.servers[id] = decl.Server
	}
	if decl.Transitions {
		s.transitions[id] = true
	}
	if decl.Attach != nil {
		s.attach[id] = append(s.attach[id], decl.Attach)
	}
	if decl.Ports != nil {
		s.ports[id] = decl.Ports
	}
}

// mountServer mounts the host's own server for a cluster without a
// generated package — a manufacturer-specific cluster, which the device
// type does not list — after the type's clusters, in the order of the
// calls: matter.js's MutableEndpoint.with adds any behavior to the type's
// (packages/node/src/endpoint/type/MutableEndpoint.ts:95-110,
// SupportedBehaviors.extend). A cluster with a generated package is
// declared, its own server as the declaration's HostServer
// (<cluster>def.Declare{HostServer: srv}, or [HostServer] for a server
// known only as a [contract.ClusterServer]); mountServer refuses it.
// [HostServer] is its public form.
func mountServer(srv contract.ClusterServer) Declaration {
	if srv == nil {
		return clusterOption{undeclared: true}
	}
	return clusterOption{decl: specserver.ClusterDeclaration{Cluster: srv.MatterDescribe().ID, Server: srv}, undeclared: true}
}

// checkServedIDs refuses a host server whose cluster id, or any attribute,
// command or event id it lists, is illegal, every one named: the endpoint
// hosting it does not come up, as matter.js aborts an endpoint's
// initialization with the ClusterImplementationError of
// ValidatedElements (packages/node/src/behavior/cluster/
// ValidatedElements.ts:190-222 at effbe2151; ValidatedElementsTest.ts:655-668
// "fails endpoint initialization for a hosted cluster with an illegal ID").
func checkServedIDs(srv contract.ClusterServer) error {
	var errs []error
	named := func(kind string, id uint32, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s 0x%08X: %w", kind, id, err))
		}
	}
	desc := srv.MatterDescribe()
	named("cluster", uint32(desc.ID), spec.CheckClusterID(desc.ID))
	for _, id := range desc.Attributes {
		named("attribute", uint32(id), spec.CheckAttributeID(id))
	}
	for _, id := range slices.Concat(desc.AcceptedCommands, desc.GeneratedCommands) {
		named("command", uint32(id), spec.CheckCommandID(id))
	}
	for _, id := range desc.Events {
		named("event", uint32(id), spec.CheckEventID(id))
	}
	return errors.Join(errs...)
}

// HostServer declares srv as the host's own server for its cluster
// (srv.MatterDescribe().ID), the one form for a host whose servers are a
// list: for a cluster with a generated package it is that package's
// <cluster>def.Declare{HostServer: srv}, resolved through the table
// script/devicegen writes (hostserver_gen.go); for any other cluster — a
// manufacturer-specific one — it mounts the server after the type's
// clusters, in the order of the calls (matter.js MutableEndpoint.with,
// packages/node/src/endpoint/type/MutableEndpoint.ts:95-110). A host that
// states more about the cluster than its server — a host port, an
// Initial patch, a feature selection, a command handler or a write veto —
// writes the typed <cluster>def.Declare instead, whose fields say so; a
// cluster is declared once either way. A nil srv is refused when the
// device is built.
func HostServer(srv contract.ClusterServer) Declaration {
	if srv == nil {
		return mountServer(nil)
	}
	if declare, ok := hostServers[srv.MatterDescribe().ID]; ok {
		return declare(srv)
	}
	return mountServer(srv)
}

// WithChangeNotifier makes the device's endpoint source a
// [contract.ChangeNotifier] that fires whenever n fires: the host-model
// relay, the host's own model telling the bridge that state its servers
// read through a host port (the valve's or ModeSelect's declared source, …)
// has moved, so the endpoint's reportable attributes are reported. It is
// the Go form of a matter.js host setting behavior state from its own
// device events, whose Datasource then reports the change
// (packages/node/src/behavior/state/managed/Datasource.ts). A server that
// notifies its own changes ([contract.ChangeNotifier] or
// [contract.AttributeChangeNotifier]) is heard by the bridge without it;
// the relay is for a host model whose servers do not forward its
// notifications. A later call replaces an earlier one; nil leaves the
// source without one.
func WithChangeNotifier(n contract.ChangeNotifier) Declaration {
	return deviceOption(func(s *settings) { s.notifier = n })
}

// WithClientClusters declares client clusters on the endpoint beyond the
// ones its device type mandates — matter.js's
// `MutableEndpoint.withClientClusters` (packages/node/src/endpoint/type/
// MutableEndpoint.ts:123-129), which extends the type's clientClusters.
// They join the Descriptor's ClientList and are what the binding manager
// selects for a Binding entry (BindingManager.ts:563-577,
// #selectClientClusters reads the type's clientClusters). A declared
// bindable application client makes Base mandate Binding, which the
// assembler then mounts where the type does not ([endpoint.Spec.ClientClusters]).
func WithClientClusters(clusterIDs ...datatype.ClusterID) Declaration {
	return deviceOption(func(s *settings) { s.clients = append(s.clients, clusterIDs...) })
}
