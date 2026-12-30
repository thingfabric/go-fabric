// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media

import (
	"context"
	"fmt"

	observerdef "thingfabric.dev/go-fabric/cluster/spec/contentappobserver"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
)

// ContentAppObserver is the ContentAppObserver host port: ContentAppMessage
// with its Data and EncodingHint (content-app-observer.element.ts:22-29),
// answered by ContentAppMessageResponse (:31-36).
type ContentAppObserver interface {
	ContentAppMessage(ctx context.Context, req observerdef.ContentAppMessageRequest) (observerdef.ContentAppMessageResponse, error)
}

// ContentAppObserverConfig carries the construction parameters of a
// ContentAppObserver server.
type ContentAppObserverConfig struct {
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
	// Port answers ContentAppMessage; required.
	Port ContentAppObserver
}

// ContentAppObserverServer is a ContentAppObserver (0x0510) server.
type ContentAppObserverServer struct {
	*specserver.Server
}

// NewContentAppObserver builds a ContentAppObserver server over cfg.Port.
func NewContentAppObserver(cfg ContentAppObserverConfig) (*ContentAppObserverServer, error) {
	if err := versiondef.Check(cfg.Version, "media.ContentAppObserverConfig"); err != nil {
		return nil, err
	}
	if cfg.Port == nil {
		return nil, fmt.Errorf("%w: ContentAppObserver", ErrNilPort)
	}
	h := handlers{}
	port := cfg.Port
	handle(h, observerdef.CmdContentAppMessage, func(ctx context.Context, req observerdef.ContentAppMessageRequest) (any, error) {
		return port.ContentAppMessage(ctx, req)
	})
	srv, err := newServer(observerdef.Definition(cfg.Version), specserver.Selection{}, specserver.Config{Handlers: h})
	if err != nil {
		return nil, fmt.Errorf("media: ContentAppObserver: %w", err)
	}
	return &ContentAppObserverServer{Server: srv}, nil
}
