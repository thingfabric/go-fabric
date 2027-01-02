// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Matter Authors, Copyright 2025 Project CHIP Authors, Apache-2.0.

package tls

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tcldef "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/tls-client-management-server/TLSClientManagementCluster.cpp: the commands' checks;
//   - tls-client-management-instance.cpp of its all-clusters-app: the provisioning of an endpoint.

// The spec's bounds (connectedhomeip TLSClientManagementCluster.cpp:43-45,
// TLSClientManagementCluster.h:35).
const (
	MaxEndpointID     uint16 = 65534
	MinHostnameLength int    = 4
	MaxHostnameLength int    = 253
)

// Configuration errors.
var (
	// ErrClientConfig reports a configuration chip's constructor refuses
	// (TLSClientManagementCluster.cpp:64-65).
	ErrClientConfig = errors.New("tls: TlsClientManagement configuration outside the cluster's model")
	// ErrNoEndpoint reports a reference count change of an endpoint the
	// fabric did not provision.
	ErrNoEndpoint = errors.New("tls: no provisioned TLS endpoint of the id")
	// ErrReferenceCount reports a reference count that would pass 255
	// (chip's CHIP_ERROR_INVALID_ARGUMENT,
	// tls-client-management-instance.cpp:422).
	ErrReferenceCount = errors.New("tls: the endpoint's reference count would pass 255")
)

// CertificateLookup is the node's certificates an endpoint names: the
// TlsCertificateManagement server ([CertificateManagement]) is one. Every
// implementation takes the [ClientManagement] built on it as its
// dependency checker, so no certificate an endpoint names can be removed:
// [NewClientManagement] installs it, and an error there fails the
// construction (in chip the TlsCertificateManagement cluster holds the
// checker — tls-certificate-management-server/TLSCertificateManagementCluster.h:105,
// consulted at TLSCertificateManagementCluster.cpp:370 and :547, and is not
// created without one,
// tls-certificate-management-server/CodegenIntegration.cpp:103-109; the interface is
// CertificateTable.h:212-238 and the TlsClientManagement delegate implements
// it, tls-client-management-server/TLSClientManagementCluster.h:120).
type CertificateLookup interface {
	RootCertificate(fabricIndex datatype.FabricIndex, caid uint16) (tcmdef.TLSCertStruct, bool)
	ClientCertificate(fabricIndex datatype.FabricIndex, ccdid uint16) (tcmdef.TLSClientCertificateDetailStruct, bool)
	// SetDependencyChecker installs checker as the check of a
	// certificate's removal; an implementation that already holds another
	// checker refuses it.
	SetDependencyChecker(checker tcmdef.DependencyChecker) error
}

// ClientManagementConfig carries the construction parameters of a
// [ClientManagement].
type ClientManagementConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// MaxProvisioned is the per-fabric capacity, 5 to 254 (chip
	// TLSClientManagementCluster.cpp:64-65).
	MaxProvisioned uint8
	// Certificates are the certificates an endpoint may name; nil names none,
	// so every ProvisionEndpoint is RootCertificateNotFound (chip holds the
	// CertificateTable, TLSClientManagementCluster.h:58-59).
	Certificates CertificateLookup
	// Store persists the endpoints under Key (the device's StableKey); nil
	// keeps them in memory.
	Store Store
	Key   string
	// Logger gets a warning about what the stored record does not carry over
	// from an earlier release; nil is [slog.Default].
	Logger *slog.Logger
}

// ClientManagement implements [contract.ClusterServer] for
// TlsClientManagement: connectedhomeip's server logic over the generated
// server — ProvisionEndpoint, FindEndpoint and RemoveEndpoint with chip's
// checks and statuses, the per-fabric endpoint table with node-wide ids and
// reference counts, the removal of a fabric's endpoints — and the
// TlsCertificateManagement server's [tcmdef.DependencyChecker]. Mirrors
// TLSClientManagementCluster.cpp and the all-clusters example delegate
// (tls-client-management-instance.cpp) (matter.js's server is the generated
// behaviour).
type ClientManagement struct {
	*specserver.Elements
	specserver.SelfHeld

	srv   *specserver.Server
	certs CertificateLookup
	store Store
	key   string
	cfg   ClientManagementConfig

	// mu guards the state below; every locked section runs through
	// [ClientManagement.locked] (TestEveryLockIsDeferred). ProvisionEndpoint
	// asks Certificates with mu held, so its check and its insert are one
	// step against a RemoveRootCertificate or RemoveClientCertificate,
	// whose dependency check takes mu: the lock order is this server's mu
	// before the lookup's, and a [CertificateLookup] must not call back
	// into this server.
	mu  sync.Mutex
	rec endpointRecord
	// behind: a save failed, so what the store holds is not known to be rec (catchUp).
	behind bool
	ids    idAllocator
	// pub serialises publish: its snapshot under mu and its store are one
	// step, so a later list is never overwritten by an earlier one (the
	// form of camera.Provider.change). Lock order: pub before mu. The store
	// goes through a [specserver.Tx] committed after pub is released
	// (reentry), so a change listener may call the server back — a command
	// or a host method that publishes takes pub again.
	pub sync.Mutex
}

// locked runs f with mu held; the deferred unlock frees the lock however
// f ends, a panic included.
func (m *ClientManagement) locked(f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*ClientManagement)(nil)
	_ contract.ClusterDataVersion      = (*ClientManagement)(nil)
	_ contract.AttributeChangeNotifier = (*ClientManagement)(nil)
	_ specserver.CommandRegistrar      = (*ClientManagement)(nil)
	_ tcldef.Host                      = (*ClientManagement)(nil)
	_ tcmdef.DependencyChecker         = (*ClientManagement)(nil)
	_ contract.FabricScopedState       = (*ClientManagement)(nil)
	_ CertificateLookup                = (*CertificateManagement)(nil)
)

// NewClientManagement builds a TlsClientManagement server with the
// endpoints the store saved for cfg.Key. Mirrors chip's constructor
// (TLSClientManagementCluster.cpp:58-68). The server installs itself as
// cfg.Certificates' dependency checker
// ([CertificateLookup.SetDependencyChecker]); a refusal is the
// constructor's error.
func NewClientManagement(ctx context.Context, cfg ClientManagementConfig) (*ClientManagement, error) {
	if err := versiondef.Check(cfg.Version, "tls.ClientManagementConfig"); err != nil {
		return nil, err
	}
	if cfg.MaxProvisioned < 5 || cfg.MaxProvisioned > 254 {
		return nil, fmt.Errorf("%w: MaxProvisioned %d", ErrClientConfig, cfg.MaxProvisioned)
	}
	m := &ClientManagement{certs: cfg.Certificates, store: cfg.Store, key: settingEndpoints + cfg.Key, cfg: cfg, ids: idAllocator{maxID: 0xFFFF}}
	if err := load(ctx, cfg.Store, m.key, &m.rec); err != nil {
		return nil, err
	}
	if err := m.rec.validate(m.key); err != nil {
		return nil, err
	}
	m.forgetCounts(ctx)
	m.ids.next = m.rec.Next
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		tcldef.CmdProvisionEndpoint: m.provision,
		tcldef.CmdFindEndpoint:      m.find,
		tcldef.CmdRemoveEndpoint:    m.remove,
	}
	srv, err := specserver.New(tcldef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrClientConfig, err)
	}
	m.srv, m.Elements, m.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	if err := srv.SetAttributes(ctx, specbase.Values{
		tcldef.AttrMaxProvisioned:       cfg.MaxProvisioned,
		tcldef.AttrProvisionedEndpoints: m.listValue(),
	}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrClientConfig, err)
	}
	if cfg.Certificates != nil {
		if err := cfg.Certificates.SetDependencyChecker(m); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrClientConfig, err)
		}
	}
	return m, nil
}

func endpointStruct(e endpointEntry) tcldef.TLSEndpointStruct {
	ccdid := spec.NullOf[uint16]()
	if e.CCDID != nil {
		ccdid = spec.ValueOf(*e.CCDID)
	}
	return tcldef.TLSEndpointStruct{
		EndpointId: e.EndpointID, Hostname: bytes.Clone(e.Hostname), Port: e.Port, Caid: e.CAID,
		Ccdid: ccdid, ReferenceCount: uint8(e.references()), FabricIndex: e.Fabric, //nolint:gosec // G115: at most 255 (hold, validate)
	}
}

// listValue is ProvisionedEndpoints at the current table; the caller holds
// mu or owns m alone.
func (m *ClientManagement) listValue() spec.List[tcldef.TLSEndpointStruct] {
	out := make(spec.List[tcldef.TLSEndpointStruct], 0, len(m.rec.Endpoints))
	for _, e := range m.rec.Endpoints {
		out = append(out, endpointStruct(e))
	}
	return out
}

func (m *ClientManagement) index(fabric datatype.FabricIndex, endpointID uint16) int {
	return slices.IndexFunc(m.rec.Endpoints, func(e endpointEntry) bool { return e.Fabric == fabric && e.EndpointID == endpointID })
}

// commitLocked saves the table; a failed save restores prev. The caller
// holds mu.
func (m *ClientManagement) commitLocked(ctx context.Context, prev endpointRecord) error {
	m.rec.Next = m.ids.next
	if err := observe.Caught(func() error { return save(ctx, m.store, m.key, m.rec) }); err != nil {
		m.rec = prev
		m.ids.next = prev.Next
		m.behind = true
		return spec.Errorf(contract.StatusFailure, "TlsClientManagement: %w", err)
	}
	m.behind = false
	return nil
}

// catchUp saves the table again after a save failed: the store may have taken what the
// command was refused for, and a restart would bring it back. A save that fails once more
// is logged, and the next command tries again.
func (m *ClientManagement) catchUp(ctx context.Context) {
	m.locked(func() {
		if !m.behind {
			return
		}
		err := observe.Caught(func() error { return save(context.WithoutCancel(ctx), m.store, m.key, m.rec) })
		if err == nil {
			m.behind = false
			return
		}
		logNotSaved(ctx, m.cfg.Logger, m.key, err)
	})
}

// publish stores the list under ctx, the change's.
func (m *ClientManagement) publish(ctx context.Context) {
	m.publishFor(ctx, ctx)
}

// publishFor is publish for a host method called with call: a module server
// that called it under its own lock tells the change itself
// ([hostcall.TellLater]).
func (m *ClientManagement) publishFor(ctx, call context.Context) {
	tx := m.srv.Begin(ctx)
	defer func() { hostcall.Tell(call, tx.Commit) }() // after pub's release: see pub
	m.pub.Lock()
	defer m.pub.Unlock()
	var v spec.List[tcldef.TLSEndpointStruct]
	m.locked(func() { v = m.listValue() })
	_ = tx.SetAttributes(contract.OriginCommand, specbase.Values{tcldef.AttrProvisionedEndpoints: v})
}

func cloneEndpoints(r endpointRecord) endpointRecord {
	out := r
	out.Endpoints = slices.Clone(r.Endpoints)
	return out
}

// ProvisionedEndpoint implements [tcldef.Host].
func (m *ClientManagement) ProvisionedEndpoint(fabricIndex datatype.FabricIndex, endpointID uint16) (tcldef.TLSEndpointStruct, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if i := m.index(fabricIndex, endpointID); i >= 0 {
		return endpointStruct(m.rec.Endpoints[i]), true
	}
	return tcldef.TLSEndpointStruct{}, false
}

// MutateEndpointReferenceCount implements [tcldef.Host]: delta moves the
// holder's share, never below 0; a ReferenceCount past 255 is
// [ErrReferenceCount]. The node's PushAvStreamTransport servers count their
// transports with it. Mirrors chip's example delegate
// (tls-client-management-instance.cpp:410-432), which keeps one number without
// holders.
//
// ctx is the host's: entered (internal/hostcall.Enter), the save and the
// change's observers see it, and the call is not abortable.
func (m *ClientManagement) MutateEndpointReferenceCount(ctx context.Context, holder string, fabricIndex datatype.FabricIndex, endpointID uint16, delta int8) error {
	return m.changeShares(ctx, func() (bool, error) {
		i := m.index(fabricIndex, endpointID)
		if i < 0 {
			return false, ErrNoEndpoint
		}
		e := &m.rec.Endpoints[i]
		return true, e.hold(holder, max(int(e.Holders[holder])+int(delta), 0))
	})
}

// HoldEndpoints implements [tcldef.Host]: uses are all the endpoints holder
// uses, in place of what it held before. One that is not provisioned is left
// out; a ReferenceCount past 255 is [ErrReferenceCount] and changes nothing,
// as a refused save does. An unchanged share is not saved again.
//
// ctx is the host's, as MutateEndpointReferenceCount's.
func (m *ClientManagement) HoldEndpoints(ctx context.Context, holder string, uses []tcldef.EndpointUse) error {
	return m.changeShares(ctx, func() (changed bool, err error) {
		for i := range m.rec.Endpoints {
			e := &m.rec.Endpoints[i]
			n := 0
			for _, u := range uses {
				if u.FabricIndex == e.Fabric && u.EndpointID == e.EndpointID {
					n += int(u.Count)
				}
			}
			if n == int(e.Holders[holder]) {
				continue
			}
			if err := e.hold(holder, n); err != nil {
				return false, err
			}
			changed = true
		}
		return changed, nil
	})
}

// changeShares runs change under mu, saves the table when it reports one and
// publishes the list; an error of either leaves the table as it was.
func (m *ClientManagement) changeShares(ctx context.Context, change func() (bool, error)) error {
	call := ctx
	ctx = hostcall.Enter(ctx)
	var changed bool
	var err error
	m.locked(func() {
		prev := cloneEndpoints(m.rec)
		if changed, err = change(); err != nil {
			m.rec = prev
			return
		}
		if changed {
			err = m.commitLocked(ctx, prev)
		}
	})
	if err != nil || !changed {
		return err
	}
	m.publishFor(ctx, call)
	return nil
}

// RootCertificateInUse implements [tcmdef.DependencyChecker]: a provisioned
// endpoint of the fabric names caid. Mirrors chip's example delegate
// RootCertCanBeRemoved (tls-client-management-instance.cpp:364-375).
func (m *ClientManagement) RootCertificateInUse(fabricIndex datatype.FabricIndex, caid uint16) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.rec.Endpoints, func(e endpointEntry) bool { return e.Fabric == fabricIndex && e.CAID == caid })
}

// ClientCertificateInUse implements [tcmdef.DependencyChecker] for a client
// certificate (ClientCertCanBeRemoved,
// tls-client-management-instance.cpp:377-389).
func (m *ClientManagement) ClientCertificateInUse(fabricIndex datatype.FabricIndex, ccdid uint16) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.rec.Endpoints, func(e endpointEntry) bool {
		return e.Fabric == fabricIndex && e.CCDID != nil && *e.CCDID == ccdid
	})
}

// provision carries out ProvisionEndpoint. Mirrors chip
// HandleProvisionEndpoint (TLSClientManagementCluster.cpp:201-240) and the
// example delegate's ProvisionEndpoint
// (tls-client-management-instance.cpp:262-328): the hostname and CAID
// bounds, the fabric's root certificate (RootCertificateNotFound) and
// client certificate (ClientCertificateNotFound), then a hostname and port
// another endpoint of the fabric holds (EndpointAlreadyInstalled); a null
// EndpointID adds an endpoint within MaxProvisioned with a reference count
// of 0, an EndpointID replaces the fabric's entry of it (NOT_FOUND without
// one) and keeps its count: a re-provision ends no push transport's use of
// the endpoint (tls-client-management-instance.cpp:304, :309-326 at
// 043d5633).
func (m *ClientManagement) provision(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcldef.ProvisionEndpointRequest](fields, "TlsClientManagement", "ProvisionEndpoint")
	if err != nil {
		return nil, err
	}
	switch {
	case len(req.Hostname) < MinHostnameLength || len(req.Hostname) > MaxHostnameLength:
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsClientManagement: hostname of %d bytes", len(req.Hostname))
	case req.Caid > MaxCertificateID:
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsClientManagement: CAID %d", req.Caid)
	}
	fabric := accessingFabric(ctx)
	var id uint16
	m.locked(func() { id, err = m.provisionLocked(ctx, fabric, req) })
	if err != nil {
		return nil, err
	}
	m.publish(ctx)
	return tcldef.ProvisionEndpointResponse{EndpointId: id}, nil
}

// provisionLocked is ProvisionEndpoint's checks and its insert in one
// step, the certificate lookups included; the caller holds mu. A
// TlsClientManagement cluster status is FAILURE with the code (chip's
// ClusterStatusCode::ClusterSpecificFailure).
func (m *ClientManagement) provisionLocked(ctx context.Context, fabric datatype.FabricIndex, req tcldef.ProvisionEndpointRequest) (uint16, error) {
	if !m.hasRoot(fabric, req.Caid) {
		return 0, spec.ClusterErrorf(contract.StatusFailure, uint8(tcldef.StatusCodeRootCertificateNotFound), "TlsClientManagement: root certificate %d not found", req.Caid)
	}
	if !req.Ccdid.Null && !m.hasClient(fabric, req.Ccdid.Value) {
		return 0, spec.ClusterErrorf(contract.StatusFailure, uint8(tcldef.StatusCodeClientCertificateNotFound), "TlsClientManagement: client certificate %d not found", req.Ccdid.Value)
	}
	inFabric := 0
	for _, e := range m.rec.Endpoints {
		if e.Fabric != fabric {
			continue
		}
		inFabric++
		if bytes.Equal(e.Hostname, req.Hostname) && e.Port == req.Port && (req.EndpointId.Null || req.EndpointId.Value != e.EndpointID) {
			return 0, spec.ClusterErrorf(contract.StatusFailure, uint8(tcldef.StatusCodeEndpointAlreadyInstalled), "TlsClientManagement: the hostname and port are provisioned")
		}
	}
	prev := cloneEndpoints(m.rec)
	var ccdid *uint16
	if !req.Ccdid.Null {
		v := req.Ccdid.Value
		ccdid = &v
	}
	entry := endpointEntry{Fabric: fabric, Hostname: bytes.Clone(req.Hostname), Port: req.Port, CAID: req.Caid, CCDID: ccdid}
	if req.EndpointId.Null {
		if inFabric >= int(m.cfg.MaxProvisioned) {
			return 0, spec.Errorf(contract.StatusResourceExhausted, "TlsClientManagement: %d endpoints", inFabric)
		}
		id, ok := m.ids.allocate(func(id uint16) bool {
			return slices.ContainsFunc(m.rec.Endpoints, func(e endpointEntry) bool { return e.EndpointID == id })
		})
		if !ok {
			return 0, spec.Errorf(contract.StatusResourceExhausted, "TlsClientManagement: no free endpoint id")
		}
		entry.EndpointID = id
		m.rec.Endpoints = append(m.rec.Endpoints, entry)
	} else {
		i := m.index(fabric, req.EndpointId.Value)
		if i < 0 {
			return 0, spec.Errorf(contract.StatusNotFound, "TlsClientManagement: endpoint %d not found", req.EndpointId.Value)
		}
		entry.EndpointID, entry.Holders = req.EndpointId.Value, m.rec.Endpoints[i].Holders
		m.rec.Endpoints[i] = entry
	}
	if err := m.commitLocked(ctx, prev); err != nil {
		return 0, err
	}
	return entry.EndpointID, nil
}

func (m *ClientManagement) hasRoot(fabric datatype.FabricIndex, caid uint16) bool {
	if m.certs == nil {
		return false
	}
	_, ok := m.certs.RootCertificate(fabric, caid)
	return ok
}

func (m *ClientManagement) hasClient(fabric datatype.FabricIndex, ccdid uint16) bool {
	if m.certs == nil {
		return false
	}
	_, ok := m.certs.ClientCertificate(fabric, ccdid)
	return ok
}

// find carries out FindEndpoint. Mirrors chip HandleFindEndpoint
// (TLSClientManagementCluster.cpp:243-272).
func (m *ClientManagement) find(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcldef.FindEndpointRequest](fields, "TlsClientManagement", "FindEndpoint")
	if err != nil {
		return nil, err
	}
	if req.EndpointId > MaxEndpointID {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsClientManagement: endpoint id %d", req.EndpointId)
	}
	e, ok := m.ProvisionedEndpoint(accessingFabric(ctx), req.EndpointId)
	if !ok {
		return nil, spec.Errorf(contract.StatusNotFound, "TlsClientManagement: endpoint %d not found", req.EndpointId)
	}
	return tcldef.FindEndpointResponse{Endpoint: e}, nil
}

// remove carries out RemoveEndpoint. Mirrors chip HandleRemoveEndpoint
// (TLSClientManagementCluster.cpp:275-296) and the example delegate's
// RemoveProvisionedEndpointByID (tls-client-management-instance.cpp:341-362):
// an unknown endpoint is NOT_FOUND, one in use (a reference count above 0)
// INVALID_IN_STATE (:352; Core §14.5.7.5).
func (m *ClientManagement) remove(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcldef.RemoveEndpointRequest](fields, "TlsClientManagement", "RemoveEndpoint")
	if err != nil {
		return nil, err
	}
	if req.EndpointId > MaxEndpointID {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsClientManagement: endpoint id %d", req.EndpointId)
	}
	fabric := accessingFabric(ctx)
	m.locked(func() {
		i := m.index(fabric, req.EndpointId)
		switch {
		case i < 0:
			err = spec.Errorf(contract.StatusNotFound, "TlsClientManagement: endpoint %d not found", req.EndpointId)
			return
		case m.rec.Endpoints[i].references() != 0:
			err = spec.Errorf(contract.StatusInvalidInState, "TlsClientManagement: endpoint %d is in use", req.EndpointId)
			return
		}
		prev := cloneEndpoints(m.rec)
		m.rec.Endpoints = slices.Delete(m.rec.Endpoints, i, i+1)
		err = m.commitLocked(ctx, prev)
	})
	if err != nil {
		return nil, err
	}
	m.publish(ctx)
	return nil, nil
}

// MatterDropFabric implements [contract.FabricScopedState], the one way a
// removed fabric leaves the server: the fabric's endpoints leave; the error
// is the store's. Mirrors chip OnFabricRemoved
// (TLSClientManagementCluster.cpp:298-301) and the example delegate's
// RemoveFabric (tls-client-management-instance.cpp:391-408).
func (m *ClientManagement) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	var err error
	changed := false
	m.locked(func() {
		prev := cloneEndpoints(m.rec)
		m.rec.Endpoints = slices.DeleteFunc(m.rec.Endpoints, func(e endpointEntry) bool { return e.Fabric == fabricIndex })
		if len(prev.Endpoints) == len(m.rec.Endpoints) {
			return
		}
		changed = true
		// A refused save keeps the table as it was (commitLocked); the
		// next reconcile drops it again.
		err = m.commitLocked(ctx, prev)
	})
	if !changed {
		m.catchUp(ctx) // what the store may hold of a refused command is the fabric's too
		return nil
	}
	if err != nil {
		return err
	}
	m.publish(ctx)
	return nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of the provisioned endpoints.
func (m *ClientManagement) MatterHeldFabrics() []datatype.FabricIndex {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []datatype.FabricIndex
	for _, e := range m.rec.Endpoints {
		out = appendFabric(out, e.Fabric)
	}
	return out
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (m *ClientManagement) MatterDataVersion() datatype.DataVersion { return m.srv.MatterDataVersion() }

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (m *ClientManagement) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return m.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (m *ClientManagement) SettleChanges(ctx context.Context) { m.srv.SettleChanges(ctx) }

// readPlain resolves an attribute for a local caller: ProvisionedEndpoints
// holds every fabric's endpoints.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (m *ClientManagement) readPlain(attrID datatype.AttributeID) (any, bool) {
	return m.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// readScoped is MatterRead's read by its reader: a peer's read of
// ProvisionedEndpoints sees its own fabric's endpoints only, as chip's
// EncodeProvisionedEndpoints (TLSClientManagementCluster.cpp:165-170)
// iterates the accessing fabric's.
func (m *ClientManagement) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, _, remote := subject.FabricView()
	if !remote || attrID != tcldef.AttrProvisionedEndpoints {
		return m.readPlain(attrID) //nolint:contextcheck // MatterRead is the unfiltered cluster-interface read
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := spec.List[tcldef.TLSEndpointStruct]{}
	for _, e := range m.rec.Endpoints {
		if fabric != 0 && e.Fabric == fabric {
			out = append(out, endpointStruct(e))
		}
	}
	return out, true
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (m *ClientManagement) MatterDescribe() contract.ClusterDescription {
	d := m.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [ClientManagement.readScoped] for a reader its value depends on, and
// [ClientManagement.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (m *ClientManagement) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := m.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, m.cfg.Version, m.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return m.readPlain(attrID)
}

// MatterWrite answers every write by the definition: the cluster has no
// writable attribute.
//
// It names the attributes the generated server's write changed.
func (m *ClientManagement) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return m.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (m *ClientManagement) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	var behind bool
	m.locked(func() { behind = m.behind })
	if behind {
		defer m.catchUp(ctx) // unless the command's own save brings the store up to date
	}
	return specserver.InvokeHeld(ctx, &m.SelfHeld, cmdID, fields)
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] ClientManagement wraps, whose lifecycle a type assertion on ClientManagement
// would not otherwise find.
func (m *ClientManagement) MatterStart(ctx context.Context) error { return m.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] ClientManagement wraps, so its quieter attributes' timers end
// with the server.
func (m *ClientManagement) MatterClose(ctx context.Context) error { return m.srv.MatterClose(ctx) }
