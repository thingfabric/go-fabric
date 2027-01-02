// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tls

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/store"
)

// Store persists a TLS server's tables: one JSON setting per server and
// device, under the device's StableKey — the shape of the DoorLock
// server's credential key (store.SettingDoorLockCredentialKey). Every
// store.Port is one (store.Settings); nil keeps the tables in memory.
// chip keeps the same tables in its persistent storage
// (tls-certificate-management-server/CertificateTableImpl.cpp,
// examples/all-clusters-app tls-client-management-instance.cpp).
type Store interface {
	GetSetting(ctx context.Context, key store.SettingKey) (value string, ok bool, err error)
	SetSetting(ctx context.Context, key store.SettingKey, value string) error
}

// The setting keys, each followed by the device's StableKey.
const (
	settingCertificates = "tls.certificates:"
	settingEndpoints    = "tls.endpoints:"
)

// ErrStore reports a table the store could not load or save.
var ErrStore = errors.New("tls: store")

// certificateRecord is what CertificateManagement persists.
type certificateRecord struct {
	Roots      []rootEntry   `json:"roots"`
	Clients    []clientEntry `json:"clients"`
	NextRoot   uint16        `json:"nextRoot"`
	NextClient uint16        `json:"nextClient"`
}

// rootEntry is a provisioned root certificate.
type rootEntry struct {
	Fabric      datatype.FabricIndex `json:"fabric"`
	CAID        uint16               `json:"caid"`
	Certificate []byte               `json:"certificate"`
}

// clientEntry is a client certificate: its key exists from ClientCSR on,
// Certificate is nil until ProvisionClientCertificate.
type clientEntry struct {
	Fabric        datatype.FabricIndex `json:"fabric"`
	CCDID         uint16               `json:"ccdid"`
	Certificate   []byte               `json:"certificate,omitempty"`
	Intermediates [][]byte             `json:"intermediates,omitempty"`
}

// endpointRecord is what ClientManagement persists.
type endpointRecord struct {
	Endpoints []endpointEntry `json:"endpoints"`
	Next      uint16          `json:"next"`
}

// endpointEntry is a provisioned TLS endpoint.
type endpointEntry struct {
	Fabric     datatype.FabricIndex `json:"fabric"`
	EndpointID uint16               `json:"endpointId"`
	Hostname   []byte               `json:"hostname"`
	Port       uint16               `json:"port"`
	CAID       uint16               `json:"caid"`
	CCDID      *uint16              `json:"ccdid,omitempty"`
	// Holders is who uses the endpoint and how often; ReferenceCount is the
	// sum. A map is replaced, never changed: a refused save puts the one
	// before back.
	Holders map[string]uint8 `json:"holders,omitempty"`
	// Count is the reference count a release before v0.46.0 saved in place
	// of the holders. It is only read ([ClientManagement.forgetCounts]).
	Count uint8 `json:"referenceCount,omitempty"`
}

// references is the endpoint's ReferenceCount: its holders' shares.
func (e endpointEntry) references() int {
	n := 0
	for _, share := range e.Holders {
		n += int(share)
	}
	return n
}

// hold makes n the holder's share.
func (e *endpointEntry) hold(holder string, n int) error {
	if e.references()-int(e.Holders[holder])+n > math.MaxUint8 {
		return ErrReferenceCount
	}
	next := maps.Clone(e.Holders)
	if n == 0 {
		delete(next, holder)
	} else {
		if next == nil {
			next = map[string]uint8{}
		}
		next[holder] = uint8(n) //nolint:gosec // G115: the sum is at most 255
	}
	e.Holders = next
	return nil
}

// forgetCounts drops the counts an earlier release saved and names the
// endpoints that had one: a count does not say whose uses it counts, and one
// no holder gives back would keep its endpoint from being removed for good.
// Until their holders take them again those endpoints count as unused.
func (m *ClientManagement) forgetCounts(ctx context.Context) {
	logger := cmp.Or(m.cfg.Logger, slog.Default())
	for i := range m.rec.Endpoints {
		e := &m.rec.Endpoints[i]
		if e.Count > 0 && len(e.Holders) == 0 {
			logger.WarnContext(ctx, "matter.tls.endpoint.references.unknown", slog.String("key", m.key),
				slog.Uint64("tls_endpoint_id", uint64(e.EndpointID)), slog.Uint64("fabric_index", uint64(e.Fabric)), slog.Uint64("count", uint64(e.Count)),
				slog.String("detail", "an earlier release saved the endpoint as in use without saying by whom; it counts as unused until it is taken again"))
		}
		e.Count = 0
	}
}

// load reads the record under key into v; v stays as it is when none was
// saved.
func load(ctx context.Context, s Store, key string, v any) error {
	if s == nil {
		return nil
	}
	raw, ok, err := s.GetSetting(ctx, store.Setting(key))
	if err != nil {
		return fmt.Errorf("%w: load %s: %w", ErrStore, key, err)
	}
	if !ok {
		return nil
	}
	if err := json.Unmarshal([]byte(raw), v); err != nil {
		return fmt.Errorf("%w: decode %s: %w", ErrStore, key, err)
	}
	return nil
}

// validate refuses a loaded certificate record this server cannot have
// written: an id at or past [MaxCertificateID] (the allocator never hands
// it out), an id two entries hold (the ids are node-wide), or an
// allocator position past the bound — with one, the allocator would hand
// out an id above the bound or, every id below taken, never return. An entry
// of fabric 0 is not refused: the node's reconcile against the fabric table
// drops it ([contract.FabricScopedState]).
func (r certificateRecord) validate(key string) error {
	if r.NextRoot > MaxCertificateID || r.NextClient > MaxCertificateID {
		return fmt.Errorf("%w: decode %s: allocator at %d / %d", ErrStore, key, r.NextRoot, r.NextClient)
	}
	roots := make(map[uint16]bool, len(r.Roots))
	for _, e := range r.Roots {
		if e.CAID >= MaxCertificateID || roots[e.CAID] {
			return fmt.Errorf("%w: decode %s: CAID %d", ErrStore, key, e.CAID)
		}
		roots[e.CAID] = true
	}
	clients := make(map[uint16]bool, len(r.Clients))
	for _, e := range r.Clients {
		if e.CCDID >= MaxCertificateID || clients[e.CCDID] {
			return fmt.Errorf("%w: decode %s: CCDID %d", ErrStore, key, e.CCDID)
		}
		clients[e.CCDID] = true
	}
	return nil
}

// validate refuses a loaded endpoint record this server cannot have
// written: the id 0xFFFF (the allocator's bound), an id two entries
// hold, or shares that pass 255.
func (r endpointRecord) validate(key string) error {
	ids := make(map[uint16]bool, len(r.Endpoints))
	for _, e := range r.Endpoints {
		if e.EndpointID == 0xFFFF || ids[e.EndpointID] {
			return fmt.Errorf("%w: decode %s: endpoint id %d", ErrStore, key, e.EndpointID)
		}
		if n := e.references(); n > math.MaxUint8 {
			return fmt.Errorf("%w: decode %s: endpoint %d with %d references", ErrStore, key, e.EndpointID, n)
		}
		ids[e.EndpointID] = true
	}
	return nil
}

// logNotSaved logs that the record under key is still to be saved, the stack of a panic
// with it.
func logNotSaved(ctx context.Context, logger *slog.Logger, key string, err error) {
	logger = cmp.Or(logger, slog.Default())
	logger.WarnContext(ctx, "matter.tls.records_not_saved", slog.String("key", key), slog.Any("err", err))
	observe.LogPanic(logger, "matter.tls.panic", "save", err)
}

// save writes v under key.
func save(ctx context.Context, s Store, key string, v any) error {
	if s == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("%w: encode %s: %w", ErrStore, key, err)
	}
	if err := s.SetSetting(ctx, store.Setting(key), string(raw)); err != nil {
		return fmt.Errorf("%w: save %s: %w", ErrStore, key, err)
	}
	return nil
}
