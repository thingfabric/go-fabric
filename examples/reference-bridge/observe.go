// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"sync"

	"thingfabric.dev/go-fabric/cluster/spec"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/generalcommissioning"
	opdef "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	tbrdef "thingfabric.dev/go-fabric/cluster/spec/threadborderroutermanagement"
	tnddef "thingfabric.dev/go-fabric/cluster/spec/threadnetworkdiagnostics"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/thobserve"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/tlv"
)

// --th-observe <file> (TESTING ONLY): the commands of the commissioning
// clusters and of the border router's two Thread clusters the daemon serves,
// with their fields, one JSON object per line. A
// certification case with a controller as its device under test proves it by
// what this daemon received (internal/chiptool, TC-DA-1.3, TC-OPCREDS-3.3,
// TC-TBRM-3.1 and TC-DGTHREAD-3.4);
// the log names the commands only.
//
// The fields are written as TLV, as they are encoded on the wire, in hex. An
// AddNOC carries the fabric's identity protection key and a Thread dataset the
// network key, so the file is the
// owner's alone (0600) and nothing of it goes to the log.

// observedClusters are the clusters --th-observe writes.
var observedClusters = []datatype.ClusterID{gcdef.ClusterID, opdef.ClusterID, tbrdef.ClusterID, tnddef.ClusterID}

// observedInvoke is a line of the file. Request and Response are the TLV of the
// command's fields, empty where there are none.
type observedInvoke struct {
	Endpoint datatype.EndpointNumber `json:"endpoint"`
	Cluster  datatype.ClusterID      `json:"cluster"`
	Command  datatype.CommandID      `json:"command"`
	Fabric   datatype.FabricIndex    `json:"fabric"`
	PASE     bool                    `json:"pase"`
	Request  string                  `json:"request,omitempty"`
	Response string                  `json:"response,omitempty"`
	Status   contract.Status         `json:"status"`
}

// applyObserver gives cfg the harness's view of the served commands when
// --th-observe names a file; --dump-surface serves none.
func applyObserver(cfg *node.Config, f flags, dump *dumpEnv, logger *slog.Logger) (err error) {
	if f.thObserve != "" && dump == nil {
		cfg.HandlerContext, err = observeInvokes(f.thObserve, logger)
	}
	return err
}

// observeInvokes opens the file and returns the node.Config.HandlerContext
// that writes to it.
func observeInvokes(path string, logger *slog.Logger) (func(context.Context) context.Context, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304: the operator's own path
	if err != nil {
		return nil, fmt.Errorf("--th-observe: %w", err)
	}
	var mu sync.Mutex
	enc := json.NewEncoder(f)
	sink := func(in thobserve.Invoke) {
		if !slices.Contains(observedClusters, in.Cluster) {
			return
		}
		line := observedInvoke{
			Endpoint: in.Endpoint, Cluster: in.Cluster, Command: in.Command, Status: in.Status,
			Fabric: in.Subject.Fabric, PASE: in.Subject.AuthMode == datatype.AuthModePASE,
		}
		var err error
		if line.Request, err = fieldsHex(in.Request); err == nil {
			line.Response, err = fieldsHex(in.Response)
		}
		if err == nil {
			mu.Lock()
			err = enc.Encode(line)
			mu.Unlock()
		}
		if err != nil {
			// The line is missing; the reader finds no command and says so.
			logger.Error("thobserve.write", slog.Any("err", err))
		}
	}
	return func(ctx context.Context) context.Context { return thobserve.With(ctx, sink) }, nil
}

// fieldsHex is a command's fields as TLV, "" for none.
func fieldsHex(v any) (string, error) {
	if v == nil {
		return "", nil
	}
	e, ok := v.(spec.Encodable)
	if !ok {
		return "", fmt.Errorf("fields of type %T have no TLV form", v)
	}
	enc := tlv.NewEncoder()
	e.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	return hex.EncodeToString(b), err
}
