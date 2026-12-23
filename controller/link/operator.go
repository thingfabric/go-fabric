// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// DefaultRollbackTimeout bounds a failed apply's rollback when
// [Config].RollbackTimeout is zero.
const DefaultRollbackTimeout = 30 * time.Second

// Config configures an [Operator].
type Config struct {
	// Nodes finds the client node of a node id; nil, or false, is
	// [ErrUnknownNode].
	Nodes func(datatype.NodeID) (*client.Node, bool)
	// RollbackTimeout bounds the rollback of a failed apply — the source's
	// re-read and restore, the withdrawal of the grants it added — which
	// runs on the apply's context with its cancellation removed, so a
	// cancelled apply still withdraws what it wrote. Zero is
	// [DefaultRollbackTimeout].
	RollbackTimeout time.Duration
	// Clock is the clock RollbackTimeout runs on, the one of the nodes'
	// controller; nil is the system clock.
	Clock clock.Clock
}

// Operator reads, applies and removes links on the nodes [Config].Nodes
// finds. It keeps no state between calls and is safe for concurrent use;
// two applies on the same lists are ordered by the devices' DataVersion,
// the later one failing with [ErrStalePlan] or DATA_VERSION_MISMATCH.
type Operator struct {
	nodes    func(datatype.NodeID) (*client.Node, bool)
	rollback time.Duration
	clk      clock.Clock
	// awaits reports a node a write waits for ([StepAwaitWake]); the
	// tests replace it (export_test.go).
	awaits func(datatype.NodeID, *client.Node) bool
	// beforeWrite runs inside a write's read-modify-write, after the
	// recompute and before the write goes out; nil outside the tests.
	beforeWrite func(Stage, datatype.NodeID)
	// beforeRestore runs inside the restore's read-modify-write, after
	// the read; nil outside the tests.
	beforeRestore func(datatype.NodeID)
}

// New is an [Operator] over cfg.
func New(cfg Config) *Operator {
	o := &Operator{nodes: cfg.Nodes, rollback: cfg.RollbackTimeout, clk: clock.Or(cfg.Clock), awaits: awaitsWake}
	if o.rollback <= 0 {
		o.rollback = DefaultRollbackTimeout
	}
	return o
}

// awaitsWake reports a sleeping LIT peer: a read or write to it is held
// until it checks in (client.WithICDAwaitTimeout bounds the hold). A peer
// that is not long-idle-time operating is sent to at once.
func awaitsWake(_ datatype.NodeID, n *client.Node) bool {
	icd := n.ICD()
	if icd == nil {
		return false
	}
	w := icd.Wakefulness()
	return w != nil && w.RequiresAwait() && !w.Awake()
}

// StepKind classifies a [Step].
type StepKind uint8

// The steps an apply reports, in the order they happen.
const (
	// StepAwaitWake: the next write waits for a sleeping node to wake.
	StepAwaitWake StepKind = iota + 1
	// StepWriteACL: a target node's ACL is read and written.
	StepWriteACL
	// StepWriteBinding: the source's Binding list is read and written.
	StepWriteBinding
	// StepRetry: the write is repeated once after DATA_VERSION_MISMATCH,
	// recomputed on a fresh read.
	StepRetry
	// StepRestoreBinding: after a failed Binding write the source's list
	// is read again and, when it changed, written back.
	StepRestoreBinding
	// StepWithdraw: the grants the apply added on a node are withdrawn.
	StepWithdraw
)

func (k StepKind) String() string {
	switch k {
	case StepAwaitWake:
		return "await wake"
	case StepWriteACL:
		return "write ACL"
	case StepWriteBinding:
		return "write Binding"
	case StepRetry:
		return "retry"
	case StepRestoreBinding:
		return "restore Binding"
	case StepWithdraw:
		return "withdraw grants"
	}
	return "unknown"
}

// Step is one step of an apply, on Node.
type Step struct {
	Kind StepKind
	Node datatype.NodeID
}

// Result is what a successful apply wrote: the target nodes whose ACL it
// wrote in write order, whether it wrote the source's Binding list, and
// how many writes it repeated after DATA_VERSION_MISMATCH.
type Result struct {
	ACL     []datatype.NodeID
	Binding bool
	Retries int
}

func (o *Operator) node(id datatype.NodeID) (*client.Node, error) {
	if o.nodes != nil {
		if n, ok := o.nodes(id); ok && n != nil {
			return n, nil
		}
	}
	return nil, &Refusal{Node: id, Err: ErrUnknownNode}
}

// Read reads the [State] a plan for source is made from: the source
// node's Binding lists on every endpoint, and each target node's ACL with
// its limits, the accessing fabric's entries. A target that does not
// report a limit gets zero for it ([Limits]). A source endpoint without a
// Binding list, or a target without an ACL, is client.ErrNoList.
func (o *Operator) Read(ctx context.Context, source Endpoint, targets ...datatype.NodeID) (State, error) {
	src, err := o.node(source.Node)
	if err != nil {
		return State{}, err
	}
	s := State{Bindings: map[datatype.EndpointNumber][]bindingdef.TargetStruct{}, ACL: map[datatype.NodeID]NodeACL{}}
	rep, err := src.Read(ctx, client.ReadRequest{
		Attributes:           []client.AttributePath{{Cluster: bindingdef.ClusterID, Attribute: bindingdef.AttrBinding, HasCluster: true, HasAttribute: true}},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return State{}, err
	}
	for i := range rep.Attributes {
		a := &rep.Attributes[i]
		if a.Path.Cluster != bindingdef.ClusterID || a.Path.Attribute != bindingdef.AttrBinding {
			continue
		}
		list, err := decodeList[bindingdef.TargetStruct](a.Value)
		if err != nil {
			return State{}, fmt.Errorf("link: the Binding of node 0x%016X endpoint %d: %w", uint64(source.Node), a.Path.Endpoint, err)
		}
		s.Bindings[a.Path.Endpoint] = list
	}
	if _, ok := s.Bindings[source.Endpoint]; !ok {
		return State{}, fmt.Errorf("%w: no Binding list on node 0x%016X endpoint %d", client.ErrNoList, uint64(source.Node), source.Endpoint)
	}
	for _, id := range targets {
		if _, done := s.ACL[id]; done {
			continue
		}
		acl, err := o.readACL(ctx, id)
		if err != nil {
			return State{}, err
		}
		s.ACL[id] = acl
	}
	return s, nil
}

func (o *Operator) readACL(ctx context.Context, id datatype.NodeID) (NodeACL, error) {
	n, err := o.node(id)
	if err != nil {
		return NodeACL{}, err
	}
	attr := func(a datatype.AttributeID) client.AttributePath { return client.AttributeAt(0, acldef.ClusterID, a) }
	rep, err := n.Read(ctx, client.ReadRequest{
		Attributes: []client.AttributePath{
			attr(acldef.AttrAcl), attr(acldef.AttrSubjectsPerAccessControlEntry),
			attr(acldef.AttrTargetsPerAccessControlEntry), attr(acldef.AttrAccessControlEntriesPerFabric),
		},
		IncludeKnownVersions: true,
	})
	if err != nil {
		return NodeACL{}, err
	}
	v, ok := rep.Value(0, acldef.ClusterID, acldef.AttrAcl)
	if !ok {
		return NodeACL{}, fmt.Errorf("%w: no ACL on node 0x%016X", client.ErrNoList, uint64(id))
	}
	entries, err := decodeList[acldef.AccessControlEntryStruct](v)
	if err != nil {
		return NodeACL{}, fmt.Errorf("link: the ACL of node 0x%016X: %w", uint64(id), err)
	}
	st, _ := acldef.StateFrom(rep.Values(0, acldef.ClusterID))
	return NodeACL{Entries: entries, Limits: Limits{
		SubjectsPerEntry: st.SubjectsPerAccessControlEntry,
		TargetsPerEntry:  st.TargetsPerAccessControlEntry,
		EntriesPerFabric: st.AccessControlEntriesPerFabric,
	}}, nil
}

// decodeList decodes a list attribute's entries in their generated type.
func decodeList[T any, P interface {
	*T
	DecodeTLV(spec.Node) error
}](v spec.Node) ([]T, error) {
	if !v.El.IsContainer || v.El.Type != tlv.TypeArray {
		return nil, client.ErrNoList
	}
	out := make([]T, 0, len(v.Children))
	for i, c := range v.Children {
		e, err := spec.DecodeStruct[T, P](c)
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		out = append(out, e)
	}
	return out, nil
}

// Remove removes l: it reads the [State], plans the removal
// ([PlanRemoval]) and applies it — the Binding off the source first, then
// the grants no remaining binding needs.
func (o *Operator) Remove(ctx context.Context, l Link, progress func(Step)) (Result, error) {
	s, err := o.Read(ctx, l.Source, l.Target.Node)
	if err != nil {
		return Result{}, err
	}
	p, err := PlanRemoval(s, l)
	if err != nil {
		return Result{}, err
	}
	return o.Apply(ctx, p, progress)
}

// Apply writes p, reporting each step to progress (nil: none). A
// creation writes the grants on every target node first, in ascending
// node order, then the source's Binding list; a removal the reverse.
//
// Each write is a client.UpdateFabricScopedList: the list read fresh, the
// plan's diff recomputed on it and written only when it equals the
// plan's ([ErrStalePlan] otherwise), conditional on the read's
// DataVersion. A DATA_VERSION_MISMATCH repeats the write once, recomputed
// on a new read ([StepRetry]); a second fails. A RESOURCE_EXHAUSTED is
// [ErrBindingTableFull] on the source and [ErrACLFull] on a target. A
// write to a sleeping LIT node first reports [StepAwaitWake]; the wait is
// bounded by client.WithICDAwaitTimeout on ctx and ends with ctx.
//
// A creation that fails withdraws the grants it added, exactly its own
// diff, each only while its entry still has the operation's shape; when
// the Binding write failed after it went out, the source's list is read
// again first and, when it differs from the list before the write,
// written back. The rollback runs on ctx without its cancellation, for
// [Config].RollbackTimeout. A removal whose ACL write fails leaves the
// Binding removed. The failure is an [*ApplyError] naming what stands.
func (o *Operator) Apply(ctx context.Context, p Plan, progress func(Step)) (Result, error) {
	if progress == nil {
		progress = func(Step) {}
	}
	if p.removal {
		return o.applyRemoval(ctx, p, progress)
	}
	var res Result
	for i, np := range p.ACL {
		if sent, err := o.writeACL(ctx, p, np, progress, &res); err != nil {
			// The failed write is withdrawn only when it went out: one
			// refused before (a stale diff, a failed read) wrote nothing,
			// and the grants it names are someone else's.
			written := p.ACL[:i]
			if sent {
				written = p.ACL[:i+1]
			}
			return res, &ApplyError{Stage: StageACL, Node: np.Node, Err: err, Binding: BindingUnchanged, Grants: o.withdraw(ctx, p, written, progress)}
		}
		res.ACL = append(res.ACL, np.Node)
	}
	if len(p.AddedBindings) > 0 {
		outcome, err := o.writeBinding(ctx, p, progress, &res)
		if err != nil {
			return res, &ApplyError{Stage: StageBinding, Node: p.Source.Node, Err: err, Binding: outcome, Grants: o.withdraw(ctx, p, p.ACL, progress)}
		}
		res.Binding = true
	}
	return res, nil
}

func (o *Operator) applyRemoval(ctx context.Context, p Plan, progress func(Step)) (Result, error) {
	var res Result
	binding := BindingUnchanged
	if len(p.RemovedBindings) > 0 {
		outcome, err := o.writeBinding(ctx, p, progress, &res)
		if err != nil {
			return res, &ApplyError{Stage: StageBinding, Node: p.Source.Node, Err: err, Binding: outcome, Grants: removalOutcomes(p.ACL, nil)}
		}
		res.Binding, binding = true, BindingWritten
	}
	for i, np := range p.ACL {
		if _, err := o.writeACL(ctx, p, np, progress, &res); err != nil {
			return res, &ApplyError{Stage: StageACL, Node: np.Node, Err: err, Binding: binding, Grants: removalOutcomes(p.ACL[i:], err)}
		}
		res.ACL = append(res.ACL, np.Node)
	}
	return res, nil
}

// removalOutcomes are the grants of nodes a removal did not write: they
// stand.
func removalOutcomes(nodes []NodePlan, err error) []GrantOutcome {
	var out []GrantOutcome
	for i, np := range nodes {
		for _, g := range np.Removed {
			o := GrantOutcome{Grant: g, Stands: true}
			if i == 0 {
				o.Err = err
			}
			out = append(out, o)
		}
	}
	return out
}

func (o *Operator) await(id datatype.NodeID, n *client.Node, progress func(Step)) {
	if o.awaits(id, n) {
		progress(Step{Kind: StepAwaitWake, Node: id})
	}
}

// update is one write of a plan: UpdateFabricScopedList with recompute,
// repeated once after DATA_VERSION_MISMATCH. sent reports that the last
// attempt's write went out — the recompute passed — so a failure may have
// changed the list; a write refused with DATA_VERSION_MISMATCH changed
// nothing.
func update[T spec.Encodable, P interface {
	*T
	DecodeTLV(spec.Node) error
}](ctx context.Context, o *Operator, stage Stage, id datatype.NodeID, n *client.Node, path client.AttributePath, progress func(Step), res *Result, recompute func([]T) ([]T, error)) (sent bool, err error) {
	kind := StepWriteACL
	if stage == StageBinding {
		kind = StepWriteBinding
	}
	for attempt := 0; ; attempt++ {
		o.await(id, n, progress)
		progress(Step{Kind: kind, Node: id})
		sent = false
		err = client.UpdateFabricScopedList[T, P](ctx, n, path, func(fresh []T) ([]T, error) {
			out, err := recompute(fresh)
			if err != nil {
				return nil, err
			}
			if o.beforeWrite != nil {
				o.beforeWrite(stage, id)
			}
			sent = true
			return out, nil
		})
		if hasStatus(err, contract.StatusDataVersionMismatch) {
			sent = false
		}
		if attempt == 0 && hasStatus(err, contract.StatusDataVersionMismatch) {
			res.Retries++
			progress(Step{Kind: StepRetry, Node: id})
			continue
		}
		if hasStatus(err, contract.StatusResourceExhausted) {
			full := ErrACLFull
			if stage == StageBinding {
				full = ErrBindingTableFull
			}
			return sent, fmt.Errorf("%w: %w", full, err)
		}
		return sent, err
	}
}

func hasStatus(err error, status contract.Status) bool {
	se, ok := errors.AsType[*client.StatusError](err)
	return ok && se.Status == status
}

var aclPath = client.AttributeAt(0, acldef.ClusterID, acldef.AttrAcl)

func (o *Operator) writeACL(ctx context.Context, p Plan, np NodePlan, progress func(Step), res *Result) (bool, error) {
	n, err := o.node(np.Node)
	if err != nil {
		return false, err
	}
	in := p.intents[np.Node]
	return update[acldef.AccessControlEntryStruct](ctx, o, StageACL, np.Node, n, aclPath, progress, res, func(fresh []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		got, err := planNode(fresh, p.Source.Node, np.Node, in)
		if err != nil {
			return nil, err
		}
		if !slices.EqualFunc(got.Added, np.Added, sameGrant) || !slices.EqualFunc(got.Removed, np.Removed, sameGrant) {
			return nil, fmt.Errorf("%w: the ACL of node 0x%016X", ErrStalePlan, uint64(np.Node))
		}
		return got.Entries, nil
	})
}

func sameGrant(a, b Grant) bool {
	return a.Subject == b.Subject && a.Target == b.Target && eqPtr(a.Cluster, b.Cluster)
}

// writeBinding writes the source's Binding list and, when the write
// failed after it went out, restores the list as it was.
func (o *Operator) writeBinding(ctx context.Context, p Plan, progress func(Step), res *Result) (BindingOutcome, error) {
	n, err := o.node(p.Source.Node)
	if err != nil {
		return BindingUnchanged, err
	}
	path := client.AttributeAt(p.Source.Endpoint, bindingdef.ClusterID, bindingdef.AttrBinding)
	var pre []bindingdef.TargetStruct
	sent, err := update[bindingdef.TargetStruct](ctx, o, StageBinding, p.Source.Node, n, path, progress, res, func(fresh []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		var out, diff, planned []bindingdef.TargetStruct
		if p.removal {
			out, diff = removeBinding(fresh, p.link)
			planned = p.RemovedBindings
		} else {
			out, diff = ensureBindings(fresh, p.links)
			planned = p.AddedBindings
		}
		if !slices.EqualFunc(diff, planned, sameBinding) {
			return nil, fmt.Errorf("%w: the Binding of node 0x%016X endpoint %d", ErrStalePlan, uint64(p.Source.Node), p.Source.Endpoint)
		}
		pre = slices.Clone(fresh)
		return out, nil
	})
	switch {
	case err == nil:
		return BindingWritten, nil
	case !sent:
		return BindingUnchanged, err
	}
	return o.restoreBinding(ctx, p.Source.Node, n, path, pre, progress), err
}

// errUnchanged ends a rollback's read-modify-write that has nothing to
// write.
var errUnchanged = errors.New("link: unchanged")

func (o *Operator) rollbackContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return clock.WithTimeout(context.WithoutCancel(ctx), o.clk, o.rollback)
}

// restoreBinding reads the source's list again and writes pre back when
// it differs; a DATA_VERSION_MISMATCH repeats it once on a new read, as
// [Operator.withdrawOn] does.
func (o *Operator) restoreBinding(ctx context.Context, id datatype.NodeID, n *client.Node, path client.AttributePath, pre []bindingdef.TargetStruct, progress func(Step)) BindingOutcome {
	rctx, cancel := o.rollbackContext(ctx)
	defer cancel()
	read := false
	var err error
	for range 2 {
		o.await(id, n, progress)
		progress(Step{Kind: StepRestoreBinding, Node: id})
		err = client.UpdateFabricScopedList(rctx, n, path, func(fresh []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
			read = true
			if o.beforeRestore != nil {
				o.beforeRestore(id)
			}
			if slices.EqualFunc(fresh, pre, sameBinding) {
				return nil, errUnchanged
			}
			return pre, nil
		})
		if !hasStatus(err, contract.StatusDataVersionMismatch) {
			break
		}
	}
	switch {
	case errors.Is(err, errUnchanged):
		return BindingUnchanged
	case err == nil:
		return BindingRestored
	case read:
		return BindingPartial
	}
	return BindingUnknown
}

// withdraw takes the grants a creation added on the written nodes off
// again: on each node's fresh list, each added target out of the entries
// of the operation's shape for the source, an entry left without targets
// deleted.
func (o *Operator) withdraw(ctx context.Context, p Plan, written []NodePlan, progress func(Step)) []GrantOutcome {
	rctx, cancel := o.rollbackContext(ctx)
	defer cancel()
	var out []GrantOutcome
	for _, np := range written {
		if len(np.Added) == 0 {
			continue
		}
		stands := make([]bool, len(np.Added))
		n, err := o.node(np.Node)
		if err == nil {
			err = o.withdrawOn(rctx, p.Source.Node, np, n, stands, progress)
		}
		for i, g := range np.Added {
			if err != nil {
				out = append(out, GrantOutcome{Grant: g, Stands: true, Err: err})
				continue
			}
			out = append(out, GrantOutcome{Grant: g, Stands: stands[i]})
		}
	}
	return out
}

func (o *Operator) withdrawOn(ctx context.Context, source datatype.NodeID, np NodePlan, n *client.Node, stands []bool, progress func(Step)) error {
	var err error
	for range 2 {
		o.await(np.Node, n, progress)
		progress(Step{Kind: StepWithdraw, Node: np.Node})
		err = client.UpdateFabricScopedList(ctx, n, aclPath, func(fresh []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
			out := fresh
			changed := false
			for _, g := range np.Added {
				var c bool
				out, c = withoutTarget(out, source, pairOfGrant(g))
				changed = changed || c
			}
			for i, g := range np.Added {
				stands[i] = granted(out, source, pairOfGrant(g))
			}
			if !changed {
				return nil, errUnchanged
			}
			return out, nil
		})
		if errors.Is(err, errUnchanged) {
			return nil
		}
		if !hasStatus(err, contract.StatusDataVersionMismatch) {
			return err
		}
	}
	return err
}

func pairOfGrant(g Grant) pair {
	return pairOf(Link{Target: g.Target, Cluster: g.Cluster})
}

// granted reports an entry that names source among its subjects and
// holds exactly p's target, whatever its other fields.
func granted(entries []acldef.AccessControlEntryStruct, source datatype.NodeID, p pair) bool {
	for _, e := range entries {
		if e.Subjects.Null || !slices.Contains(e.Subjects.Value, uint64(source)) || e.Targets.Null {
			continue
		}
		if slices.ContainsFunc(e.Targets.Value, p.is) {
			return true
		}
	}
	return false
}
