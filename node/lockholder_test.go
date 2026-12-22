// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"bufio"
	"fmt"
	"os"

	"thingfabric.dev/go-fabric/store"
)

// holdStoreLock is the second process of the startup report's
// second-instance test (startStoreHolder): when the environment names a
// database file it opens it, says "ready" and holds it until its standard
// input ends, then exits; otherwise it returns false.
func holdStoreLock() bool {
	path := os.Getenv("GOFABRIC_NODE_STORE_LOCK_HOLDER")
	if path == "" {
		return false
	}
	db, err := store.OpenSQLite(path)
	if err != nil {
		fmt.Println("error:", err)
		os.Exit(1)
	}
	_ = db.Ping()
	fmt.Println("ready")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	os.Exit(0)
	return true
}
