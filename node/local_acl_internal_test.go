// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/internal/versiontest"

	"thingfabric.dev/go-fabric/contract"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/mdns"
	"thingfabric.dev/go-fabric/store"
)

// pausingACLPort is the node's store with one ListACL that, once armed,
// reports its entry and then waits for release, or for the controller's
// write to wait on the AccessControl lock, before it returns.
type pausingACLPort struct {
	store.Port
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (p *pausingACLPort) ListACL(ctx context.Context, fabricIndex datatype.FabricIndex) ([]store.ACLEntry, error) {
	acl, err := p.Port.ListACL(ctx, fabricIndex)
	if p.armed.CompareAndSwap(true, false) {
		close(p.entered)
		// Until the controller's write went through, or waits for the
		// AccessControl lock this read runs under.
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); runtime.Gosched() {
			select {
			case <-p.release:
				return acl, err
			default:
			}
			if blockedIn("(*AccessControl).MatterWrite") {
				break
			}
		}
	}
	return acl, err
}

// TestLocalACLEntryTakesTheACLWriteLock: the node's own ACL entries — the
// WebRtcTransportRequestor's and the OTA provider's — are read, compared and stored under the
// AccessControl server's write lock (AccessControl.EnsureEntry), so a controller's ACL write of
// the same fabric runs before or after them as a whole; the controller's entry is in the fabric's
// ACL at the end, beside the node's when the node's ran first.
func TestLocalACLEntryTakesTheACLWriteLock(t *testing.T) {
	t.Parallel()
	for _, site := range []string{"requestor", "ota provider"} {
		t.Run(site, func(t *testing.T) {
			t.Parallel()
			ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
			n, _, idx := commissionedKeeperNode(t, mdns.NewNoop())
			port := &pausingACLPort{Port: n.st, entered: make(chan struct{}), release: make(chan struct{})}
			// The entry is the AccessControl server's write
			// (AccessControl.EnsureEntry): the server reads through the
			// pausing port.
			server, err := core.NewAccessControl(ctx, core.AccessControlConfig{Version: versiontest.Profile(), Store: port})
			if err != nil {
				t.Fatal(err)
			}
			n.root.AccessControl = server
			port.armed.Store(true)

			done := make(chan struct{})
			go func() {
				defer close(done)
				if site == "requestor" {
					n.ensureRequestorACLOn(ctx, idx, 7)
				} else {
					n.ensureOTAProviderACLOn(ctx, idx, 7)
				}
			}()
			<-port.entered

			admin := uint64(0x0000_0000_0000_1122)
			written := make(chan error, 1)
			go func() {
				written <- func() error {
					_, err := n.root.AccessControl.MatterWrite(ctx, 0x0000, []acldef.AccessControlEntryStruct{{Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{admin}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: idx}})
					return err
				}()
				close(port.release)
			}()
			<-done
			if err := <-written; err != nil {
				t.Fatalf("the controller's ACL write: %v", err)
			}

			acl, err := n.st.ListACL(ctx, idx)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(acl, func(e store.ACLEntry) bool { return slices.Contains(e.Subjects, admin) }) {
				t.Fatalf("fabric %d's ACL after the node's entry and a controller's write: %+v, want the controller's Administer entry", idx, acl)
			}
		})
	}
}

// blockedIn reports whether a goroutine waits for a mutex inside fn, read
// from the goroutines' stacks.
func blockedIn(fn string) bool {
	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	for _, g := range strings.Split(stacks, "\n\n") {
		if strings.Contains(g, "sync.(*Mutex).Lock") && strings.Contains(g, fn) {
			return true
		}
	}
	return false
}
