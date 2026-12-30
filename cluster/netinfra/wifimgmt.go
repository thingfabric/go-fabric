// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2024-2026 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/wifi-network-management-server/WiFiNetworkManagementCluster.h (connectedhomeip) — pin lifts are followed function by function.

package netinfra

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	wdef "thingfabric.dev/go-fabric/cluster/spec/wifinetworkmanagement"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/caseauth"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/internal/specbase"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/wifi-network-management-server/WiFiNetworkManagementCluster.cpp: SetNetworkCredentials;
//   - src/app/clusters/wifi-network-management-server/WiFiNetworkManagementCluster.h: the method set.

// WiFiNetworkManagement (0x0451) after connectedhomeip
// src/app/clusters/wifi-network-management-server/
// WiFiNetworkManagementCluster.cpp at 043d5633, cited below by line.

// ErrInvalidCredentials is a Wi-Fi credential pair
// [WiFiManagementServer.SetNetworkCredentials] refuses: an SSID outside 1 to
// 32 bytes, or a passphrase that is neither 8 to 63 bytes nor 64 hexadecimal
// digits (chip's CHIP_ERROR_INVALID_ARGUMENT,
// WiFiNetworkManagementCluster.cpp:76-77).
var ErrInvalidCredentials = errors.New("netinfra: invalid Wi-Fi network credentials")

// maxSSIDLen is the SSID's capacity (WiFiNetworkManagementCluster.h:67,
// FixedByteBuffer<32>), the attribute's constraint "1 to 32".
const maxSSIDLen = 32

// WiFiManagementConfig carries the WiFiNetworkManagement server's
// construction parameters.
type WiFiManagementConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Clock is the real-time clock the PassphraseSurrogate follows
	// (WiFiNetworkManagementCluster.cpp:95-99); the system clock when nil.
	Clock clock.Clock
}

// WiFiManagementServer implements [contract.ClusterServer] for
// WiFiNetworkManagement. The credentials are the host's state: it sets them
// with [WiFiManagementServer.SetNetworkCredentials] and drops them with
// [WiFiManagementServer.ClearNetworkCredentials]; Ssid and
// PassphraseSurrogate read null without them
// (WiFiNetworkManagementCluster.cpp:114-117). The passphrase is never an
// attribute, never logged and never part of an error: only
// NetworkPassphraseRequest over a CASE session returns it (:129-138).
type WiFiManagementServer struct {
	*specserver.Elements
	// SelfHeld is the typed server's command handlers, write veto and
	// SetAttributes over srv.
	specserver.SelfHeld

	srv   *specserver.Server
	clock clock.Clock

	// change serialises SetNetworkCredentials and ClearNetworkCredentials:
	// each takes the new credentials under mu and stores them into a
	// [specserver.Tx] after mu is released (the values are checked first,
	// so the store refuses none), since the generated server runs a change
	// callback inline and a callback may read the credentials back. The Tx
	// commits — tells the callbacks — after change is released too, so a
	// callback may change the credentials again (reentry): the store under
	// change keeps the attributes in change's order, and a
	// [contract.Change] names attributes, not values.
	change sync.Mutex
	// mu guards ssid, passphrase and surrogate.
	mu         sync.Mutex
	ssid       []byte
	passphrase []byte
	surrogate  uint64
}

// Compile-time assertions.
var (
	_ contract.ClusterServer           = (*WiFiManagementServer)(nil)
	_ contract.ClusterDataVersion      = (*WiFiManagementServer)(nil)
	_ contract.AttributeChangeNotifier = (*WiFiManagementServer)(nil)
)

// NewWiFiManagement builds a WiFiNetworkManagement server without
// credentials: Ssid and PassphraseSurrogate null, FeatureMap 0
// (WiFiNetworkManagementCluster.cpp:105-121), NetworkPassphraseRequest
// accepted (:152-159).
func NewWiFiManagement(cfg WiFiManagementConfig) (*WiFiManagementServer, error) {
	if err := versiondef.Check(cfg.Version, "netinfra.WiFiManagementConfig"); err != nil {
		return nil, err
	}
	s := &WiFiManagementServer{clock: cfg.Clock}
	if s.clock == nil {
		s.clock = clock.System{}
	}
	srv, err := specserver.New(wdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{
		Initial:  map[datatype.AttributeID]any{wdef.AttrSsid: nil, wdef.AttrPassphraseSurrogate: nil},
		Handlers: map[datatype.CommandID]specserver.CommandHandler{wdef.CmdNetworkPassphraseRequest: s.networkPassphraseRequest},
	})
	if err != nil {
		return nil, fmt.Errorf("netinfra: %w", err)
	}
	s.Elements, s.SelfHeld, s.srv = srv.Elements, specserver.NewSelfHeld(srv), srv
	return s, nil
}

// validWPAPersonalCredential is chip's IsValidWpaPersonalCredential
// (WiFiNetworkManagementCluster.cpp:44-56): a passphrase of 8 to 63 bytes, or
// a raw PSK of 64 hexadecimal digits.
func validWPAPersonalCredential(credential []byte) bool {
	if n := len(credential); n >= 8 && n <= 63 {
		return true
	}
	if len(credential) != 64 {
		return false
	}
	for _, c := range credential {
		if !isHexDigit(c) {
			return false
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// SetNetworkCredentials stores the network's SSID and passphrase
// (WiFiNetworkManagementCluster.cpp:74-103): a pair outside chip's limits
// is [ErrInvalidCredentials] and changes nothing; the same pair again
// reports nothing. A changed SSID reports Ssid; a changed passphrase
// advances PassphraseSurrogate — one past the last, or the real time in
// milliseconds when that is later (:94-99) — and reports it.
//
// ctx is the host's: entered (internal/hostcall.Enter), the change's
// observers see it, and the call is not abortable.
func (s *WiFiManagementServer) SetNetworkCredentials(ctx context.Context, ssid, passphrase []byte) error {
	ctx = hostcall.Enter(ctx)
	if len(ssid) < 1 || len(ssid) > maxSSIDLen {
		return fmt.Errorf("%w: SSID length %d outside 1 to %d", ErrInvalidCredentials, len(ssid), maxSSIDLen)
	}
	if !validWPAPersonalCredential(passphrase) {
		// The length only: the passphrase itself never reaches an error.
		return fmt.Errorf("%w: passphrase of %d bytes is no WPA personal credential", ErrInvalidCredentials, len(passphrase))
	}
	tx := s.srv.Begin(ctx)
	defer tx.Commit() // after change's release: see change
	s.change.Lock()
	defer s.change.Unlock()
	s.mu.Lock()
	ssidChanged := !bytes.Equal(s.ssid, ssid)
	passphraseChanged := !bytes.Equal(s.passphrase, passphrase)
	if !ssidChanged && !passphraseChanged {
		s.mu.Unlock()
		return nil
	}
	changes := map[datatype.AttributeID]any{}
	surrogate := s.surrogate
	if ssidChanged {
		changes[wdef.AttrSsid] = slices.Clone(ssid)
	}
	if passphraseChanged {
		surrogate++
		if now := s.clock.Now().UnixMilli(); now > 0 && uint64(now) > surrogate {
			surrogate = uint64(now)
		}
		changes[wdef.AttrPassphraseSurrogate] = surrogate
	}
	prevPassphrase := s.passphrase
	s.ssid, s.passphrase, s.surrogate = slices.Clone(ssid), slices.Clone(passphrase), surrogate
	s.mu.Unlock()
	// The replaced passphrase is zeroed, as a cleared one is.
	if passphraseChanged {
		clear(prevPassphrase)
	}
	// The values are inside the definition's constraints (checked above),
	// which is all SetAttributes checks: it refuses none of them.
	return tx.SetAttributes(contract.OriginHostSet, specbase.Values(changes))
}

// ClearNetworkCredentials drops the credentials
// (WiFiNetworkManagementCluster.cpp:62-72): Ssid and PassphraseSurrogate read
// null and are reported; without credentials it reports nothing. The
// surrogate's count survives, so the next passphrase still advances it. ctx
// is the host's, entered as [WiFiManagementServer.SetNetworkCredentials]
// enters it.
func (s *WiFiManagementServer) ClearNetworkCredentials(ctx context.Context) error {
	tx := s.srv.Begin(hostcall.Enter(ctx))
	defer tx.Commit() // after change's release: see change
	s.change.Lock()
	defer s.change.Unlock()
	s.mu.Lock()
	if s.ssid == nil {
		s.mu.Unlock()
		return nil
	}
	clear(s.passphrase)
	s.ssid, s.passphrase = nil, nil
	s.mu.Unlock()
	// Null is inside the definition of both attributes, which is all
	// SetAttributes checks.
	return tx.SetAttributes(contract.OriginHostSet, specbase.Values{wdef.AttrSsid: nil, wdef.AttrPassphraseSurrogate: nil})
}

// HasNetworkCredentials reports whether credentials are set
// (WiFiNetworkManagementCluster.h:45).
func (s *WiFiManagementServer) HasNetworkCredentials() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ssid != nil
}

// SSID returns the stored SSID, nil without credentials (.h:49).
func (s *WiFiManagementServer) SSID() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ssid)
}

// Passphrase returns the stored passphrase, nil without credentials
// (.h:53).
func (s *WiFiManagementServer) Passphrase() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.passphrase)
}

// networkPassphraseRequest is chip's NetworkPassphraseRequest
// (WiFiNetworkManagementCluster.cpp:129-138): a session that is not CASE is
// UNSUPPORTED_ACCESS, a server without credentials INVALID_IN_STATE.
func (s *WiFiManagementServer) networkPassphraseRequest(ctx context.Context, _ any) (any, error) {
	if !isCASE(ctx) {
		return nil, spec.Errorf(contract.StatusUnsupportedAccess, "netinfra: NetworkPassphraseRequest needs a CASE session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ssid == nil {
		return nil, spec.Errorf(contract.StatusInvalidInState, "netinfra: no Wi-Fi network credentials")
	}
	return wdef.NetworkPassphraseResponse{Passphrase: slices.Clone(s.passphrase)}, nil
}

// isCASE reports whether a request arrived over a CASE session: chip's check
// of the subject's AuthMode (WiFiNetworkManagementCluster.cpp:130), the
// module's one rule ([caseauth.IsCASE]).
func isCASE(ctx context.Context) bool { return caseauth.IsCASE(ctx) }

// SetAttributes implements [specserver.AttributeSetter]: Ssid and
// PassphraseSurrogate are the credentials' ([specserver.ErrNotHeld] for a value
// other than the one served), set through
// [WiFiManagementServer.SetNetworkCredentials].
func (s *WiFiManagementServer) SetAttributes(_ context.Context, patch specserver.Patch) error {
	values := patch.AttributeValues()
	for _, id := range slices.Sorted(maps.Keys(values)) {
		cur, _ := s.srv.Value(id)
		if !sameValue(cur, values[id]) {
			return fmt.Errorf("%w: netinfra: WiFiNetworkManagement attribute 0x%04X follows the credentials (SetNetworkCredentials)", specserver.ErrNotHeld, id)
		}
	}
	return nil
}

// sameValue compares a stored value with a host's: nil, bytes or a
// comparable scalar.
func sameValue(a, b any) bool {
	if ab, ok := a.([]byte); ok {
		bb, ok := b.([]byte)
		return ok && bytes.Equal(ab, bb)
	}
	if _, ok := b.([]byte); ok {
		return false
	}
	return a == b
}

// --- plumbing -------------------------------------------------------------

// MatterDataVersion implements [contract.ClusterDataVersion].
func (s *WiFiManagementServer) MatterDataVersion() datatype.DataVersion {
	return s.srv.MatterDataVersion()
}

// OnAttributeChange implements [contract.AttributeChangeNotifier]: cb gets
// the change's context without its cancellation.
func (s *WiFiManagementServer) OnAttributeChange(cb func(ctx context.Context, change contract.Change)) (unsubscribe func()) {
	return s.srv.OnAttributeChange(cb)
}

// SettleChanges implements [contract.ChangeSettler].
func (s *WiFiManagementServer) SettleChanges(ctx context.Context) { s.srv.SettleChanges(ctx) }

// MatterRead implements [contract.ClusterServer].
func (s *WiFiManagementServer) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	return s.srv.MatterRead(ctx, attrID)
}

// MatterWrite implements [contract.ClusterServer]: both attributes are
// read-only (WiFiNetworkManagementCluster.cpp:105-121 has no write), which
// the definition answers.
//
// It names the attributes the generated server's write changed.
func (s *WiFiManagementServer) MatterWrite(ctx context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	return s.srv.MatterWrite(ctx, attrID, value)
}

// MatterInvoke implements [contract.ClusterServer]: a host's handler
// first ([specserver.SelfHeld.Handle]), then the server's own.
func (s *WiFiManagementServer) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	return specserver.InvokeHeld(ctx, &s.SelfHeld, cmdID, fields)
}

// MatterDescribe implements [contract.ClusterServer].
func (s *WiFiManagementServer) MatterDescribe() contract.ClusterDescription {
	d := s.srv.MatterDescribe()
	return d
}

// The host methods the typed server's Host returns.
var _ wdef.Host = (*WiFiManagementServer)(nil)

// MatterStart implements [contract.Lifecycle]: it starts the
// [specserver.Server] WiFiManagementServer wraps, whose lifecycle a type assertion on WiFiManagementServer
// would not otherwise find.
func (s *WiFiManagementServer) MatterStart(ctx context.Context) error { return s.srv.MatterStart(ctx) }

// MatterClose implements [contract.Lifecycle]: it closes the
// [specserver.Server] WiFiManagementServer wraps, so its quieter attributes' timers end
// with the server.
func (s *WiFiManagementServer) MatterClose(ctx context.Context) error { return s.srv.MatterClose(ctx) }
