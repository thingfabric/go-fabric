// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command dclsnapshot refreshes controller/dcl/snapshot/data from the CSA
// Distributed Compliance Ledger: `make update-dcl-snapshot`. It is a review
// step like the schema refresh, run by hand, never automatically: read the
// diff of the data directory before committing it.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"time"

	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclfetch"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	out := flag.String("out", "controller/dcl/snapshot/data", "the snapshot directory")
	ledger := flag.String("ledger", dcl.ProductionURL, "the ledger's base URL")
	vendorsOnly := flag.Bool("vendors-only", false, "refresh the vendor list alone, leaving the certificates as they are")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	client := dcl.NewClient(*ledger)
	client.Logger = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	if *vendorsOnly {
		n, err := dclfetch.FetchVendors(ctx, client, *out, time.Now().UTC().Truncate(time.Second).Format(time.RFC3339))
		if err != nil {
			return err
		}
		fmt.Printf("%s: %d vendors from %s\n", *out, n, *ledger)
		return nil
	}
	src, err := dclfetch.Fetch(ctx, client, dclfetch.CDSignerKeyIDs, *out, time.Now())
	if err != nil {
		return err
	}
	fmt.Printf("%s: %d PAAs, %d CD signers from %s at %s\n", *out, src.PAA.ExpectedCount, src.CDSigners.ExpectedCount, src.Ledger, src.BuiltAt.Format(time.RFC3339))
	return nil
}
