// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package groups

import (
	"context"
	"errors"
	"testing"

	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// refusingStore refuses the calls named in refuse.
type refusingStore struct {
	*memStore
	refuse string
}

var errRefused = errors.New("store: refused")

func (s *refusingStore) check(call string) error {
	if s.refuse == call {
		return errRefused
	}
	return nil
}

func (s *refusingStore) UpsertGroupTableEntry(ctx context.Context, e store.GroupTableEntry) error {
	return errors.Join(s.check("write table"), unless(s.refuse == "write table", func() error { return s.memStore.UpsertGroupTableEntry(ctx, e) }))
}

func (s *refusingStore) RemoveGroupTableEntry(ctx context.Context, f datatype.FabricIndex, g datatype.GroupID) error {
	return errors.Join(s.check("remove table"), unless(s.refuse == "remove table", func() error { return s.memStore.RemoveGroupTableEntry(ctx, f, g) }))
}

func (s *refusingStore) UpsertGroupcastGroup(ctx context.Context, g store.GroupcastGroup) error {
	return errors.Join(s.check("write props"), unless(s.refuse == "write props", func() error { return s.memStore.UpsertGroupcastGroup(ctx, g) }))
}

func (s *refusingStore) RemoveGroupcastGroup(ctx context.Context, f datatype.FabricIndex, g datatype.GroupID) error {
	return errors.Join(s.check("remove props"), unless(s.refuse == "remove props", func() error { return s.memStore.RemoveGroupcastGroup(ctx, f, g) }))
}

func (s *refusingStore) RemoveGroup(ctx context.Context, f datatype.FabricIndex, g datatype.GroupID) error {
	return errors.Join(s.check("remove group"), unless(s.refuse == "remove group", func() error { return s.memStore.RemoveGroup(ctx, f, g) }))
}

func unless(skip bool, fn func() error) error {
	if skip {
		return nil
	}
	return fn()
}

// TestMutationsAnnounceWhatTheyApplied holds, for each change of the group
// state, who is told: nobody of a change the store refused, and of what was
// applied before a refusal the observers it concerns, with the store free
// again for them.
func TestMutationsAnnounceWhatTheyApplied(t *testing.T) {
	t.Parallel()
	const fabric, group = datatype.FabricIndex(1), datatype.GroupID(0x0101)
	ctx := context.Background()
	policy := defaultMcastAddrPolicy ^ 1
	join := func(m *Manager) error { return m.AddEndpointForGroup(ctx, fabric, group, 3, nil) }
	leave := func(m *Manager) error {
		_, err := m.RemoveEndpoint(ctx, fabric, 3, group, false)
		return err
	}
	setProps := func(m *Manager) error {
		return m.UpdateGroupProperties(ctx, fabric, group, func(p *GroupProperties) { p.McastAddrPolicy = policy })
	}
	dropProps := func(m *Manager) error { return m.RemoveGroupProperties(ctx, fabric, group) }

	type told struct{ memberships, tables, groupcast int }
	for name, tc := range map[string]struct {
		before []func(*Manager) error
		do     func(*Manager) error
		refuse string
		want   told
	}{
		"join a new group":                  {do: join, want: told{1, 1, 1}},
		"join a new group, refused":         {do: join, refuse: "write table"},
		"join again":                        {before: []func(*Manager) error{join}, do: join, want: told{0, 1, 1}},
		"leave":                             {before: []func(*Manager) error{join}, do: leave, want: told{1, 1, 1}},
		"leave, refused":                    {before: []func(*Manager) error{join}, do: leave, refuse: "remove table"},
		"leave with properties":             {before: []func(*Manager) error{join, setProps}, do: leave, want: told{1, 1, 1}},
		"leave with properties, refused":    {before: []func(*Manager) error{join, setProps}, do: leave, refuse: "remove group"},
		"leave a group it is not in":        {do: leave},
		"set a policy":                      {before: []func(*Manager) error{join}, do: setProps, want: told{1, 0, 1}},
		"set a policy without members":      {do: setProps, want: told{0, 0, 1}},
		"set a policy, refused":             {before: []func(*Manager) error{join}, do: setProps, refuse: "write props"},
		"set the same policy":               {before: []func(*Manager) error{setProps}, do: setProps},
		"drop the properties":               {before: []func(*Manager) error{join, setProps}, do: dropProps, want: told{1, 0, 1}},
		"drop the properties, refused":      {before: []func(*Manager) error{join, setProps}, do: dropProps, refuse: "remove props"},
		"drop properties there are none of": {before: []func(*Manager) error{join}, do: dropProps},
		"reload":                            {do: func(m *Manager) error { return m.Reload(ctx, fabric) }, want: told{0, 0, 1}},
		"a fabric the store does not have":  {do: func(m *Manager) error { return m.AddEndpointForGroup(ctx, 9, group, 3, nil) }},
		"properties of a fabric it has not got": {do: func(m *Manager) error {
			return m.UpdateGroupProperties(ctx, 9, group, func(p *GroupProperties) { p.McastAddrPolicy = policy })
		}},
	} {
		_, mem := newTestManager(t)
		st := &refusingStore{memStore: mem}
		m, err := NewManager(st, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, step := range tc.before {
			if err := step(m); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		var got told
		free := func() {
			if !m.storeMu.TryLock() {
				t.Errorf("%s: an observer runs while the store is held", name)
				return
			}
			m.storeMu.Unlock()
		}
		m.OnMembershipChanged(func() { free(); got.memberships++ })
		m.OnGroupTableChanged(func(datatype.FabricIndex) { free(); got.tables++ })
		m.OnGroupcastChanged(func(context.Context, datatype.FabricIndex) { free(); got.groupcast++ })
		st.refuse = tc.refuse
		if err := tc.do(m); errors.Is(err, errRefused) != (tc.refuse != "") {
			t.Errorf("%s: %v", name, err)
		}
		free()
		if got != tc.want {
			t.Errorf("%s: told %+v, want %+v", name, got, tc.want)
		}
	}
}
