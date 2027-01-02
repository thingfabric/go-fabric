// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"time"

	"thingfabric.dev/go-fabric/bridge"
	"thingfabric.dev/go-fabric/clock"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	bindingdef "thingfabric.dev/go-fabric/cluster/spec/binding"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/endpoint"
	"thingfabric.dev/go-fabric/schema"
	"thingfabric.dev/go-fabric/store"
)

// The settings keys the node keeps its state under. They are the
// reference daemon's (examples/reference-bridge/persist.go:72-78 at b4ea1f96^,
// wiring.go:950-987 at b4ea1f96^), so a database the daemon wrote keeps its labels,
// configuration versions, scene tables and counters under the facade.
const (
	rootNodeLabelKey              = "basic_information.node_label"
	rootLocationKey               = "basic_information.location"
	rootConfigVersionKey          = "basic_information.configuration_version"
	rootLocationCommissionedKey   = "basic_information.location_commissioned"
	endpointLabelKeyRoot          = "bridged_node_label."
	endpointConfigVersionKey      = "bridged_configuration_version."
	scenesKeyRoot                 = "scenes."
	bindingKeyRoot                = "binding."
	rebootCountSetting            = "gendiag.reboot_count"
	operationalTimeSetting        = "gendiag.operational_ms"
	legacyOperationalHoursSetting = "gendiag.operational_hours"
)

// keyedSettingRoots are the settings roots the node keeps a bridged
// endpoint's state under by its stable key, one key per endpoint: the root
// and the key's String(). [Aggregator.Forget] erases each of them for a
// forgotten key (nonVolatile.forget); the nonvolatile attribute values,
// one key per attribute, are erased beside them (nonVolatileCandidates),
// and what the store itself keeps by an endpoint's key by the store
// (store.EndpointRecords, held to the schema by its own test).
// A root added here is erased with the rest; one this package keeps
// without adding it fails TestKeyedSettingRootsAreForgotten.
var keyedSettingRoots = []string{
	endpointLabelKeyRoot,
	endpointConfigVersionKey,
	scenesKeyRoot,
	bindingKeyRoot,
	bridgedUserLabelKeyRoot,
	endpointSurfaceKey,
}

// keyedSettingKeys are the keys of every keyed setting root at
// endpointKeys.
func keyedSettingKeys(endpointKeys []string) []string {
	keys := make([]string, 0, len(keyedSettingRoots)*len(endpointKeys))
	for _, root := range keyedSettingRoots {
		for _, key := range endpointKeys {
			keys = append(keys, root+key)
		}
	}
	return keys
}

// persisted keeps the controller-written state of the node's endpoints in
// the store's settings table: a bridged endpoint's NodeLabel and
// ConfigurationVersion under its stable key, its scene table, and the
// root's NodeLabel, Location and ConfigurationVersion — the daemon's
// persistedLabels (persist.go:64-188 at b4ea1f96^). A stable key is persisted under
// its String(), the identity the assembler keys endpoint numbers by —
// an [endpoint.StringKey] under the string itself, so a database the
// daemon wrote reads back; a host's own key type under what it prints.
type persisted struct {
	st     Settings
	logger *slog.Logger
	// salt is the node's UniqueID rotation salt
	// ([Config].RotateUniqueIDs, drawn by [uniqueIDRotationSalt]); all
	// zero, the default, is no rotation.
	salt [16]byte
	// saveLater is [Node.saveLater]; nil in the state of a host's own, which
	// saves nothing through it ([NewEndpointState]).
	saveLater func(ctx context.Context, what string, err error, save func(ctx context.Context) error)
}

// EndpointState is the endpoint-level stack state the facade keeps for its
// own assembler, exported for a host that keeps it itself or assembles its
// endpoints itself ([Config].Snapshotter, issue #117): a bridged endpoint's
// scene table (under "scenes.<key>") and the NodeLabel a controller wrote
// (under "bridged_node_label.<key>"), each keyed by the endpoint's stable
// key's String(). It is the assembler's [endpoint.Persistence] — a change a
// controller causes is stored with the change, and a refused store answers
// FAILURE (the store-error rule of store/doc.go) — and the label's load: a
// host restores a label by setting its endpoint.Spec's NodeLabel from
// LoadNodeLabel before assembling, as the facade's [Aggregator] does.
type EndpointState interface {
	EndpointPersistence
	// LoadNodeLabel returns the label stored for key, "" for none.
	LoadNodeLabel(ctx context.Context, key device.SourceKey) (string, error)
}

// NewEndpointState returns the facade's [EndpointState] over st's settings
// table — the keys the node uses, so a host may build it before [New] (for
// the assembler its [Config].Snapshotter runs) over a store the node later opens. st
// must hold the store schema (store.Apply); a nil logger is
// slog.Default(). A refused save is logged and returned.
func NewEndpointState(st Settings, logger *slog.Logger) EndpointState {
	if logger == nil {
		logger = slog.Default()
	}
	return persisted{st: st, logger: logger}
}

// endpointState is the endpoint-level persistence the node's assembler
// and Aggregator use: EndpointState, else own.
func (c *Config) endpointState(own persisted) EndpointState {
	if c.EndpointState != nil {
		return c.EndpointState
	}
	return own
}

// keyString is the settings-key suffix of a stable key, false for nil.
func keyString(key device.SourceKey) (string, bool) {
	if key == nil {
		return "", false
	}
	return key.String(), true
}

// loadUint32 reads the version stored under key, 0 for none. The store's
// error is returned: a version read as 0 after a failed read would be
// served lower and stored lower at the next raise, against "a version
// never decreases". A value that does not decode is logged and read as
// none.
func (p persisted) loadUint32(ctx context.Context, key string) (uint32, error) {
	v, ok, err := p.st.GetSetting(ctx, store.Setting(key))
	if err != nil {
		return 0, fmt.Errorf("node: load %s: %w", key, err)
	}
	if !ok {
		return 0, nil
	}
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		p.logger.WarnContext(ctx, "config_version.restore", slog.String("key", key), slog.Any("err", err))
		return 0, nil
	}
	return uint32(n), nil
}

// configVersion returns the ConfigurationVersion persisted for a bridged
// endpoint, 0 for none, and the store's error (loadUint32).
func (p persisted) configVersion(ctx context.Context, key device.SourceKey) (uint32, error) {
	k, ok := keyString(key)
	if !ok {
		return 0, nil
	}
	return p.loadUint32(ctx, endpointConfigVersionKey+k)
}

// configVersionValues are the settings values of what
// bridge.IncreaseConfigurationVersion raised, by key.
func (p persisted) configVersionValues(topo *endpoint.Topology, v bridge.ConfigurationVersions) map[store.SettingKey]string {
	values := map[store.SettingKey]string{}
	if v.Node != 0 {
		values[store.Setting(rootConfigVersionKey)] = strconv.FormatUint(uint64(v.Node), 10)
	}
	for id, n := range v.Bridged {
		if ep := topo.FindByID(id); ep != nil {
			if k, ok := keyString(ep.SourceKey); ok {
				values[store.Setting(endpointConfigVersionKey+k)] = strconv.FormatUint(uint64(n), 10)
			}
		}
	}
	return values
}

// settingKeys are the names keys as the keys of settings whose values are
// not secrets: every key the node keeps of its own but the Rotating Device
// Identifier's unique id (node.go).
func settingKeys(keys []string) []store.SettingKey {
	out := make([]store.SettingKey, len(keys))
	for i, k := range keys {
		out[i] = store.Setting(k)
	}
	return out
}

// storeConfigVersions persists what bridge.IncreaseConfigurationVersion
// raised: a version never decreases, so it outlives a restart. Every
// version is written in one write, all or none; a refused write is
// returned.
func (p persisted) storeConfigVersions(ctx context.Context, topo *endpoint.Topology, v bridge.ConfigurationVersions) error {
	if err := p.st.SetSettings(ctx, p.configVersionValues(topo, v)); err != nil {
		return fmt.Errorf("node: persist configuration versions: %w", err)
	}
	return nil
}

// SaveNodeLabel implements [EndpointState]: the label under
// "bridged_node_label.<key>"; a refused write is logged and returned, so a
// controller's write answers FAILURE.
func (p persisted) SaveNodeLabel(ctx context.Context, key device.SourceKey, label string) error {
	k, ok := keyString(key)
	if !ok {
		return nil
	}
	if err := p.st.SetSetting(context.WithoutCancel(ctx), store.Setting(endpointLabelKeyRoot+k), label); err != nil {
		p.logger.WarnContext(ctx, "label.persist", slog.Any("err", err))
		return fmt.Errorf("node: persist the NodeLabel of %s: %w", k, err)
	}
	return nil
}

// LoadNodeLabel implements [EndpointState]: the label persisted for a
// bridged endpoint, "" for none.
func (p persisted) LoadNodeLabel(ctx context.Context, key device.SourceKey) (string, error) {
	k, ok := keyString(key)
	if !ok {
		return "", nil
	}
	label, _, err := p.st.GetSetting(ctx, store.Setting(endpointLabelKeyRoot+k))
	if err != nil {
		return "", fmt.Errorf("node: load the NodeLabel of %s: %w", k, err)
	}
	return label, nil
}

// restoreRoot applies the persisted root NodeLabel, Location and
// ConfigurationVersion and wires their persistence. A store that fails a
// read fails it, and New with it, as countBoot's does: the default served
// in the stored value's place would be stored over it at the next write
// — one write stores both labels — and a version read as 0 would go down.
func (p persisted) restoreRoot(ctx context.Context, b *BasicInformationServer) error {
	v, ok, err := p.st.GetSetting(ctx, store.Setting(rootNodeLabelKey))
	if err != nil {
		return fmt.Errorf("node: load %s: %w", rootNodeLabelKey, err)
	}
	if ok {
		_ = b.RestoreNodeLabel(v)
	}
	if v, ok, err = p.st.GetSetting(ctx, store.Setting(rootLocationKey)); err != nil {
		return fmt.Errorf("node: load %s: %w", rootLocationKey, err)
	}
	if ok {
		_ = b.RestoreLocation(v)
	}
	version, err := p.loadUint32(ctx, rootConfigVersionKey)
	if err != nil {
		return err
	}
	b.RestoreConfigurationVersion(version)
	// A store failure fails the write (mattercore.BasicInformation
	// SetOnPersistentWrite): the host's SetNodeLabel returns it, a
	// controller's write answers FAILURE. The store gets the write's
	// context with its cancellation (a port with a result): a host's SetNodeLabel
	// hands an entered one, which nothing cancels; a controller's write ends with
	// its request. Both keys go in one write (store.Settings.SetSettings): a refused
	// write leaves neither changed, so a label that answered FAILURE is not served
	// after a restart.
	b.SetOnPersistentWrite(func(ctx context.Context, nodeLabel, location string) error {
		err := p.st.SetSettings(ctx, map[store.SettingKey]string{store.Setting(rootNodeLabelKey): nodeLabel, store.Setting(rootLocationKey): location})
		if err != nil {
			p.logger.WarnContext(ctx, "label.persist", slog.Any("err", err))
		}
		return err
	})
	return nil
}

// locationCommissioned reports whether the store says that the node was
// commissioned since its Location was last its own (markLocation).
func (p persisted) locationCommissioned(ctx context.Context) (bool, error) {
	_, ok, err := p.st.GetSetting(ctx, store.Setting(rootLocationCommissionedKey))
	return ok, err
}

// markLocation stores that the node is commissioned, so that its Location goes
// with the last fabric. The mark is made with a fabric there and not at the
// removal of the last one: a node that loses power between the removal and the
// mark would keep the Location. A node without the mark has had no fabric, and
// keeps the Location a failed commissioning left.
func (p persisted) markLocation(ctx context.Context) {
	marked, err := p.locationCommissioned(ctx)
	if err == nil && !marked {
		err = p.st.SetSetting(ctx, store.Setting(rootLocationCommissionedKey), "1")
	}
	if err != nil {
		p.logger.WarnContext(ctx, "node.location.mark", slog.Any("err", err))
	}
}

// LoadScenes implements [EndpointState] (endpoint.Persistence): the table
// under "scenes.<key>", nil for none; a refused read is logged and
// returned, and the endpoint's table stays unloaded until a load succeeds.
func (p persisted) LoadScenes(ctx context.Context, key device.SourceKey) ([]byte, error) {
	k, ok := keyString(key)
	if !ok {
		return nil, nil
	}
	v, found, err := p.st.GetSetting(ctx, store.Setting(scenesKeyRoot+k))
	if err != nil {
		p.logger.WarnContext(ctx, "scenes.load", slog.Any("err", err))
		return nil, fmt.Errorf("node: load the scene table of %s: %w", k, err)
	}
	if !found {
		return nil, nil
	}
	return []byte(v), nil
}

// SaveScenes implements [EndpointState] (endpoint.Persistence): the table
// under "scenes.<key>"; a refused write is logged and returned, so a scene
// command answers FAILURE.
func (p persisted) SaveScenes(ctx context.Context, key device.SourceKey, table []byte) error {
	k, ok := keyString(key)
	if !ok {
		return nil
	}
	if err := p.st.SetSetting(context.WithoutCancel(ctx), store.Setting(scenesKeyRoot+k), string(table)); err != nil {
		p.logger.WarnContext(ctx, "scenes.persist", slog.Any("err", err))
		return fmt.Errorf("node: persist the scene table of %s: %w", k, err)
	}
	return nil
}

// uniqueID returns the BasicInformation UniqueID the store pinned on an
// earlier boot, or derives one, pins it and returns it — matter.js
// BasicInformationServer initialize (BasicInformationServer.ts:89-91):
// uniqueId is created once when the state holds none and persisted
// (quality N), so the attribute keeps its F quality across a config edit
// to the label the derivation reads. The key is the daemon's
// (store.SettingUniqueID). A boot with UniqueID rotation
// ([Config].RotateUniqueIDs) serves the derived value under its salt
// ([rotatedUniqueID]) and neither reads nor writes the store, so the value
// a boot without rotation pinned before is served again once rotation is
// off. A value the store refuses to pin is served and pinned later: the next
// start derives the same one from the same configuration.
func (p persisted) uniqueID(ctx context.Context, derive func() string) (string, error) {
	if p.salt != ([16]byte{}) {
		return rotatedUniqueID(p.salt, derive()), nil
	}
	stored, found, err := p.st.GetSetting(ctx, store.SettingUniqueID)
	if err != nil {
		return "", err
	}
	if found && stored != "" {
		return stored, nil
	}
	id := derive()
	pin := func(ctx context.Context) error { return p.st.SetSetting(ctx, store.SettingUniqueID, id) }
	if err := pin(ctx); err != nil {
		if p.saveLater == nil {
			return "", err
		}
		p.saveLater(ctx, "unique_id", err, pin)
	}
	return id, nil
}

// uniqueIDRotationSalt is the UniqueID rotation salt of a node: 16 fresh
// random bytes when rotate ([Config].RotateUniqueIDs), else all zero — no
// rotation. Each node draws its own, so two nodes in one process rotate
// independently.
func uniqueIDRotationSalt(rotate bool) [16]byte {
	var salt [16]byte
	if rotate {
		_, _ = rand.Read(salt[:]) // never fails: crypto/rand.Read crashes the program instead
	}
	return salt
}

// rotatedUniqueID is the UniqueID a boot under salt serves in place of the
// stable derived one: the first 16 bytes of SHA-256(hex(salt) ‖ "|" ‖
// derived), hex-encoded — 32 characters, the shape of
// mattercore.DeriveUniqueID, and another value for every salt.
func rotatedUniqueID(salt [16]byte, derived string) string {
	h := sha256.Sum256([]byte(hex.EncodeToString(salt[:]) + "|" + derived))
	return hex.EncodeToString(h[:16])
}

// countBoot returns this boot's RebootCount and persists it: 0 on the
// first boot of a database, one more on every boot after — matter.js
// GeneralDiagnosticsServer.ts initialize(), as the daemon's countBoot
// (wiring.go:954-976 at b4ea1f96^). unsaved is the store's refusal to keep the
// count, which is no reason to stay down: the boot counts all the same, and the
// caller has it saved later.
func countBoot(ctx context.Context, st Settings) (count uint16, unsaved, err error) {
	raw, ok, err := st.GetSetting(ctx, store.Setting(rebootCountSetting))
	if err != nil {
		return 0, nil, err
	}
	if ok {
		prev, perr := strconv.ParseUint(raw, 10, 16)
		if perr != nil {
			return 0, nil, fmt.Errorf("%s %q: %w", rebootCountSetting, raw, perr)
		}
		count = uint16(min(prev+1, math.MaxUint16))
	}
	return count, saveBoot(ctx, st, count), nil
}

// saveBoot stores this boot's RebootCount.
func saveBoot(ctx context.Context, st Settings, count uint16) error {
	return st.SetSetting(ctx, store.Setting(rebootCountSetting), strconv.FormatUint(uint64(count), 10))
}

// loadOperationalTime is the operational time earlier boots accumulated,
// in milliseconds, or in whole hours under the legacy key
// (wiring.go:989-1013 at b4ea1f96^).
func loadOperationalTime(ctx context.Context, st Settings) (time.Duration, error) {
	raw, ok, err := st.GetSetting(ctx, store.Setting(operationalTimeSetting))
	if err != nil {
		return 0, err
	}
	if ok {
		ms, err := strconv.ParseUint(raw, 10, 63)
		if err != nil || ms > uint64(math.MaxInt64/int64(time.Millisecond)) {
			return 0, fmt.Errorf("node: %s %q: not a millisecond count", operationalTimeSetting, raw)
		}
		return time.Duration(ms) * time.Millisecond, nil //nolint:gosec // bounded above
	}
	raw, ok, err = st.GetSetting(ctx, store.Setting(legacyOperationalHoursSetting))
	if err != nil || !ok {
		return 0, err
	}
	h, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("%s %q: %w", legacyOperationalHoursSetting, raw, err)
	}
	return time.Duration(min(h, uint64(math.MaxInt64/int64(time.Hour)))) * time.Hour, nil //nolint:gosec // bounded above
}

// storeOperationalTime persists the operational time in milliseconds.
func storeOperationalTime(ctx context.Context, st Settings, g *GeneralDiagnosticsServer) error {
	ms := g.TotalOperationalTime().Milliseconds()
	return st.SetSetting(ctx, store.Setting(operationalTimeSetting), strconv.FormatInt(ms, 10))
}

// keepOperationalTime persists the operational time at the times of schedule until
// ctx ends; Stop stores it once more.
func keepOperationalTime(ctx context.Context, clk Clock, st Settings, g *GeneralDiagnosticsServer, schedule clock.RetrySchedule, logger *slog.Logger) {
	waits := schedule.Intervals(func() float64 { return 0 })
	for {
		if wait, _ := waits.Next(); !clock.Sleep(clock.Or(clk), wait, ctx.Done()) {
			return
		}
		if err := storeOperationalTime(ctx, st, g); err != nil {
			logger.WarnContext(ctx, "gendiag.operational_hours.persist", slog.Any("err", err))
		}
	}
}

// bindingKey is the settings key an endpoint's Binding list is kept
// under: "binding." and the endpoint's stable key, as its NodeLabel and
// scene table are (keyString); an endpoint without one (the root, the
// Aggregator, a host topology's unkeyed endpoint) under "@" and its
// number, which is fixed for those.
func bindingKey(ep *endpoint.Endpoint) string {
	if k, ok := keyString(ep.SourceKey); ok {
		return bindingKeyRoot + k
	}
	return bindingKeyRoot + "@" + strconv.FormatUint(uint64(ep.ID), 10)
}

// storedBinding is one Binding entry as the store keeps it; an absent
// field is its zero.
type storedBinding struct {
	Node        datatype.NodeID         `json:"node,omitempty"`
	Group       datatype.GroupID        `json:"group,omitempty"`
	Endpoint    datatype.EndpointNumber `json:"endpoint,omitempty"`
	Cluster     datatype.ClusterID      `json:"cluster,omitempty"`
	FabricIndex datatype.FabricIndex    `json:"fabricIndex"`
	// NodePresent / EndpointPresent / ClusterPresent keep a target naming
	// node 0, endpoint 0, or cluster 0 or 0xFFFFFFFF; absent in a list
	// stored before they existed, which then reads as before.
	NodePresent     bool `json:"nodePresent,omitempty"`
	EndpointPresent bool `json:"endpointPresent,omitempty"`
	ClusterPresent  bool `json:"clusterPresent,omitempty"`
}

// storedClusterAbsent is the Cluster an earlier store wrote for an absent
// cluster; a stored entry carrying it without ClusterPresent reads as
// naming none.
const storedClusterAbsent datatype.ClusterID = 0xFFFFFFFF

// target is the stored entry in the generated form: a field whose presence
// flag is set is present; without the flag a zero Node, Group, Endpoint or
// Cluster, and a Cluster of storedClusterAbsent, is absent.
func (e storedBinding) target() bindingdef.TargetStruct {
	t := bindingdef.TargetStruct{FabricIndex: e.FabricIndex}
	if e.Node != 0 || e.NodePresent {
		t.Node = &e.Node
	}
	if e.Group != 0 {
		t.Group = &e.Group
	}
	if e.Endpoint != 0 || e.EndpointPresent {
		t.Endpoint = &e.Endpoint
	}
	if e.ClusterPresent || (e.Cluster != 0 && e.Cluster != storedClusterAbsent) {
		t.Cluster = &e.Cluster
	}
	return t
}

// storeBinding is the entry as the store keeps it ([storedBinding]).
func storeBinding(t bindingdef.TargetStruct) storedBinding {
	e := storedBinding{FabricIndex: t.FabricIndex}
	if t.Node != nil {
		e.Node, e.NodePresent = *t.Node, *t.Node == 0
	}
	if t.Group != nil {
		e.Group = *t.Group
	}
	if t.Endpoint != nil {
		e.Endpoint, e.EndpointPresent = *t.Endpoint, *t.Endpoint == 0
	}
	if t.Cluster != nil {
		e.Cluster, e.ClusterPresent = *t.Cluster, *t.Cluster == 0 || *t.Cluster == storedClusterAbsent
	}
	return e
}

// bindingConfig keeps the Binding list of the endpoint under key in the
// settings table — the Binding attribute is nonvolatile (quality N,
// matter.js packages/model/src/standard/elements/binding.element.ts:
// 21-25), persisted as UserLabel's list is (buildLabels).
func (p persisted) bindingConfig(ctx context.Context, version *schema.VersionProfile, key string) mattercore.BindingConfig {
	// The node's fabric list, the source AccessControl checks a write's
	// fabric against: the node's store.Port lists its fabrics. A settings
	// store without the list leaves Fabrics nil, the persisted Binding
	// refuses every request write (fail closed), and the log says why.
	fabrics, ok := p.st.(mattercore.FabricSource)
	if !ok {
		p.logger.WarnContext(ctx, "binding.no_fabric_source", slog.String("key", key),
			slog.String("reason", "the store lists no fabrics; request writes to this Binding are refused"))
	}
	return mattercore.BindingConfig{
		Version: version,
		Fabrics: fabrics,
		// Load and Save run under the context the Binding hands them: the
		// entered one of Persist, the change's without its cancellation.
		Load: func(ctx context.Context) ([]bindingdef.TargetStruct, error) {
			v, ok, err := p.st.GetSetting(ctx, store.Setting(key))
			if err != nil || !ok {
				return nil, err
			}
			var stored []storedBinding
			if err := json.Unmarshal([]byte(v), &stored); err != nil {
				// A list that does not decode restores nothing; the next
				// change overwrites it.
				p.logger.WarnContext(ctx, "binding.restore", slog.String("key", key), slog.Any("err", err))
				return nil, nil
			}
			out := make([]bindingdef.TargetStruct, 0, len(stored))
			for _, e := range stored {
				out = append(out, e.target())
			}
			return out, nil
		},
		Save: func(ctx context.Context, list []bindingdef.TargetStruct) error {
			stored := make([]storedBinding, 0, len(list))
			for _, e := range list {
				stored = append(stored, storeBinding(e))
			}
			b, err := json.Marshal(stored)
			if err == nil {
				err = p.st.SetSetting(ctx, store.Setting(key), string(b))
			}
			if err != nil {
				p.logger.WarnContext(ctx, "binding.persist", slog.String("key", key), slog.Any("err", err))
			}
			return err
		},
	}
}
