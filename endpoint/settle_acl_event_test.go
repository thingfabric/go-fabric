// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package endpoint

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"thingfabric.dev/go-fabric/cluster/core"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/memstore"
)

// blockingEmitter holds up the first event until release is closed and counts them.
type blockingEmitter struct {
	release chan struct{}
	told    atomic.Int32
}

func (e *blockingEmitter) MatterEmitEvent(context.Context, datatype.EndpointNumber, datatype.ClusterID, datatype.EventID, any, contract.EventPriority) {
	if e.told.Load() == 0 {
		<-e.release
	}
	e.told.Add(1)
}

// TestAnACLWriteIsAnsweredAfterItsEvent: a peer's write of the Acl is not answered
// before the event that says who changed it, also while a hook holds up the event of
// another write; after [settleBound] it is answered without it, and the event follows.
func TestAnACLWriteIsAnsweredAfterItsEvent(t *testing.T) {
	t.Parallel()
	for name, freed := range map[string]time.Duration{"the hook is free in time": time.Second, "the hook blocks on": 10 * settleBound} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				st := memstore.New()
				fabric, err := st.AddFabric(t.Context(), store.FabricRecord{FabricID: 1, NodeID: 2, VendorID: 0xFFF1, RootPublicKey: make([]byte, 65)})
				if err != nil {
					t.Fatal(err)
				}
				srv, err := core.NewAccessControl(t.Context(), core.AccessControlConfig{Version: versiontest.Profile(), Store: st})
				if err != nil {
					t.Fatal(err)
				}
				em := &blockingEmitter{release: make(chan struct{})}
				srv.SetMatterEventEmitter(em)
				d := NewTopologyDispatcher(&Topology{Version: versiontest.Profile(), Endpoints: []*Endpoint{
					{Version: versiontest.Profile(), ID: 0},
					{Version: versiontest.Profile(), ID: 1, DeviceType: 0x0202, FriendlyName: "A", SourceKey: StringKey("a"), Source: deviceTypeSource{dt: 0x0202, servers: []contract.ClusterServer{srv}}},
				}})
				d.SetACLLister(UnenforcedACL{})
				write := func(node uint64) {
					peer := contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: fabric, NodeID: 1, FabricFiltered: true}
					path := im.ConcreteAttributePath{Endpoint: 1, Cluster: acldef.ClusterID, Attribute: acldef.AttrAcl, HasEndpoint: true, HasCluster: true, HasAttribute: true}
					res := d.Write(contract.WithSubject(t.Context(), peer), peer, path, im.AttributeValue{Value: []acldef.AccessControlEntryStruct{{
						Privilege: 5, AuthMode: 2, Subjects: spec.ValueOf([]uint64{node}), Targets: spec.NullOf[[]acldef.AccessControlTargetStruct](), FabricIndex: fabric,
					}}})
					if len(res) != 1 || res[0].Status != contract.StatusSuccess {
						t.Errorf("the write: %+v", res)
					}
				}
				go write(0x11)
				synctest.Wait()
				time.AfterFunc(freed, func() { close(em.release) })
				start := time.Now()
				write(0x22)
				waited, told := time.Since(start), em.told.Load()
				if want := min(freed, settleBound); waited != want || (freed < settleBound) != (told == 2) {
					t.Errorf("answered after %v with %d events told, want %v", waited, told, want)
				}
				<-em.release
				synctest.Wait()
				if em.told.Load() != 2 {
					t.Errorf("%d events told in the end, want both writes'", em.told.Load())
				}
			})
		})
	}
}
