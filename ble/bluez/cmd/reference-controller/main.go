// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Command reference-controller is the reference controller with BLE over
// BlueZ: examples/reference-controller's command line, plus pair --ble.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"thingfabric.dev/go-fabric/ble/bluez"
	"thingfabric.dev/go-fabric/examples/reference-controller/cli"
)

// central is the BlueZ central on adapter.
func central(ctx context.Context, adapter string) (cli.Central, error) {
	c, err := bluez.NewCentral(ctx, bluez.Options{Adapter: adapter})
	if err != nil {
		return nil, err
	}
	return c, nil
}

func main() {
	if err := cli.Run(os.Args[1:], os.Stdin, os.Stdout, cli.Options{Central: central}); err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprintln(os.Stderr, "reference-controller:", err)
		}
		os.Exit(1)
	}
}
