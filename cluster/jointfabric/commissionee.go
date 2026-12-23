// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.cpp (connectedhomeip) — the order of its steps is the behaviour, held by TestCommissioneeStageOrder.

package jointfabric

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"

	"thingfabric.dev/go-fabric/client/jcm"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/mattercert"
)

// Parts of this file are ported from connectedhomeip:
//   - src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.cpp: the stages;
//   - src/app/clusters/joint-fabric-administrator-server/JCMCommissionee.h: the method set.

// rootPublicKeyLength is the length of a root's P-256 key, uncompressed.
const rootPublicKeyLength = 65

// errCommissionerInfo is a commissioner whose attributes do not name its
// administrator fabric, that fabric's root or its certificate chain.
var errCommissionerInfo = errors.New("jointfabric: the commissioner's administrator data is incomplete")

// commissionee is the administrator's side of the trust verification: what it
// finds out about a commissioner that announced its JointFabricAdministrator
// endpoint, before the commissioner's fabric counts as verified. One value
// serves one announcement. Mirrors connectedhomeip's JCMCommissionee
// (JCMCommissionee.h:49-73 at 043d5633).
type commissionee struct {
	a               *Administrator
	accessingFabric datatype.FabricIndex
	// peer is the commissioner the reach reads, the one of the invoking
	// session; reach is the administrator's at the announcement.
	peer  jfadef.Peer
	reach jfadef.CommissionerReach
	info  jcm.Info
}

func (a *Administrator) newCommissionee(accessingFabric datatype.FabricIndex, endpointID datatype.EndpointNumber) *commissionee {
	c := &commissionee{a: a, accessingFabric: accessingFabric, info: jcm.NewInfo(), peer: jfadef.Peer{FabricIndex: accessingFabric}, reach: a.reachPort()}
	c.info.AdminEndpointID = endpointID
	return c
}

// run verifies the commissioner and returns the result: Success only when
// every step succeeded and ctx, which the fail-safe ends, still holds. The
// order of the steps is connectedhomeip's (JCMCommissionee.cpp:90-118 at
// 043d5633, GetNextTrustVerificationStage).
func (c *commissionee) run(ctx context.Context) jcm.Result {
	steps := []jcm.Step{
		{Stage: jcm.StageStoringEndpointID, Do: c.storeEndpointID},
		{Stage: jcm.StageReadingCommissionerAdminFabricIndex, Do: c.readCommissionerAdminFabricIndex},
		{Stage: jcm.StagePerformingVendorIDVerification, Do: c.performVendorIDVerification},
		{Stage: jcm.StageCrossCheckingAdministratorIDs, Do: c.crossCheckAdministratorIDs},
	}
	for i := range steps {
		steps[i].Do = unlessEnded(steps[i].Do)
	}
	err := jcm.Run(ctx, steps, nil)
	var failure jcm.Failure
	switch {
	case errors.As(err, &failure):
		return failure.Result
	case err != nil, ctx.Err() != nil:
		return jcm.InternalError
	}
	return jcm.Success
}

// unlessEnded is do under a context that has not ended; under one that has,
// the stage is an InternalError and does nothing.
func unlessEnded(do func(context.Context) (jcm.Result, error)) func(context.Context) (jcm.Result, error) {
	return func(ctx context.Context) (jcm.Result, error) {
		if err := ctx.Err(); err != nil {
			return jcm.InternalError, err
		}
		return do(ctx)
	}
}

// storeEndpointID keeps the commissioner's endpoint, before anything about
// the commissioner is verified; the invalid endpoint is refused
// (JCMCommissionee.cpp:169-181 at 043d5633, StoreEndpointId).
func (c *commissionee) storeEndpointID(context.Context) (jcm.Result, error) {
	if c.info.AdminEndpointID == jcm.InvalidEndpointID {
		return jcm.InvalidAdministratorEndpointID, nil
	}
	c.a.mu.Lock()
	c.a.peerEndpoint = c.info.AdminEndpointID
	c.a.mu.Unlock()
	return jcm.Success, nil
}

// readCommissionerAdminFabricIndex reads the commissioner's
// AdministratorFabricIndex. A failed read and a null index are
// ReadAdminAttributeFailed, an index outside 1 to 254 is
// InvalidAdministratorFabricIndex (JCMCommissionee.cpp:183-224 at 043d5633,
// ReadCommissionerAdminFabricIndex).
func (c *commissionee) readCommissionerAdminFabricIndex(ctx context.Context) (jcm.Result, error) {
	if c.reach == nil {
		return jcm.ReadAdminAttributeFailed, nil
	}
	idx, null, err := c.reach.ReadAdministratorFabricIndex(ctx, c.peer, c.info.AdminEndpointID)
	switch {
	case err != nil, null:
		return jcm.ReadAdminAttributeFailed, err
	case idx == 0 || idx == 0xFF:
		return jcm.InvalidAdministratorFabricIndex, nil
	}
	c.info.AdminFabricIndex = idx
	return jcm.Success, nil
}

// readAdminFabrics takes the root public key, the fabric id and the vendor id
// from the commissioner's Fabrics entry of the administrator fabric
// (JCMCommissionee.cpp:226-268 at 043d5633, ReadAdminFabrics).
func (c *commissionee) readAdminFabrics(ctx context.Context) error {
	fabrics, err := c.reach.ReadFabrics(ctx, c.peer)
	if err != nil {
		return err
	}
	for _, f := range fabrics {
		if f.FabricIndex == c.info.AdminFabricIndex {
			if len(f.RootPublicKey) != rootPublicKeyLength {
				return fmt.Errorf("%w: a root public key of %d bytes", errCommissionerInfo, len(f.RootPublicKey))
			}
			c.info.RootPublicKey = slices.Clone(f.RootPublicKey)
			c.info.AdminFabricID, c.info.AdminVendorID = f.FabricId, f.VendorId
			return nil
		}
	}
	return errCommissionerInfo
}

// readAdminCerts takes the trusted root whose public key is the administrator
// fabric's. A root that does not decode ends the search
// (JCMCommissionee.cpp:349-415 at 043d5633, ReadAdminCerts).
func (c *commissionee) readAdminCerts(ctx context.Context) error {
	roots, err := c.reach.ReadTrustedRootCertificates(ctx, c.peer)
	if err != nil {
		return err
	}
	for _, r := range roots {
		cert, err := mattercert.Decode(r)
		if err != nil {
			return err
		}
		if len(r) > 0 && bytes.Equal(cert.PublicKey, c.info.RootPublicKey) {
			c.info.AdminRCAC = slices.Clone(r)
			return nil
		}
	}
	return errCommissionerInfo
}

// readAdminNOCs takes the NOC and the ICAC of the administrator fabric;
// without either the commissioner is refused (JCMCommissionee.cpp:417-486 at
// 043d5633, ReadAdminNOCs).
func (c *commissionee) readAdminNOCs(ctx context.Context) error {
	nocs, err := c.reach.ReadNOCs(ctx, c.peer)
	if err != nil {
		return err
	}
	for _, n := range nocs {
		if n.FabricIndex != c.info.AdminFabricIndex {
			continue
		}
		if len(n.Noc) == 0 || n.Icac.Null || len(n.Icac.Value) == 0 {
			return errCommissionerInfo
		}
		c.info.AdminNOC, c.info.AdminICAC = slices.Clone(n.Noc), slices.Clone(n.Icac.Value)
		return nil
	}
	return errCommissionerInfo
}

// fetchCommissionerInfo reads the fabrics, the roots and the NOCs, each only
// when the one before succeeded (JCMCommissionee.cpp:270-302 at 043d5633,
// FetchCommissionerInfo).
func (c *commissionee) fetchCommissionerInfo(ctx context.Context) error {
	if c.reach == nil {
		return errCommissionerInfo
	}
	if err := c.readAdminFabrics(ctx); err != nil {
		return err
	}
	if err := c.readAdminCerts(ctx); err != nil {
		return err
	}
	return c.readAdminNOCs(ctx)
}

// performVendorIDVerification reads the commissioner's administrator data and
// verifies its vendor id with it. Whatever fails of the two is
// VendorIDVerificationFailed, and data not read is never signed for
// (JCMCommissionee.cpp:304-330 at 043d5633, PerformVendorIdVerification).
//
// Without a trust anchor lookup it fails closed ([jcm.ErrNoTrustAnchor]).
// connectedhomeip answers the lookup with the commissioner's own root
// (JCMCommissionee.cpp:71-81 at 043d5633), which checks nothing about the
// vendor; here a host has to choose that, with [jcm.SelfAnchored] (review II,
// R2-P6-sec-1850, owner decision 190).
func (c *commissionee) performVendorIDVerification(ctx context.Context) (jcm.Result, error) {
	if err := c.fetchCommissionerInfo(ctx); err != nil {
		return jcm.VendorIDVerificationFailed, err
	}
	if err := jcm.VerifyVendorID(ctx, peerSigner{c.reach, c.peer}, &c.info, c.a.trustAnchors, nil); err != nil {
		return jcm.VendorIDVerificationFailed, err
	}
	return jcm.Success, nil
}

// crossCheckAdministratorIDs compares the commissioner's administrator fabric
// with the fabric the announcement arrived on: that one, not the index the
// commissioner reports, is what the verification marks
// (JCMCommissionee.cpp:332-347 at 043d5633, CrossCheckAdministratorIds).
func (c *commissionee) crossCheckAdministratorIDs(ctx context.Context) (jcm.Result, error) {
	fabrics, _, _ := c.a.node()
	if fabrics == nil {
		return jcm.InternalError, nil
	}
	f, err := fabrics.GetFabric(ctx, c.accessingFabric)
	if err != nil {
		return jcm.InternalError, err
	}
	return c.validateAdministratorIDsMatch(f.FabricID, f.RootPublicKey), nil
}

// validateAdministratorIDsMatch: another fabric id or another root key is
// AdministratorIDMismatched, a key that is not 65 bytes long InternalError
// (JCMCommissionee.cpp:488-512 at 043d5633, ValidateAdministratorIdsMatch).
func (c *commissionee) validateAdministratorIDsMatch(accessingFabricID datatype.FabricID, accessingRootPublicKey []byte) jcm.Result {
	if accessingFabricID != c.info.AdminFabricID {
		return jcm.AdministratorIDMismatched
	}
	if len(accessingRootPublicKey) != rootPublicKeyLength || len(c.info.RootPublicKey) != rootPublicKeyLength {
		return jcm.InternalError
	}
	if !bytes.Equal(c.info.RootPublicKey, accessingRootPublicKey) {
		return jcm.AdministratorIDMismatched
	}
	return jcm.Success
}

// peerSigner is the reach's SignVIDVerification bound to the peer, the
// jcm.Signer VerifyVendorID sends the request through.
type peerSigner struct {
	reach jfadef.CommissionerReach
	peer  jfadef.Peer
}

func (s peerSigner) SignVIDVerification(ctx context.Context, fabricIndex datatype.FabricIndex, clientChallenge []byte) (opcreds.SignVidVerificationResponse, []byte, error) {
	return s.reach.SignVIDVerification(ctx, s.peer, fabricIndex, clientChallenge)
}
