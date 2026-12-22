// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package device

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	groupsdef "thingfabric.dev/go-fabric/cluster/spec/groups"
	lcdef "thingfabric.dev/go-fabric/cluster/spec/levelcontrol"
	onoffdef "thingfabric.dev/go-fabric/cluster/spec/onoff"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
)

// TestSettingsOfEachStatement holds what each kind of statement about a
// cluster counts as: whether it names the cluster ([settings.names]), opts
// into it alone ([onlyOptIn]), supplies the host's server alone
// ([onlyHostServer]), states anything at all ([declaredAt]), and is allowed
// for a cluster the type lists, one it does not and one the assembler
// mounts ([checkOptedClusters]).
func TestSettingsOfEachStatement(t *testing.T) {
	t.Parallel()
	attach := func(contract.ClusterServer) error { return nil }
	server := func(id datatype.ClusterID) contract.ClusterServer { return describedServer{id: id} }
	statements := []struct {
		name string
		make func(id datatype.ClusterID) clusterOption
		want string // names, only opt-in, only host server, declared at
	}{
		{"opt-in", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id}, mount: true}
		}, "names optIn declared"},
		{"features", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, HasFeatures: true}}
		}, "declared"},
		{"opt-in with features", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, HasFeatures: true, Features: 1}, mount: true}
		}, "names declared"},
		{"initial values", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Initial: map[datatype.AttributeID]any{0: true}}}
		}, "names declared"},
		{"no initial values", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Initial: map[datatype.AttributeID]any{}}}
		}, "names declared"},
		{"elements", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Elements: specserver.Selection{Commands: []datatype.CommandID{1}}}}
		}, "names declared"},
		{"no elements", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Elements: specserver.Selection{Commands: []datatype.CommandID{}}}}
		}, ""},
		{"host server", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Server: server(id)}}
		}, "names hostServer declared"},
		{"mounted host server", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Server: server(id)}, mount: true}
		}, "names declared"},
		{"hooks", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Attach: attach}}
		}, "declared"},
		{"transitions", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Transitions: true}}
		}, ""},
		{"ports", func(id datatype.ClusterID) clusterOption {
			return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Ports: struct{ Setting int }{1}}}
		}, ""},
	}
	for _, st := range statements {
		s := newSettings()
		if err := s.declare(st.make(onoffdef.ClusterID)); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		var got []string
		for _, q := range []struct {
			name string
			is   bool
		}{
			{"names", s.names(onoffdef.ClusterID)},
			{"optIn", onlyOptIn(s, onoffdef.ClusterID)},
			{"hostServer", onlyHostServer(s, onoffdef.ClusterID)},
			{"declared", declaredAt(s, onoffdef.ClusterID)},
		} {
			if q.is {
				got = append(got, q.name)
			}
		}
		if strings.Join(got, " ") != st.want {
			t.Errorf("%s: %q, want %q", st.name, strings.Join(got, " "), st.want)
		}
		if s.names(lcdef.ClusterID) || declaredAt(s, lcdef.ClusterID) || onlyOptIn(s, lcdef.ClusterID) || onlyHostServer(s, lcdef.ClusterID) {
			t.Errorf("%s: a statement about OnOff states something about LevelControl", st.name)
		}
	}
}

// TestCheckOptedClusters holds the refusals of [checkOptedClusters] by
// statement and cluster: OnOff, which the type lists, LevelControl, which it
// does not, and Groups, which the assembler mounts.
func TestCheckOptedClusters(t *testing.T) {
	t.Parallel()
	typ := &Type{Name: "T", Servers: []ClusterRequirement{{ID: onoffdef.ClusterID, Name: "OnOff"}, {ID: groupsdef.ClusterID, Name: "Groups"}}}
	optIn := func(id datatype.ClusterID) clusterOption {
		return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id}, mount: true}
	}
	host := func(id datatype.ClusterID) clusterOption {
		return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Server: describedServer{id: id}}}
	}
	features := func(id datatype.ClusterID) clusterOption {
		return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, HasFeatures: true}}
	}
	initial := func(id datatype.ClusterID) clusterOption {
		return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Initial: map[datatype.AttributeID]any{0: true}}}
	}
	elements := func(id datatype.ClusterID, f uint32) clusterOption {
		return clusterOption{decl: specserver.ClusterDeclaration{Cluster: id, Elements: specserver.Selection{Features: f, Attributes: []datatype.AttributeID{0}}}}
	}
	for _, c := range []struct {
		name  string
		decls []clusterOption
		want  string // a part of the refusal, "" for none
	}{
		{"opt-in, listed", []clusterOption{optIn(onoffdef.ClusterID)}, ""},
		{"opt-in, not listed", []clusterOption{optIn(lcdef.ClusterID)}, "no server cluster requirement"},
		{"opt-in, the assembler's", []clusterOption{optIn(groupsdef.ClusterID)}, ""},
		{"initial, the assembler's", []clusterOption{optIn(groupsdef.ClusterID), initial(groupsdef.ClusterID)}, "the endpoint assembler mounts"},
		{"host server, the assembler's", []clusterOption{host(groupsdef.ClusterID)}, "the endpoint assembler mounts"},
		{"features alone, not listed", []clusterOption{features(lcdef.ClusterID)}, ""},
		{"initial, not listed", []clusterOption{initial(lcdef.ClusterID)}, "no server cluster requirement"},
		{"host server, not listed", []clusterOption{host(lcdef.ClusterID)}, ""},
		{"host server and features", []clusterOption{host(onoffdef.ClusterID), features(onoffdef.ClusterID)}, "Features for cluster 0x0006"},
		{"host server and elements", []clusterOption{host(onoffdef.ClusterID), elements(onoffdef.ClusterID, 0)}, "elements for cluster 0x0006"},
		{"host server and initial", []clusterOption{host(onoffdef.ClusterID), initial(onoffdef.ClusterID)}, "Initial for cluster 0x0006"},
		{"elements with features", []clusterOption{elements(onoffdef.ClusterID, 1)}, "state features"},
	} {
		s := newSettings()
		for _, d := range c.decls {
			if err := s.declare(d); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		err := checkOptedClusters(typ, s)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && (!errors.Is(err, ErrConfiguration) || !strings.Contains(fmt.Sprint(err), c.want)):
			t.Errorf("%s: %v, want a refusal with %q", c.name, err, c.want)
		}
	}
}

// describedServer is a host's server that only names its cluster.
type describedServer struct{ id datatype.ClusterID }

func (d describedServer) MatterDescribe() contract.ClusterDescription {
	return contract.ClusterDescription{ID: d.id}
}

func (describedServer) MatterRead(context.Context, datatype.AttributeID) (any, bool) {
	return nil, false
}

func (describedServer) MatterWrite(context.Context, datatype.AttributeID, any) ([]datatype.AttributeID, error) {
	return nil, nil
}

func (describedServer) MatterInvoke(context.Context, datatype.CommandID, any) (any, error) {
	return nil, nil
}
