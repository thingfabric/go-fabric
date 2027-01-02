// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2021-2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/push-av-stream-transport-server/PushAVStreamTransportLogic.cpp (connectedhomeip) — pin lifts are followed function by function.

package camera

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/cluster"
	zmdef "thingfabric.dev/go-fabric/cluster/spec/zonemanagement"
	"thingfabric.dev/go-fabric/schema"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/deepcopy"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/push-av-stream-transport-server/PushAVStreamTransportLogic.cpp: the validation of the options and the commands;
//   - src/app/clusters/push-av-stream-transport-server/constants.h: the bounds;
//   - src/app/clusters/push-av-stream-transport-server/push-av-stream-transport-storage.h: the rules cited below;
//   - examples/camera-app/linux/src/clusters/push-av-stream-transport/push-av-stream-manager.cpp: the check of the pre-roll length.

// The spec's bounds (connectedhomeip
// push-av-stream-transport-server/constants.h:37-45,
// PushAVStreamTransportLogic.cpp:40-41) and chip's
// CHIP_CONFIG_MAX_NUM_PUSH_TRANSPORTS (src/lib/core/CHIPConfig.h:2099).
const (
	minURLLength                   = 13
	maxURLLength                   = 2000
	minSegmentDuration             = 500
	maxSegmentDuration             = 65500
	minStreamNameLength            = 1
	maxStreamNameLength            = 16
	maxPushStreams                 = 16
	maxConnectionID         uint16 = 65535
	maxTLSEndpointID        uint16 = 65534
	DefaultMaxPushPerFabric        = 4
)

// The enum bounds of the model's values.
const (
	maxTriggerType      = padef.TransportTriggerTypeContinuous
	maxActivationReason = padef.TriggerActivationReasonDoorbellPressed
	maxTransportStatus  = padef.TransportStatusInactive
	maxCMAFInterface    = padef.CMAFInterfaceInterface2Hls
)

// ErrNoPushTransportPort reports a PushAvStreamTransport built without
// its port.
var ErrNoPushTransportPort = errors.New("camera: PushAvStreamTransport needs a PushTransportPort")

// ErrNoTLSHolder reports [PushTransportConfig.TLSEndpoints] without the name
// the server counts under ([PushTransportConfig.TLSHolder]).
var ErrNoTLSHolder = errors.New("camera: PushTransportConfig.TLSEndpoints needs a TLSHolder")

// ZoneSource is the camera's zones a motion trigger names: [*Zones] is
// one. chip's delegate answers ValidateZoneId and
// ValidateMotionZoneListSize from the ZoneManagement server
// (push-av-stream-manager.cpp:725-757).
type ZoneSource interface {
	ZoneList() []zmdef.ZoneInformationStruct
	MaxZones() uint8
}

var _ ZoneSource = (*Zones)(nil)

// PushTransportConfig carries the construction parameters of a
// [PushTransport].
type PushTransportConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Features is the FeatureMap selection.
	Features padef.Feature
	// Port is the camera's push uploader; required.
	Port padef.PushTransportPort
	// Streams is the camera's CameraAvStreamManagement server and Zones
	// its ZoneManagement server; nil is a camera without either.
	Streams StreamSource
	Zones   ZoneSource
	// TLSEndpoints and TLSCertificates are the node's TlsClientManagement and
	// TlsCertificateManagement servers
	// (push-av-stream-transport-server/CodegenIntegration.cpp:140, :149).
	TLSEndpoints    padef.TLSEndpoints
	TLSCertificates padef.TLSCertificates
	// TLSHolder names the server where it counts its transports on their TLS
	// endpoints ([padef.TLSEndpoints]): the device's stable key, which no
	// other server counts under. Required with TLSEndpoints.
	TLSHolder string
	// Connections are the transports the host persisted (chip's
	// LoadCurrentConnections, PushAVStreamTransportLogic.cpp:2302-2364). One
	// with an ExpiryTime is deallocated that many seconds after the server was
	// built: the time it ran before is not in it.
	Connections []padef.TransportConfigurationStruct
	// MaxPerFabric bounds a fabric's transports; 0 is chip's 4.
	MaxPerFabric int
	// Clock runs the expiry timers; nil is the system clock.
	Clock clock.Clock
}

// PushTransport implements [contract.ClusterServer] for
// PushAvStreamTransport: connectedhomeip's server logic over the generated
// server — the transport options' validation, the TLS endpoint, the URL, the
// streams and the motion zones checked before the [padef.PushTransportPort]
// allocates a transport, the per-fabric connection table with its expiry
// timers, and the PushTransportBegin and PushTransportEnd events the host
// reports. Mirrors PushAVStreamTransportLogic.cpp (matter.js's server is the
// generated behaviour).
type PushTransport struct {
	*specserver.Elements
	specserver.SelfHeld

	srv   *specserver.Server
	port  padef.PushTransportPort
	cfg   PushTransportConfig
	view  streamView
	clock clock.Clock

	// op serialises the commands, the expiries and the fabric removal
	// from their checks through the port to their commit ([serial]); pub
	// serialises each change of the connection table with its
	// publication; mu guards the state below.
	// Nothing is told under op or pub (reentry): each change is told
	// after both are released ([begin], [holdOp]).
	op       sync.Mutex
	pub      sync.Mutex
	mu       sync.Mutex
	endpoint datatype.EndpointNumber
	conns    []padef.TransportConfigurationStruct
	timers   map[uint16]*expiry
	// quiesced is set by MatterClose, which stopped the expiries;
	// SetEndpoint arms them again for the time left.
	quiesced bool
	// mounted says an endpoint has the server: only then a restored
	// connection's expiry runs.
	mounted  bool
	lastID   uint16
	tlsEP    padef.TLSEndpoints
	holder   string // whom tlsEP counts the transports for
	ownTLS   bool   // tlsEP is the configuration's, which AttachTLS leaves
	tlsCerts padef.TLSCertificates
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*PushTransport)(nil)
	_ contract.ClusterDataVersion      = (*PushTransport)(nil)
	_ contract.AttributeChangeNotifier = (*PushTransport)(nil)
	_ contract.EventReceiver           = (*PushTransport)(nil)
	_ specserver.CommandRegistrar      = (*PushTransport)(nil)
	_ specserver.Restorer              = (*PushTransport)(nil)
	_ padef.Host                       = (*PushTransport)(nil)
)

// NewPushTransport builds a PushAvStreamTransport server on cfg.Port with
// the connections the host persisted; SupportedFormats is chip's CMAF over
// CMAF ingest (PushAVStreamTransportLogic.cpp:88-92).
func NewPushTransport(cfg PushTransportConfig) (*PushTransport, error) {
	if err := versiondef.Check(cfg.Version, "camera.PushTransportConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, ErrNoPushTransportPort
	}
	if cfg.TLSEndpoints != nil && cfg.TLSHolder == "" {
		return nil, ErrNoTLSHolder
	}
	if cfg.MaxPerFabric <= 0 {
		cfg.MaxPerFabric = DefaultMaxPushPerFabric
	}
	clk := cfg.Clock
	if clk == nil {
		clk = clock.System{}
	}
	p := &PushTransport{
		port: cfg.Port, cfg: cfg, view: streamView{cfg.Streams}, clock: clk, timers: map[uint16]*expiry{},
		tlsEP: cfg.TLSEndpoints, tlsCerts: cfg.TLSCertificates, holder: cfg.TLSHolder, ownTLS: cfg.TLSEndpoints != nil,
	}
	p.conns = deepcopy.Each(cfg.Connections)
	p.restoreExpiriesLocked(context.Background()) // no request: the constructor
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		padef.CmdAllocatePushTransport:    serial(&p.op, p.allocate),
		padef.CmdDeallocatePushTransport:  serial(&p.op, p.deallocate),
		padef.CmdModifyPushTransport:      serial(&p.op, p.modify),
		padef.CmdSetTransportStatus:       serial(&p.op, p.setStatus),
		padef.CmdManuallyTriggerTransport: serial(&p.op, p.trigger),
		padef.CmdFindTransport:            serial(&p.op, p.find),
	}
	srv, err := specserver.New(padef.Definition(cfg.Version), specserver.Selection{Features: uint32(cfg.Features)}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	p.srv, p.Elements, p.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	p.holdEndpoints(context.Background()) // no request: the constructor
	// no request: the constructor's initial store, before any observer.
	if err := srv.SetAttributes(context.Background(), specbase.Values{
		padef.AttrSupportedFormats: spec.List[padef.SupportedFormatStruct]{{
			ContainerFormat: padef.ContainerFormatCmaf, IngestMethod: padef.IngestMethodsCmafIngest,
		}},
		padef.AttrCurrentConnections: spec.List[padef.TransportConfigurationStruct](nonNil(p.conns)),
	}); err != nil {
		return nil, fmt.Errorf("camera: %w", err)
	}
	return p, nil
}

// RestoreAttributes implements [specserver.Restorer]: the values a store kept
// across a restart — CurrentConnections taken as [PushTransportConfig] takes
// Connections (chip's LoadCurrentConnections,
// PushAVStreamTransportLogic.cpp:2302-2364), the server's table with it; any
// other value set as the host's ([specserver.SelfHeld.SetAttributes]). All or
// nothing. ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (p *PushTransport) RestoreAttributes(ctx context.Context, patch specserver.Patch) error {
	ctx = hostcall.Enter(ctx)
	values := maps.Clone(patch.AttributeValues())
	v, ok := values[padef.AttrCurrentConnections]
	if !ok {
		return p.SetAttributes(ctx, patch)
	}
	checked, err := p.CheckSet(padef.AttrCurrentConnections, v, nil)
	if err != nil {
		return err
	}
	var conns []padef.TransportConfigurationStruct
	if !spec.Assign(&conns, checked) {
		return fmt.Errorf("%w: camera: CurrentConnections %T", specserver.ErrInvalidValue, checked)
	}
	values[padef.AttrCurrentConnections] = spec.List[padef.TransportConfigurationStruct](nonNil(conns))
	tx, tell := begin(ctx, p.srv)
	defer tell() // after pub's release, or op's: see begin
	p.pub.Lock()
	defer p.pub.Unlock()
	if err := tx.SetAttributes(contract.OriginHostSet, specbase.Values(values)); err != nil {
		return err
	}
	p.mu.Lock()
	p.conns = conns
	p.restoreExpiriesLocked(ctx)
	p.mu.Unlock()
	p.holdEndpoints(ctx)
	return nil
}

// holdEndpoints states the server's share of the TLS endpoints: the
// transports it was built or restored with, in place of what it held before.
// An endpoint's ReferenceCount is the sum over the servers that use it (Core
// §14.5.4.2). chip raises the stored count to each server's own number instead
// (RaiseTLSEndpointReferenceCounts, PushAVStreamTransportLogic.cpp:317-384 at
// 043d5633). A share that cannot be stated stays the stored one.
func (p *PushTransport) holdEndpoints(ctx context.Context) {
	p.mu.Lock()
	endpoints, holder := p.tlsEP, p.holder
	p.mu.Unlock()
	if endpoints == nil {
		return
	}
	var uses []tcldef.EndpointUse
	for _, c := range p.Connections() {
		if c.TransportOptions != nil {
			uses = append(uses, tcldef.EndpointUse{FabricIndex: c.FabricIndex, EndpointID: c.TransportOptions.TlsEndpointId, Count: 1})
		}
	}
	_ = endpoints.HoldEndpoints(ctx, holder, uses)
}

// reference counts a transport on its TLS endpoint, up or down; the caller
// holds op, and the TLS server's observers hear of it after.
func (p *PushTransport) reference(ctx context.Context, fabric datatype.FabricIndex, endpointID uint16, delta int8) error {
	p.mu.Lock()
	endpoints, holder := p.tlsEP, p.holder
	p.mu.Unlock()
	if endpoints == nil {
		return errors.New("camera: no TLS client management")
	}
	if err := endpoints.MutateEndpointReferenceCount(tellAfterOp(ctx), holder, fabric, endpointID, delta); err != nil {
		return fmt.Errorf("camera: ReferenceCount of TLS endpoint %d: %w", endpointID, err)
	}
	return nil
}

// Connections returns CurrentConnections: a deep copy, which the caller
// may change.
func (p *PushTransport) Connections() []padef.TransportConfigurationStruct {
	p.mu.Lock()
	defer p.mu.Unlock()
	return deepcopy.Each(p.conns)
}

// AttachTLS hands the server the node's TLS servers and the name it counts
// its transports under, the endpoint's stable key: each lookup the
// configuration left nil is set, one the host set stays. The node calls it
// for every PushAvStreamTransport of its topology when it mounts the TLS
// servers on endpoint 0 (node.Config.TLS); chip wires the same delegates
// (push-av-stream-transport-server/CodegenIntegration.cpp:140, :149).
//
// The server states its share of the endpoints when they are not the ones it
// has: at the first call, and under another node.
func (p *PushTransport) AttachTLS(holder string, endpoints padef.TLSEndpoints, certificates padef.TLSCertificates) {
	p.mu.Lock()
	attach := !p.ownTLS && endpoints != nil && (holder != p.holder || !sameLookup(p.tlsEP, endpoints))
	if attach {
		p.tlsEP, p.holder = endpoints, holder
	}
	if p.cfg.TLSCertificates == nil && certificates != nil {
		p.tlsCerts = certificates
	}
	p.mu.Unlock()
	if attach {
		p.holdEndpoints(context.Background()) // no request: the node assembles its topology
	}
}

// sameLookup reports whether a and b are the same lookup; ones that cannot be
// compared are not.
func sameLookup(a, b padef.TLSEndpoints) bool {
	return a != nil && b != nil && reflect.ValueOf(a).Comparable() && reflect.ValueOf(b).Comparable() && a == b
}

// expiry is a connection's armed deallocation: its timer and its
// deadline on the server's clock, which a remount re-arms from.
type expiry struct {
	timer clock.Timer
	at    time.Time
	ctx   context.Context //nolint:containedctx // the allocating call entered (hostcall.Enter): its host values, for the port call
}

// Close stops the expiry timers (chip's Shutdown,
// PushAVStreamTransportLogic.cpp:112-120) as [PushTransport.MatterClose]
// does.
func (p *PushTransport) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, e := range p.timers {
		if e.timer != nil {
			e.timer.Stop()
			e.timer = nil
		}
	}
	p.quiesced = true
}

// MatterClose implements [contract.Lifecycle]: the bridge calls it
// when the server leaves the topology or stops. Every connection's expiry
// timer stops, so none reaches the port or changes CurrentConnections
// afterwards; the deadlines are kept, and the [PushTransport.SetEndpoint]
// of a reassembly that puts the same server back arms each again for the
// time left — at once for one that passed meanwhile — as EvseServer does.
func (p *PushTransport) MatterClose(ctx context.Context) error {
	p.Close()
	return p.srv.MatterClose(ctx)
}

// MatterStart implements [contract.Lifecycle]: PushTransport arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*PushTransport) MatterStart(context.Context) error { return nil }

// change applies edit to a copy of the connection table and, when edit
// reports a change, publishes the result (a command's change, as each one
// is) and keeps it — both under pub; a table the schema refuses is neither
// published nor kept. The table is published under ctx.
func (p *PushTransport) change(ctx context.Context, edit func([]padef.TransportConfigurationStruct) ([]padef.TransportConfigurationStruct, bool)) error {
	type connections = []padef.TransportConfigurationStruct
	table := kept[connections]{pub: &p.pub, mu: &p.mu, state: &p.conns, clone: deepcopy.Each[padef.TransportConfigurationStruct]}
	if err := table.change(ctx, p.srv, contract.OriginCommand, func(next *connections) map[datatype.AttributeID]any {
		conns, changed := edit(*next)
		if !changed {
			return nil
		}
		*next = conns
		return map[datatype.AttributeID]any{padef.AttrCurrentConnections: spec.List[padef.TransportConfigurationStruct](nonNil(deepcopy.Each(conns)))}
	}); err != nil {
		return fmt.Errorf("camera: CurrentConnections: %w", err)
	}
	return nil
}

// commitError answers a command whose change the store refused.
func commitError(err error) error {
	return spec.Errorf(contract.StatusFailure, "%w", err)
}

// indexLocked returns the index of the fabric's connection of the id (chip's
// FindStreamTransportConnectionWithinFabric,
// PushAVStreamTransportLogic.cpp:416-429); the caller holds mu.
func (p *PushTransport) indexLocked(id uint16, fabric datatype.FabricIndex, anyFabric bool) int {
	return slices.IndexFunc(p.conns, func(c padef.TransportConfigurationStruct) bool {
		return c.ConnectionId == id && (anyFabric || c.FabricIndex == fabric)
	})
}

// A PushAvStreamTransport cluster status is FAILURE with the code
// (chip's AddClusterSpecificFailure): spec.ClusterErrorf.

func pushErr(code padef.StatusCodeEnum, format string, args ...any) error {
	return spec.ClusterErrorf(contract.StatusFailure, uint8(code), "%s", fmt.Sprintf("PushAvStreamTransport: "+format, args...))
}

func pushf(status contract.Status, format string, args ...any) error {
	return spec.Errorf(status, "PushAvStreamTransport: "+format, args...)
}

// validateOptions is chip's ValidateIncomingTransportOptions
// (PushAVStreamTransportLogic.cpp:571-847).
func (p *PushTransport) validateOptions(o padef.TransportOptionsStruct) error {
	if uint8(o.StreamUsage) > usageLiveView {
		return pushf(contract.StatusConstraintError, "StreamUsage %d", o.StreamUsage)
	}
	if o.VideoStreams != nil {
		if len(*o.VideoStreams) > maxPushStreams {
			return pushf(contract.StatusConstraintError, "%d video streams", len(*o.VideoStreams))
		}
		for _, s := range *o.VideoStreams {
			if len(s.VideoStreamName) < minStreamNameLength || len(s.VideoStreamName) > maxStreamNameLength {
				return pushf(contract.StatusConstraintError, "video stream name %q", s.VideoStreamName)
			}
		}
	}
	if o.AudioStreams != nil {
		if len(*o.AudioStreams) > maxPushStreams {
			return pushf(contract.StatusConstraintError, "%d audio streams", len(*o.AudioStreams))
		}
		for _, s := range *o.AudioStreams {
			if len(s.AudioStreamName) < minStreamNameLength || len(s.AudioStreamName) > maxStreamNameLength {
				return pushf(contract.StatusConstraintError, "audio stream name %q", s.AudioStreamName)
			}
		}
	}
	if o.TlsEndpointId > maxTLSEndpointID {
		return pushf(contract.StatusConstraintError, "TLSEndpointID %d", o.TlsEndpointId)
	}
	if len(o.Url) < minURLLength || len(o.Url) > maxURLLength {
		return pushf(contract.StatusConstraintError, "URL of %d characters", len(o.Url))
	}
	if err := p.validateTrigger(o.TriggerOptions); err != nil {
		return err
	}
	if o.IngestMethod != padef.IngestMethodsCmafIngest {
		return pushf(contract.StatusConstraintError, "IngestMethod %d", o.IngestMethod)
	}
	return p.validateContainer(o.ContainerOptions)
}

// validateTrigger is the trigger part of ValidateIncomingTransportOptions
// (PushAVStreamTransportLogic.cpp:647-780). The model has no AmbientContext
// trigger (chip's :718-725).
func (p *PushTransport) validateTrigger(t padef.TransportTriggerOptionsStruct) error {
	perZone := p.HasFeature(padef.FeaturePerZoneSensitivity)
	if t.TriggerType > maxTriggerType {
		return pushf(contract.StatusConstraintError, "TriggerType %d", t.TriggerType)
	}
	if t.TriggerType == padef.TransportTriggerTypeMotion {
		if t.MotionZones == nil {
			return pushf(contract.StatusInvalidCommand, "a motion trigger without MotionZones")
		}
		if !t.MotionZones.Null {
			for _, z := range t.MotionZones.Value {
				switch {
				case perZone && z.Sensitivity == nil:
					return pushf(contract.StatusInvalidCommand, "a zone without its sensitivity")
				case perZone && (*z.Sensitivity < 1 || *z.Sensitivity > 10):
					return pushf(contract.StatusConstraintError, "zone sensitivity %d", *z.Sensitivity)
				case !perZone && z.Sensitivity != nil:
					return pushf(contract.StatusInvalidCommand, "a zone sensitivity without PERZONESENS")
				}
			}
		}
		switch {
		case t.MotionTimeControl == nil:
			return pushf(contract.StatusInvalidCommand, "a motion trigger without MotionTimeControl")
		case t.MotionTimeControl.InitialDuration < 1:
			return pushf(contract.StatusConstraintError, "InitialDuration 0")
		case t.MotionTimeControl.MaxDuration < 1:
			return pushf(contract.StatusConstraintError, "MaxDuration 0")
		}
	} else {
		switch {
		case t.MotionZones != nil:
			return pushf(contract.StatusInvalidCommand, "MotionZones without a motion trigger")
		case t.MotionTimeControl != nil:
			return pushf(contract.StatusInvalidCommand, "MotionTimeControl without a motion trigger")
		}
	}
	if t.TriggerType == padef.TransportTriggerTypeMotion && !perZone {
		if t.MotionSensitivity == nil {
			return pushf(contract.StatusInvalidCommand, "a motion trigger without MotionSensitivity")
		}
		if v := t.MotionSensitivity; !v.Null && (v.Value < 1 || v.Value > 10) {
			return pushf(contract.StatusConstraintError, "MotionSensitivity %d", v.Value)
		}
	} else if t.MotionSensitivity != nil {
		return pushf(contract.StatusInvalidCommand, "an unexpected MotionSensitivity")
	}
	if t.TriggerType == padef.TransportTriggerTypeMotion || t.TriggerType == padef.TransportTriggerTypeCommand {
		if t.MaxPreRollLen == nil {
			return pushf(contract.StatusInvalidCommand, "a trigger without MaxPreRollLen")
		}
	} else if t.MaxPreRollLen != nil {
		return pushf(contract.StatusInvalidCommand, "an unexpected MaxPreRollLen")
	}
	return nil
}

// validateContainer is the container part of ValidateIncomingTransportOptions
// (PushAVStreamTransportLogic.cpp:788-844).
func (p *PushTransport) validateContainer(c padef.ContainerOptionsStruct) error {
	if c.ContainerType != padef.ContainerFormatCmaf {
		return pushf(contract.StatusConstraintError, "ContainerType %d", c.ContainerType)
	}
	o := c.CmafContainerOptions
	switch {
	case o == nil:
		return pushf(contract.StatusInvalidCommand, "CMAF without CMAFContainerOptions")
	case o.CmafInterface > maxCMAFInterface:
		return pushf(contract.StatusConstraintError, "CMAFInterface %d", o.CmafInterface)
	case o.SegmentDuration < minSegmentDuration || o.SegmentDuration > maxSegmentDuration:
		return pushf(contract.StatusConstraintError, "SegmentDuration %d", o.SegmentDuration)
	case o.ChunkDuration > o.SegmentDuration/2:
		return pushf(contract.StatusConstraintError, "ChunkDuration %d", o.ChunkDuration)
	case !p.HasFeature(padef.FeatureMetadata) && o.MetadataEnabled != nil:
		return pushf(contract.StatusInvalidCommand, "MetadataEnabled without METADATA")
	}
	return nil
}

// validateStreams is chip's ValidateStreamParameters
// (PushAVStreamTransportLogic.cpp:849-1061): the stream lists or the deprecated
// ids, never both and one at least; the lists free of duplicate names and ids
// and naming allocated streams; a null deprecated id selects the usage's stream
// (INVALID_IN_STATE without one), an id must be allocated (InvalidStream). It
// returns the options to store: the deprecated ids become one-stream lists
// named "video" and "audio", and an empty list is stored absent
// (push-av-stream-transport-storage.h:430-457, :495-506, :539-550:
// TransportOptionsStorage copies a list stream by stream and clears one with no
// stream).
func (p *PushTransport) validateStreams(o padef.TransportOptionsStruct) (padef.TransportOptionsStruct, error) {
	out := o
	if out.VideoStreams != nil && len(*out.VideoStreams) == 0 {
		out.VideoStreams = nil
	}
	if out.AudioStreams != nil && len(*out.AudioStreams) == 0 {
		out.AudioStreams = nil
	}
	hasNew := (o.VideoStreams != nil && len(*o.VideoStreams) > 0) || (o.AudioStreams != nil && len(*o.AudioStreams) > 0)
	hasOld := o.VideoStreamId != nil || o.AudioStreamId != nil
	switch {
	case hasNew && hasOld:
		return out, pushf(contract.StatusInvalidCommand, "a stream list beside a deprecated stream id")
	case !hasNew && !hasOld:
		return out, pushf(contract.StatusInvalidCommand, "no stream")
	}
	if hasNew {
		return out, p.validateStreamLists(o)
	}
	if o.VideoStreamId != nil {
		id, err := p.oldStream(o.StreamUsage, *o.VideoStreamId, true)
		if err != nil {
			return out, err
		}
		v := spec.ValueOf(id)
		out.VideoStreamId = &v
		out.VideoStreams = &[]padef.VideoStreamStruct{{VideoStreamName: "video", VideoStreamId: id}}
	}
	if o.AudioStreamId != nil {
		id, err := p.oldStream(o.StreamUsage, *o.AudioStreamId, false)
		if err != nil {
			return out, err
		}
		v := spec.ValueOf(id)
		out.AudioStreamId = &v
		out.AudioStreams = &[]padef.AudioStreamStruct{{AudioStreamName: "audio", AudioStreamId: id}}
	}
	return out, nil
}

// validateStreamLists is the list part of ValidateStreamParameters
// (PushAVStreamTransportLogic.cpp:871-966): no duplicate names or ids, the
// lists' streams allocated, an audio name no video stream's, one stream at
// least.
func (p *PushTransport) validateStreamLists(o padef.TransportOptionsStruct) error {
	videoNames := map[string]bool{}
	count := 0
	if o.VideoStreams != nil {
		ids := map[uint16]bool{}
		for _, s := range *o.VideoStreams {
			videoNames[s.VideoStreamName], ids[s.VideoStreamId] = true, true
		}
		if len(videoNames) != len(*o.VideoStreams) || len(ids) != len(*o.VideoStreams) {
			return pushErr(padef.StatusCodeDuplicateStreamValues, "a duplicate video stream name or id")
		}
		for _, s := range *o.VideoStreams {
			if !p.view.allocated(s.VideoStreamId, true) { // PushAVStreamTransportLogic.cpp:902-907, SetVideoStream
				return pushf(contract.StatusInvalidCommand, "video stream %d is not allocated", s.VideoStreamId)
			}
		}
		count += len(*o.VideoStreams)
	}
	if o.AudioStreams != nil {
		names, ids := map[string]bool{}, map[uint16]bool{}
		for _, s := range *o.AudioStreams {
			names[s.AudioStreamName], ids[s.AudioStreamId] = true, true
		}
		if len(names) != len(*o.AudioStreams) || len(ids) != len(*o.AudioStreams) {
			return pushErr(padef.StatusCodeDuplicateStreamValues, "a duplicate audio stream name or id")
		}
		for _, s := range *o.AudioStreams {
			if videoNames[s.AudioStreamName] {
				return pushErr(padef.StatusCodeInvalidStream, "audio stream name %q is a video stream's", s.AudioStreamName)
			}
			if !p.view.allocated(s.AudioStreamId, false) { // PushAVStreamTransportLogic.cpp:952-955, SetAudioStream
				return pushf(contract.StatusInvalidCommand, "audio stream %d is not allocated", s.AudioStreamId)
			}
		}
		count += len(*o.AudioStreams)
	}
	if count == 0 {
		return pushErr(padef.StatusCodeInvalidStream, "no stream")
	}
	return nil
}

// oldStream resolves a deprecated stream id: null is the camera app's
// SelectVideoStream/SelectAudioStream, the first allocated stream of the
// usage (push-av-stream-manager.cpp:669-723), any refusal INVALID_IN_STATE
// (PushAVStreamTransportLogic.cpp:981-986, :1024-1029); an id is
// SetVideoStream/SetAudioStream, an allocated stream
// (push-av-stream-manager.cpp:759-800), InvalidStream otherwise
// (PushAVStreamTransportLogic.cpp:995-1001, :1038-1044).
func (p *PushTransport) oldStream(usage padef.StreamUsageEnum, id spec.Nullable[uint16], video bool) (uint16, error) {
	if id.Null {
		if video {
			for _, s := range p.view.videos() {
				if uint8(s.StreamUsage) == uint8(usage) {
					return s.VideoStreamId, nil
				}
			}
		} else {
			for _, s := range p.view.audios() {
				if uint8(s.StreamUsage) == uint8(usage) {
					return s.AudioStreamId, nil
				}
			}
		}
		return 0, pushf(contract.StatusInvalidInState, "no allocated stream of StreamUsage %d", usage)
	}
	if !p.view.allocated(id.Value, video) {
		return 0, pushErr(padef.StatusCodeInvalidStream, "stream %d is not allocated", id.Value)
	}
	return id.Value, nil
}

func pushRequest[T any](fields any, name string) (T, error) {
	req, ok := specserver.RequestOf[T](fields)
	if !ok {
		return req, pushf(contract.StatusInvalidCommand, "%s payload %T", name, fields)
	}
	return req, nil
}

// credentials is chip's TLS endpoint check of AllocatePushTransport
// (LoadTLSEndpointCertificates, PushAVStreamTransportLogic.cpp:281-315): the
// accessing fabric's provisioned endpoint with a client certificate, and —
// with the certificate server — its root and client certificates;
// InvalidTLSEndpoint otherwise, and always without the endpoint server.
func (p *PushTransport) credentials(fabric datatype.FabricIndex, endpointID uint16) (padef.TLSCredentials, error) {
	p.mu.Lock()
	endpoints, certificates := p.tlsEP, p.tlsCerts
	p.mu.Unlock()
	if endpoints == nil {
		return padef.TLSCredentials{}, pushErr(padef.StatusCodeInvalidTlsEndpoint, "no TLS client management")
	}
	ep, ok := endpoints.ProvisionedEndpoint(fabric, endpointID)
	if !ok || ep.Ccdid.Null {
		return padef.TLSCredentials{}, pushErr(padef.StatusCodeInvalidTlsEndpoint, "TLS endpoint %d is not provisioned with a client certificate", endpointID)
	}
	cred := padef.TLSCredentials{Endpoint: ep}
	if certificates == nil {
		return cred, nil
	}
	client, okc := certificates.ClientCertificate(fabric, ep.Ccdid.Value)
	root, okr := certificates.RootCertificate(fabric, ep.Caid)
	if !okc || !okr {
		return padef.TLSCredentials{}, pushErr(padef.StatusCodeInvalidTlsEndpoint, "TLS endpoint %d's certificates are not provisioned", endpointID)
	}
	if root.Certificate != nil {
		cred.RootCertificate = *root.Certificate
	}
	if client.ClientCertificate != nil && !client.ClientCertificate.Null {
		cred.ClientCertificate = client.ClientCertificate.Value
	}
	if client.IntermediateCertificates != nil {
		cred.IntermediateCertificates = *client.IntermediateCertificates
	}
	return cred, nil
}

// checkZones is the motion-zone part of AllocatePushTransport
// (PushAVStreamTransportLogic.cpp:1169-1235): no zone twice and one null zone
// at most (ALREADY_EXISTS), the list within MaxZones
// (DYNAMIC_CONSTRAINT_ERROR), each zone a zone of the camera (InvalidZone).
func (p *PushTransport) checkZones(t padef.TransportTriggerOptionsStruct) error {
	if t.TriggerType != padef.TransportTriggerTypeMotion || t.MotionZones == nil || t.MotionZones.Null {
		return nil
	}
	zones := t.MotionZones.Value
	seen, null := map[uint16]bool{}, false
	for _, z := range zones {
		if z.Zone.Null {
			if null {
				return pushf(contract.StatusAlreadyExists, "a second null zone")
			}
			null = true
			continue
		}
		if seen[z.Zone.Value] {
			return pushf(contract.StatusAlreadyExists, "zone %d twice", z.Zone.Value)
		}
		seen[z.Zone.Value] = true
	}
	var known []zmdef.ZoneInformationStruct
	maxZones := 0
	if p.cfg.Zones != nil {
		known, maxZones = p.cfg.Zones.ZoneList(), int(p.cfg.Zones.MaxZones())
	}
	if len(zones) > maxZones { // push-av-stream-manager.cpp:744-757
		return pushf(contract.StatusDynamicConstraintError, "%d motion zones", len(zones))
	}
	for _, z := range zones {
		if !z.Zone.Null && !slices.ContainsFunc(known, func(k zmdef.ZoneInformationStruct) bool { return k.ZoneId == z.Zone.Value }) {
			return pushErr(padef.StatusCodeInvalidZone, "zone %d is not the camera's", z.Zone.Value)
		}
	}
	return nil
}

// segmentDuration is the camera app's ValidateSegmentDuration
// (push-av-stream-manager.cpp:592-629): the segment duration a multiple
// of the deprecated video stream's key-frame interval (InvalidOptions,
// PushAVStreamTransportLogic.cpp:1257-1270).
func (p *PushTransport) segmentDuration(o padef.TransportOptionsStruct) error {
	if o.VideoStreamId == nil || o.VideoStreamId.Null {
		return nil
	}
	s, ok := p.view.video(o.VideoStreamId.Value)
	if seg := o.ContainerOptions.CmafContainerOptions; seg != nil {
		if !ok || s.KeyFrameInterval == 0 || seg.SegmentDuration%s.KeyFrameInterval != 0 {
			return pushErr(padef.StatusCodeInvalidOptions, "SegmentDuration %d and the key-frame interval", seg.SegmentDuration)
		}
	}
	return nil
}

// allocate carries out AllocatePushTransport. Mirrors chip
// HandleAllocatePushTransport (PushAVStreamTransportLogic.cpp:1064-1381).
func (p *PushTransport) allocate(ctx context.Context, fields any) (any, error) {
	req, err := pushRequest[padef.AllocatePushTransportRequest](fields, "AllocatePushTransport")
	if err != nil {
		return nil, err
	}
	fabric := accessingFabricOf(ctx)
	p.mu.Lock()
	n := 0
	for _, c := range p.conns {
		if c.FabricIndex == fabric {
			n++
		}
	}
	p.mu.Unlock()
	if n >= p.cfg.MaxPerFabric {
		return nil, pushf(contract.StatusResourceExhausted, "%d transports", n)
	}
	o := req.TransportOptions
	if err := p.validateOptions(o); err != nil {
		return nil, err
	}
	cred, err := p.credentials(fabric, o.TlsEndpointId)
	if err != nil {
		return nil, err
	}
	if o.IngestMethod != padef.IngestMethodsCmafIngest || o.ContainerOptions.ContainerType != padef.ContainerFormatCmaf {
		return nil, pushErr(padef.StatusCodeInvalidCombination, "the ingest method and container format")
	}
	if o.ContainerOptions.CmafContainerOptions != nil && !ValidPushURL(o.Url) {
		return nil, pushErr(padef.StatusCodeInvalidUrl, "URL %q", o.Url)
	}
	if !p.view.usageSupported(uint8(o.StreamUsage)) {
		return nil, pushErr(padef.StatusCodeInvalidStreamUsage, "StreamUsage %d", o.StreamUsage)
	}
	if err := p.checkZones(o.TriggerOptions); err != nil {
		return nil, err
	}
	stored, err := p.validateStreams(o)
	if err != nil {
		return nil, err
	}
	if o.ContainerOptions.CmafContainerOptions != nil {
		if err := p.segmentDuration(stored); err != nil {
			return nil, err
		}
	}
	var firstVideo, firstAudio *uint16
	if o.VideoStreams != nil && len(*o.VideoStreams) > 0 {
		id := (*o.VideoStreams)[0].VideoStreamId
		firstVideo, stored.VideoStreamId = &id, nvalue(id)
	}
	if o.AudioStreams != nil && len(*o.AudioStreams) > 0 {
		id := (*o.AudioStreams)[0].AudioStreamId
		firstAudio, stored.AudioStreamId = &id, nvalue(id)
	}
	if err := p.port.ValidateBandwidthLimit(ctx, o.StreamUsage, firstVideo, firstAudio); err != nil {
		return nil, portError("ValidateBandwidthLimit", err)
	}
	// ValidateMaxPreRollLength (push-av-stream-manager.cpp:631-667): a
	// non-zero pre-roll at least the key-frame interval.
	if stored.VideoStreamId != nil && !stored.VideoStreamId.Null && o.TriggerOptions.MaxPreRollLen != nil && *o.TriggerOptions.MaxPreRollLen != 0 {
		s, ok := p.view.video(stored.VideoStreamId.Value)
		if !ok || *o.TriggerOptions.MaxPreRollLen < s.KeyFrameInterval {
			return nil, pushErr(padef.StatusCodeInvalidPreRollLength, "MaxPreRollLen %d", *o.TriggerOptions.MaxPreRollLen)
		}
	}
	id, ok := p.generateID()
	if !ok {
		return nil, pushf(contract.StatusResourceExhausted, "every connection id is in use")
	}
	opts := stored
	conn := padef.TransportConfigurationStruct{ConnectionId: id, TransportStatus: padef.TransportStatusInactive, TransportOptions: &opts, FabricIndex: fabric}
	if err := p.allocateAtPort(ctx, conn, cred, o.ExpiryTime); err != nil {
		return nil, err
	}
	return padef.AllocatePushTransportResponse{TransportConfiguration: conn}, nil
}

// allocateAtPort has the camera allocate the connection and stores it. Its
// TLS endpoint is in use before the camera is asked, so that it is not
// removed meanwhile, and no longer when either refuses
// (PushAVStreamTransportLogic.cpp:1331-1378 at 043d5633).
func (p *PushTransport) allocateAtPort(ctx context.Context, conn padef.TransportConfigurationStruct, cred padef.TLSCredentials, expirySeconds *uint32) error {
	endpointID := conn.TransportOptions.TlsEndpointId
	if err := p.reference(ctx, conn.FabricIndex, endpointID, 1); err != nil {
		return commitError(err)
	}
	err := observe.Caught(func() error {
		return p.port.AllocatePushTransport(ctx, conn.ConnectionId, conn.FabricIndex, *conn.TransportOptions, cred)
	})
	if err != nil {
		if observe.Panicked(err) { // the camera may have allocated it first
			_ = p.callPort("deallocate", func() error { return p.port.DeallocatePushTransport(ctx, conn.ConnectionId) })
		}
		err = portError("AllocatePushTransport", err)
	} else {
		err = p.commitAllocation(ctx, conn, expirySeconds)
	}
	if err != nil {
		p.release(ctx, conn.FabricIndex, endpointID) // the refusal is the answer
	}
	return err
}

// commitAllocation stores an allocated connection and arms its expiry
// (PushAVStreamTransportLogic.cpp:1344-1370). A connection CurrentConnections
// refuses is deallocated at the port before the command answers FAILURE: the
// port allocated it, and no controller could deallocate a connection the
// table does not hold. The port's error, if any, joins the FAILURE's message.
func (p *PushTransport) commitAllocation(ctx context.Context, conn padef.TransportConfigurationStruct, expirySeconds *uint32) error {
	if err := p.change(ctx, func(next []padef.TransportConfigurationStruct) ([]padef.TransportConfigurationStruct, bool) {
		return append(next, conn.Clone()), true
	}); err != nil {
		return undoneError(err, p.callPort("deallocate", func() error { return p.port.DeallocatePushTransport(ctx, conn.ConnectionId) }))
	}
	if expirySeconds != nil {
		p.mu.Lock()
		p.scheduleLocked(ctx, conn.ConnectionId, time.Duration(*expirySeconds)*time.Second)
		p.mu.Unlock()
	}
	return nil
}

func nvalue(id uint16) *spec.Nullable[uint16] {
	v := spec.ValueOf(id)
	return &v
}

// generateID is chip's GenerateConnectionID
// (PushAVStreamTransportLogic.cpp:431-446): counting on from the last id it
// gave out, the first no connection holds, from 1, wrapping within 0..65534.
func (p *PushTransport) generateID() (uint16, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := range uint32(maxConnectionID) {
		cand := uint16((uint32(p.lastID) + i + 1) % uint32(maxConnectionID))
		if p.indexLocked(cand, 0, true) < 0 {
			p.lastID = cand
			return cand, true
		}
	}
	return 0, false
}

// scheduleLocked arms the expiry of a connection. chip's
// ScheduleTransportDeallocate (PushAVStreamTransportLogic.cpp:541-569) takes
// ExpiryTime as the seconds until the deallocation (:1369); the timer runs on
// the server's clock, under ctx as a host call enters it: the arming call's
// host values, none of its request's — the expiry decides nothing by the
// subject, and the command's afterOp is no longer its to join.
func (p *PushTransport) scheduleLocked(ctx context.Context, id uint16, after time.Duration) {
	if e, ok := p.timers[id]; ok && e.timer != nil {
		e.timer.Stop()
	}
	e := &expiry{at: p.clock.Now().Add(after), ctx: hostcall.Enter(ctx)}
	p.timers[id] = e
	if p.quiesced {
		// A command in flight across MatterClose: the deadline is kept,
		// and SetEndpoint arms it for the time left.
		return
	}
	e.timer = p.clock.AfterFunc(after, observe.Contained(nil, "matter.camera.panic", "expiry", func() { p.expire(e.ctx, id, e) }))
}

// restoreExpiriesLocked gives each restored connection with an ExpiryTime its
// expiry, the whole time from now, and ends those of connections that are no
// longer held. chip's LoadCurrentConnections arms none
// (PushAVStreamTransportLogic.cpp:2302-2364 at 043d5633): there a transport
// allocated for a time stays for good once the camera restarted. An expiry
// that already runs keeps its deadline.
func (p *PushTransport) restoreExpiriesLocked(ctx context.Context) {
	for id, e := range p.timers {
		if p.indexLocked(id, 0, true) < 0 {
			if e.timer != nil {
				e.timer.Stop()
			}
			delete(p.timers, id)
		}
	}
	for i := range p.conns {
		c := &p.conns[i]
		if c.TransportOptions == nil || c.TransportOptions.ExpiryTime == nil || p.timers[c.ConnectionId] != nil {
			continue
		}
		after := time.Duration(*c.TransportOptions.ExpiryTime) * time.Second
		if p.mounted {
			p.scheduleLocked(ctx, c.ConnectionId, after)
			continue
		}
		p.timers[c.ConnectionId] = &expiry{at: p.clock.Now().Add(after), ctx: hostcall.Enter(ctx)}
	}
}

// expire is chip's PushAVStreamTransportDeallocateCallback
// (PushAVStreamTransportLogic.cpp:448-475): the port deallocates, and on
// success the connection leaves. An expiry a quiesce, a removal or a later
// schedule replaced does nothing. ctx is the one the expiry was armed under
// (expiry.ctx).
func (p *PushTransport) expire(ctx context.Context, id uint16, e *expiry) {
	ctx, tell := holdOp(ctx)
	defer tell() // after op's release: see holdOp
	p.op.Lock()
	defer p.op.Unlock()
	p.mu.Lock()
	current := p.timers[id] == e && e.timer != nil
	p.mu.Unlock()
	if !current {
		return
	}
	if err := p.port.DeallocatePushTransport(ctx, id); err != nil {
		return
	}
	_ = p.remove(ctx, id, true) // a shorter table the store held before cannot be refused
}

// remove drops a connection and its expiry under ctx; the caller holds op.
// With release its TLS endpoint is counted down once the connection is gone —
// not for a removed fabric, whose endpoints leave with it; a count the TLS
// server cannot store stays too high, which keeps the endpoint
// (RemoveStreamTransportConnection, PushAVStreamTransportLogic.cpp:177-211 at
// 043d5633).
func (p *PushTransport) remove(ctx context.Context, id uint16, release bool) error {
	var removed *padef.TransportConfigurationStruct
	p.mu.Lock()
	if e, ok := p.timers[id]; ok { // RemoveTimerAppState
		if e.timer != nil {
			e.timer.Stop()
		}
		delete(p.timers, id)
	}
	p.mu.Unlock()
	if err := p.change(ctx, func(next []padef.TransportConfigurationStruct) ([]padef.TransportConfigurationStruct, bool) {
		i := slices.IndexFunc(next, func(c padef.TransportConfigurationStruct) bool { return c.ConnectionId == id })
		if i < 0 {
			return next, false
		}
		removed = new(next[i])
		return slices.Delete(next, i, i+1), true
	}); err != nil {
		return err
	}
	if release && removed != nil && removed.TransportOptions != nil {
		p.release(ctx, removed.FabricIndex, removed.TransportOptions.TlsEndpointId)
	}
	return nil
}

// deallocate carries out DeallocatePushTransport. Mirrors chip
// HandleDeallocatePushTransport (PushAVStreamTransportLogic.cpp:1383-1428).
func (p *PushTransport) deallocate(ctx context.Context, fields any) (any, error) {
	req, err := pushRequest[padef.DeallocatePushTransportRequest](fields, "DeallocatePushTransport")
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	found := p.indexLocked(req.ConnectionId, accessingFabricOf(ctx), false) >= 0
	p.mu.Unlock()
	switch {
	case !found:
		return nil, pushf(contract.StatusNotFound, "connection %d not found", req.ConnectionId)
	case p.port.TransportBusy(ctx, req.ConnectionId):
		return nil, pushf(contract.StatusBusy, "connection %d is busy", req.ConnectionId)
	}
	if err := p.port.DeallocatePushTransport(ctx, req.ConnectionId); err != nil {
		return nil, portError("DeallocatePushTransport", err)
	}
	if err := p.remove(ctx, req.ConnectionId, true); err != nil {
		return nil, commitError(err)
	}
	return nil, nil
}

// modify carries out ModifyPushTransport. Mirrors chip
// HandleModifyPushTransport (PushAVStreamTransportLogic.cpp:1430-1563 at
// 043d5633): the options' validation, the fabric's connection, not busy,
// the streams, the TLS endpoint as at the allocation — its certificates may
// have changed since; then the port, and the connection takes the options.
// A transport that changes its endpoint is counted on the new one before
// the port is asked, and leaves the one it does not end on.
func (p *PushTransport) modify(ctx context.Context, fields any) (any, error) {
	req, err := pushRequest[padef.ModifyPushTransportRequest](fields, "ModifyPushTransport")
	if err != nil {
		return nil, err
	}
	if err := p.validateOptions(req.TransportOptions); err != nil {
		return nil, err
	}
	fabric := accessingFabricOf(ctx)
	p.mu.Lock()
	var previous *padef.TransportOptionsStruct
	i := p.indexLocked(req.ConnectionId, fabric, false)
	if i >= 0 && p.conns[i].TransportOptions != nil {
		previous = new(p.conns[i].TransportOptions.Clone())
	}
	p.mu.Unlock()
	switch {
	case previous == nil:
		return nil, pushf(contract.StatusNotFound, "connection %d not found", req.ConnectionId)
	case p.port.TransportBusy(ctx, req.ConnectionId):
		return nil, pushf(contract.StatusBusy, "connection %d is busy", req.ConnectionId)
	}
	stored, err := p.validateStreams(req.TransportOptions)
	if err != nil {
		return nil, err
	}
	cred, err := p.credentials(fabric, stored.TlsEndpointId)
	if err != nil {
		return nil, err
	}
	moved := stored.TlsEndpointId != previous.TlsEndpointId
	if moved {
		if err := p.reference(ctx, fabric, stored.TlsEndpointId, 1); err != nil {
			return nil, pushErr(padef.StatusCodeInvalidTlsEndpoint, "%v", err)
		}
	}
	err = p.applyModification(ctx, req.ConnectionId, fabric, stored, cred, *previous)
	if moved {
		left := previous.TlsEndpointId
		if err != nil {
			left = stored.TlsEndpointId
		}
		p.release(ctx, fabric, left) // the modification is the answer
	}
	return nil, err
}

// applyModification has the port take the options and the connection keep
// them. When the connection cannot, the port is given the previous options
// again, with their endpoint's certificates; without those there is no
// undo, or the camera would upload with the old options to the new
// endpoint's credentials. An undo's failure joins the FAILURE's message.
func (p *PushTransport) applyModification(ctx context.Context, id uint16, fabric datatype.FabricIndex, stored padef.TransportOptionsStruct, cred padef.TLSCredentials, previous padef.TransportOptionsStruct) error {
	if err := observe.Caught(func() error { return p.port.ModifyPushTransport(ctx, id, stored, cred) }); err != nil {
		if observe.Panicked(err) { // the camera may have taken them first
			_ = p.modifyBack(ctx, id, fabric, previous)
		}
		return portError("ModifyPushTransport", err)
	}
	err := p.change(ctx, func(next []padef.TransportConfigurationStruct) ([]padef.TransportConfigurationStruct, bool) {
		i := slices.IndexFunc(next, func(c padef.TransportConfigurationStruct) bool {
			return c.ConnectionId == id && c.FabricIndex == fabric
		})
		if i < 0 {
			return next, false
		}
		opts := stored.Clone()
		next[i].TransportOptions = &opts
		return next, true
	})
	if err == nil {
		return nil
	}
	return undoneError(err, p.modifyBack(ctx, id, fabric, previous))
}

// modifyBack gives the port a connection's previous options again.
func (p *PushTransport) modifyBack(ctx context.Context, id uint16, fabric datatype.FabricIndex, previous padef.TransportOptionsStruct) error {
	old, err := p.credentials(fabric, previous.TlsEndpointId)
	if err != nil {
		return err
	}
	return p.callPort("modify_back", func() error { return p.port.ModifyPushTransport(ctx, id, previous, old) })
}

// release counts the TLS endpoint down by one connection. What it is released for
// stands, so a count its holder refuses, or panics over, stays too high.
func (p *PushTransport) release(ctx context.Context, fabric datatype.FabricIndex, endpointID uint16) {
	_ = p.callPort("release_endpoint", func() error { return p.reference(ctx, fabric, endpointID, -1) })
}

// callPort is fn, host code whose outcome another one's stands over: a panic is logged
// and is an error like its own.
func (p *PushTransport) callPort(event string, fn func() error) error {
	err := observe.Caught(fn)
	observe.LogPanic(nil, "camera.push_transport.panic", event, err)
	return err
}

// undoneError answers a command whose change the store refused after the
// port took it, undo being what taking it back from the port answered.
func undoneError(err, undo error) error {
	if undo != nil {
		return commitError(fmt.Errorf("%w (undoing at the port: %v)", err, undo)) //nolint:errorlint // the port's error is context, not a cause
	}
	return commitError(err)
}

// setStatus carries out SetTransportStatus. Mirrors chip
// HandleSetTransportStatus (PushAVStreamTransportLogic.cpp:1565-1663 at
// 043d5633): a null id is every connection of the fabric. chip takes the
// status back at the camera when its store refuses the connections; here
// the host persists them from the change, and a table that differs in
// statuses alone is not refused.
func (p *PushTransport) setStatus(ctx context.Context, fields any) (any, error) {
	req, err := pushRequest[padef.SetTransportStatusRequest](fields, "SetTransportStatus")
	if err != nil {
		return nil, err
	}
	if req.TransportStatus > maxTransportStatus {
		return nil, pushf(contract.StatusConstraintError, "TransportStatus %d", req.TransportStatus)
	}
	fabric := accessingFabricOf(ctx)
	var ids []uint16
	p.mu.Lock()
	for _, c := range p.conns {
		if c.FabricIndex == fabric && (req.ConnectionId.Null || c.ConnectionId == req.ConnectionId.Value) {
			ids = append(ids, c.ConnectionId)
		}
	}
	p.mu.Unlock()
	if !req.ConnectionId.Null && len(ids) == 0 {
		return nil, pushf(contract.StatusNotFound, "connection %d not found", req.ConnectionId.Value)
	}
	if err := p.port.SetTransportStatus(ctx, slices.Clone(ids), req.TransportStatus); err != nil {
		return nil, portError("SetTransportStatus", err)
	}
	if err := p.change(ctx, func(next []padef.TransportConfigurationStruct) ([]padef.TransportConfigurationStruct, bool) {
		for i := range next {
			if slices.Contains(ids, next[i].ConnectionId) {
				next[i].TransportStatus = req.TransportStatus
			}
		}
		return next, true
	}); err != nil {
		return nil, commitError(err)
	}
	return nil, nil
}

// trigger carries out ManuallyTriggerTransport. Mirrors chip
// HandleManuallyTriggerTransport (PushAVStreamTransportLogic.cpp:1665-1765):
// the reason and the time control, the fabric's connection, the privacy modes
// of its usage, not busy, an active transport (InvalidTransportStatus), not
// continuous (InvalidTriggerType), a Command trigger needs a time control
// (DYNAMIC_CONSTRAINT_ERROR); without one the transport's motion time control
// goes to the port.
func (p *PushTransport) trigger(ctx context.Context, fields any) (any, error) {
	req, err := pushRequest[padef.ManuallyTriggerTransportRequest](fields, "ManuallyTriggerTransport")
	if err != nil {
		return nil, err
	}
	if req.ActivationReason > maxActivationReason {
		return nil, pushf(contract.StatusConstraintError, "ActivationReason %d", req.ActivationReason)
	}
	if tc := req.TimeControl; tc != nil {
		if tc.InitialDuration < 1 {
			return nil, pushf(contract.StatusConstraintError, "InitialDuration 0")
		}
		if tc.MaxDuration < 1 {
			return nil, pushf(contract.StatusConstraintError, "MaxDuration 0")
		}
	}
	p.mu.Lock()
	var conn padef.TransportConfigurationStruct
	i := p.indexLocked(req.ConnectionId, accessingFabricOf(ctx), false)
	if i >= 0 {
		conn = p.conns[i]
	}
	p.mu.Unlock()
	if i < 0 || conn.TransportOptions == nil {
		return nil, pushf(contract.StatusNotFound, "connection %d not found", req.ConnectionId)
	}
	opts := conn.TransportOptions
	if err := p.view.checkPrivacy("PushAvStreamTransport", uint8(opts.StreamUsage)); err != nil {
		return nil, err
	}
	switch {
	case p.port.TransportBusy(ctx, req.ConnectionId):
		return nil, pushf(contract.StatusBusy, "connection %d is busy", req.ConnectionId)
	case conn.TransportStatus == padef.TransportStatusInactive:
		return nil, pushErr(padef.StatusCodeInvalidTransportStatus, "connection %d is inactive", req.ConnectionId)
	case opts.TriggerOptions.TriggerType == padef.TransportTriggerTypeContinuous:
		return nil, pushErr(padef.StatusCodeInvalidTriggerType, "connection %d is continuous", req.ConnectionId)
	case opts.TriggerOptions.TriggerType == padef.TransportTriggerTypeCommand && req.TimeControl == nil:
		return nil, pushf(contract.StatusDynamicConstraintError, "a command trigger without TimeControl")
	}
	tc := req.TimeControl
	if tc == nil {
		tc = opts.TriggerOptions.MotionTimeControl
	}
	if err := p.port.ManuallyTriggerTransport(ctx, req.ConnectionId, req.ActivationReason, tc); err != nil {
		return nil, portError("ManuallyTriggerTransport", err)
	}
	return nil, nil
}

// find carries out FindTransport. Mirrors chip HandleFindTransport
// (PushAVStreamTransportLogic.cpp:1768-1827): a null id answers the fabric's
// connections, NOT_FOUND without any (:1783-1790, :1815-1819).
func (p *PushTransport) find(ctx context.Context, fields any) (any, error) {
	req, err := pushRequest[padef.FindTransportRequest](fields, "FindTransport")
	if err != nil {
		return nil, err
	}
	fabric := accessingFabricOf(ctx)
	var out []padef.TransportConfigurationStruct
	for _, c := range p.Connections() {
		if c.FabricIndex == fabric && (req.ConnectionId.Null || c.ConnectionId == req.ConnectionId.Value) {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, pushf(contract.StatusNotFound, "no connection")
	}
	return padef.FindTransportResponse{TransportConfigurations: out}, nil
}

// TransportStarted implements [padef.Host]. Mirrors chip
// NotifyTransportStarted and GeneratePushTransportBeginEvent
// (PushAVStreamTransportLogic.cpp:2197-2230, :2125-2154 at 043d5633): the
// ActivationReason of a Command trigger — CONSTRAINT_ERROR without one, and
// none in any other trigger's event —, the container type, and for CMAF the
// session number. ctx is the host's: entered (internal/hostcall.Enter); the
// port's session number is asked and the event emitted under it, and the call
// is not abortable.
func (p *PushTransport) TransportStarted(ctx context.Context, connectionID uint16, triggerType padef.TransportTriggerTypeEnum, activationReason *padef.TriggerActivationReasonEnum, cmafSessionNumber *uint64) error {
	ctx = hostcall.Enter(ctx)
	container, number, err := p.eventFields(ctx, connectionID, cmafSessionNumber)
	if err != nil {
		return err
	}
	if triggerType != padef.TransportTriggerTypeCommand {
		activationReason = nil
	} else if activationReason == nil {
		return pushf(contract.StatusConstraintError, "a command trigger without ActivationReason")
	}
	return p.srv.EmitEvent(ctx, padef.EventPushTransportBegin, padef.PushTransportBeginEvent{
		ConnectionId: connectionID, TriggerType: triggerType, ActivationReason: activationReason,
		ContainerType: &container, CmafSessionNumber: number,
	})
}

// TransportStopped implements [padef.Host]. Mirrors chip
// NotifyTransportStopped and GeneratePushTransportEndEvent
// (PushAVStreamTransportLogic.cpp:2247-2264, :2156-2195 at 043d5633). ctx is
// the host's, entered as [PushTransport.TransportStarted] enters it.
func (p *PushTransport) TransportStopped(ctx context.Context, connectionID uint16, cmafSessionNumber *uint64) error {
	ctx = hostcall.Enter(ctx)
	container, number, err := p.eventFields(ctx, connectionID, cmafSessionNumber)
	if err != nil {
		return err
	}
	return p.srv.EmitEvent(ctx, padef.EventPushTransportEnd, padef.PushTransportEndEvent{
		ConnectionId: connectionID, ContainerType: &container, CmafSessionNumber: number,
	})
}

// eventFields are an event's container type and CMAF session number: the
// host's, or without one the port's, asked under ctx. A connection that
// left before its event was reported — deallocated or expired — still has
// one when the host names the session, with the CMAF container, the only
// one served; an unknown connection is NOT_FOUND otherwise.
func (p *PushTransport) eventFields(ctx context.Context, connectionID uint16, session *uint64) (padef.ContainerFormatEnum, *uint64, error) {
	p.mu.Lock()
	i := p.indexLocked(connectionID, 0, true)
	var conn padef.TransportConfigurationStruct
	if i >= 0 {
		conn = p.conns[i]
	}
	p.mu.Unlock()
	if i < 0 || conn.TransportOptions == nil {
		if session != nil {
			return padef.ContainerFormatCmaf, session, nil
		}
		return 0, nil, pushf(contract.StatusNotFound, "connection %d not found", connectionID)
	}
	container := conn.TransportOptions.ContainerOptions.ContainerType
	if container != padef.ContainerFormatCmaf {
		return container, nil, nil
	}
	if session == nil {
		if n, ok := p.port.CMAFSessionNumber(ctx, connectionID); ok {
			session = &n
		}
	}
	return container, session, nil
}

// accessingFabricOf is the invoking fabric; 0 without one.
func accessingFabricOf(ctx context.Context) datatype.FabricIndex {
	subject := contract.SubjectOf(ctx)
	fabric, _ := subject.AccessingFabric()
	return fabric
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (p *PushTransport) MatterDataVersion() datatype.DataVersion { return p.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]; the
// host persists CurrentConnections from it. cb gets the change's context
// without its cancellation.
func (p *PushTransport) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return p.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (p *PushTransport) SettleChanges(ctx context.Context) { p.srv.SettleChanges(ctx) }

// readPlain resolves an attribute for a local caller: CurrentConnections
// holds every fabric's connections.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (p *PushTransport) readPlain(attrID datatype.AttributeID) (any, bool) {
	return p.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// readScoped is MatterRead's read by its reader:
// CurrentConnections is fabric-sensitive ("R S V"), so a peer's read sees
// its own fabric's connections only.
func (p *PushTransport) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, _, remote := subject.FabricView()
	if attrID != padef.AttrCurrentConnections || !remote {
		return p.readPlain(attrID) //nolint:contextcheck // MatterRead is the unfiltered cluster-interface read
	}
	out := spec.List[padef.TransportConfigurationStruct]{}
	for _, c := range p.Connections() {
		if fabric != 0 && c.FabricIndex == fabric {
			out = append(out, c)
		}
	}
	return out, true
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (p *PushTransport) MatterDescribe() contract.ClusterDescription {
	d := p.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [PushTransport.readScoped] for a reader its value depends on, and
// [PushTransport.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (p *PushTransport) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := p.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, p.cfg.Version, p.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return p.readPlain(attrID)
}

// MatterWrite answers every write by the definition: the cluster has no
// writable attribute.
//
// It names the attributes the generated server's write changed.
func (p *PushTransport) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return p.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (p *PushTransport) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &p.SelfHeld, cmdID, fields)
}

// SetMatterEventEmitter implements [contract.EventReceiver].
func (p *PushTransport) SetMatterEventEmitter(emitter contract.EventEmitter) {
	p.srv.SetMatterEventEmitter(emitter)
}

// SetEndpoint stamps the endpoint the events are addressed to; the bridge
// calls it at reassembly, for every server of the new topology. A server
// [PushTransport.MatterClose] stopped comes back here, and each kept
// expiry, a restored connection's too, is armed for the time left.
func (p *PushTransport) SetEndpoint(endpoint datatype.EndpointNumber) {
	// The store is stamped first: an expiry re-armed below that fires at
	// once publishes on the new endpoint.
	p.srv.SetEndpoint(endpoint) // the store emits on it (EmitEvent, the typed Record<Event>)
	p.mu.Lock()
	p.endpoint = endpoint
	p.quiesced, p.mounted = false, true
	now := p.clock.Now()
	for id, e := range p.timers {
		if e.timer == nil {
			p.scheduleLocked(e.ctx, id, max(e.at.Sub(now), 0))
		}
	}
	p.mu.Unlock()
}
