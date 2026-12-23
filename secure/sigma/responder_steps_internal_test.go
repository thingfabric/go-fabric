// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package sigma

import (
	"errors"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/secure/sessionparams"
)

// sigma2Of is the full handshake's reply of a [Responder.ProcessSigma1]
// step: its Sigma2, or an error when the step failed or took the
// resumption fast path.
func sigma2Of(res Sigma1ProcessResult, err error) (Sigma2, error) {
	if err != nil {
		return Sigma2{}, err
	}
	if res.Sigma2 == nil {
		return Sigma2{}, errors.New("test: the Sigma1 took the resumption fast path")
	}
	return *res.Sigma2, nil
}

// The test-only reads of the responder's state, under its lock: the
// production API hands the established session out only as the step's
// [Established] value.

func (r *Responder) peerSessionIDForTest() datatype.SessionID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peerSessionID
}

func (r *Responder) peerNodeIDForTest() datatype.NodeID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peerNodeID
}

func (r *Responder) peerCATsForTest() []uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.peerCATs) == 0 {
		return nil
	}
	return append([]uint32(nil), r.peerCATs...)
}

func (r *Responder) resumeInfoForTest() ResumeInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.resume
	out.PresentedResumptionID = append([]byte(nil), r.resume.PresentedResumptionID...)
	out.IssuedResumptionID = append([]byte(nil), r.resume.IssuedResumptionID...)
	return out
}

func (r *Responder) sessionKeysForTest() (SessionKeys, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != responderStateFinished {
		return SessionKeys{}, false
	}
	return r.keys, true
}

func (r *Responder) ecdhSharedSecretForTest() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.shared) == 0 {
		return nil
	}
	return append([]byte(nil), r.shared...)
}

func (r *Responder) resumptionIDForTest() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.resumptionID) == 0 {
		return nil
	}
	return append([]byte(nil), r.resumptionID...)
}

// sessionIDForTest is the local session id the responder announces next, or
// announced last.
func (r *Responder) sessionIDForTest() datatype.SessionID {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionID
}

// identityForTest is the fabric and node the responder answers under.
func (r *Responder) identityForTest() (fabric datatype.FabricIndex, node datatype.NodeID, ok bool) {
	fabric, ok = r.Fabric()
	if !ok {
		return 0, 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return fabric, r.identity.NodeID, true
}

// peerParamsForTest is what the initiator stated of itself.
func (r *Responder) peerParamsForTest() (sessionparams.Parameters, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peerSessionParams == nil {
		return sessionparams.Parameters{}, false
	}
	return *r.peerSessionParams, true
}
