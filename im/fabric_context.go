// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package im

import (
	"context"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// The subject of a request — its accessing fabric, auth mode, peer node,
// CATs, group, FabricFiltered flag and the session's qualities — is one
// value, [contract.Subject], passed to every gate of this package as a
// parameter and to a cluster server in the request's context
// ([contract.WithSubject], which the endpoint dispatcher stamps). Its zero
// value is no subject, and every gate below refuses it.

// checkSubjectACL is the IM ACL gate for one location once the gate is
// active (an [ACLChecker] is wired and the subject is not PASE). A subject
// that is no peer — the zero value, which no transport ever stated, and the
// node itself, which no peer request carries — is refused with
// UnsupportedAccess before the access-control source is asked, and so is a
// peer without an accessing fabric: it fails closed instead of skipping the
// check. Mirrors chip src/transport/UnauthenticatedSessionTable.h:82-85 (an
// unauthenticated session's SubjectDescriptor is empty: fabric 0, auth mode
// none) and src/access/AccessControl.cpp:365, AccessControl.cpp:393-554
// (Check calls CheckACL; no entry matches: AccessControl.cpp:553). matter.js never reaches the gate there:
// InteractionServer.ts:161 `requiresSecureSession = true`.
//
// An index the caller could not resolve (endpoint.FabricIndexUnresolvable)
// is no accessing fabric either and is refused here, before the
// access-control source is asked: the gate does not rest on every
// [ACLChecker] knowing that index ([HasAccessingFabric]).
func checkSubjectACL(ctx context.Context, c ACLChecker, subject contract.Subject, endpoint datatype.EndpointNumber, clusterID datatype.ClusterID, privilege datatype.Privilege) contract.Status {
	if !subject.IsPeer() || !HasAccessingFabric(subject.Fabric) {
		return contract.StatusUnsupportedAccess
	}
	return c.CheckACL(ctx, subject, endpoint, clusterID, privilege)
}

// HasAccessingFabric reports whether fabricIndex names a fabric — the one
// reading of "no accessing fabric" every gate of this package uses: the
// subject's access check, the fabric-scoped write and invoke gates, the
// group authorizer. Matter constrains a fabric index to "1 to 254" (matter.js
// packages/model/src/standard/elements/fabric-index.element.ts:12-14 at
// effbe2151); 0 is a session without a fabric — PASE before AddNOC,
// matter.js FabricIndex.NO_FABRIC (packages/types/src/datatype/FabricIndex.ts:28
// at effbe2151) — and anything above 254 an index the caller could not
// resolve (endpoint.FabricIndexUnresolvable). Neither is an accessing
// fabric. No reference models an index it cannot resolve; reading it as no
// fabric is this module's fail-closed rule.
//
// Exported for the gate that runs outside this package on the same
// question: the bridge's filter of a subscription's attribute reports
// (bridge.readAuthorizedResults).
func HasAccessingFabric(fabricIndex datatype.FabricIndex) bool {
	return fabricIndex >= 1 && fabricIndex <= 254
}
