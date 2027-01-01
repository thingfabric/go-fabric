// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package node

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strconv"

	"thingfabric.dev/go-fabric/bridge"
	bidef "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/surface"
)

// The settings keys an endpoint's effective surface is kept under, next to
// its ConfigurationVersion: a bridged endpoint (and a part) under
// "bridged_surface_digest." and its stable key, as
// "bridged_configuration_version." keys the version; an endpoint without
// one (the Aggregator, a host topology's unkeyed endpoint) under "@" and
// its number, as [bindingKey] keys its Binding list; the root under its
// own key, as rootConfigVersionKey keys the root's version.
const (
	endpointSurfaceKey = "bridged_surface_digest."
	rootSurfaceKey     = "basic_information.surface_digest"
)

// matterVersionKey is the setting the node's Matter version is kept under,
// beside the root's ConfigurationVersion, as the patch the module serves of
// it ("1.6.1"). It is read for one thing: to notice at the next start that
// the version changed. Which version a node runs at is the host's
// ([Config].Surface).
const matterVersionKey = "basic_information.matter_version"

// maxChanged bounds the announced changes [Node.Surface] reports.
const maxChanged = 100

// storedSurface is what the store keeps for an endpoint: the digest of its
// effective surface and the surface itself (the endpoint alone, without
// its number), so a later change can be told as a [surface.Diff].
type storedSurface struct {
	Digest  string          `json:"digest"`
	Surface surface.Surface `json:"surface"`
}

// assembledEndpoint is one endpoint of the assembled topology with its key
// in the surface report, its settings key and its effective surface.
type assembledEndpoint struct {
	ep       *endpoint.Endpoint
	key      string
	storeKey string
	surface  surface.Endpoint
}

// surfaceKeys returns the endpoint's key in the surface report and the
// settings key its surface is persisted under: "" and [rootSurfaceKey]
// for the root, [AggregatorSurfaceKey] for the Aggregator, the rendered
// stable key otherwise — "@" and the number for an endpoint without one.
func surfaceKeys(ep *endpoint.Endpoint) (key, storeKey string) {
	switch {
	case ep.IsRoot():
		return "", rootSurfaceKey
	case ep.IsAggregator():
		return AggregatorSurfaceKey, endpointSurfaceKey + "@" + strconv.FormatUint(uint64(ep.ID), 10)
	}
	if k, ok := keyString(ep.SourceKey); ok && k != "" {
		return k, endpointSurfaceKey + k
	}
	at := "@" + strconv.FormatUint(uint64(ep.ID), 10)
	return at, endpointSurfaceKey + at
}

// assembledSurface reads every endpoint of topo as a controller's wildcard
// read of it returns: the servers the endpoint assembler mounts
// (endpoint.ClusterServers) through endpoint.SurfaceEndpoint — the one
// function the wire and the snapshot share — with the device types the
// endpoint's Descriptor lists, and its number.
func assembledSurface(topo *endpoint.Topology) []assembledEndpoint {
	out := make([]assembledEndpoint, 0, len(topo.Endpoints))
	for _, ep := range topo.Endpoints {
		if ep == nil {
			continue
		}
		key, storeKey := surfaceKeys(ep)
		s := endpoint.SurfaceEndpoint(topo.Version, key, endpoint.ClusterServers(ep))
		s.Number = ep.ID
		out = append(out, assembledEndpoint{ep: ep, key: key, storeKey: storeKey, surface: s})
	}
	return out
}

// loadSurface returns the surface persisted under storeKey: its digest —
// recomputed from the stored surface when that decodes, so a change of
// the canonical encoding is no change of the surface — and the surface;
// ok is false when none is persisted (or what is does not decode, which
// counts as none). A store that fails the read returns its error: the
// endpoint's surface is unknown, not absent.
func (p persisted) loadSurface(ctx context.Context, storeKey string) (digest [32]byte, before *surface.Endpoint, ok bool, err error) {
	v, found, err := p.st.GetSetting(ctx, store.Setting(storeKey))
	if err != nil {
		return digest, nil, false, err
	}
	if !found || v == "" {
		return digest, nil, false, nil
	}
	var st storedSurface
	if err := json.Unmarshal([]byte(v), &st); err != nil {
		p.logger.WarnContext(ctx, "surface.restore", slog.String("key", storeKey), slog.Any("err", err))
		return digest, nil, false, nil
	}
	if len(st.Surface.Endpoints) == 1 {
		ep := st.Surface.Endpoints[0]
		return ep.Digest(), &ep, true, nil
	}
	b, derr := hex.DecodeString(st.Digest)
	if derr != nil || len(b) != len(digest) {
		p.logger.WarnContext(ctx, "surface.restore", slog.String("key", storeKey), slog.String("value", st.Digest))
		return digest, nil, false, nil //nolint:nilerr // a stored digest that does not decode counts as none, as an undecodable surface does
	}
	copy(digest[:], b)
	return digest, nil, true, nil
}

// surfaceValue is ep (its number left out) and its digest as the settings
// value storeSurface writes.
func surfaceValue(ep surface.Endpoint) (string, error) {
	ep.Number = 0
	digest := ep.Digest()
	b, err := json.Marshal(storedSurface{Digest: hex.EncodeToString(digest[:]), Surface: surface.Surface{Endpoints: []surface.Endpoint{ep}}})
	return string(b), err
}

// storeSurface persists ep (its number left out) and its digest under
// storeKey; stored is false when the store refused it.
func (p persisted) storeSurface(ctx context.Context, storeKey string, ep surface.Endpoint) (stored bool) {
	v, err := surfaceValue(ep)
	if err == nil {
		err = p.st.SetSetting(ctx, store.Setting(storeKey), v)
	}
	if err != nil {
		p.logger.WarnContext(ctx, "surface.persist", slog.String("key", storeKey), slog.Any("err", err))
	}
	return err == nil
}

// owedSurfaces is what the store has not taken of the announcements of this
// run. A surface is announced once, whether or not the store takes it: until
// it does, the announced surface is the one the endpoint is compared with, and
// each later announcement repeats the write. It is kept in memory alone, so
// the next start compares with what the store holds and raises again for a
// surface it never took (notes/parity/by_design.md
// BD-Matter-SurfaceChange-AnnouncedOncePerRun). The zero value owes nothing.
type owedSurfaces struct {
	// surfaces are the refused surfaces by settings key.
	surfaces map[string]surface.Endpoint
	// versions are the settings keys of the ConfigurationVersions raised
	// with them. The values are read when the write is repeated: a version
	// may have been raised further since.
	versions map[store.SettingKey]bool
}

func (o *owedSurfaces) empty() bool { return len(o.surfaces) == 0 && len(o.versions) == 0 }

// owe records a refused surface.
func (o *owedSurfaces) owe(storeKey string, ep surface.Endpoint) {
	if o.surfaces == nil {
		o.surfaces = map[string]surface.Endpoint{}
	}
	o.surfaces[storeKey] = ep
}

// oweVersion records the settings key of a refused ConfigurationVersion.
func (o *owedSurfaces) oweVersion(key store.SettingKey) {
	if o.versions == nil {
		o.versions = map[store.SettingKey]bool{}
	}
	o.versions[key] = true
}

// served restricts what is owed to the endpoints of the assembly and
// returns the ConfigurationVersions owed, at the value each endpoint of topo
// serves now. An endpoint that left the topology owes nothing: added again it
// restores its version from the store, and is compared with it.
func (o *owedSurfaces) served(topo *endpoint.Topology, assembled []assembledEndpoint) map[store.SettingKey]string {
	present := make(map[string]bool, len(assembled))
	values := map[store.SettingKey]string{}
	for i := range assembled {
		e := &assembled[i]
		present[e.storeKey] = true
		var key store.SettingKey
		var version uint32
		if e.ep.IsRoot() {
			key = store.Setting(rootConfigVersionKey)
			version, _ = servedValue(topo.FindByID(0), bidef.ClusterID, bidef.AttrConfigurationVersion).(uint32)
		} else if k, ok := keyString(e.ep.SourceKey); ok {
			key, version = store.Setting(endpointConfigVersionKey+k), e.ep.ConfigurationVersion()
		}
		if version != 0 && o.versions[key] {
			values[key] = strconv.FormatUint(uint64(version), 10)
		}
	}
	maps.DeleteFunc(o.surfaces, func(k string, _ surface.Endpoint) bool { return !present[k] })
	maps.DeleteFunc(o.versions, func(k store.SettingKey, _ bool) bool { _, ok := values[k]; return !ok })
	return values
}

// loadAnnounced returns the surface the endpoint under storeKey was last
// announced with: the one the store refused in this run, else the persisted
// one ([persisted.loadSurface]).
func (n *Node) loadAnnounced(ctx context.Context, storeKey string) (digest [32]byte, before *surface.Endpoint, ok bool, err error) {
	if ep, owed := n.owed.surfaces[storeKey]; owed {
		return ep.Digest(), &ep, true, nil
	}
	return n.persisted.loadSurface(ctx, storeKey)
}

// persistAnnouncement writes values — the raised versions, what an earlier
// announcement of this run is owed of them, and the Matter version — and the
// surfaces, new and owed, as one write: a surface stored without its raised
// version would keep the next start from finding the change again, and the
// version served now would go back down after a restart. A refused write
// stores none of it and is owed; raised names the versions this announcement
// raised.
func (n *Node) persistAnnouncement(ctx context.Context, values, raised map[store.SettingKey]string, drifts []surfaceDrift) {
	for i := range drifts {
		n.owed.owe(drifts[i].storeKey, drifts[i].surface)
	}
	for k := range raised {
		n.owed.oweVersion(k)
	}
	for storeKey := range n.owed.surfaces {
		v, err := surfaceValue(n.owed.surfaces[storeKey])
		if err != nil {
			n.logger.WarnContext(ctx, "surface.persist", slog.String("key", storeKey), slog.Any("err", err))
			continue
		}
		values[store.Setting(storeKey)] = v
	}
	if err := n.persisted.st.SetSettings(ctx, values); err != nil {
		n.logger.WarnContext(ctx, "configuration_version.persist", slog.Any("err", err))
		return
	}
	n.owed = owedSurfaces{}
}

// forgetSurface drops the surface persisted for the bridged endpoint with
// the rendered key: a withheld endpoint serves nothing, and when it is
// served again its surface is a first assembly, not a change. Nothing is
// written when none is persisted.
func (p persisted) forgetSurface(ctx context.Context, key string) {
	storeKey := endpointSurfaceKey + key
	if v, found, err := p.st.GetSetting(ctx, store.Setting(storeKey)); err != nil || !found || v == "" {
		return
	}
	if err := p.st.SetSetting(ctx, store.Setting(storeKey), ""); err != nil {
		p.logger.WarnContext(ctx, "surface.persist", slog.String("key", storeKey), slog.Any("err", err))
	}
}

// matterVersion is the Matter version stored under [matterVersionKey]; ""
// when none is.
func (p persisted) matterVersion(ctx context.Context) (string, error) {
	v, _, err := p.st.GetSetting(ctx, store.Setting(matterVersionKey))
	return v, err
}

// versionChange compares the node's Matter version with the one the store
// keeps. The first start on a store records it and announces nothing — so
// does the first start of a store that a release without this record wrote:
// the jump to another version in that same update is not noticed. A store that
// fails the read leaves the question to the next announcement.
// changed says that the version is another than before: the revisions
// BasicInformation states are then others at once, so the announcement
// raises the root's ConfigurationVersion and stores the version with it.
func (n *Node) versionChange(ctx context.Context) (before string, changed bool) {
	now := string(n.version.Level())
	before, err := n.persisted.matterVersion(ctx)
	if err == nil && before == "" {
		err = n.persisted.st.SetSetting(ctx, store.Setting(matterVersionKey), now)
	}
	if err != nil {
		n.logger.WarnContext(ctx, "matter_version.persist", slog.Any("err", err))
		return "", false
	}
	return before, before != "" && before != now
}

// announceVersion adds the node's Matter version to the values an
// announcement of a changed version writes. root is the root's
// ConfigurationVersion the announcement raised, 0 for none. The version is
// raised for once a run: until the raise succeeded nothing is recorded, so
// the next announcement, or the next start, finds the change again; after it
// only the write is owed, and one that was refused is repeated with the
// ConfigurationVersion topo's root serves. The caller holds announceMu.
func (n *Node) announceVersion(ctx context.Context, topo *endpoint.Topology, before string, root uint32, values map[store.SettingKey]string) {
	now := string(n.version.Level())
	switch {
	case root == 0 && !n.versionRaised:
		return
	case root == 0:
		if v, ok := servedValue(topo.FindByID(0), bidef.ClusterID, bidef.AttrConfigurationVersion).(uint32); ok {
			values[store.Setting(rootConfigVersionKey)] = strconv.FormatUint(uint64(v), 10)
		}
	case !n.versionRaised:
		n.versionRaised = true
		n.logger.InfoContext(ctx, "matter version changed", slog.String("from", before), slog.String("to", now))
	}
	values[store.Setting(matterVersionKey)] = now
}

// raiseVersions raises, as one change, the ConfigurationVersion of the
// device of every drift and the root's, and returns the raised versions.
func (n *Node) raiseVersions(ctx context.Context, topo *endpoint.Topology, drifts []surfaceDrift) bridge.ConfigurationVersions {
	// The device of each changed bridged endpoint is raised — every
	// endpoint the host grouped under its DeviceKey, the endpoint alone
	// without one (one entry, addressed by the key).
	var raise []endpoint.DeviceKey
	for i := range drifts {
		if id, ok := configurationVersionCarrier(topo, drifts[i].ep); ok {
			if ep := topo.FindByID(id); ep != nil && !ep.DeviceKey.IsZero() && !slices.Contains(raise, ep.DeviceKey) {
				raise = append(raise, ep.DeviceKey)
			}
		}
	}
	versions, err := n.br.IncreaseNodeConfigurationVersionWith(ctx, func(c *bridge.ConfigurationChange) error {
		for _, d := range raise {
			if _, err := c.IncreaseConfigurationVersion(ctx, d); err != nil {
				n.logger.WarnContext(ctx, "surface.configuration_version", slog.Any("err", err))
			}
		}
		return nil
	})
	if err != nil {
		n.logger.WarnContext(ctx, "surface.configuration_version", slog.Any("err", err))
	}
	return versions
}

// ranWithoutSurfaces reports a store that a release without this record wrote
// (before v0.15.0): it holds a fabric and no surface of the root, which the
// first announcement after every start writes. Whether that release served the
// same cannot be told, and an unchanged ConfigurationVersion says that it did,
// so the announcement takes every surface for changed, once. Without a fabric nobody has read anything. A store
// that fails a read leaves the question to the next announcement.
func (n *Node) ranWithoutSurfaces(ctx context.Context) bool {
	if _, _, ok, err := n.loadAnnounced(ctx, rootSurfaceKey); ok || err != nil {
		return false
	}
	fabrics, err := n.st.ListFabrics(ctx)
	return err == nil && len(fabrics) > 0
}

// surfaceDrift is one endpoint whose effective surface differs from the
// one persisted for it, or is not known to be the same
// ([Node.ranWithoutSurfaces]); before is then zero.
type surfaceDrift struct {
	assembledEndpoint
	before  [32]byte
	after   [32]byte
	changes []surface.Change
}

// announceSurface compares every endpoint of the bridge's topology with
// the surface persisted for it and announces a change the way the
// standard provides (ADR 0030 decision 6): in one
// [bridge.Bridge.IncreaseNodeConfigurationVersionWith] change it raises
// the BridgedDeviceBasicInformation ConfigurationVersion of every bridged
// endpoint that changed — for a part, of the bridged endpoint it belongs
// to — and the root's BasicInformation ConfigurationVersion once, then
// bumps the DataVersion of a changed bridged endpoint's Descriptor and of
// every cluster the [surface.Diff] names, persists the raised versions and
// the new surfaces, and logs one "surface changed" record per endpoint. A
// change of the root's or the Aggregator's surface raises the root's
// version alone, and so does another Matter version than the store's last
// ([Node.versionChange]), with or without a changed surface. An endpoint
// without a persisted surface — its first assembly — is persisted without a
// raise, unless the store is of a release that kept none
// ([Node.ranWithoutSurfaces]); an unchanged one writes nothing. A change is announced once a run: when the store refuses the
// write, a later announcement repeats the write alone ([owedSurfaces]).
//
// matter.js provides the raise and leaves the "when" to the application
// (increaseConfigurationVersion,
// packages/node/src/behaviors/basic-information/BasicInformationServer.ts:132-138
// at 2fc8945be; its documentation :35-37). Its only production caller at the pin is the bridged node's
// coupled raise
// (packages/node/src/behaviors/bridged-device-basic-information/BridgedDeviceBasicInformationServer.ts:86);
// raising it on a surface change, or for another Matter version, is this
// module's own rule, ahead of matter.js.
func (n *Node) announceSurface(ctx context.Context) {
	topo := n.br.Topology()
	if topo == nil {
		return
	}
	n.announceMu.Lock()
	defer n.announceMu.Unlock()
	var drifts []surfaceDrift
	// The composition record's first assembly is judged against what the
	// run before persisted (diagreport_comp.go): the device types of each
	// endpoint with a persisted surface, and the root's version before
	// this announcement raises it.
	seed := n.compRec.startSeed(topo)
	assembled := assembledSurface(topo)
	owedVersions := n.owed.served(topo, assembled)
	repeat := !n.owed.empty()
	unknown := n.ranWithoutSurfaces(ctx)
	for _, e := range assembled {
		after := e.surface.Digest()
		before, prev, ok, err := n.loadAnnounced(ctx, e.storeKey)
		seed.add(uint16(e.ep.ID), &e.surface, prev, err == nil && ok)
		switch {
		case err != nil:
			// Neither a first assembly nor a known surface: nothing is
			// stored over it, and the next announcement compares again.
			n.logger.WarnContext(ctx, "surface.restore", slog.String("key", e.storeKey), slog.Any("err", err))
		case !ok && unknown:
			drifts = append(drifts, surfaceDrift{assembledEndpoint: e, after: after})
		case !ok:
			if !n.persisted.storeSurface(ctx, e.storeKey, e.surface) {
				n.owed.owe(e.storeKey, e.surface)
			}
		case before != after:
			d := surfaceDrift{assembledEndpoint: e, before: before, after: after}
			if prev != nil {
				prev.Key = e.key
				d.changes = surface.Diff(surface.Surface{Endpoints: []surface.Endpoint{*prev}}, surface.Surface{Endpoints: []surface.Endpoint{e.surface}})
			}
			drifts = append(drifts, d)
		}
	}
	versionBefore, versionChanged := n.versionChange(ctx)
	if len(drifts) == 0 && !versionChanged && !repeat {
		return
	}
	var versions bridge.ConfigurationVersions
	if len(drifts) > 0 || (versionChanged && !n.versionRaised) {
		versions = n.raiseVersions(ctx, topo, drifts)
	}
	raised := n.persisted.configVersionValues(topo, versions)
	values := owedVersions
	maps.Copy(values, raised)
	if versionChanged {
		n.announceVersion(ctx, topo, versionBefore, versions.Node, values)
	}
	n.persistAnnouncement(ctx, values, raised, drifts)
	at := n.cfg.Clock.Now()
	announced := make([]SurfaceChange, 0, len(drifts))
	for i := range drifts {
		d := &drifts[i]
		if !d.ep.IsRoot() && !d.ep.IsAggregator() {
			// The root's and the Aggregator's servers keep their own
			// DataVersion, which follows their content (a Descriptor's
			// lists); a bridged endpoint's lives on the endpoint.
			d.ep.BumpClusterDataVersion(descriptorClusterID)
			for _, id := range changedClusters(d.changes) {
				if id != descriptorClusterID {
					d.ep.BumpClusterDataVersion(id)
				}
			}
		}
		change := SurfaceChange{Endpoint: d.key, Before: d.before, After: d.after, Changes: d.changes, At: at}
		n.recordChange(change)
		announced = append(announced, change)
		n.logDrift(ctx, d)
	}
	// The observers run last, once every change is recorded and logged:
	// an observer that reads Node.Surface sees the whole announcement.
	// They run from deliverSurfaceChanges, which the caller runs once the
	// reassembly's locks are released: an observer may call back into
	// the Aggregator. Queued under announceMu, so the queue keeps the
	// announcement order.
	n.deliverMu.Lock()
	n.deliverQ = append(n.deliverQ, announced...)
	n.deliverMu.Unlock()
}

// logDrift logs an endpoint's announced surface change.
func (n *Node) logDrift(ctx context.Context, d *surfaceDrift) {
	lines := make([]string, 0, len(d.changes))
	for i := range d.changes {
		lines = append(lines, d.changes[i].String())
	}
	if d.before == ([32]byte{}) {
		lines = append(lines, "not known: an earlier release stored no surface to compare with")
	}
	n.logger.InfoContext(ctx, "surface changed",
		slog.String("key", d.key),
		slog.Int("endpoint", int(d.ep.ID)),
		slog.String("from", hex.EncodeToString(d.before[:])[:12]),
		slog.String("to", hex.EncodeToString(d.after[:])[:12]),
		slog.Any("changed", lines))
}

// deliverSurfaceChanges hands the queued surface changes to the
// OnSurfaceChanged observers, one change at a time in announcement order,
// with no node lock held. While one goroutine delivers, others only queue:
// their changes are taken by it once the observer it is in returned — so a
// change an observer causes is delivered after that observer, not inside
// it. Called after announceSurface with announceMu and the Aggregator's
// Aggregator.reassembling released.
//
// Mirrors matter.js packages/node/src/endpoint/properties/
// EndpointLifecycle.ts:272-296 at 2fc8945be: a change raised while one is
// being emitted is enqueued (#queuedUpdates, "if we're currently
// emitting, enqueue") and emitted by the running loop after the current
// emit returns.
func (n *Node) deliverSurfaceChanges() {
	n.deliverMu.Lock()
	if n.delivering {
		n.deliverMu.Unlock()
		return
	}
	n.delivering = true
	finished := false
	// An observer that ends its goroutine (runtime.Goexit) leaves the
	// queue to the next caller rather than to no one.
	defer func() {
		if !finished {
			n.deliverMu.Lock()
			n.delivering = false
			n.deliverMu.Unlock()
		}
	}()
	for len(n.deliverQ) > 0 {
		c := n.deliverQ[0]
		n.deliverQ = n.deliverQ[1:]
		n.deliverMu.Unlock()
		// Delivered by whichever goroutine drains the queue, possibly
		// not the one whose assembly made the change: the node's run
		// values, not a caller's.
		ctx := n.runValues()
		for _, o := range n.observerList() {
			if fn := o.OnSurfaceChanged; fn != nil {
				observe(n.logger, "surface_changed", func() { fn(ctx, c) })
			}
		}
		n.deliverMu.Lock()
	}
	// Found empty and released in one critical section: a change queued
	// after it finds no delivery running and is delivered by its caller.
	n.deliverQ = nil
	n.delivering = false
	finished = true
	n.deliverMu.Unlock()
}

// descriptorClusterID is the Descriptor cluster (descriptor.element.ts,
// 0x001D).
const descriptorClusterID datatype.ClusterID = 0x001D

// configurationVersionCarrier returns the number of the bridged endpoint
// whose BridgedDeviceBasicInformation announces a change of ep: ep itself,
// or for a part the bridged endpoint it belongs to; false for the root,
// the Aggregator and a part under either, whose change the root's
// BasicInformation announces.
func configurationVersionCarrier(topo *endpoint.Topology, ep *endpoint.Endpoint) (datatype.EndpointNumber, bool) {
	for range len(topo.Endpoints) {
		if ep == nil || ep.IsRoot() || ep.IsAggregator() {
			return 0, false
		}
		if !ep.Part {
			return ep.ID, true
		}
		ep = topo.FindByID(ep.ParentEndpointID)
	}
	return 0, false
}

// changedClusters are the ids of the clusters changes name, ascending and
// once each: a cluster added, removed or changed in its revision,
// FeatureMap or one of its lists. A device type change names none.
func changedClusters(changes []surface.Change) []datatype.ClusterID {
	var out []datatype.ClusterID
	for i := range changes {
		ch := &changes[i]
		if ch.Kind == surface.KindDeviceType || slices.Contains(out, ch.Cluster) {
			continue
		}
		out = append(out, ch.Cluster)
	}
	slices.Sort(out)
	return out
}

// recordChange keeps c for [Node.Surface], the last [maxChanged].
func (n *Node) recordChange(c SurfaceChange) {
	n.changedMu.Lock()
	defer n.changedMu.Unlock()
	n.changed = append(n.changed, c)
	if over := len(n.changed) - maxChanged; over > 0 {
		n.changed = slices.Delete(n.changed, 0, over)
	}
}

// announcedChanges returns a copy of the changes announced so far.
func (n *Node) announcedChanges() []SurfaceChange {
	n.changedMu.Lock()
	defer n.changedMu.Unlock()
	return SurfaceReport{Changed: n.changed}.Clone().Changed
}
