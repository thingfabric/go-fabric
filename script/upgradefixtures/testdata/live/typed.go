// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// releases: v0.39.0 v0.45.0 v0.51.0

package main

import (
	"context"
	"crypto/ecdsa"

	"thingfabric.dev/go-fabric/cluster/lock"
	"thingfabric.dev/go-fabric/cluster/spec"
	tlscert "thingfabric.dev/go-fabric/cluster/spec/tlscertificatemanagement"
	tlsclient "thingfabric.dev/go-fabric/cluster/spec/tlsclientmanagement"
	"thingfabric.dev/go-fabric/cluster/tls"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/sigma"
	"thingfabric.dev/go-fabric/store"
)

type (
	endpointNumber = datatype.EndpointNumber
)

const wifiNetworks store.SecretSetting = "netcomm.wifi.networks"

func openNode(ctx context.Context, path, listen string) *node.Node {
	cfg := nodeConfig()
	cfg.Store = node.StorePath{Path: path, Sealer: sealer()}
	cfg.Network = node.Network{Listen: listen, PreferIPv4: true, MDNS: node.MDNSAdvertiser{Advertiser: mdns.NewNoop()}}
	return must1(node.New(ctx, cfg))
}

func stopNode(ctx context.Context, n *node.Node) { must(n.Stop(ctx)) }

func newLamp(ctx context.Context, key string) node.Endpoint {
	return must1(device.NewOnOffLight(ctx, device.Options{StableKey: device.StringKey(key), Name: key}))
}

func newSwitch(ctx context.Context, key string) node.Endpoint {
	return must1(device.NewOnOffLightSwitch(ctx, device.Options{StableKey: device.StringKey(key), Name: key}))
}

func commandPresent(*im.ConcreteCommandPath) {}

func privateKey(id sigma.Identity) []byte { return must1(id.Signer.(*ecdsa.PrivateKey).Bytes()) }

// makeCredentialKey has a lock server create the node's credential key.
func makeCredentialKey(ctx context.Context, st storePort) {
	must1(lock.New(ctx, lock.Config{
		Features: lockFeatures, NumberOfTotalUsersSupported: 5, NumberOfPinUsersSupported: 5, MinPinCodeLength: 4, MaxPinCodeLength: 8,
		NumberOfCredentialsSupportedPerUser: 1, WrongCodeEntryLimit: 5, UserCodeTemporaryDisableTime: 10, Auth: st.(*store.Store), AuthKey: lockKey,
	}))
}

// adoptSecret keeps a host's secret, which the release marks as sealed.
func adoptSecret(ctx context.Context, st storePort) {
	const key store.SecretSetting = "fixture.host_secret"
	must(st.SetSetting(ctx, key, "host secret"))
	if s, ok := st.(*store.Store); ok && variant() == "sealed" {
		must4(s.AdoptSecret(ctx, key))
	}
}

func must4[A, B, C any](_ A, _ B, _ C, err error) { must(err) }

func rollback(ctx context.Context, st storePort, index uint8) {
	must1(st.RollbackFabric(ctx, datatype.FabricIndex(index)))
}

// tlsKeys stands in for a host's TLS key store.
type tlsKeys struct{ tlscert.CertificatePort }

func (tlsKeys) CertificateValid(context.Context, []byte) bool { return true }

// writeTLS provisions a root certificate and a TLS endpoint two transports
// use.
func writeTLS(ctx context.Context, st storePort, exp *expectation) {
	const fabric = datatype.FabricIndex(1)
	peer := contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: 112233})
	certs := must1(tls.NewCertificateManagement(ctx, tls.CertificateManagementConfig{MaxRootCertificates: 5, MaxClientCertificates: 5, Port: tlsKeys{}, Store: st, Key: "root"}))
	endpoints := must1(tls.NewClientManagement(ctx, tls.ClientManagementConfig{MaxProvisioned: 5, Certificates: certs, Store: st, Key: "root"}))
	root := must1(certs.MatterInvoke(peer, tlscert.CmdProvisionRootCertificate, tlscert.ProvisionRootCertificateRequest{Certificate: must1(st.GetFabric(ctx, fabric)).RootCert, Caid: spec.NullOf[uint16]()}))
	exp.TLS = &tlsEndpoint{Fabric: 1, Hostname: "push.fixture.example", CAID: value[tlscert.ProvisionRootCertificateResponse](root).Caid, Count: 2}
	made := must1(endpoints.MatterInvoke(peer, tlsclient.CmdProvisionEndpoint, tlsclient.ProvisionEndpointRequest{
		Hostname: []byte(exp.TLS.Hostname), Port: 443, Caid: exp.TLS.CAID, Ccdid: spec.NullOf[uint16](), EndpointId: spec.NullOf[uint16](),
	}))
	exp.TLS.ID = value[tlsclient.ProvisionEndpointResponse](made).EndpointId
	useTLSEndpoint(ctx, endpoints, fabric, exp.TLS.ID)
}

func value[T any](v any) T {
	if p, ok := v.(*T); ok {
		return *p
	}
	return v.(T)
}
