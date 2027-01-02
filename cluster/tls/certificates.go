// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Matter Authors, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/tls-certificate-management-server/TLSCertificateManagementCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

package tls

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster"
	"thingfabric.dev/go-fabric/cluster/spec"
	tcmdef "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/tls-certificate-management-server/TLSCertificateManagementCluster.cpp: the commands' checks;
//   - src/app/clusters/tls-certificate-management-server/CertificateTableImpl.cpp: the rules cited below;
//   - tls-certificate-management-instance.cpp of its all-clusters-app: the rules cited below.

// The spec's bounds (connectedhomeip TLSCertificateManagementCluster.cpp
// :43-47, CertificateTable.h:35-36).
const (
	MaxCertificateBytes                = 3000
	MaxFingerprintBytes                = 64
	MaxIntermediateCertificates        = 10
	NonceBytes                         = 32
	MaxSignatureBytes                  = 128
	MaxCertificateID            uint16 = 65534
)

// Configuration errors.
var (
	// ErrCertificateConfig reports a configuration chip's constructor
	// refuses (TLSCertificateManagementCluster.cpp:76-77).
	ErrCertificateConfig = errors.New("tls: TlsCertificateManagement configuration outside the cluster's model")
	// ErrNoCertificatePort reports a server built without its port.
	ErrNoCertificatePort = errors.New("tls: TlsCertificateManagement needs a CertificatePort")
	// ErrDependencyChecker reports a dependency checker the server does
	// not take ([CertificateManagement.SetDependencyChecker]).
	ErrDependencyChecker = errors.New("tls: TlsCertificateManagement refuses the dependency checker")
)

// CertificateManagementConfig carries the construction parameters of a
// [CertificateManagement].
type CertificateManagementConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// MaxRootCertificates and MaxClientCertificates are the per-fabric
	// capacities, at least 5 each (chip
	// TLSCertificateManagementCluster.cpp:76-77;
	// tls-certificate-management-server/CodegenIntegration.cpp:116-118 passes
	// the per-fabric maxima).
	MaxRootCertificates   uint8
	MaxClientCertificates uint8
	// Port is the key store; required.
	Port tcmdef.CertificatePort
	// Store persists the tables under Key (the device's StableKey); nil
	// keeps them in memory.
	Store Store
	Key   string
	// Checker refuses the removal of a certificate a TLS endpoint names;
	// nil allows every removal. A [ClientManagement] built on the server
	// installs itself instead ([CertificateManagement.SetDependencyChecker]);
	// with a Checker here, that construction fails.
	Checker tcmdef.DependencyChecker
}

// CertificateManagement implements [contract.ClusterServer] for
// TlsCertificateManagement: connectedhomeip's server logic over the generated
// server — the nine commands with chip's checks and statuses, the per-fabric
// root and client certificate tables with node-wide ids, the removal of a
// fabric's entries — while the [tcmdef.CertificatePort] holds the keys.
// Mirrors TLSCertificateManagementCluster.cpp (matter.js's server is the
// generated behaviour).
//
// A peer's read of ProvisionedRootCertificates or
// ProvisionedClientCertificates serves the full entries only over a
// session that carries Large Messages ([contract.Subject.LargeMessage]);
// over any other transport an entry carries its id and fabric alone, the
// certificate fields omitted. The specification forbids them there (Core
// §14.4.4.3, §14.4.4.4, §14.4.5.2, §14.4.5.4),
// TC_TLSCERT_2_2.py:126-132 and TC_TLSCERT_2_9.py:174-181 at 043d5633
// check it, and chip encodes the id-only struct
// (TLSCertificateManagementCluster.cpp:114, :151-155, :170-171 at
// 043d5633). matter.js
// has no server logic for the cluster (TlsCertificateManagementServer.ts:14
// at 2fc8945be, the empty generated subclass): ADR 0037, by_design
// BD-Spec-TlsCertificateManagement-LargeMessageFields. A NULL
// ClientCertificate (CSR pending) is omitted too, as chip does.
type CertificateManagement struct {
	*specserver.Elements
	specserver.SelfHeld

	srv   *specserver.Server
	port  tcmdef.CertificatePort
	store Store
	key   string
	cfg   CertificateManagementConfig

	// mu guards the state below. Every locked section runs through
	// [CertificateManagement.locked], so a panic in one cannot strand the
	// lock (TestEveryLockIsDeferred). A command checks under mu, calls the
	// port without it, and checks again under mu before it acts: another
	// session of the fabric may have acted in the port's window.
	mu  sync.Mutex
	rec certificateRecord
	// behind: a save failed, so what the store holds is not known to be rec (catchUp).
	behind  bool
	roots   idAllocator
	clients idAllocator
	checker tcmdef.DependencyChecker
	// pending holds the CCDIDs a fresh ClientCSR reserved while the port
	// makes its key, with their fabric: they count against the fabric's
	// capacity and are never handed out twice. A fabric's removal drops
	// its reservations; the CSR then drops its key.
	pending map[uint16]datatype.FabricIndex
	// removingRoots and removingClients hold the certificates a removal
	// is deciding on (its dependency check runs without mu): the lookups
	// of [tcmdef.Host] do not see them, so no TLS endpoint can name one
	// in that window.
	removingRoots   map[certRef]int
	removingClients map[certRef]int
	// pub serialises publish: its snapshot under mu and its store are one
	// step, so a later list is never overwritten by an earlier one (the
	// form of camera.Provider.change). Lock order: pub before mu. The store
	// goes through a [specserver.Tx] committed after pub is released
	// (reentry), so a change listener may call the server back — a command
	// or a host method that publishes takes pub again.
	pub sync.Mutex
}

// certRef names a certificate of a fabric.
type certRef struct {
	fabric datatype.FabricIndex
	id     uint16
}

// locked runs f with mu held; the deferred unlock frees the lock however
// f ends, a panic included.
func (c *CertificateManagement) locked(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*CertificateManagement)(nil)
	_ contract.ClusterDataVersion      = (*CertificateManagement)(nil)
	_ contract.AttributeChangeNotifier = (*CertificateManagement)(nil)
	_ specserver.CommandRegistrar      = (*CertificateManagement)(nil)
	_ tcmdef.Host                      = (*CertificateManagement)(nil)
	_ contract.FabricScopedState       = (*CertificateManagement)(nil)
)

// NewCertificateManagement builds a TlsCertificateManagement server on
// cfg.Port with the tables the store saved for cfg.Key. Mirrors chip's
// constructor and Startup (TLSCertificateManagementCluster.cpp:67-96).
func NewCertificateManagement(ctx context.Context, cfg CertificateManagementConfig) (*CertificateManagement, error) {
	if err := versiondef.Check(cfg.Version, "tls.CertificateManagementConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, ErrNoCertificatePort
	}
	if cfg.MaxRootCertificates < 5 || cfg.MaxClientCertificates < 5 {
		return nil, fmt.Errorf("%w: MaxRootCertificates %d, MaxClientCertificates %d", ErrCertificateConfig, cfg.MaxRootCertificates, cfg.MaxClientCertificates)
	}
	c := &CertificateManagement{
		port: cfg.Port, store: cfg.Store, key: settingCertificates + cfg.Key, cfg: cfg, checker: cfg.Checker,
		roots: idAllocator{maxID: MaxCertificateID}, clients: idAllocator{maxID: MaxCertificateID},
		pending: map[uint16]datatype.FabricIndex{}, removingRoots: map[certRef]int{}, removingClients: map[certRef]int{},
	}
	if err := load(ctx, cfg.Store, c.key, &c.rec); err != nil {
		return nil, err
	}
	if err := c.rec.validate(c.key); err != nil {
		return nil, err
	}
	c.roots.next, c.clients.next = c.rec.NextRoot, c.rec.NextClient
	handlers := map[datatype.CommandID]specserver.CommandHandler{
		tcmdef.CmdProvisionRootCertificate:   c.provisionRoot,
		tcmdef.CmdFindRootCertificate:        c.findRoot,
		tcmdef.CmdLookupRootCertificate:      c.lookupRoot,
		tcmdef.CmdRemoveRootCertificate:      c.removeRoot,
		tcmdef.CmdClientCsr:                  c.clientCSR,
		tcmdef.CmdProvisionClientCertificate: c.provisionClient,
		tcmdef.CmdFindClientCertificate:      c.findClient,
		tcmdef.CmdLookupClientCertificate:    c.lookupClient,
		tcmdef.CmdRemoveClientCertificate:    c.removeClient,
	}
	srv, err := specserver.New(tcmdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: handlers})
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCertificateConfig, err)
	}
	c.srv, c.Elements, c.SelfHeld = srv, srv.Elements, specserver.NewSelfHeld(srv)
	values := c.listValues()
	values[tcmdef.AttrMaxRootCertificates] = cfg.MaxRootCertificates
	values[tcmdef.AttrMaxClientCertificates] = cfg.MaxClientCertificates
	if err := srv.SetAttributes(ctx, specbase.Values(values)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCertificateConfig, err)
	}
	return c, nil
}

// SetDependencyChecker implements [CertificateLookup]: checker becomes
// the check of a removal. A server that already holds another checker —
// [CertificateManagementConfig.Checker], or an earlier [ClientManagement]
// — refuses it with [ErrDependencyChecker].
func (c *CertificateManagement) SetDependencyChecker(checker tcmdef.DependencyChecker) error {
	var err error
	c.locked(func() {
		switch {
		case checker == nil:
			err = fmt.Errorf("%w: nil", ErrDependencyChecker)
		case c.checker != nil && !sameChecker(c.checker, checker):
			err = fmt.Errorf("%w: the server already has one", ErrDependencyChecker)
		default:
			c.checker = checker
		}
	})
	return err
}

// sameChecker reports whether a and b are the one checker: of the same
// comparable dynamic type and equal. A checker of an uncomparable type is
// never the same as another, so comparing it cannot panic.
func sameChecker(a, b tcmdef.DependencyChecker) bool {
	ta := reflect.TypeOf(a)
	return ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}

// RootCertificate implements [tcmdef.Host]. A certificate whose removal
// is deciding is not found.
func (c *CertificateManagement) RootCertificate(fabricIndex datatype.FabricIndex, caid uint16) (tcmdef.TLSCertStruct, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i := c.rootIndex(fabricIndex, caid); i >= 0 && c.removingRoots[certRef{fabricIndex, caid}] == 0 {
		return rootStruct(c.rec.Roots[i]), true
	}
	return tcmdef.TLSCertStruct{}, false
}

// ClientCertificate implements [tcmdef.Host]. A certificate whose removal
// is deciding is not found.
func (c *CertificateManagement) ClientCertificate(fabricIndex datatype.FabricIndex, ccdid uint16) (tcmdef.TLSClientCertificateDetailStruct, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i := c.clientIndex(fabricIndex, ccdid); i >= 0 && c.removingClients[certRef{fabricIndex, ccdid}] == 0 {
		return clientStruct(c.rec.Clients[i]), true
	}
	return tcmdef.TLSClientCertificateDetailStruct{}, false
}

func (c *CertificateManagement) rootIndex(fabric datatype.FabricIndex, caid uint16) int {
	return slices.IndexFunc(c.rec.Roots, func(e rootEntry) bool { return e.Fabric == fabric && e.CAID == caid })
}

func (c *CertificateManagement) clientIndex(fabric datatype.FabricIndex, ccdid uint16) int {
	return slices.IndexFunc(c.rec.Clients, func(e clientEntry) bool { return e.Fabric == fabric && e.CCDID == ccdid })
}

func rootStruct(e rootEntry) tcmdef.TLSCertStruct {
	cert := bytes.Clone(e.Certificate)
	return tcmdef.TLSCertStruct{Caid: e.CAID, Certificate: &cert, FabricIndex: e.Fabric}
}

func clientStruct(e clientEntry) tcmdef.TLSClientCertificateDetailStruct {
	cert := spec.NullOf[[]byte]()
	if e.Certificate != nil {
		cert = spec.ValueOf(bytes.Clone(e.Certificate))
	}
	out := tcmdef.TLSClientCertificateDetailStruct{Ccdid: e.CCDID, ClientCertificate: &cert, FabricIndex: e.Fabric}
	// The intermediates are always present, an empty list for none — a
	// CSR-only entry's too: chip's example table encodes the field in
	// both branches (tls-certificate-management-instance.cpp:107-124).
	inter := make([][]byte, len(e.Intermediates))
	for i, b := range e.Intermediates {
		inter[i] = bytes.Clone(b)
	}
	out.IntermediateCertificates = &inter
	return out
}

// listValues is the two lists at the current tables; the caller holds mu
// or owns c alone.
func (c *CertificateManagement) listValues() map[datatype.AttributeID]any {
	roots := make(spec.List[tcmdef.TLSCertStruct], 0, len(c.rec.Roots))
	for _, e := range c.rec.Roots {
		roots = append(roots, rootStruct(e))
	}
	clients := make(spec.List[tcmdef.TLSClientCertificateDetailStruct], 0, len(c.rec.Clients))
	for _, e := range c.rec.Clients {
		clients = append(clients, clientStruct(e))
	}
	return map[datatype.AttributeID]any{
		tcmdef.AttrProvisionedRootCertificates:   roots,
		tcmdef.AttrProvisionedClientCertificates: clients,
	}
}

// commitLocked saves the tables and publishes both lists; a failed save restores
// prev and answers FAILURE (chip's table write failing, e.g.
// tls-certificate-management-instance.cpp:158). The caller holds mu.
func (c *CertificateManagement) commitLocked(ctx context.Context, prev certificateRecord) error {
	c.rec.NextRoot, c.rec.NextClient = c.roots.next, c.clients.next
	if err := observe.Caught(func() error { return save(ctx, c.store, c.key, c.rec) }); err != nil {
		c.rec = prev
		c.roots.next, c.clients.next = prev.NextRoot, prev.NextClient
		c.behind = true
		return spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: %w", err)
	}
	c.behind = false
	return nil
}

// catchUp saves the tables again after a save failed: the store may have taken what the
// command was refused for, and a restart would bring it back. A save that fails once more
// is logged, and the next command tries again.
func (c *CertificateManagement) catchUp(ctx context.Context) {
	c.locked(func() {
		if !c.behind {
			return
		}
		err := observe.Caught(func() error { return save(context.WithoutCancel(ctx), c.store, c.key, c.rec) })
		if err == nil {
			c.behind = false
			return
		}
		logNotSaved(ctx, nil, c.key, err)
	})
}

// publish stores both lists under ctx, the change's.
func (c *CertificateManagement) publish(ctx context.Context) {
	tx := c.srv.Begin(ctx)
	defer tx.Commit() // after pub's release: see pub
	c.pub.Lock()
	defer c.pub.Unlock()
	var values map[datatype.AttributeID]any
	c.locked(func() { values = c.listValues() })
	_ = tx.SetAttributes(contract.OriginCommand, specbase.Values(values))
}

func cloneRecord(r certificateRecord) certificateRecord {
	out := r
	out.Roots = slices.Clone(r.Roots)
	out.Clients = slices.Clone(r.Clients)
	return out
}

// accessingFabric is the invoking fabric; 0 without one (chip's
// kUndefinedFabricIndex).
func accessingFabric(ctx context.Context) datatype.FabricIndex {
	subject := contract.SubjectOf(ctx)
	fabric, _ := subject.AccessingFabric()
	return fabric
}

func requestOf[T any](fields any, clusterName, name string) (T, error) {
	req, ok := specserver.RequestOf[T](fields)
	if !ok {
		return req, spec.Errorf(contract.StatusInvalidCommand, "%s: %s payload %T", clusterName, name, fields)
	}
	return req, nil
}

func fingerprint(cert []byte) []byte {
	sum := sha256.Sum256(cert)
	return sum[:]
}

// provisionRoot carries out ProvisionRootCertificate. Mirrors chip
// HandleProvisionRootCertificate (TLSCertificateManagementCluster.cpp
// :236-289) and the example delegate's ProvisionRootCert
// (tls-certificate-management-instance.cpp:148-161): a certificate of at
// most 3000 bytes the fabric does not hold yet; a null CAID adds one
// within MaxRootCertificates, a CAID replaces the fabric's entry of it;
// the port judges its validity.
func (c *CertificateManagement) provisionRoot(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.ProvisionRootCertificateRequest](fields, "TlsCertificateManagement", "ProvisionRootCertificate")
	if err != nil {
		return nil, err
	}
	if len(req.Certificate) > MaxCertificateBytes {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: certificate of %d bytes", len(req.Certificate))
	}
	fabric := accessingFabric(ctx)
	c.locked(func() { err = c.checkRootLocked(fabric, req) })
	if err != nil {
		return nil, err
	}
	if !c.port.CertificateValid(ctx, req.Certificate) {
		return nil, spec.Errorf(contract.StatusDynamicConstraintError, "TlsCertificateManagement: the root certificate is not valid now")
	}
	caid := req.Caid.Value
	c.locked(func() {
		// The checks again: a removal of the CAID, or a provision that
		// took the last slot or the same certificate, may have landed in
		// the port's window.
		if err = c.checkRootLocked(fabric, req); err != nil {
			return
		}
		prev := cloneRecord(c.rec)
		if req.Caid.Null {
			id, ok := c.roots.allocate(func(id uint16) bool {
				return slices.ContainsFunc(c.rec.Roots, func(e rootEntry) bool { return e.CAID == id })
			})
			if !ok { // CertificateTableImpl.cpp:414
				err = spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: no free CAID")
				return
			}
			caid = id
			c.rec.Roots = append(c.rec.Roots, rootEntry{Fabric: fabric, CAID: caid, Certificate: bytes.Clone(req.Certificate)})
		} else {
			c.rec.Roots[c.rootIndex(fabric, caid)].Certificate = bytes.Clone(req.Certificate)
		}
		err = c.commitLocked(ctx, prev)
	})
	if err != nil {
		return nil, err
	}
	c.publish(ctx)
	return tcmdef.ProvisionRootCertificateResponse{Caid: caid}, nil
}

// checkRootLocked is ProvisionRootCertificate's checks before the port
// (TLSCertificateManagementCluster.cpp:240-257); the caller holds mu.
func (c *CertificateManagement) checkRootLocked(fabric datatype.FabricIndex, req tcmdef.ProvisionRootCertificateRequest) error {
	exists := slices.ContainsFunc(c.rec.Roots, func(e rootEntry) bool { // LookupRootCert by fingerprint
		return e.Fabric == fabric && bytes.Equal(fingerprint(e.Certificate), fingerprint(req.Certificate))
	})
	count := 0
	for _, e := range c.rec.Roots {
		if e.Fabric == fabric {
			count++
		}
	}
	found := !req.Caid.Null && c.rootIndex(fabric, req.Caid.Value) >= 0
	switch {
	case exists:
		return spec.Errorf(contract.StatusAlreadyExists, "TlsCertificateManagement: the root certificate is provisioned")
	case req.Caid.Null && count >= int(c.cfg.MaxRootCertificates):
		return spec.Errorf(contract.StatusResourceExhausted, "TlsCertificateManagement: %d root certificates", count)
	case !req.Caid.Null && req.Caid.Value > MaxCertificateID:
		return spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: CAID %d", req.Caid.Value)
	case !req.Caid.Null && !found:
		return spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: CAID %d not found", req.Caid.Value)
	}
	return nil
}

// findRoot carries out FindRootCertificate. Mirrors chip
// HandleFindRootCertificate (TLSCertificateManagementCluster.cpp:291-335): a
// null CAID answers the fabric's certificates, NOT_FOUND for none; a CAID the
// fabric's entry of it.
func (c *CertificateManagement) findRoot(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.FindRootCertificateRequest](fields, "TlsCertificateManagement", "FindRootCertificate")
	if err != nil {
		return nil, err
	}
	if !req.Caid.Null && req.Caid.Value > MaxCertificateID {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: CAID %d", req.Caid.Value)
	}
	fabric := accessingFabric(ctx)
	var out []tcmdef.TLSCertStruct
	c.locked(func() {
		for _, e := range c.rec.Roots {
			if e.Fabric == fabric && (req.Caid.Null || e.CAID == req.Caid.Value) {
				out = append(out, rootStruct(e))
			}
		}
	})
	if len(out) == 0 {
		return nil, spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: no root certificate")
	}
	return tcmdef.FindRootCertificateResponse{CertificateDetails: out}, nil
}

// lookupRoot carries out LookupRootCertificate. Mirrors chip
// HandleLookupRootCertificate (TLSCertificateManagementCluster.cpp:338-361)
// and the example delegate's fingerprint, the SHA-256 of the certificate
// (tls-certificate-management-instance.cpp:139-146, :223-247).
func (c *CertificateManagement) lookupRoot(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.LookupRootCertificateRequest](fields, "TlsCertificateManagement", "LookupRootCertificate")
	if err != nil {
		return nil, err
	}
	if len(req.Fingerprint) > MaxFingerprintBytes {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: fingerprint of %d bytes", len(req.Fingerprint))
	}
	fabric := accessingFabric(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.rec.Roots {
		if e.Fabric == fabric && bytes.Equal(fingerprint(e.Certificate), req.Fingerprint) {
			return tcmdef.LookupRootCertificateResponse{Caid: e.CAID}, nil
		}
	}
	return nil, spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: no root certificate of the fingerprint")
}

// removeRoot carries out RemoveRootCertificate. Mirrors chip
// HandleRemoveRootCertificate (TLSCertificateManagementCluster.cpp:364-382)
// and the example delegate's RemoveRootCert
// (tls-certificate-management-instance.cpp:259-272): a certificate a TLS
// endpoint names is INVALID_IN_STATE, an unknown one NOT_FOUND.
func (c *CertificateManagement) removeRoot(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.RemoveRootCertificateRequest](fields, "TlsCertificateManagement", "RemoveRootCertificate")
	if err != nil {
		return nil, err
	}
	if req.Caid > MaxCertificateID {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: CAID %d", req.Caid)
	}
	fabric := accessingFabric(ctx)
	ref := certRef{fabric, req.Caid}
	var checker tcmdef.DependencyChecker
	c.locked(func() {
		checker = c.checker
		c.removingRoots[ref]++
	})
	marked := true
	defer func() { // the checker panicked
		if marked {
			c.locked(func() { unmark(c.removingRoots, ref) })
		}
	}()
	inUse := checker != nil && checker.RootCertificateInUse(fabric, req.Caid)
	c.locked(func() {
		unmark(c.removingRoots, ref)
		marked = false
		if inUse {
			err = spec.Errorf(contract.StatusInvalidInState, "TlsCertificateManagement: CAID %d is in use", req.Caid)
			return
		}
		i := c.rootIndex(fabric, req.Caid)
		if i < 0 {
			err = spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: CAID %d not found", req.Caid)
			return
		}
		prev := cloneRecord(c.rec)
		c.rec.Roots = slices.Delete(c.rec.Roots, i, i+1)
		err = c.commitLocked(ctx, prev)
	})
	if err != nil {
		return nil, err
	}
	c.publish(ctx)
	return nil, nil
}

// unmark ends one removal's mark of ref; the caller holds mu.
func unmark(marks map[certRef]int, ref certRef) {
	if marks[ref] <= 1 {
		delete(marks, ref)
		return
	}
	marks[ref]--
}

// clientCSR carries out ClientCSR. Mirrors chip HandleGenerateClientCsr
// (TLSCertificateManagementCluster.cpp:385-417) and
// CertificateTableImpl::PrepareClientCertificate
// (CertificateTableImpl.cpp:461-513): a 32-byte nonce; a null CCDID makes a
// new key within MaxClientCertificates and a new entry without a certificate,
// a CCDID signs with the fabric's existing key of it (an unknown one is
// FAILURE, the table's GetTableEntry failing at :475).
func (c *CertificateManagement) clientCSR(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.ClientCsrRequest](fields, "TlsCertificateManagement", "ClientCSR")
	if err != nil {
		return nil, err
	}
	if len(req.Nonce) != NonceBytes {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: nonce of %d bytes", len(req.Nonce))
	}
	fabric := accessingFabric(ctx)
	ccdid, fresh := req.Ccdid.Value, req.Ccdid.Null
	var prevNext uint16
	c.locked(func() {
		if !fresh {
			if c.clientIndex(fabric, ccdid) < 0 { // CertificateTableImpl.cpp:475
				err = spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: CCDID %d not found", ccdid)
			}
			return
		}
		count := 0
		for _, e := range c.rec.Clients {
			if e.Fabric == fabric {
				count++
			}
		}
		for _, f := range c.pending {
			if f == fabric {
				count++
			}
		}
		if count >= int(c.cfg.MaxClientCertificates) {
			err = spec.Errorf(contract.StatusResourceExhausted, "TlsCertificateManagement: %d client certificates", count)
			return
		}
		prevNext = c.clients.next
		id, ok := c.clients.allocate(func(id uint16) bool {
			if _, held := c.pending[id]; held {
				return true
			}
			return slices.ContainsFunc(c.rec.Clients, func(e clientEntry) bool { return e.CCDID == id })
		})
		if !ok { // CertificateTableImpl.cpp:502
			err = spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: no free CCDID")
			return
		}
		ccdid = id
		c.pending[id] = fabric
	})
	if err != nil {
		return nil, err
	}
	answered := false
	defer func() {
		if fresh && !answered { // the port panicked
			c.release(ccdid, prevNext)
		}
	}()
	csr, sig, err := c.port.GenerateCSR(ctx, fabric, ccdid, fresh, req.Nonce)
	answered = true
	if err == nil && (len(csr) > MaxCertificateBytes || len(sig) > MaxSignatureBytes) { // chip aborts there (VerifyOrDie, TLSCertificateManagementCluster.cpp:403-404)
		err = spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: CSR of %d bytes, signature of %d", len(csr), len(sig))
		if fresh {
			c.dropClientKey(ctx, fabric, ccdid)
		}
	} else if err != nil {
		err = portError("GenerateCSR", err)
	}
	if err != nil {
		if fresh {
			c.release(ccdid, prevNext)
		}
		return nil, err
	}
	if !fresh {
		// A RemoveClientCertificate of the CCDID in the port's window
		// dropped the key the CSR signed with.
		c.locked(func() {
			if c.clientIndex(fabric, ccdid) < 0 {
				err = spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: CCDID %d not found", ccdid)
			}
		})
		if err != nil {
			return nil, err
		}
		return tcmdef.ClientCsrResponse{Ccdid: ccdid, Csr: csr, NonceSignature: sig}, nil
	}
	c.locked(func() {
		if _, held := c.pending[ccdid]; !held { // the fabric left in the port's window
			err = spec.Errorf(contract.StatusFailure, "TlsCertificateManagement: fabric %d removed", fabric)
			return
		}
		delete(c.pending, ccdid)
		prev := cloneRecord(c.rec)
		c.rec.Clients = append(c.rec.Clients, clientEntry{Fabric: fabric, CCDID: ccdid})
		err = c.commitLocked(ctx, prev)
	})
	if err != nil {
		// No entry names the key the port made.
		c.dropClientKey(ctx, fabric, ccdid)
		return nil, err
	}
	c.publish(ctx)
	return tcmdef.ClientCsrResponse{Ccdid: ccdid, Csr: csr, NonceSignature: sig}, nil
}

// dropClientKey has the port drop a key no entry names any longer. That stands whatever
// the port does, so a panic is logged and what is left to do goes on.
func (c *CertificateManagement) dropClientKey(ctx context.Context, fabric datatype.FabricIndex, ccdid uint16) {
	observe.Contain(nil, "matter.tls_certificates.panic", "remove_client_key", func() { c.port.RemoveClientKey(ctx, fabric, ccdid) })
}

// release gives back the CCDID a failed fresh ClientCSR reserved; the
// allocator steps back only when no CSR took an id after it, so an id
// another CSR in flight holds is never handed out again.
func (c *CertificateManagement) release(ccdid, prevNext uint16) {
	c.locked(func() {
		delete(c.pending, ccdid)
		if c.clients.next == ccdid+1 {
			c.clients.next = prevNext
		}
	})
}

// provisionClient carries out ProvisionClientCertificate. Mirrors chip
// HandleProvisionClientCertificate
// (TLSCertificateManagementCluster.cpp:420-467) and the example delegate's
// ProvisionClientCert with CertificateTableImpl::UpdateClientCertificateEntry
// (tls-certificate-management-instance.cpp:303-322,
// CertificateTableImpl.cpp:515-534): the bounds, the validity of the
// certificate and each intermediate, a certificate the fabric does not hold
// yet, the fabric's entry of the CCDID, and the entry's key in the
// certificate (DYNAMIC_CONSTRAINT_ERROR otherwise).
func (c *CertificateManagement) provisionClient(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.ProvisionClientCertificateRequest](fields, "TlsCertificateManagement", "ProvisionClientCertificate")
	if err != nil {
		return nil, err
	}
	switch {
	case req.Ccdid > MaxCertificateID:
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: CCDID %d", req.Ccdid)
	case len(req.ClientCertificate) > MaxCertificateBytes:
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: certificate of %d bytes", len(req.ClientCertificate))
	case !c.port.CertificateValid(ctx, req.ClientCertificate):
		return nil, spec.Errorf(contract.StatusDynamicConstraintError, "TlsCertificateManagement: the client certificate is not valid now")
	case len(req.IntermediateCertificates) > MaxIntermediateCertificates:
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: %d intermediate certificates", len(req.IntermediateCertificates))
	}
	for _, inter := range req.IntermediateCertificates {
		if len(inter) > MaxCertificateBytes {
			return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: intermediate certificate of %d bytes", len(inter))
		}
		if !c.port.CertificateValid(ctx, inter) {
			return nil, spec.Errorf(contract.StatusDynamicConstraintError, "TlsCertificateManagement: an intermediate certificate is not valid now")
		}
	}
	fabric := accessingFabric(ctx)
	c.locked(func() { err = c.checkClientLocked(fabric, req) })
	if err != nil {
		return nil, err
	}
	if !c.port.ClientKeyMatches(ctx, fabric, req.Ccdid, req.ClientCertificate) { // CertificateTableImpl.cpp:526-529
		return nil, spec.Errorf(contract.StatusDynamicConstraintError, "TlsCertificateManagement: the certificate does not carry CCDID %d's key", req.Ccdid)
	}
	c.locked(func() {
		// The checks again, for a command of the fabric in the port's
		// window.
		if err = c.checkClientLocked(fabric, req); err != nil {
			return
		}
		i := c.clientIndex(fabric, req.Ccdid)
		prev := cloneRecord(c.rec)
		inter := make([][]byte, len(req.IntermediateCertificates))
		for j, b := range req.IntermediateCertificates {
			inter[j] = bytes.Clone(b)
		}
		c.rec.Clients[i].Certificate = bytes.Clone(req.ClientCertificate)
		c.rec.Clients[i].Intermediates = inter
		err = c.commitLocked(ctx, prev)
	})
	if err != nil {
		return nil, err
	}
	c.publish(ctx)
	return nil, nil
}

// checkClientLocked is ProvisionClientCertificate's table checks
// (TLSCertificateManagementCluster.cpp:450-457); the caller holds mu.
func (c *CertificateManagement) checkClientLocked(fabric datatype.FabricIndex, req tcmdef.ProvisionClientCertificateRequest) error {
	exists := slices.ContainsFunc(c.rec.Clients, func(e clientEntry) bool { // LookupClientCert
		return e.Fabric == fabric && e.Certificate != nil && bytes.Equal(fingerprint(e.Certificate), fingerprint(req.ClientCertificate))
	})
	switch {
	case exists:
		return spec.Errorf(contract.StatusAlreadyExists, "TlsCertificateManagement: the client certificate is provisioned")
	case c.clientIndex(fabric, req.Ccdid) < 0:
		return spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: CCDID %d not found", req.Ccdid)
	}
	return nil
}

// findClient carries out FindClientCertificate. Mirrors chip
// HandleFindClientCertificate (TLSCertificateManagementCluster.cpp:470-511).
func (c *CertificateManagement) findClient(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.FindClientCertificateRequest](fields, "TlsCertificateManagement", "FindClientCertificate")
	if err != nil {
		return nil, err
	}
	if !req.Ccdid.Null && req.Ccdid.Value > MaxCertificateID {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: CCDID %d", req.Ccdid.Value)
	}
	fabric := accessingFabric(ctx)
	var out []tcmdef.TLSClientCertificateDetailStruct
	c.locked(func() {
		for _, e := range c.rec.Clients {
			if e.Fabric == fabric && (req.Ccdid.Null || e.CCDID == req.Ccdid.Value) {
				out = append(out, clientStruct(e))
			}
		}
	})
	if len(out) == 0 {
		return nil, spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: no client certificate")
	}
	return tcmdef.FindClientCertificateResponse{CertificateDetails: out}, nil
}

// lookupClient carries out LookupClientCertificate. Mirrors chip
// HandleLookupClientCertificate
// (TLSCertificateManagementCluster.cpp:514-538); an entry without a
// certificate has no fingerprint
// (tls-certificate-management-instance.cpp:386-414).
func (c *CertificateManagement) lookupClient(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.LookupClientCertificateRequest](fields, "TlsCertificateManagement", "LookupClientCertificate")
	if err != nil {
		return nil, err
	}
	if len(req.Fingerprint) > MaxFingerprintBytes {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: fingerprint of %d bytes", len(req.Fingerprint))
	}
	fabric := accessingFabric(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, e := range c.rec.Clients {
		if e.Fabric == fabric && e.Certificate != nil && bytes.Equal(fingerprint(e.Certificate), req.Fingerprint) {
			return tcmdef.LookupClientCertificateResponse{Ccdid: e.CCDID}, nil
		}
	}
	return nil, spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: no client certificate of the fingerprint")
}

// removeClient carries out RemoveClientCertificate. Mirrors chip
// HandleRemoveClientCertificate (TLSCertificateManagementCluster.cpp:541-559)
// and the example delegate's RemoveClientCert
// (tls-certificate-management-instance.cpp:426-439); the port drops the key.
func (c *CertificateManagement) removeClient(ctx context.Context, fields any) (any, error) {
	req, err := requestOf[tcmdef.RemoveClientCertificateRequest](fields, "TlsCertificateManagement", "RemoveClientCertificate")
	if err != nil {
		return nil, err
	}
	if req.Ccdid > MaxCertificateID {
		return nil, spec.Errorf(contract.StatusConstraintError, "TlsCertificateManagement: CCDID %d", req.Ccdid)
	}
	fabric := accessingFabric(ctx)
	ref := certRef{fabric, req.Ccdid}
	var checker tcmdef.DependencyChecker
	c.locked(func() {
		checker = c.checker
		c.removingClients[ref]++
	})
	marked := true
	defer func() { // the checker panicked
		if marked {
			c.locked(func() { unmark(c.removingClients, ref) })
		}
	}()
	inUse := checker != nil && checker.ClientCertificateInUse(fabric, req.Ccdid)
	c.locked(func() {
		unmark(c.removingClients, ref)
		marked = false
		if inUse {
			err = spec.Errorf(contract.StatusInvalidInState, "TlsCertificateManagement: CCDID %d is in use", req.Ccdid)
			return
		}
		i := c.clientIndex(fabric, req.Ccdid)
		if i < 0 {
			err = spec.Errorf(contract.StatusNotFound, "TlsCertificateManagement: CCDID %d not found", req.Ccdid)
			return
		}
		prev := cloneRecord(c.rec)
		c.rec.Clients = slices.Delete(c.rec.Clients, i, i+1)
		err = c.commitLocked(ctx, prev)
	})
	if err != nil {
		return nil, err
	}
	c.dropClientKey(ctx, fabric, req.Ccdid)
	c.publish(ctx)
	return nil, nil
}

// MatterHeldFabrics implements [contract.FabricScopedState]: the fabrics
// of the root and client certificates.
func (c *CertificateManagement) MatterHeldFabrics() []datatype.FabricIndex {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []datatype.FabricIndex
	for _, e := range c.rec.Roots {
		out = appendFabric(out, e.Fabric)
	}
	for _, e := range c.rec.Clients {
		out = appendFabric(out, e.Fabric)
	}
	return out
}

// appendFabric appends f to fabrics unless it is there already.
func appendFabric(fabrics []datatype.FabricIndex, f datatype.FabricIndex) []datatype.FabricIndex {
	if slices.Contains(fabrics, f) {
		return fabrics
	}
	return append(fabrics, f)
}

// MatterDropFabric implements [contract.FabricScopedState], the one way a
// removed fabric leaves the server: the fabric's certificates and their keys
// leave; the error is the store's. Mirrors chip OnFabricRemoved
// (TLSCertificateManagementCluster.cpp:583-587) and
// CertificateTableImpl::RemoveFabric (CertificateTableImpl.cpp:572-599).
func (c *CertificateManagement) MatterDropFabric(ctx context.Context, fabricIndex datatype.FabricIndex) error {
	var dropped []uint16
	var err error
	changed := false
	c.locked(func() {
		// A fresh ClientCSR of the fabric in flight finds its reservation
		// gone and drops its key.
		for id, f := range c.pending {
			if f == fabricIndex {
				delete(c.pending, id)
			}
		}
		prev := cloneRecord(c.rec)
		for _, e := range c.rec.Clients {
			if e.Fabric == fabricIndex {
				dropped = append(dropped, e.CCDID)
			}
		}
		c.rec.Roots = slices.DeleteFunc(c.rec.Roots, func(e rootEntry) bool { return e.Fabric == fabricIndex })
		c.rec.Clients = slices.DeleteFunc(c.rec.Clients, func(e clientEntry) bool { return e.Fabric == fabricIndex })
		if len(prev.Roots) == len(c.rec.Roots) && len(dropped) == 0 {
			return
		}
		changed = true
		// A refused save keeps the tables as they were (commitLocked); the
		// next reconcile drops them again.
		err = c.commitLocked(ctx, prev)
	})
	if !changed {
		c.catchUp(ctx) // what the store may hold of a refused command is the fabric's too
		return nil
	}
	if err != nil {
		return err
	}
	for _, id := range dropped {
		c.dropClientKey(ctx, fabricIndex, id)
	}
	c.publish(ctx)
	return nil
}

// MatterDataVersion implements [contract.ClusterDataVersion].
func (c *CertificateManagement) MatterDataVersion() datatype.DataVersion {
	return c.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (c *CertificateManagement) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return c.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (c *CertificateManagement) SettleChanges(ctx context.Context) { c.srv.SettleChanges(ctx) }

// readPlain resolves an attribute for a local caller: the lists hold
// every fabric's entries.
//
//nolint:contextcheck // the unfiltered read: ScopedReadFailed found no accessing fabric, so no request state applies below
func (c *CertificateManagement) readPlain(attrID datatype.AttributeID) (any, bool) {
	return c.srv.MatterRead(contract.WithSubject(context.Background(), contract.InternalSubject()), attrID)
}

// readScoped is MatterRead's read by its reader: a peer's
// read of either list sees its own fabric's entries only, as chip's
// ReadAttribute encodes the accessing fabric's certificates
// (TLSCertificateManagementCluster.cpp:108-177).
func (c *CertificateManagement) readScoped(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	subject := contract.SubjectOf(ctx)
	fabric, _, remote := subject.FabricView()
	if !remote || (attrID != tcmdef.AttrProvisionedRootCertificates && attrID != tcmdef.AttrProvisionedClientCertificates) {
		return c.readPlain(attrID) //nolint:contextcheck // MatterRead is the unfiltered cluster-interface read
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	// The certificate fields travel over a Large-Message transport only
	// (see [CertificateManagement]).
	large := subject.LargeMessage
	if attrID == tcmdef.AttrProvisionedRootCertificates {
		out := spec.List[tcmdef.TLSCertStruct]{}
		for _, e := range c.rec.Roots {
			if fabric != 0 && e.Fabric == fabric {
				out = append(out, rootStructOver(e, large))
			}
		}
		return out, true
	}
	out := spec.List[tcmdef.TLSClientCertificateDetailStruct]{}
	for _, e := range c.rec.Clients {
		if fabric != 0 && e.Fabric == fabric {
			out = append(out, clientStructOver(e, large))
		}
	}
	return out, true
}

// rootStructOver is e as a peer reads it: in full over a Large-Message
// transport, its id and fabric alone otherwise (Core §14.4.4.3; chip's
// TLSCertificateManagementCluster.cpp:151-155 at 043d5633).
func rootStructOver(e rootEntry, largeMessage bool) tcmdef.TLSCertStruct {
	if largeMessage {
		return rootStruct(e)
	}
	return tcmdef.TLSCertStruct{Caid: e.CAID, FabricIndex: e.Fabric}
}

// clientStructOver is e as a peer reads it: in full over a Large-Message
// transport, its id and fabric alone otherwise — ClientCertificate and
// IntermediateCertificates omitted (Core §14.4.4.4), a NULL
// ClientCertificate too, as chip omits it regardless: its idOnlyCert
// carries fabricIndex and ccdid only
// (TLSCertificateManagementCluster.cpp:170-174 at 043d5633).
func clientStructOver(e clientEntry, largeMessage bool) tcmdef.TLSClientCertificateDetailStruct {
	if largeMessage {
		return clientStruct(e)
	}
	return tcmdef.TLSClientCertificateDetailStruct{Ccdid: e.CCDID, FabricIndex: e.Fabric}
}

// MatterDescribe implements [contract.ClusterServer]: the definition's
// description; MatterRead reads by its reader ([contract.ClusterDescription.FilteredRead]).
func (c *CertificateManagement) MatterDescribe() contract.ClusterDescription {
	d := c.Elements.MatterDescribe()
	d.FilteredRead = true
	return d
}

// MatterRead implements [contract.ClusterServer]: the read of
// [CertificateManagement.readScoped] for a reader its value depends on, and
// [CertificateManagement.readPlain]'s otherwise — except on a request for a fabric-scoped
// attribute the scoped read could not answer ([cluster.ScopedReadFailed]).
func (c *CertificateManagement) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	if v, ok := c.readScoped(ctx, attrID); ok {
		return v, true
	}
	if cluster.ScopedReadFailed(ctx, c.cfg.Version, c.MatterDescribe().ID, attrID) {
		return nil, false
	}
	return c.readPlain(attrID)
}

// MatterWrite answers every write by the definition: the cluster has no
// writable attribute.
//
// It names the attributes the generated server's write changed.
func (c *CertificateManagement) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return c.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke dispatches an accepted command; a host's handler runs in
// its place ([specserver.SelfHeld.Handle]).
func (c *CertificateManagement) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	var behind bool
	c.locked(func() { behind = c.behind })
	if behind {
		defer c.catchUp(ctx) // unless the command's own save brings the store up to date
	}
	return specserver.InvokeHeld(ctx, &c.SelfHeld, cmdID, fields)
}

// portError is a port's refusal: its status when it names one by type
// ([specserver.CarriesStatus] — a host's contract.StatusError or an
// im.StatusCodeError), FAILURE otherwise.
func portError(what string, err error) error {
	if specserver.CarriesStatus(err) {
		return err
	}
	return spec.Errorf(contract.StatusFailure, "tls: %s refused: %w", what, err)
}

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] CertificateManagement wraps, whose lifecycle a type assertion on CertificateManagement
// would not otherwise find.
func (c *CertificateManagement) MatterStart(ctx context.Context) error { return c.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] CertificateManagement wraps, so its quieter attributes' timers end
// with the server.
func (c *CertificateManagement) MatterClose(ctx context.Context) error { return c.srv.MatterClose(ctx) }
