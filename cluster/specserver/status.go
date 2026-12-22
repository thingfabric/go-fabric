// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package specserver

import (
	"errors"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/im"
)

// CarriesStatus reports whether err names the wire status it answers by
// type: a host's [contract.StatusError] (by value or by pointer — the
// facade's way to carry a status, contract/status.go) or an
// [im.StatusCodeError] (a server's own, spec.StatusError among them). A
// server that forwards a port's refusal returns such an error as is — the
// dispatcher answers the status it names (endpoint classifyError) — and
// wraps any other in FAILURE.
func CarriesStatus(err error) bool {
	if _, ok := hostStatus(err); ok {
		return true
	}
	_, ok := errors.AsType[im.StatusCodeError](err)
	return ok
}

// StatusOf is the IM status err answers: Success for nil, the status a
// [CarriesStatus] error names, FAILURE for any other error and for a host
// status naming Success (an error never answers Success) — as the
// dispatcher answers them, in its order (a host's status first). A
// cluster-specific status the error carries is not part of it.
func StatusOf(err error) contract.Status {
	if err == nil {
		return contract.StatusSuccess
	}
	if se, ok := hostStatus(err); ok {
		if se.Status == contract.StatusSuccess {
			return contract.StatusFailure
		}
		return se.Status
	}
	if sce, ok := errors.AsType[im.StatusCodeError](err); ok {
		return sce.MatterStatusCode()
	}
	return contract.StatusFailure
}

// hostStatus is the [contract.StatusError] in err's chain, by value or by
// pointer (the dispatcher's hostStatusError).
func hostStatus(err error) (contract.StatusError, bool) {
	if se, ok := errors.AsType[contract.StatusError](err); ok {
		return se, true
	}
	if se, ok := errors.AsType[*contract.StatusError](err); ok && se != nil {
		return *se, true
	}
	return contract.StatusError{}, false
}
