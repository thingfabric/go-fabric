// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	tlscertificatemanagement "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tlsclientmanagement "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/schema"

	padef "thingfabric.dev/go-fabric/cluster/spec/pushavstreamtransport"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/surface"
)

// TLSConfig mounts TlsCertificateManagement and TlsClientManagement on
// endpoint 0: connectedhomeip serves both on the root endpoint only (its example
// delegates refuse any other than kRootEndpointId,
// tls-certificate-management-instance.cpp:261 of the all-clusters-app at
// 043d5633), and RootNode lists them as optional. The node hands their lookups
// to every PushAvStreamTransport server of its topology whose declaration names
// none (cluster/camera PushTransport.AttachTLS), as chip's codegen wires the two
// TLS delegates into the push transport (src/app/clusters/
// push-av-stream-transport-server/CodegenIntegration.cpp:140-165).
type TLSConfig struct {
	// CertificatePort is the node's TLS key store; required.
	CertificatePort tlscertificatemanagement.CertificatePort
	// MaxRootCertificates and MaxClientCertificates are the per-fabric
	// capacities, 5 to 254; 0 is chip's 5
	// (CHIP_CONFIG_TLS_MAX_ROOT_PER_FABRIC_CERTS_TABLE_SIZE,
	// CHIP_CONFIG_TLS_MAX_CLIENT_CERTS_PER_FABRIC_TABLE_SIZE,
	// src/lib/core/CHIPConfig.h:2052, :2043 at 043d5633).
	MaxRootCertificates   uint8
	MaxClientCertificates uint8
	// MaxProvisioned is the per-fabric endpoint capacity, 5 to 254; 0 is
	// chip's 5 (CHIP_CONFIG_TLS_MAX_PROVISIONED_ENDPOINTS, CHIPConfig.h:2063
	// at 043d5633).
	MaxProvisioned uint8
	// CertificateStore and EndpointStore persist the tables; nil is the
	// node's store.
	CertificateStore TLSCertificateStore
	EndpointStore    TLSCertificateStore
}

// The capacities the cluster/tls servers take, each tlsMinCapacity to
// tlsMaxCapacity (cluster/tls NewCertificateManagement and
// NewClientManagement refuse the rest).
// TestTLSConfigBoundsAgreeWithTheCluster holds these to the servers.
const (
	tlsMinCapacity = 5
	tlsMaxCapacity = 254
)

// capacityErrors refuses a capacity the cluster/tls constructors would
// refuse at New, so Validate reports it as [ErrInvalidConfig]; 0 is the
// default and valid.
func (t *TLSConfig) capacityErrors() []error {
	var errs []error
	for _, f := range []struct {
		name string
		v    uint8
	}{{"MaxRootCertificates", t.MaxRootCertificates}, {"MaxClientCertificates", t.MaxClientCertificates}, {"MaxProvisioned", t.MaxProvisioned}} {
		if f.v != 0 && (f.v < tlsMinCapacity || f.v > tlsMaxCapacity) {
			errs = append(errs, fmt.Errorf("node: TLS.%s %d is outside %d to %d", f.name, f.v, tlsMinCapacity, tlsMaxCapacity))
		}
	}
	return errs
}

// errNoCertificatePort reports a TLSConfig without its CertificatePort.
var errNoCertificatePort = errors.New("node: TLS needs a CertificatePort")

// tlsKey is the key the root's TLS tables persist under.
const tlsKey = "root"

// orFive is v, or chip's default 5 for 0.
func orFive(v uint8) uint8 {
	if v == 0 {
		return 5
	}
	return v
}

// buildTLS builds the root's two TLS servers of cfg.TLS.
func buildTLS(ctx context.Context, version *schema.VersionProfile, cfg *TLSConfig, st StorePort, logger *slog.Logger) (cm *TLSCertificateManagementServer, cl *TLSClientManagementServer, err error) {
	if cfg.CertificatePort == nil {
		return nil, nil, errNoCertificatePort
	}
	certStore, epStore := cfg.CertificateStore, cfg.EndpointStore
	if certStore == nil && st != nil {
		certStore = st
	}
	if epStore == nil && st != nil {
		epStore = st
	}
	certs, err := tls.NewCertificateManagement(ctx, tls.CertificateManagementConfig{
		Version:             version,
		MaxRootCertificates: orFive(cfg.MaxRootCertificates), MaxClientCertificates: orFive(cfg.MaxClientCertificates),
		Port: cfg.CertificatePort, Store: certStore, Key: tlsKey,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("tls certificate management: %w", err)
	}
	client, err := tls.NewClientManagement(ctx, tls.ClientManagementConfig{
		Version:        version,
		MaxProvisioned: orFive(cfg.MaxProvisioned), Certificates: certs, Store: epStore, Key: tlsKey,
		Logger: logger,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("tls client management: %w", err)
	}
	return certs, client, nil
}

// tlsLevelErrors refuses [Config].TLS under surface policies whose level
// does not have both TLS clusters, or that refuse them. Each cluster is
// judged as the root judges it once built ([rootClusterElement],
// host-declared). Below 1.5.1 the level policy does not remove them —
// the RootNode device type may mandate them at the pin, so the root
// keeps them "mandatory at pin (absent at level …)" — but a node that
// composes at such a level would serve two clusters its level does not
// know; the TLS configuration is refused instead, before anything is
// built. Policies whose level is invalid are left to their own check.
// The arm for policies that remove a cluster is a guard only: both are
// judged mandatory, so [surface.Evaluate] keeps them against a Remove
// and the arm does not fire at this pin.
func (c *Config) tlsLevelErrors() []error {
	if c.TLS == nil || c.Surface.Validate() != nil {
		return nil
	}
	version, err := c.Surface.Version.Profile()
	if err != nil {
		return nil // Validate reports it
	}
	level := c.Surface.EffectiveLevel()
	ids := []datatype.ClusterID{tlscertificatemanagement.ClusterID, tlsclientmanagement.ClusterID}
	cands := make([]surface.Element, 0, len(ids))
	for _, id := range ids {
		el := rootClusterElement(version, id, true)
		if el.Levels != 0 && !el.Levels.Has(level) {
			return []error{fmt.Errorf("node: Config.TLS needs TlsCertificateManagement and TlsClientManagement, which surface level %s does not have", level)}
		}
		cands = append(cands, el)
	}
	kept, _, err := surface.Evaluate(cands, c.Surface)
	if err != nil {
		return []error{fmt.Errorf("node: Config.TLS: %w", err)}
	}
	if len(kept) != len(ids) {
		return []error{fmt.Errorf("node: Config.TLS needs TlsCertificateManagement and TlsClientManagement on the root, which the surface policies remove (level %s)", level)}
	}
	return nil
}

// tlsAttacher is a cluster server that takes the node's TLS lookups: the
// PushAvStreamTransport server (cluster/camera PushTransport).
type tlsAttacher interface {
	AttachTLS(holder string, endpoints padef.TLSEndpoints, certificates padef.TLSCertificates)
}

// attachTLS hands the root's TLS servers to the push transports of the
// topology as its endpoints join, each under its endpoint's stable key;
// without node TLS nothing changes. A camera that leaves keeps its share of
// the TLS endpoints, as the node keeps its transports for its return
// ([Aggregator.Remove]); [Node.dropTLSShares] ends it. One that is back
// without the cluster holds nothing.
func (n *Node) attachTLS(ctx context.Context, t *endpoint.Topology) {
	certs, client := n.root.TLSCertificateManagement, n.root.TLSClientManagement
	if certs == nil || client == nil {
		return
	}
	for _, ep := range t.Endpoints {
		if ep == nil {
			continue
		}
		attached := false
		for _, srv := range endpoint.ClusterServers(ep) {
			if a, ok := srv.(tlsAttacher); ok {
				a.AttachTLS(tlsHolder(ep), client, certs)
				attached = true
			}
		}
		if !attached {
			// A refused save leaves the share, which the next assembly ends.
			_ = client.HoldEndpoints(context.WithoutCancel(ctx), tlsHolder(ep), nil)
		}
	}
}

// tlsHolder names ep in the TLS endpoints' counts: its stable key, or "@" and
// its number without one, as its nonvolatile values are kept.
func tlsHolder(ep *endpoint.Endpoint) string {
	if key, ok := keyString(ep.SourceKey); ok {
		return key
	}
	return "@" + strconv.FormatUint(uint64(ep.ID), 10)
}

// dropTLSShares ends the shares of endpoints that left for good — a
// [Aggregator.Forget], a retired partition: their transports are erased with
// them, and nothing else would let an administrator remove the TLS endpoints
// they used.
func (n *Node) dropTLSShares(ctx context.Context, keys []string) error {
	client := n.root.TLSClientManagement
	if client == nil {
		return nil
	}
	var errs []error
	for _, key := range keys {
		errs = append(errs, client.HoldEndpoints(ctx, key, nil))
	}
	return errors.Join(errs...)
}
