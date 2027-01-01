// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/discovery"
	"thingfabric.dev/go-fabric/client/peer"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/ca"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/client/sqlstore"
	"thingfabric.dev/go-fabric/controller/commissioner"
	ctldcl "thingfabric.dev/go-fabric/controller/dcl"
	"thingfabric.dev/go-fabric/controller/dcl/snapshot"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/transport/udp"
)

// Settings keys of the database (store.Store's matter_settings table).
// The CA and the fabric record are controller.New's, under
// ca.DefaultSettingKey ("controller.ca", the fabric under
// "controller.ca.fabric"), the keys this tool always used.
const (
	dclTrustKey  = "controller.dcl.trust"
	selfKey      = "controller.self"
	groupKeyPref = "controller.group."
)

// The fabric a first run creates: controller.New's random fabric and root
// node id under the test vendor 0xFFF1; the label is this tool's.
const (
	fabricVendorID = controller.DefaultVendorID
	fabricLabel    = "go-fabric controller"
)

// hooks are the seams a test replaces: the DNS-SD socket of the
// controller here, its advertiser and group transport in selfHooks.
var hooks struct {
	names func(log *slog.Logger) (*discovery.Names, error)
}

// stack is the controller (controller.New over the database: CA, fabric,
// socket, DNS-SD, peers, commissioner, registry — and, for group and ota,
// its OTA push and group sender) and the trust store this tool composes
// for it.
type stack struct {
	e        *env
	db       *sql.DB
	settings *store.Store
	ctl      *controller.Controller
	fabric   *commissioner.Fabric
	set      *peer.Set
	com      *commissioner.Commissioner
	reg      *client.Registry
	certs    *ctldcl.CertificateStore
	policy   attestation.Policy

	// images is the OTA push's image store.
	images *softwareupdate.Images
	// restore undoes what a command changed on a node for its run; close
	// runs it, so every return of the command — an error after the
	// change included — undoes it.
	restore []func()
}

// openDB opens the database and applies the node store's and the client
// registry's schemas (both idempotent).
func openDB(ctx context.Context, path string) (*sql.DB, error) {
	db, err := controller.OpenDB(path)
	if err != nil {
		return nil, err
	}
	if err := store.Apply(ctx, db, nil); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := sqlstore.Apply(ctx, db, nil); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return db, nil
}

// isIPv4Listen reports whether a listen address names an IPv4 host.
func isIPv4Listen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.To4() != nil
}

// openStack builds the controller over the database: the trust set
// --trust, --trust-dir and --dcl name, the CA root key --ca-key names, the
// sealer --seal-key names, the socket --listen names, then controller.New,
// which creates or loads the fabric and builds the rest. The nodes stay stopped (ManualStart): each
// command connects the node it acts on.
func openStack(e *env) (_ *stack, err error) {
	s := &stack{e: e}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	if s.db, err = openDB(e.ctx, e.opts.db); err != nil {
		return nil, err
	}
	// --seal-key: the controller and this tool's own settings store seal
	// with the same sealer — every store of a sealed database needs it
	// (store.NewSealed).
	sealer, err := openSealKey(e.opts.sealKey)
	if err != nil {
		return nil, err
	}
	if sealer == nil {
		s.settings = store.New(s.db)
	} else if s.settings, err = store.NewSealed(e.ctx, s.db, sealer); err != nil {
		return nil, fmt.Errorf("--seal-key: %w", err)
	}
	if s.policy, err = attestationPolicy(e); err != nil {
		return nil, err
	}
	rootSigner, err := openCAKey(e, ca.SettingStore{Settings: s.settings})
	if err != nil {
		return nil, err
	}
	mode, err := attestation.ParseTrustMode(e.opts.trust)
	if err != nil {
		return nil, fmt.Errorf("--trust: %w", err)
	}
	snap, err := openSnapshot(e)
	if err != nil {
		return nil, err
	}
	if s.certs, err = openTrust(e, s.settings, snap); err != nil {
		return nil, err
	}
	var online attestation.PAAStore
	if s.certs != nil {
		online = s.certs
	}
	trust, err := attestation.Trust(mode, snap, online, attestation.TrustOptions{Logger: e.log})
	if err != nil {
		return nil, fmt.Errorf("--trust: %w", err)
	}
	// The socket is this tool's, for --listen's IPv4 preference, so it is
	// held to --interface here. Opened again, it keeps the port it has got.
	socketAddr := e.opts.listen
	openSocket := func() (*controller.UDPListener, error) {
		l, err := udp.New(udp.Config{LocalAddr: socketAddr, PreferIPv4: isIPv4Listen(e.opts.listen), Interfaces: e.opts.interfaces})
		if err == nil {
			socketAddr = l.LocalAddr().String()
		}
		return l, err
	}
	cfg := controller.Config{
		Version: controller.Matter16,
		DB:      s.db, Attestation: trust, OpenListener: openSocket,
		VendorID: fabricVendorID, Label: fabricLabel, CAKey: rootSigner, Sealer: sealer,
		Logger: e.log, Node: client.Config{Logger: e.log}, ManualStart: true, Names: hooks.names, Interfaces: e.opts.interfaces,
	}
	if e.ownNode {
		if err := migrateSelfRecord(e.ctx, s.settings); err != nil {
			return nil, err
		}
		cfg.OTA = s.otaConfig()
	}
	if selfHooks.advertiser != nil {
		cfg.Advertiser = selfHooks.advertiser()
	}
	if selfHooks.transport != nil {
		cfg.GroupTransport = selfHooks.transport()
	}
	s.ctl, err = controller.New(e.ctx, cfg)
	if err != nil {
		return nil, err
	}
	if selfHooks.started != nil {
		selfHooks.started(s.ctl.Fabric().RootNodeID, s.ctl.Addr())
	}
	s.fabric, s.set, s.com, s.reg = s.ctl.Fabric(), s.ctl.Peers(), s.ctl.Commissioner(), s.ctl.Registry()
	return s, nil
}

// close tears the stack down: the command's node changes undone
// (restore), the controller (with the tree it serves),
// the trust store, the database.
func (s *stack) close() {
	ctx := context.Background()
	for _, f := range s.restore {
		f()
	}
	s.restore = nil
	if s.ctl != nil {
		_ = s.ctl.Close(ctx)
	}
	if s.certs != nil {
		s.certs.Close()
	}
	if s.db != nil {
		_ = s.db.Close()
	}
}

// openSnapshot is the DCL snapshot: --trust-dir's, else the embedded one.
// Its fetch time goes to the debug log, so a stale set is noticed.
func openSnapshot(e *env) (*snapshot.Snapshot, error) {
	var snap *snapshot.Snapshot
	var err error
	where := "embedded"
	if e.opts.trustDir != "" {
		where = e.opts.trustDir
		snap, err = snapshot.Load(os.DirFS(e.opts.trustDir))
	} else {
		snap, err = snapshot.Embedded()
	}
	if snap == nil {
		return nil, fmt.Errorf("DCL snapshot %s: %w", where, err)
	}
	if err != nil {
		// A malformed entry ends its kind's load; what came before is used.
		e.log.Warn("controller.dcl_snapshot.malformed", "from", where, "err", err)
	}
	src := snap.Source()
	paas, cds := snap.Len()
	e.log.Debug("controller.dcl_snapshot", "from", where, "ledger", src.Ledger, "fetched", src.BuiltAt.Format(time.RFC3339),
		"paas", paas, "cd_signers", cds, "skipped", snap.Skipped())
	return snap, nil
}

// openTrust is the online DCL trust store --dcl names, nil for off (the
// snapshot and, with --trust development, the test PAAs are used then). What it asks the ledger is in README.md.
func openTrust(e *env, settings *store.Store, snap *snapshot.Snapshot) (*ctldcl.CertificateStore, error) {
	var c *dcl.Client
	testnet, key := false, dclTrustKey
	switch e.opts.dcl {
	case "", "off":
		return nil, nil
	case "prod", "testnet":
		if !e.attests {
			return nil, nil
		}
	}
	switch e.opts.dcl {
	case "prod":
		c = dcl.NewClient(dcl.ProductionURL)
	case "testnet":
		// The test net's roots are not the production ledger's to withdraw.
		c, testnet, key = dcl.NewClient(dcl.TestNetURL), true, dclTrustKey+".testnet"
	default:
		return nil, fmt.Errorf("--dcl %q, want prod, testnet or off", e.opts.dcl)
	}
	return ctldcl.OpenCertificateStore(e.ctx, ctldcl.CertificateOptions{
		Client: c, FetchTestCertificates: testnet, Snapshot: snap,
		Store:    dcl.SettingStore{Settings: settings, Key: key},
		CRLStore: dcl.DirectoryCRLStore{Path: e.opts.db + ".crls"}, Logger: e.log,
	})
}

// attestationPolicy is --attestation: accept, reject, or ask on the
// console; unset is ask on a terminal and reject otherwise.
func attestationPolicy(e *env) (attestation.Policy, error) {
	mode := e.opts.attestation
	if mode == "" {
		mode = "reject"
		if isTerminal(e.stdin) {
			mode = "ask"
		}
	}
	switch mode {
	case "accept":
		return attestation.Policy{On: attestation.Accept}, nil
	case "reject":
		return attestation.Policy{On: attestation.Reject}, nil
	case "ask":
		return attestation.Policy{Decide: func(ctx context.Context, findings []attestation.Finding) (bool, string, error) {
			for _, f := range findings {
				e.printf("attestation finding: %s: %s\n", f.Check, f.Message)
			}
			if confirm(e, "Commission the device anyway?") {
				return true, "", nil
			}
			return false, "attestation findings rejected on the console", nil
		}}, nil
	}
	return attestation.Policy{}, fmt.Errorf("--attestation %q, want accept, reject or ask", mode)
}

// errUnknownNode is a node argument the registry does not hold.
var errUnknownNode = errors.New("unknown node")

// parseNodeID reads a node id, decimal or 0x hex.
func parseNodeID(s string) (datatype.NodeID, error) {
	id, err := strconv.ParseUint(s, 0, 64)
	if err != nil || id == 0 {
		return 0, fmt.Errorf("node id %q", s)
	}
	return datatype.NodeID(id), nil
}

// node finds a paired node by its node id or the registry's local id
// ("peer1").
func (s *stack) node(arg string) (*client.Node, datatype.NodeID, error) {
	if strings.HasPrefix(arg, "peer") {
		if n := s.reg.Get(arg); n != nil {
			addr, _ := n.PeerAddress()
			return n, addr.NodeID, nil
		}
		return nil, 0, fmt.Errorf("%w %q", errUnknownNode, arg)
	}
	id, err := parseNodeID(arg)
	if err != nil {
		return nil, 0, err
	}
	n := s.reg.GetByAddress(s.fabric.AddressOf(id))
	if n == nil {
		return nil, 0, fmt.Errorf("%w 0x%016X: pair it first (nodes lists the paired ones)", errUnknownNode, id)
	}
	return n, id, nil
}

// withStack opens the stack, runs f, closes the stack.
func withStack(e *env, f func(s *stack) error) error {
	s, err := openStack(e)
	if err != nil {
		return err
	}
	defer s.close()
	return f(s)
}

// timeoutCtx is the command's network deadline (--timeout, default 60s).
func (e *env) timeoutCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(e.ctx, e.opts.timeout.or(defaultTimeout))
}
