// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package link

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	acldef "thingfabric.dev/go-fabric/cluster/spec/accesscontrol"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
)

// DefaultRollbackTimeout bounds a failed apply's rollback when
// [Config].RollbackTimeout is zero.
const DefaultRollbackTimeout = 30 * time.Second

// Config configures an [Operator].
type Config struct {
	// Nodes finds the client node of a node id; nil, or false, is a node the
	// controller does not hold ([NodeState].Unknown).
	Nodes func(datatype.NodeID) (*client.Node, bool)
	// List names the nodes [Operator.Image] covers, each one Nodes finds;
	// nil is none.
	List func() []datatype.NodeID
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
// finds. It keeps no list between calls and is safe for concurrent use.
//
// One Operator runs one [Operator.Apply] or [Operator.Remove] at a time for a
// source node, the subjects of removed grants included: a second one waits
// until the first has ended, its rollback included, or until its own context
// ends, and reports it ([StepQueued]). A grant and the bindings that rest on
// it have the same source node, so neither operation can take a grant away
// that the other rests on. The wait may be as long as that of the first for a
// sleeping node. Operations of different sources run side by side; on one
// target they take turns for the read and write of its ACL alone. The
// progress function must not start another operation for the same source and
// wait for it.
//
// Nothing orders it with another Operator, another controller of the fabric
// or a write past the Operator. Such a change is met by the fresh read of
// every write, and by the device, which refuses a write to a list that
// changed after its read. What neither sees is a change of another list than
// the one written: a binding added on the source after the last look at its
// lists, and before its grant goes, stands without a grant until [Evaluate]
// reports it [Missing] and it is planned again. It is never a grant too many
// that is written.
type Operator struct {
	// sources orders the operations by the nodes whose Binding lists they rest
	// on, acls the read-modify-writes of each node's ACL. An operation takes
	// its sources first and then one ACL at a time.
	sources, acls nodeLocks
	nodes         func(datatype.NodeID) (*client.Node, bool)
	list          func() []datatype.NodeID
	rollback      time.Duration
	clk           clock.Clock
	// delivery tells what becomes of a request to a node; the tests replace
	// it (export_test.go).
	delivery func(context.Context, datatype.NodeID, *client.Node) client.Delivery
	// beforeWrite runs inside a write's read-modify-write, after the
	// recompute and before the write goes out; nil outside the tests.
	beforeWrite func(Stage, datatype.NodeID)
	// beforeRestore runs inside the restore's read-modify-write, after
	// the read; nil outside the tests.
	beforeRestore func(datatype.NodeID)
}

// New is an [Operator] over cfg.
func New(cfg Config) *Operator {
	o := &Operator{nodes: cfg.Nodes, list: cfg.List, rollback: cfg.RollbackTimeout, clk: clock.Or(cfg.Clock), delivery: deliveryOf}
	if o.rollback <= 0 {
		o.rollback = DefaultRollbackTimeout
	}
	return o
}

func deliveryOf(ctx context.Context, _ datatype.NodeID, n *client.Node) client.Delivery {
	return n.Delivery(ctx)
}

// StepKind classifies a [Step].
type StepKind uint8

// The steps a read or an apply reports.
const (
	// StepAwaitWake: the next request waits for a sleeping LIT node to wake.
	// Step.CheckIn is when the node is expected, Step.Deadline when the wait
	// gives up.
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
	// StepSleepyNode: the next request is sent at once to a node that sleeps
	// and may answer late. Nothing tells when it wakes; Step.Deadline is the
	// end of the attempt.
	StepSleepyNode
	// StepRead: a node's lists are read, for a [State] or for a check of an
	// apply.
	StepRead
	// StepQueued: another operation of the same Operator works with Step.Node
	// as its source, or on its ACL; this one goes on when that has ended.
	// Step.Deadline is the end of the wait: of the apply's context, or of the
	// time a rollback has. Zero when nothing bounds it.
	StepQueued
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
	case StepSleepyNode:
		return "sleepy node"
	case StepRead:
		return "read"
	case StepQueued:
		return "queued"
	}
	return "unknown"
}

// Step is one step of a read or an apply, on Node.
type Step struct {
	Kind StepKind
	Node datatype.NodeID
	// CheckIn is, for StepAwaitWake, when the node's next Check-In is due;
	// zero when none is, as when it is overdue.
	CheckIn time.Time
	// Deadline is, for StepAwaitWake, when the wait ends without the node;
	// for StepSleepyNode, about when the attempt is given up if the node does
	// not answer, computed from its session parameters (client.Delivery) and
	// not counting a wait behind the controller's other requests; it is not
	// when the node wakes. No later than the deadline of
	// the apply's context. Zero when nothing bounds it.
	Deadline time.Time
}

// Result is what an apply wrote. With an [*ApplyError] it is what was
// written before the failure.
type Result struct {
	// ACL are the target nodes whose ACL it wrote, in write order.
	ACL []datatype.NodeID
	// Binding is set when it wrote the source's Binding list.
	Binding bool
	// Removed are the grants a removal took away.
	Removed []Grant
	// UnknownTargets are the target nodes of removed links the controller
	// holds no node of ([Plan].UnknownTargets): a grant may stand there.
	UnknownTargets []datatype.NodeID
	// Retries is how many writes it repeated after DATA_VERSION_MISMATCH.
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

// Remove removes the links and grants of r: it reads what [Removal.Query]
// names, plans on it ([PlanRemoval]) and writes — the Bindings off the
// source first, then the grants nothing needs any more. A plan that is
// refused, and a read that fails, return their own error with nothing
// written.
func (o *Operator) Remove(ctx context.Context, r Removal, progress func(Step)) (Result, error) {
	progress = orNone(progress)
	release, _, err := o.sources.acquire(ctx, r.Query().Bindings, queued(ctx, progress))
	if err != nil {
		return Result{}, err
	}
	defer release()
	s, _, err := o.read(ctx, r.Query(), progress)
	if err != nil {
		return Result{}, err
	}
	p, err := PlanRemoval(s, r)
	if err != nil {
		return Result{}, err
	}
	return o.writeRemoval(ctx, p, progress)
}

// Apply writes p, reporting each step to progress (nil: none). A
// creation writes the grants on every target node first, in ascending
// node order, then the source's Binding list; a removal the reverse. An
// [Plan.Empty] plan does nothing.
//
// Before the first write Apply looks, on fresh reads, at the lists the plan
// rests on and would not look at again: for a creation those it finds as
// they should be and does not write; for a removal the ACLs and every Binding
// list of the grants' subjects, on which the whole plan is made again. What
// changed since is [ErrStalePlan] at [StageCheck], with nothing written, so a
// plan from the images ([Operator.Image]) is as safe to apply as one from
// [Operator.Read]. A removal looks once more at the source's lists right
// after it wrote its Binding, for which it may have waited long: a grant
// something needs by then stays, and the apply is stale at [StageACL].
//
// Each write is a client.UpdateFabricScopedList: the list read fresh, the
// plan's diff recomputed on it and written only when it equals the
// plan's ([ErrStalePlan] otherwise), conditional on the read's
// DataVersion. A DATA_VERSION_MISMATCH repeats the write once, recomputed
// on a new read ([StepRetry]); a second fails. A RESOURCE_EXHAUSTED is
// [ErrBindingTableFull] on the source and [ErrACLFull] on a target.
//
// A request to a sleeping LIT node first reports [StepAwaitWake]; the wait
// is bounded by client.WithICDAwaitTimeout on ctx and ends with ctx. One to
// another node that sleeps reports [StepSleepyNode].
//
// A creation that fails withdraws the grants it added, exactly its own
// diff, each only while its entry still has the operation's shape; when
// the Binding write failed after it went out, the source's list is read
// again first and, when it differs from the list before the write,
// written back, with what another client added to it since. A grant that a
// binding of someone else on that list needs is left standing. The rollback
// runs on ctx without its cancellation, for
// [Config].RollbackTimeout. A removal whose ACL write fails leaves the
// Binding removed; removing the same again finishes it. The failure is an
// [*ApplyError] naming what stands.
func (o *Operator) Apply(ctx context.Context, p Plan, progress func(Step)) (Result, error) {
	progress = orNone(progress)
	if p.Empty() {
		return Result{UnknownTargets: p.UnknownTargets}, nil
	}
	release, waited, err := o.sources.acquire(ctx, p.subjects(), queued(ctx, progress))
	if err != nil {
		return Result{}, &ApplyError{Stage: StageCheck, Node: waited, Err: err, Binding: BindingUnchanged, Grants: removalOutcomes(p.ACL, nil)}
	}
	defer release()
	if p.Removal() {
		again, node, err := o.replanRemoval(ctx, p, progress)
		if err != nil {
			return Result{}, &ApplyError{Stage: StageCheck, Node: node, Err: err, Binding: BindingUnchanged, Grants: removalOutcomes(p.ACL, nil)}
		}
		return o.writeRemoval(ctx, again, progress)
	}
	if node, err := o.checkUnwritten(ctx, p, progress); err != nil {
		return Result{}, &ApplyError{Stage: StageCheck, Node: node, Err: err, Binding: BindingUnchanged}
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
			return res, &ApplyError{Stage: StageACL, Node: np.Node, Err: err, Binding: BindingUnchanged, Grants: o.withdraw(ctx, written, nil, progress)}
		}
		res.ACL = append(res.ACL, np.Node)
	}
	if len(p.AddedBindings) > 0 {
		outcome, others, err := o.writeBinding(ctx, p, progress, &res)
		if err != nil {
			keep := func(node datatype.NodeID) []need {
				return neededBy(map[datatype.EndpointNumber][]bindingdef.TargetStruct{p.Source.Endpoint: others}, p.Source.Node, node)
			}
			return res, &ApplyError{Stage: StageBinding, Node: p.Source.Node, Err: err, Binding: outcome, Grants: o.withdraw(ctx, p.ACL, keep, progress)}
		}
		res.Binding = true
	}
	return res, nil
}

// checkUnwritten reads the lists a creation finds as they should be and
// does not write: a target's ACL that covers its links, and the source's list
// when it has every binding. One that no longer does is stale — a binding
// would be written without its grant, or a grant without its binding.
func (o *Operator) checkUnwritten(ctx context.Context, p Plan, progress func(Step)) (datatype.NodeID, error) {
	for _, node := range targetNodes(p.links) {
		if slices.ContainsFunc(p.ACL, func(np NodePlan) bool { return np.Node == node }) {
			continue
		}
		n, err := o.node(node)
		if err != nil {
			return node, err
		}
		acl, err := o.readACL(ctx, node, n, progress)
		if err != nil {
			return node, err
		}
		if in := p.intents[node]; slices.ContainsFunc(in.ensure, func(e need) bool { return !covered(acl.Entries, e.subject, e.pair) }) {
			return node, staleACL(node)
		}
	}
	if len(p.AddedBindings) > 0 {
		return 0, nil
	}
	n, err := o.node(p.Source.Node)
	if err != nil {
		return p.Source.Node, err
	}
	lists, _, err := o.readBindings(ctx, p.Source.Node, n, progress)
	if err != nil {
		return p.Source.Node, err
	}
	if _, added := ensureBindings(lists[p.Source.Endpoint], p.links); len(added) > 0 {
		return p.Source.Node, staleBinding(p.Source)
	}
	return 0, nil
}

func staleACL(node datatype.NodeID) error {
	return fmt.Errorf("%w: the ACL of node 0x%016X", ErrStalePlan, uint64(node))
}

func staleBinding(source Endpoint) error {
	return fmt.Errorf("%w: the Binding of node 0x%016X endpoint %d", ErrStalePlan, uint64(source.Node), source.Endpoint)
}

// replanRemoval makes the removal p again on a fresh read and returns the
// new plan, which has p's diff; another diff is stale. node is the one an
// error is about.
func (o *Operator) replanRemoval(ctx context.Context, p Plan, progress func(Step)) (again Plan, node datatype.NodeID, err error) {
	s, node, err := o.read(ctx, p.removal.Query(), progress)
	if err != nil {
		return Plan{}, node, err
	}
	again, err = PlanRemoval(s, *p.removal)
	if err != nil {
		if r, ok := errors.AsType[*Refusal](err); ok {
			node = r.Node
		} else {
			node = p.Source.Node
		}
		return Plan{}, node, err
	}
	if !slices.EqualFunc(again.RemovedBindings, p.RemovedBindings, sameBinding) {
		return Plan{}, p.Source.Node, staleBinding(p.Source)
	}
	for _, id := range slices.Concat(again.UnknownTargets, p.UnknownTargets) {
		if !slices.Contains(again.UnknownTargets, id) || !slices.Contains(p.UnknownTargets, id) {
			return Plan{}, id, fmt.Errorf("%w: whether the controller holds node 0x%016X", ErrStalePlan, uint64(id))
		}
	}
	for id := range p.intents {
		if !slices.EqualFunc(removedOn(again, id), removedOn(p, id), sameGrant) {
			return Plan{}, id, staleACL(id)
		}
	}
	return again, 0, nil
}

// removedOn are the grants p removes on node.
func removedOn(p Plan, node datatype.NodeID) []Grant {
	for _, np := range p.ACL {
		if np.Node == node {
			return np.Removed
		}
	}
	return nil
}

func (o *Operator) writeRemoval(ctx context.Context, p Plan, progress func(Step)) (Result, error) {
	res := Result{UnknownTargets: p.UnknownTargets}
	binding := BindingUnchanged
	if len(p.RemovedBindings) > 0 {
		outcome, _, err := o.writeBinding(ctx, p, progress, &res)
		if err != nil {
			return res, &ApplyError{Stage: StageBinding, Node: p.Source.Node, Err: err, Binding: outcome, Grants: removalOutcomes(p.ACL, nil)}
		}
		res.Binding, binding = true, BindingWritten
		if len(p.ACL) > 0 {
			var node datatype.NodeID
			if p, node, err = o.redrop(ctx, p, progress); err != nil {
				return res, &ApplyError{Stage: StageACL, Node: node, Err: err, Binding: binding, Grants: removalOutcomes(p.ACL, nil)}
			}
		}
	}
	for i, np := range p.ACL {
		if sent, err := o.writeACL(ctx, p, np, progress, &res); err != nil {
			grants := removalOutcomes(p.ACL[i:], err)
			if sent {
				o.confirm(ctx, np, grants[:len(np.Removed)], progress)
			}
			return res, &ApplyError{Stage: StageACL, Node: np.Node, Err: err, Binding: binding, Grants: grants}
		}
		res.ACL = append(res.ACL, np.Node)
		res.Removed = append(res.Removed, np.Removed...)
	}
	return res, nil
}

// redrop plans the drops of the removal p again on the Binding lists as they
// are after its Binding write, which may have waited long for the source: the
// source's, which is awake now, then those of the other grants' subjects.
// Another diff than p's is stale. It returns p, with what the ACL writes have
// to keep brought up to date.
func (o *Operator) redrop(ctx context.Context, p Plan, progress func(Step)) (Plan, datatype.NodeID, error) {
	after := State{Nodes: maps.Clone(p.after.Nodes)}
	for _, id := range p.subjects() {
		st := after.Nodes[id]
		if st.Unknown {
			continue
		}
		n, err := o.node(id)
		if err != nil {
			return p, id, err
		}
		if st.Bindings, st.UnreadBindings, err = o.readBindings(ctx, id, n, progress); err != nil {
			return p, id, err
		}
		after.Nodes[id] = st
	}
	intents := maps.Clone(p.intents)
	for _, id := range slices.Sorted(maps.Keys(p.intents)) {
		np, in, err := planDrop(after, p, id)
		if err != nil {
			return p, id, fmt.Errorf("%w: %w", staleACL(id), err)
		}
		if !slices.EqualFunc(np.Removed, removedOn(p, id), sameGrant) {
			return p, id, staleACL(id)
		}
		intents[id] = in
	}
	p.intents = intents
	return p, 0, nil
}

// confirm looks whether the grants of np, whose removal went out and
// failed, are gone; outcomes are theirs. A look that fails leaves them
// standing, as [ErrNotConfirmed].
func (o *Operator) confirm(ctx context.Context, np NodePlan, outcomes []GrantOutcome, progress func(Step)) {
	rctx, cancel := o.rollbackContext(ctx)
	defer cancel()
	n, err := o.node(np.Node)
	var acl NodeACL
	if err == nil {
		acl, err = o.readACL(rctx, np.Node, n, progress)
	}
	for i := range outcomes {
		g := &outcomes[i]
		if err != nil {
			g.Err = fmt.Errorf("%w: %w", ErrNotConfirmed, g.Err)
			continue
		}
		if g.Stands = granted(acl.Entries, g.Grant.Subject, needOf(g.Grant).pair); !g.Stands {
			g.Err = nil
		}
	}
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

// queued reports the wait for another operation on a node.
func queued(ctx context.Context, progress func(Step)) func(datatype.NodeID) {
	return func(id datatype.NodeID) {
		end, _ := ctx.Deadline()
		progress(Step{Kind: StepQueued, Node: id, Deadline: end})
	}
}

// await reports, before requests that follow each other on n, that they have
// to wait for it or may be answered late.
func (o *Operator) await(ctx context.Context, id datatype.NodeID, n *client.Node, requests int, progress func(Step)) {
	d := o.delivery(ctx, id, n)
	step := Step{Node: id}
	limit := d.Limit
	switch d.Kind {
	case client.DeliverHeld:
		step.Kind, step.CheckIn = StepAwaitWake, d.CheckIn
	case client.DeliverSleepy:
		step.Kind = StepSleepyNode
		limit *= time.Duration(requests)
	default:
		return
	}
	if limit > 0 {
		step.Deadline = o.clk.Now().Add(limit)
	}
	if end, ok := ctx.Deadline(); ok && (step.Deadline.IsZero() || end.Before(step.Deadline)) {
		step.Deadline = end
	}
	progress(step)
}

// updateRequests are the requests of one client.UpdateFabricScopedList: the
// read and the write.
const updateRequests = 2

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
		o.await(ctx, id, n, updateRequests, progress)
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
	release, _, err := o.acls.acquire(ctx, []datatype.NodeID{np.Node}, queued(ctx, progress))
	if err != nil {
		return false, err
	}
	defer release()
	in := p.intents[np.Node]
	return update[acldef.AccessControlEntryStruct](ctx, o, StageACL, np.Node, n, aclPath, progress, res, func(fresh []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
		got, err := planNode(fresh, np.Node, in)
		if err != nil {
			return nil, err
		}
		if !slices.EqualFunc(got.Added, np.Added, sameGrant) || !slices.EqualFunc(got.Removed, np.Removed, sameGrant) {
			return nil, staleACL(np.Node)
		}
		return got.Entries, nil
	})
}

func sameGrant(a, b Grant) bool {
	return a.Subject == b.Subject && a.Target == b.Target && eqPtr(a.Cluster, b.Cluster)
}

// writeBinding writes the source's Binding list and, when the write
// failed after it went out, restores the list as it was. others are, of a
// failed write, the bindings of someone else on the list as last read; nil
// when nothing was read. Of a write that did not go out that is the whole
// list: a binding of the plan's on it is another client's, for the plan's
// was never written. Of one that went out it is the list without the plan's.
func (o *Operator) writeBinding(ctx context.Context, p Plan, progress func(Step), res *Result) (outcome BindingOutcome, others []bindingdef.TargetStruct, err error) {
	n, err := o.node(p.Source.Node)
	if err != nil {
		return BindingUnchanged, nil, err
	}
	path := client.AttributeAt(p.Source.Endpoint, bindingdef.ClusterID, bindingdef.AttrBinding)
	var pre []bindingdef.TargetStruct
	sent, err := update[bindingdef.TargetStruct](ctx, o, StageBinding, p.Source.Node, n, path, progress, res, func(fresh []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
		others = fresh
		var out, diff, planned []bindingdef.TargetStruct
		if p.Removal() {
			out, diff = removeBindings(fresh, p.links)
			planned = p.RemovedBindings
		} else {
			out, diff = ensureBindings(fresh, p.links)
			planned = p.AddedBindings
		}
		if !slices.EqualFunc(diff, planned, sameBinding) {
			return nil, staleBinding(p.Source)
		}
		pre = slices.Clone(fresh)
		return out, nil
	})
	switch {
	case err == nil:
		return BindingWritten, nil, nil
	case !sent:
		return BindingUnchanged, others, err
	}
	r := &restore{pre: pre, own: slices.Concat(p.AddedBindings, p.RemovedBindings), list: pre}
	outcome = o.restoreBinding(ctx, p.Source.Node, n, path, r, progress)
	return outcome, r.list, err
}

// restore is what a source's Binding list goes back to after a failed write.
type restore struct {
	// pre is the list before the write, own the bindings the plan adds or
	// removes.
	pre, own []bindingdef.TargetStruct
	// list is pre with what the last read showed someone else to have added:
	// bindings of neither pre nor own.
	list []bindingdef.TargetStruct
}

func (r *restore) see(fresh []bindingdef.TargetStruct) {
	r.list = slices.Clone(r.pre)
	for _, b := range fresh {
		if !slices.ContainsFunc(slices.Concat(r.pre, r.own), func(have bindingdef.TargetStruct) bool { return sameBinding(have, b) }) {
			r.list = append(r.list, b)
		}
	}
}

// errUnchanged ends a rollback's read-modify-write that has nothing to
// write.
var errUnchanged = errors.New("link: unchanged")

func (o *Operator) rollbackContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return clock.WithTimeout(context.WithoutCancel(ctx), o.clk, o.rollback)
}

// restoreBinding reads the source's list again and writes r.list back when
// it differs: the list as it was, and what someone else added since. An
// entry someone else took away since is indistinguishable from one the
// failed write did not get to, and comes back. A DATA_VERSION_MISMATCH repeats it once on a new read, as
// [Operator.withdrawOn] does.
func (o *Operator) restoreBinding(ctx context.Context, id datatype.NodeID, n *client.Node, path client.AttributePath, r *restore, progress func(Step)) BindingOutcome {
	rctx, cancel := o.rollbackContext(ctx)
	defer cancel()
	read := false
	var err error
	for range 2 {
		o.await(rctx, id, n, updateRequests, progress)
		progress(Step{Kind: StepRestoreBinding, Node: id})
		err = client.UpdateFabricScopedList(rctx, n, path, func(fresh []bindingdef.TargetStruct) ([]bindingdef.TargetStruct, error) {
			read = true
			if o.beforeRestore != nil {
				o.beforeRestore(id)
			}
			r.see(fresh)
			if slices.EqualFunc(fresh, r.list, sameBinding) {
				return nil, errUnchanged
			}
			return r.list, nil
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
// of the operation's shape for its subject, an entry left without targets
// deleted. One that keep needs by node, a binding of someone else, stays, and
// says so ([ErrGrantNeeded]).
func (o *Operator) withdraw(ctx context.Context, written []NodePlan, keep func(node datatype.NodeID) []need, progress func(Step)) []GrantOutcome {
	rctx, cancel := o.rollbackContext(ctx)
	defer cancel()
	var out []GrantOutcome
	for _, np := range written {
		if len(np.Added) == 0 {
			continue
		}
		outcomes := make([]GrantOutcome, len(np.Added))
		var needs []need
		if keep != nil {
			needs = keep(np.Node)
		}
		n, err := o.node(np.Node)
		if err == nil {
			err = o.withdrawOn(rctx, np, n, needs, outcomes, progress)
		}
		for i, g := range np.Added {
			if err != nil {
				outcomes[i] = GrantOutcome{Stands: true, Err: err}
			}
			outcomes[i].Grant = g
		}
		out = append(out, outcomes...)
	}
	return out
}

func (o *Operator) withdrawOn(ctx context.Context, np NodePlan, n *client.Node, keep []need, outcomes []GrantOutcome, progress func(Step)) error {
	release, _, err := o.acls.acquire(ctx, []datatype.NodeID{np.Node}, queued(ctx, progress))
	if err != nil {
		return err
	}
	defer release()
	sent := false
	for range 2 {
		o.await(ctx, np.Node, n, updateRequests, progress)
		progress(Step{Kind: StepWithdraw, Node: np.Node})
		err = client.UpdateFabricScopedList(ctx, n, aclPath, func(fresh []acldef.AccessControlEntryStruct) ([]acldef.AccessControlEntryStruct, error) {
			out := fresh
			changed := false
			for i, g := range np.Added {
				outcomes[i] = GrantOutcome{}
				switch rest, d := dropOne(out, needOf(g), keep); d {
				case dropDone:
					out, changed = rest, true
				case dropNeeded:
					outcomes[i].Err = ErrGrantNeeded
				case dropAbsent:
				}
			}
			for i, g := range np.Added {
				outcomes[i].Stands = granted(out, g.Subject, needOf(g).pair)
			}
			if !changed {
				return nil, errUnchanged
			}
			sent = true
			return out, nil
		})
		if errors.Is(err, errUnchanged) {
			return nil
		}
		if !hasStatus(err, contract.StatusDataVersionMismatch) {
			break
		}
		sent = false
	}
	if _, answered := errors.AsType[*client.StatusError](err); err != nil && sent && !answered {
		return fmt.Errorf("%w: %w", ErrNotConfirmed, err)
	}
	return err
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
