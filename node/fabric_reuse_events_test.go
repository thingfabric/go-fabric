// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"

	"thingfabric.dev/go-fabric/bridge/bridgetest"
	"thingfabric.dev/go-fabric/cluster/core"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	ccdef "thingfabric.dev/go-fabric/cluster/spec/commissionercontrol"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
)

// allowAll is an access control list that grants everything.
type allowAll struct{}

func (allowAll) CheckACL(context.Context, contract.Subject, datatype.EndpointNumber, datatype.ClusterID, datatype.Privilege) contract.Status {
	return contract.StatusSuccess
}

// reusedIndex is a node whose one fabric goes and whose next fabric takes its
// index.
type reusedIndex struct {
	n  *node.Node
	db *sql.DB
	fi datatype.FabricIndex
}

// former commissions the fabric that goes, on a node of cfg.
func former(t *testing.T, edit func(*node.Config)) *reusedIndex {
	t.Helper()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	cfg := minimalConfig(db)
	if edit != nil {
		edit(&cfg)
	}
	n, c, _ := commissioned(t, cfg)
	return &reusedIndex{n: n, db: db, fi: c.FabricIndex()}
}

// as is a request of the fabric's administrator.
func (r *reusedIndex) as(ctx context.Context) context.Context {
	return contract.WithSubject(ctx, contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: r.fi, FabricFiltered: true, NodeID: 1})
}

func (r *reusedIndex) remove(t *testing.T) {
	t.Helper()
	if err := r.n.RemoveFabric(t.Context(), r.fi); err != nil {
		t.Fatalf("RemoveFabric: %v", err)
	}
}

// next commissions the fabric that takes the index.
func (r *reusedIndex) next(t *testing.T) {
	t.Helper()
	if err := store.New(r.db).SetMetadataCounter(t.Context(), "next_fabric_index", uint64(r.fi)); err != nil {
		t.Fatal(err)
	}
	waitLive(t, "the window to reopen", func() bool { return r.n.Window().Open })
	opts := commissionerOptions()
	opts.FabricID, opts.Seed = testFabricID+1, 9
	again := bridgetest.Dial(t, r.n.Bridge().LocalAddr(), opts)
	if _, err := again.Commission(t.Context()); err != nil {
		t.Fatalf("Commission again: %v", err)
	}
	if again.FabricIndex() != r.fi {
		t.Fatalf("the second fabric took index %d, want the reused %d", again.FabricIndex(), r.fi)
	}
}

// read is what the administrator of the fabric that has the index reads of
// an event.
func (r *reusedIndex) read(t *testing.T, cluster datatype.ClusterID, event datatype.EventID) []im.EventReport {
	t.Helper()
	reader := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: r.fi, NodeID: 1, FabricFiltered: true}
	_, events := im.NewEventReports(t.Context(), im.EventReadAuthorizer{Version: versiontest.Profile(), Checker: allowAll{}, Subject: reader}, r.n.Bridge().EventLog(),
		[]im.ConcreteEventPath{{Cluster: cluster, HasCluster: true, Event: event, HasEvent: true}}, nil)
	return events
}

// readsItsOwnEntry: the new fabric reads the event of the administrator's
// entry its AddNOC installed, and no other of the kind.
func (r *reusedIndex) readsItsOwnEntry(t *testing.T) {
	t.Helper()
	got := r.read(t, acldef.ClusterID, acldef.EventAccessControlEntryChanged)
	if len(got) != 1 {
		t.Fatalf("the new fabric reads %d entry events, want its own: %+v", len(got), got)
	}
	if ev, ok := got[0].Data.Value.(acldef.AccessControlEntryChangedEvent); !ok || ev.ChangeType != acldef.ChangeTypeAdded {
		t.Errorf("entry event %+v, want Added", got[0].Data.Value)
	}
}

func (r *reusedIndex) writeExtension(ctx context.Context, data ...byte) error {
	_, err := r.n.Root().AccessControl.MatterWrite(r.as(ctx), acldef.AttrExtension, []acldef.AccessControlExtensionStruct{{Data: data}})
	return err
}

// TestReusedFabricIndexReadsNoEventOfTheFormerFabric: an event of a removed
// fabric that is told after the removal is not in the log for the next
// fabric at the index, which reads its own.
func TestReusedFabricIndexReadsNoEventOfTheFormerFabric(t *testing.T) {
	t.Parallel()
	t.Run("an ACL change whose event a hook holds up", func(t *testing.T) {
		t.Parallel()
		r := former(t, nil)
		telling, gate := make(chan struct{}), make(chan struct{})
		open := sync.OnceFunc(func() { close(gate) })
		defer open()
		hold := sync.OnceFunc(func() { close(telling); <-gate })
		r.n.Observe(node.Observers{OnEvent: func(_ context.Context, ev node.Event) {
			if ev.Cluster == acldef.ClusterID && ev.Event == acldef.EventAccessControlExtensionChanged {
				hold()
			}
		}})
		var writes sync.WaitGroup
		write := func(data ...byte) {
			writes.Go(func() {
				if err := r.writeExtension(t.Context(), data...); err != nil {
					t.Errorf("write Extension: %v", err)
				}
			})
		}
		write(0x17, 0x18)
		<-telling
		write(0x17, 0x24, 0x01, 0x01, 0x18) // one member, tagged
		waitLive(t, "the second write to be stored", func() bool {
			v, _ := r.n.Root().AccessControl.MatterRead(contract.WithSubject(t.Context(), contract.InternalSubject()), acldef.AttrExtension)
			l, _ := v.([]acldef.AccessControlExtensionStruct)
			return len(l) == 1 && len(l[0].Data) == 5
		})
		r.remove(t) // no hook holds a removal up
		open()
		writes.Wait()
		r.next(t)
		if got := r.read(t, acldef.ClusterID, acldef.EventAccessControlExtensionChanged); len(got) != 0 {
			t.Errorf("the new fabric reads %+v", got)
		}
		r.readsItsOwnEntry(t)
	})

	t.Run("an approval answered after the removal", func(t *testing.T) {
		t.Parallel()
		answer, asked, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
		r := former(t, func(cfg *node.Config) {
			cfg.CommissionerControl = &node.CommissionerControlConfig{
				Approver: approverFunc(func(context.Context, core.CommissioningApprovalRequest) (bool, error) {
					defer close(answered)
					close(asked)
					<-answer // whatever becomes of its context
					return true, nil
				}),
				Commissioner:              reverseCommissionerFunc(func(context.Context, core.ReverseCommissioning) error { return nil }),
				SupportedDeviceCategories: ccdef.SupportedDeviceCategoryFabricSynchronization,
			}
		})
		cc := r.n.CommissionerControl()
		if _, err := cc.MatterInvoke(r.as(t.Context()), ccdef.CmdRequestCommissioningApproval, ccdef.RequestCommissioningApprovalRequest{RequestId: 7, VendorId: 0xFFF1, ProductId: 0x8001}); err != nil {
			t.Fatal(err)
		}
		<-asked
		r.remove(t)
		close(answer)
		<-answered
		if err := cc.Close(t.Context()); err != nil { // the approval's work has ended
			t.Fatal(err)
		}
		r.next(t)
		if got := r.read(t, ccdef.ClusterID, ccdef.EventCommissioningRequestResult); len(got) != 0 {
			t.Errorf("the new fabric reads %+v", got)
		}
		r.readsItsOwnEntry(t)
	})

	t.Run("a group message in the test period", func(t *testing.T) {
		t.Parallel()
		r := former(t, nil)
		gc := r.n.Root().Groupcast
		if _, err := gc.MatterInvoke(r.as(t.Context()), gcdef.CmdGroupcastTesting, gcdef.GroupcastTestingRequest{TestOperation: gcdef.GroupcastTestingEnableListenerTesting}); err != nil {
			t.Fatal(err)
		}
		message := func() {
			r.n.Groups().ReportGroupMessage(groups.GroupMessageEvent{Result: gcdef.GroupcastTestResultNoAvailableKey})
		}
		message()
		if got := r.read(t, gcdef.ClusterID, gcdef.EventGroupcastTesting); len(got) != 1 {
			t.Fatalf("precondition: %d events of the test period, want 1", len(got))
		}
		r.remove(t)
		message()
		r.next(t)
		message()
		if got := r.read(t, gcdef.ClusterID, gcdef.EventGroupcastTesting); len(got) != 0 {
			t.Errorf("the new fabric reads %+v", got)
		}
		r.readsItsOwnEntry(t)
	})
}

// TestAnEventObserverRemovesTheFabric: an observer may remove the fabric
// whose event it is told, on the goroutine that tells it.
func TestAnEventObserverRemovesTheFabric(t *testing.T) {
	t.Parallel()
	r := former(t, nil)
	r.n.Observe(node.Observers{OnEvent: func(ctx context.Context, ev node.Event) {
		if ev.Cluster == acldef.ClusterID && ev.Event == acldef.EventAccessControlExtensionChanged {
			if err := r.n.RemoveFabric(ctx, r.fi); err != nil {
				t.Errorf("RemoveFabric: %v", err)
			}
		}
	}})
	if err := r.writeExtension(t.Context(), 0x17, 0x18); err != nil {
		t.Fatal(err)
	}
	if fabrics, err := r.n.FabricInfos(t.Context()); err != nil || len(fabrics) != 0 {
		t.Errorf("fabrics %+v, %v, want none", fabrics, err)
	}
}

// TestFabricAfterARolledBackAddNOCReadsItsOwnEvent: an AddNOC that is rolled
// back closes its index to events; the fabric that takes the index next has
// its own.
func TestFabricAfterARolledBackAddNOCReadsItsOwnEvent(t *testing.T) {
	t.Parallel()
	db := openDB(t, filepath.Join(t.TempDir(), "node.db"))
	n := newNode(t, minimalConfig(db))
	if err := n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The ACL write fails AddNOC after its fabric row, and its own rollback
	// is refused as well: the row stays for the fail-safe's end.
	for _, stmt := range []string{
		`CREATE TRIGGER refuse_acl BEFORE INSERT ON matter_acl_entries BEGIN SELECT RAISE(ABORT, 'test: acl refused'); END`,
		`CREATE TRIGGER refuse_removal BEFORE DELETE ON matter_fabrics BEGIN SELECT RAISE(ABORT, 'test: removal refused'); END`,
	} {
		if _, err := db.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	c := bridgetest.Dial(t, n.Bridge().LocalAddr(), commissionerOptions())
	if _, err := c.Commission(t.Context()); err == nil {
		t.Fatal("Commission succeeded although the store refused the ACL")
	}
	for _, trigger := range []string{"refuse_acl", "refuse_removal"} {
		if _, err := db.ExecContext(t.Context(), `DROP TRIGGER `+trigger); err != nil {
			t.Fatal(err)
		}
	}
	node.RollBackCredentials(t.Context(), n, 0)
	r := &reusedIndex{n: n, db: db, fi: 1}
	if _, taken := n.Bridge().EventLog().AppendRecord(im.EventRecord{Cluster: acldef.ClusterID, EventID: acldef.EventAccessControlEntryChanged, Fabric: r.fi, HasFabric: true}); taken {
		t.Fatalf("precondition: the rolled-back index %d still takes events", r.fi)
	}
	r.next(t)
	r.readsItsOwnEntry(t)
}

// TestFabricEventsAfterARestart: a fabric that is still there after a restart
// has its events recorded.
func TestFabricEventsAfterARestart(t *testing.T) {
	t.Parallel()
	r := former(t, nil)
	if err := r.n.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.n = newNode(t, minimalConfig(r.db))
	if err := r.n.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := r.writeExtension(t.Context(), 0x17, 0x18); err != nil {
		t.Fatal(err)
	}
	if got := r.read(t, acldef.ClusterID, acldef.EventAccessControlExtensionChanged); len(got) != 1 {
		t.Errorf("%d events after the restart, want the one of the write", len(got))
	}
}

type approverFunc func(ctx context.Context, r core.CommissioningApprovalRequest) (bool, error)

func (f approverFunc) Approve(ctx context.Context, r core.CommissioningApprovalRequest) (bool, error) {
	return f(ctx, r)
}

type reverseCommissionerFunc func(ctx context.Context, rc core.ReverseCommissioning) error

func (f reverseCommissionerFunc) CommissionNode(ctx context.Context, rc core.ReverseCommissioning) error {
	return f(ctx, rc)
}
