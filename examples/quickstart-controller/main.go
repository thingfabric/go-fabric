// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command quickstart-controller is the smallest Matter controller on
// go-fabric: it keeps one fabric in a SQLite file, pairs a node by its QR or
// manual code, reads its NodeLabel, toggles its endpoint 1 OnOff and prints
// the OnOff reports of a subscription until Ctrl-C.
// docs/getting-started/controller.md walks through it; the reference
// controller (examples/reference-controller) is the complete tool.
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
)

func main() {
	dbPath := flag.String("db", "quickstart-controller.db", "the SQLite file holding the fabric and the paired nodes")
	code := flag.String("code", "", "pair the node with this QR (MT:…) or manual code first")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, *dbPath, *code, nil)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run opens the controller, pairs the node code names — and then uses
// that node — or, without a code, uses the first node an earlier run
// paired. edit, when set, changes the controller's configuration (a test
// injects its DNS-SD cache); the program passes nil.
func run(ctx context.Context, dbPath, code string, edit func(*controller.Config)) error {
	db, err := openDB(dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	c, err := open(ctx, db, "[::]:0", slog.Default(), edit)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(context.WithoutCancel(ctx)) }()
	if code != "" {
		// This program exits; a resident host keeps the default subscription.
		paired, err := c.Pair(ctx, controller.ByCode(code), controller.PairOptions{AutoSubscribe: client.AutoSubscribeOff})
		if err != nil {
			return err
		}
		return use(ctx, paired)
	}
	nodes := c.Nodes()
	if len(nodes) == 0 {
		return errors.New("no paired node: pass -code")
	}
	fmt.Printf("Using node %s, the first one paired before\n", nodes[0].ID())
	return use(ctx, nodes[0])
}

// openDB opens the SQLite file the controller keeps its fabric in, with
// the module's own driver.
func openDB(path string) (*sql.DB, error) { return controller.OpenDB(path) }

// open builds the controller over the database: the fabric (created on the
// first run, loaded afterwards), the socket, DNS-SD, peers, commissioner,
// registry — one call. The trust store is the CSA's test PAAs, for
// development devices; a production controller passes a DCL-backed one.
// A nil Config.Names opens the DNS-SD cache on the network; edit, when
// set, changes the configuration first.
func open(ctx context.Context, db *sql.DB, listen string, log *slog.Logger, edit func(*controller.Config)) (*controller.Controller, error) {
	cfg := controller.Config{
		Version:     controller.Matter16, // the Matter version it speaks
		DB:          db,
		Attestation: attestation.TestStore(),
		Listen:      listen,
		Label:       "quickstart",
		Logger:      log,
		ManualStart: true, // the program reads and subscribes itself
	}
	if edit != nil {
		edit(&cfg)
	}
	return controller.New(ctx, cfg)
}

// use reads, invokes and subscribes through the node's client image.
func use(ctx context.Context, n *client.Node) error {
	var read client.ReadRequest
	read.Attributes = []client.AttributePath{client.ClusterAt(0, basicinfo.ClusterID)}
	if _, err := n.Read(ctx, read); err != nil {
		return err
	}
	// The typed read: the image's values as the generated State.
	if info, _ := basicinfo.StateFrom(n.Endpoint(0).Cluster(basicinfo.ClusterID)); info.NodeLabel != "" {
		fmt.Printf("NodeLabel: %s\n", info.NodeLabel)
	}
	if _, err := n.Invoke(ctx, 1, onoffdef.ToggleRequest{}, client.InvokeOptions{}); err != nil {
		return err
	}
	sub, err := n.Subscribe(ctx, client.SubscribeRequest{
		Attributes:         []client.AttributePath{client.AttributeAt(1, onoffdef.ClusterID, onoffdef.AttrOnOff)},
		MaxIntervalCeiling: client.Interval(time.Minute),
		Updated: func(ctx context.Context, r *client.Report) error { // keep it short: it runs on the report's exchange
			if _, ok := r.Value(1, onoffdef.ClusterID, onoffdef.AttrOnOff); ok {
				st, _ := onoffdef.StateFrom(r.Values(1, onoffdef.ClusterID))
				fmt.Printf("OnOff: %v\n", st.OnOff)
			}
			return nil
		},
	})
	if err != nil {
		return err
	}
	defer sub.Close()
	select {
	case <-ctx.Done():
	case <-sub.Done():
	}
	return nil
}
