// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	gcdef "thingfabric.dev/go-fabric/cluster/spec/groupcast"
	"thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/groups"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// groupKeySet is a key set of one epoch key, all bytes key, that has started.
func groupKeySet(id uint16, key byte) controller.GroupKeySet {
	return controller.GroupKeySet{GroupKeySetID: id, EpochKey0: bytes.Repeat([]byte{key}, 16), EpochStart0: 1}
}

// groupSends records the group datagrams a controller sends.
type groupSends struct {
	mu   sync.Mutex
	to   []net.IP
	data [][]byte
}

func (s *groupSends) SendMulticast(group net.IP, _ int, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.to, s.data = append(s.to, slices.Clone(group)), append(s.data, slices.Clone(payload))
	return nil
}

// last is the address of the last datagram and the group session id in its
// header (bytes 1 and 2), which the operational key decides.
func (s *groupSends) last(t *testing.T) (to net.IP, session [2]byte) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.to) == 0 {
		t.Fatal("nothing sent")
	}
	return s.to[len(s.to)-1], [2]byte(s.data[len(s.data)-1][1:3])
}

// TestGroupsAddress: a request goes to the address the group's policy names,
// its own without one, and the policy of the last Set counts for the next
// request; so does the key.
func TestGroupsAddress(t *testing.T) {
	t.Parallel()
	const group = 0x0101
	sends := &groupSends{}
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.GroupTransport = sends })
	ctx, g := t.Context(), c.Groups()
	own := groups.MulticastAddress(c.Fabric().FabricID, group)
	sessions := make([][2]byte, 0, 4)
	for i, step := range []struct {
		key    byte
		policy controller.GroupAddressPolicy
		want   net.IP
	}{
		{key: 1, want: own},
		{key: 1, policy: controller.GroupAddressIANA, want: groups.IANAGroupcastAddress},
		{key: 1, policy: controller.GroupAddressPerGroup, want: own},
		{key: 2, policy: controller.GroupAddressIANA, want: groups.IANAGroupcastAddress},
	} {
		if err := g.Set(ctx, controller.Group{ID: group, KeySet: groupKeySet(5, step.key), AddressPolicy: step.policy}); err != nil {
			t.Fatal(err)
		}
		if err := g.Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{}); err != nil {
			t.Fatal(err)
		}
		to, session := sends.last(t)
		if !to.Equal(step.want) {
			t.Errorf("step %d: sent to %s, want %s", i, to, step.want)
		}
		sessions = append(sessions, session)
	}
	if sessions[0] != sessions[1] || sessions[0] != sessions[2] || sessions[0] == sessions[3] {
		t.Errorf("group sessions %x, want the first three on one key and the last on another", sessions)
	}
	path := client.AttributePath{Cluster: bidef.ClusterID, Attribute: bidef.AttrNodeLabel, HasCluster: true, HasAttribute: true}
	if err := g.Write(ctx, group, path, spec.String("x"), controller.GroupRequestOptions{}); err != nil {
		t.Errorf("Write: %v", err)
	}
	if n := len(sends.to); n != 5 {
		t.Errorf("%d datagrams, want one per request", n)
	}
	path.HasEndpoint = true
	if err := g.Write(ctx, group, path, spec.String("x"), controller.GroupRequestOptions{}); !errors.Is(err, controller.ErrGroupInvalidOperation) {
		t.Errorf("Write to an endpoint: %v, want ErrGroupInvalidOperation", err)
	}
	if err := g.Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{Timed: true}); !errors.Is(err, controller.ErrGroupInvalidOperation) {
		t.Errorf("a timed Invoke: %v, want ErrGroupInvalidOperation", err)
	}
	if err := g.Invoke(ctx, 7, onoff.OnRequest{}, controller.GroupRequestOptions{}); !errors.Is(err, controller.ErrGroupNoKey) {
		t.Errorf("Invoke to an unknown group: %v, want ErrGroupNoKey", err)
	}
}

// TestGroupsSetRemoveList: List says what Set holds, also after a restart;
// Remove forgets key, address and mapping, and keeps a key set another group
// names; a Set to another key set lets the one before go.
func TestGroupsSetRemoveList(t *testing.T) {
	t.Parallel()
	site := fabrictest.NewSite(t, fabrictest.Options{})
	cfg := site.ControllerConfig(fabrictest.ControllerOptions{})
	sends := &groupSends{}
	cfg.GroupTransport = sends
	db := store.New(cfg.DB)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	var c *controller.Controller
	open := func() {
		t.Helper()
		if err := site.Run(ctx, func(ctx context.Context) (err error) { c, err = controller.New(ctx, cfg); return err }); err != nil {
			t.Fatal(err)
		}
	}
	open()
	t.Cleanup(func() { _ = site.Run(context.Background(), c.Close) })
	type held struct {
		id     datatype.GroupID
		keySet uint16
		key    byte
		policy controller.GroupAddressPolicy
	}
	want := func(when string, want []held, keySets ...uint16) {
		t.Helper()
		list, err := c.Groups().List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]held, 0, len(list))
		for _, g := range list {
			got = append(got, held{g.ID, g.KeySet.GroupKeySetID, g.KeySet.EpochKey0[0], g.AddressPolicy})
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %+v, want %+v", when, got, want)
		}
		stored, err := db.ListGroupKeySets(ctx, c.Fabric().FabricIndex)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]uint16, 0, len(stored))
		for _, ks := range stored {
			ids = append(ids, ks.GroupKeySetID)
		}
		if !slices.Equal(ids, keySets) {
			t.Errorf("%s: key sets %v stored, want %v", when, ids, keySets)
		}
	}
	set := func(h held) {
		t.Helper()
		if err := c.Groups().Set(ctx, controller.Group{ID: h.id, KeySet: groupKeySet(h.keySet, h.key), AddressPolicy: h.policy}); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(id datatype.GroupID) {
		t.Helper()
		if err := c.Groups().Remove(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	a, b := held{id: 9, keySet: 5, key: 1, policy: controller.GroupAddressIANA}, held{id: 2, keySet: 5, key: 1}
	want("at first", []held{})
	set(a)
	set(b)
	want("two groups on one key set", []held{b, a}, 5)

	if err := site.Run(ctx, c.Close); err != nil {
		t.Fatal(err)
	}
	open()
	want("after a restart", []held{b, a}, 5)
	if err := c.Groups().Invoke(ctx, a.id, onoff.OnRequest{}, controller.GroupRequestOptions{}); err != nil {
		t.Fatal(err)
	}
	if to, _ := sends.last(t); !to.Equal(groups.IANAGroupcastAddress) {
		t.Errorf("after a restart sent to %s, want %s", to, groups.IANAGroupcastAddress)
	}

	remove(a.id)
	want("one removed", []held{b}, 5)
	if err := c.Groups().Invoke(ctx, a.id, onoff.OnRequest{}, controller.GroupRequestOptions{}); !errors.Is(err, controller.ErrGroupNoKey) {
		t.Errorf("Invoke to a removed group: %v, want ErrGroupNoKey", err)
	}
	if rows, err := db.ListGroupcastGroups(ctx, c.Fabric().FabricIndex); err != nil || len(rows) != 0 {
		t.Errorf("properties after the removal: %v (%v), want none", rows, err)
	}
	remove(a.id) // no error
	b.keySet = 6
	set(b)
	want("another key set", []held{b}, 6)
	remove(b.id)
	want("none left", []held{})
}

// TestGroupsSetRefusal: what Set refuses writes nothing and leaves the group as
// it was.
func TestGroupsSetRefusal(t *testing.T) {
	t.Parallel()
	_, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.GroupTransport = &groupSends{} })
	ctx, g := t.Context(), c.Groups()
	if err := g.Set(ctx, controller.Group{ID: 1, KeySet: groupKeySet(5, 1)}); err != nil {
		t.Fatal(err)
	}
	short := groupKeySet(5, 2)
	short.EpochKey0 = short.EpochKey0[:15]
	epochs := func(start0, start1, start2 uint64) controller.GroupKeySet {
		ks := groupKeySet(5, 2)
		ks.EpochStart0 = start0
		if start1 != 0 {
			ks.EpochKey1, ks.EpochStart1 = ks.EpochKey0, start1
		}
		if start2 != 0 {
			ks.EpochKey2, ks.EpochStart2 = ks.EpochKey0, start2
		}
		return ks
	}
	for name, group := range map[string]controller.Group{
		"no group id":       {KeySet: groupKeySet(5, 2), AddressPolicy: controller.GroupAddressIANA},
		"the IPK's key set": {ID: 1, KeySet: groupKeySet(0, 2), AddressPolicy: controller.GroupAddressIANA},
		"a short epoch key": {ID: 1, KeySet: short, AddressPolicy: controller.GroupAddressIANA},
		"an unknown policy": {ID: 1, KeySet: groupKeySet(5, 2), AddressPolicy: 2},
	} {
		if err := g.Set(ctx, group); err == nil {
			t.Errorf("%s: no error", name)
		}
		list, err := g.List(ctx)
		if err != nil || len(list) != 1 || list[0].KeySet.EpochKey0[0] != 1 || list[0].AddressPolicy != controller.GroupAddressPerGroup {
			t.Errorf("%s: the groups are %+v (%v) afterwards", name, list, err)
		}
	}
	for name, ks := range map[string]controller.GroupKeySet{
		"a short epoch key":              short,
		"a start time 0":                 epochs(0, 0, 0),
		"a second epoch not after first": epochs(7, 7, 0),
		"a third epoch not after second": epochs(7, 9, 8),
		"a third epoch without a second": epochs(7, 0, 8),
	} {
		if err := g.Set(ctx, controller.Group{ID: 1, KeySet: ks, AddressPolicy: controller.GroupAddressIANA}); !errors.Is(err, controller.ErrGroupKeySet) {
			t.Errorf("%s: %v, want ErrGroupKeySet", name, err)
		}
		list, err := g.List(ctx)
		if err != nil || len(list) != 1 || list[0].KeySet.EpochKey0[0] != 1 || list[0].AddressPolicy != controller.GroupAddressPerGroup {
			t.Errorf("%s: the groups are %+v (%v) afterwards", name, list, err)
		}
	}
	for n, ks := range []controller.GroupKeySet{epochs(7, 0, 0), epochs(7, 8, 0), epochs(7, 8, 9)} {
		if err := g.Set(ctx, controller.Group{ID: 1, KeySet: ks}); err != nil {
			t.Errorf("%d ascending epochs: %v", n+1, err)
		}
		list, err := g.List(ctx)
		if err != nil || len(list) != 1 || list[0].KeySet.EpochStart0 != 7 || list[0].KeySet.EpochStart1 != ks.EpochStart1 || list[0].KeySet.EpochStart2 != ks.EpochStart2 {
			t.Errorf("%d ascending epochs: the groups are %+v (%v)", n+1, list, err)
		}
	}
	if err := g.Set(ctx, controller.Group{KeySet: groupKeySet(5, 1)}); !errors.Is(err, controller.ErrGroupInvalidID) {
		t.Errorf("group 0: %v, want ErrGroupInvalidID", err)
	}
	if err := g.Remove(ctx, 0); !errors.Is(err, controller.ErrGroupInvalidID) {
		t.Errorf("Remove of group 0: %v, want ErrGroupInvalidID", err)
	}
}

// TestGroupsBesideClose: Set, Remove and Invoke run beside each other and
// beside Close without a race or a deadlock. Run under -race.
func TestGroupsBesideClose(t *testing.T) {
	t.Parallel()
	site, _, c := siteController(t, fabrictest.Topology{}, func(cfg *controller.Config) { cfg.GroupTransport = &groupSends{} })
	g := c.Groups()
	var wg, running sync.WaitGroup
	for i := range 3 {
		running.Add(1)
		wg.Go(func() {
			first := sync.OnceFunc(running.Done)
			defer first()
			for {
				group := controller.Group{ID: 1, KeySet: groupKeySet(5, byte(i)), AddressPolicy: controller.GroupAddressPolicy(i % 2)}
				if err := g.Set(t.Context(), group); err != nil {
					if !errors.Is(err, controller.ErrClosed) {
						t.Errorf("Set: %v", err)
					}
					return
				}
				_ = g.Invoke(t.Context(), 1, onoff.OnRequest{}, controller.GroupRequestOptions{})
				if i == 0 {
					_ = g.Remove(t.Context(), 1)
				}
				first()
			}
		})
	}
	running.Wait()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := site.Run(ctx, c.Close); err != nil {
		t.Error(err)
	}
	wg.Wait()
}

// TestGroupsReachAMemberOnTheSharedAddress: a light that joined through
// Groupcast with the IanaAddr policy takes the controller's group command.
func TestGroupsReachAMemberOnTheSharedAddress(t *testing.T) {
	t.Parallel()
	const group = 0x0101
	light, err := device.NewOnOffLight(context.Background(), device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: endpoint.StringKey("light"), Name: "light"})
	if err != nil {
		t.Fatal(err)
	}
	site, dev, c, n := sitePair(t, fabrictest.Topology{Bridged: []node.Endpoint{light}}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	ep, ok := light.EndpointNumber()
	if !ok {
		t.Fatal("the light has no endpoint number")
	}
	keySet := groupKeySet(5, 1)
	if err := site.Run(ctx, func(ctx context.Context) error {
		_, err := n.Invoke(ctx, 0, gcdef.JoinGroupRequest{
			GroupId: group, Endpoints: []datatype.EndpointNumber{ep}, KeySetId: keySet.GroupKeySetID, Key: new(keySet.EpochKey0),
			UseAuxiliaryAcl: new(true), McastAddrPolicy: new(gcdef.MulticastAddrPolicyIanaAddr),
		}, client.InvokeOptions{})
		return err
	}); err != nil {
		t.Fatalf("JoinGroup: %v", err)
	}
	if err := site.Eventually(ctx, "the light on the shared address", func() bool { return site.Net().Members(groups.IANAGroupcastAddress) == 1 }); err != nil {
		t.Fatal(err)
	}
	if err := c.Groups().Set(ctx, controller.Group{ID: group, KeySet: keySet, AddressPolicy: controller.GroupAddressIANA}); err != nil {
		t.Fatal(err)
	}
	if err := c.Groups().Invoke(ctx, group, onoff.OnRequest{}, controller.GroupRequestOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := site.Eventually(ctx, "the light on", func() bool {
		v, err := dev.Node().ReadAttribute(ctx, ep, onoff.ClusterID, onoff.AttrOnOff)
		return err == nil && v.Value == true
	}); err != nil {
		t.Fatal(err)
	}
}
