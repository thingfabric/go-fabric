// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package core

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"time"

	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/internal/logattrs"
	"thingfabric.dev/go-fabric/internal/pairsignal"
)

// The debug lines of the provider's commands: each request and each answer with
// the requestor, the session, the exchange and the request's message counter.
// The update token authorises an apply, so a line has its fingerprint and
// length only, the same on every command that carries the token.

// logCommand writes one line of a command of peer.
func (p *OTAProvider) logCommand(ctx context.Context, event string, peer OTAPeer, attrs func() []slog.Attr) {
	if !p.logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	if r, ok := logattrs.RequestFrom(ctx); ok {
		p.logger.LogAttrs(ctx, slog.LevelDebug, event, r.Attrs(attrs()...)...)
		return
	}
	// A caller that is no message of a peer, a test or a host, names the
	// requestor only.
	p.logger.LogAttrs(ctx, slog.LevelDebug, event, append([]slog.Attr{
		slog.Int("fabric_index", int(peer.FabricIndex)), slog.Uint64("node_id", uint64(peer.NodeID)),
	}, attrs()...)...)
}

// tokenAttrs are an update token's fingerprint and length.
func tokenAttrs(token []byte) []slog.Attr {
	return []slog.Attr{slog.String("token_id", pairsignal.TokenID(token)), slog.Int("token_bytes", len(token))}
}

// delayAttr is a DelayedActionTime, which is in seconds.
func delayAttr(seconds uint32) slog.Attr {
	return slog.Duration("delay", time.Duration(seconds)*time.Second)
}

func (p *OTAProvider) logQuery(ctx context.Context, peer OTAPeer, req provdef.QueryImageRequest) {
	p.logCommand(ctx, "ota.provider.query_image", peer, func() []slog.Attr {
		// As numbers: a JSON handler writes a list of a one-byte type as text.
		protocols := make([]int, 0, len(req.ProtocolsSupported))
		for _, protocol := range req.ProtocolsSupported {
			protocols = append(protocols, int(protocol))
		}
		attrs := []slog.Attr{
			slog.Int("vendor_id", int(req.VendorId)), slog.Int("product_id", int(req.ProductId)), slog.Uint64("sw_version", uint64(req.SoftwareVersion)),
			slog.Any("protocols", protocols),
		}
		if req.HardwareVersion != nil {
			attrs = append(attrs, slog.Int("hw_version", int(*req.HardwareVersion)))
		}
		if req.Location != nil {
			attrs = append(attrs, slog.String("location", *req.Location))
		}
		if req.RequestorCanConsent != nil {
			attrs = append(attrs, slog.Bool("can_consent", *req.RequestorCanConsent))
		}
		return append(attrs, metadataAttr(req.MetadataForProvider)...)
	})
}

func (p *OTAProvider) logQueryAnswer(ctx context.Context, peer OTAPeer, resp provdef.QueryImageResponse) {
	p.logCommand(ctx, "ota.provider.query_image_response", peer, func() []slog.Attr {
		attrs := []slog.Attr{slog.Int("status", int(resp.Status))}
		if resp.DelayedActionTime != nil {
			attrs = append(attrs, delayAttr(*resp.DelayedActionTime))
		}
		if resp.ImageUri != nil {
			attrs = append(attrs, slog.String("image_uri", loggedImageURI(*resp.ImageUri)))
		}
		if resp.SoftwareVersion != nil {
			attrs = append(attrs, slog.Uint64("sw_version", uint64(*resp.SoftwareVersion)))
		}
		if resp.SoftwareVersionString != nil {
			attrs = append(attrs, slog.String("sw_version_string", *resp.SoftwareVersionString))
		}
		if resp.UpdateToken != nil {
			attrs = append(attrs, tokenAttrs(*resp.UpdateToken)...)
		}
		if resp.UserConsentNeeded != nil {
			attrs = append(attrs, slog.Bool("user_consent_needed", *resp.UserConsentNeeded))
		}
		return append(attrs, metadataAttr(resp.MetadataForRequestor)...)
	})
}

// loggedImageURI is an ImageURI as a line may state it. A BDX URI names a node
// and a file and stays whole. Any other is the host's, whose user info, query
// or fragment may carry a credential: it is stated without them, and one that
// does not parse into a host and a path is not stated.
func loggedImageURI(uri string) string {
	if strings.HasPrefix(uri, "bdx://") {
		return uri
	}
	u, err := url.Parse(uri)
	if err != nil || u.Host == "" {
		return "(not stated)"
	}
	return (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath}).String()
}

// metadataAttr is the length of a command's metadata, nothing for a command
// without the field. What it holds is the vendor's own and stays out of the log.
func metadataAttr(metadata *[]byte) []slog.Attr {
	if metadata == nil {
		return nil
	}
	return []slog.Attr{slog.Int("metadata_bytes", len(*metadata))}
}

func (p *OTAProvider) logApply(ctx context.Context, peer OTAPeer, req provdef.ApplyUpdateRequestRequest) {
	p.logCommand(ctx, "ota.provider.apply_update_request", peer, func() []slog.Attr {
		return append(tokenAttrs(req.UpdateToken), slog.Uint64("sw_version", uint64(req.NewVersion)))
	})
}

func (p *OTAProvider) logApplyAnswer(ctx context.Context, peer OTAPeer, resp provdef.ApplyUpdateResponse) {
	p.logCommand(ctx, "ota.provider.apply_update_response", peer, func() []slog.Attr {
		return []slog.Attr{slog.Int("action", int(resp.Action)), delayAttr(resp.DelayedActionTime)}
	})
}

func (p *OTAProvider) logApplied(ctx context.Context, peer OTAPeer, req provdef.NotifyUpdateAppliedRequest) {
	p.logCommand(ctx, "ota.provider.notify_update_applied", peer, func() []slog.Attr {
		return append(tokenAttrs(req.UpdateToken), slog.Uint64("sw_version", uint64(req.SoftwareVersion)))
	})
}
