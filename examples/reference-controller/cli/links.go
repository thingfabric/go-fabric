// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"flag"
	"fmt"
	"slices"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/controller/link"
	"thingfabric.dev/go-fabric/datatype"
)

// linkTarget is the target of --to, <node>/<endpoint>[/<Cluster>]: without a
// cluster the binding names none and the grant is endpoint-wide
// (link.Target.AllClusters). The node need not be paired any more.
func (s *stack) linkTarget(to string) (link.Target, error) {
	parts := strings.Split(to, "/")
	if len(parts) < 2 || len(parts) > 3 {
		return link.Target{}, fmt.Errorf("--to %q: want <node>/<endpoint>[/<Cluster>]", to)
	}
	id, err := parseNodeID(parts[0])
	if err != nil {
		if _, id, err = s.node(parts[0]); err != nil {
			return link.Target{}, err
		}
	}
	ep, err := parseU16(parts[1])
	if err != nil {
		return link.Target{}, fmt.Errorf("--to endpoint %q", parts[1])
	}
	t := link.Target{Endpoint: link.Endpoint{Node: id, Endpoint: datatype.EndpointNumber(ep)}, AllClusters: true}
	if len(parts) == 3 {
		cid, _, err := lookupCluster(parts[2])
		if err != nil {
			return link.Target{}, err
		}
		t.Clusters, t.AllClusters = []datatype.ClusterID{cid}, false
	}
	return t, nil
}

func nodeArg(id datatype.NodeID) string { return fmt.Sprintf("0x%X", uint64(id)) }

// linkStep prints what the user can do something about: a node that sleeps.
func (e *env) linkStep(s link.Step) {
	until := ""
	if !s.Deadline.IsZero() {
		until = " until " + s.Deadline.Format(time.TimeOnly)
	}
	switch s.Kind {
	case link.StepAwaitWake:
		e.printf("node %d is asleep: press a button on it (waiting%s)\n", s.Node, until)
	case link.StepSleepyNode:
		e.printf("node %d sleeps between messages: it may answer late (trying%s)\n", s.Node, until)
	default:
	}
}

// cmdUnbind removes one link through the controller's link operation
// (link.Operator.Remove): the Binding entry on the source, then the grants on
// the target nothing needs any more. The target may be a node that left the
// fabric.
func cmdUnbind(e *env, args []string) error {
	var to string
	pos, err := parseArgs(e, "unbind", args, func(fs *flag.FlagSet) {
		fs.StringVar(&to, "to", "", "the target: <node>/<endpoint>[/<Cluster>]")
	})
	if err != nil {
		return err
	}
	if err := wantArgs("unbind", pos, 2, 2); err != nil {
		return err
	}
	if to == "" {
		return fmt.Errorf("usage: %s", commands["unbind"].usage)
	}
	ep, err := parseU16(pos[1])
	if err != nil {
		return fmt.Errorf("endpoint %q", pos[1])
	}
	return withStack(e, func(s *stack) error {
		_, src, err := s.node(pos[0])
		if err != nil {
			return err
		}
		t, err := s.linkTarget(to)
		if err != nil {
			return err
		}
		l := link.Link{Source: link.Endpoint{Node: src, Endpoint: datatype.EndpointNumber(ep)}, Target: t.Endpoint}
		if !t.AllClusters {
			l.Cluster = &t.Clusters[0]
		}
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		res, err := s.ctl.Links().Remove(ctx, link.Removal{Links: []link.Link{l}}, e.linkStep)
		if err != nil {
			return err
		}
		for _, id := range res.UnknownTargets {
			e.printf("node %d is not paired: a grant for node %d may still stand on it\n", id, src)
		}
		if !res.Binding && len(res.ACL) == 0 {
			e.printf("no such link\n")
			return nil
		}
		e.printf("removed: binding %v, %d grant(s) on %d node(s)\n", res.Binding, len(res.Removed), len(res.ACL))
		return nil
	})
}

// cmdLinks lists the links of every paired node, and the grants nothing
// needs. It reads the nodes; --cached takes the controller's images of them
// instead and sends nothing, so that a change since the last contact is not
// in it.
func cmdLinks(e *env, args []string) error {
	var cached bool
	pos, err := parseArgs(e, "links", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&cached, "cached", false, "list from the stored images, without reading the nodes")
	})
	if err != nil {
		return err
	}
	if err := wantArgs("links", pos, 0, 0); err != nil {
		return err
	}
	return withStack(e, func(s *stack) error {
		links := s.ctl.Links()
		st := links.Image()
		if !cached {
			var all []datatype.NodeID
			for id, n := range st.Nodes {
				if !n.Unknown {
					all = append(all, id)
				}
			}
			slices.Sort(all)
			ctx, cancel := e.timeoutCtx()
			defer cancel()
			if st, err = links.Read(ctx, link.Query{Bindings: all, ACLs: all}, e.linkStep); err != nil {
				return err
			}
		}
		for _, f := range link.Evaluate(st) {
			from, to, cluster := f.Link.Source.Node, f.Link.Target, f.Link.Cluster
			source := fmt.Sprintf("node %d endpoint %d", from, f.Link.Source.Endpoint)
			switch f.Kind {
			case link.Skipped:
				e.printf("%-15s %s: a binding without a node\n", f.Kind, source)
				continue
			case link.Orphan, link.SubjectUnknown, link.SubjectUnread:
				source, to, cluster = fmt.Sprintf("node %d", f.Grant.Subject), f.Grant.Target, f.Grant.Cluster
			default:
			}
			name := "every cluster"
			if cluster != nil {
				name = clusterName(*cluster)
			}
			e.printf("%-15s %s -> node %d endpoint %d %s\n", f.Kind, source, to.Node, to.Endpoint, name)
		}
		return nil
	})
}
