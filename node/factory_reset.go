// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/endpoint/sqlitestore"
	"thingfabric.dev/go-fabric/internal/hostcall"
	"thingfabric.dev/go-fabric/store"
)

// FactoryReset returns the node to its factory state and stops it: every
// fabric is removed through the RemoveFabric fan-out ([Node.RemoveFabric]:
// the Leave event, the sessions and subscriptions, the CASE identity, the
// group state, the host's OnFabricRemoved), then the node stops, and what
// it persisted is erased — the credential store ([store.Eraser]: fabrics,
// ACL, group keys, resumption records, subscriptions, settings and
// counters, the pinned UniqueID and the Wi-Fi networks among them) and
// every endpoint record of [Config].Store.Endpoints, so the numbers they
// held are free. A node that is stopped already has its store erased; one
// whose [Store].Path the stop closed has the file reopened for the erase.
// The stores erased are the ones the node used: a [Store].Credentials or
// [Store].Endpoints override as it is, and the store New built on the file
// for the other. A SQLite file the node's stores are on is scrubbed after
// every delete ([store.Scrub]), so none of the erased bytes — endpoint
// records included — remain in it. A scrub that does not finish (another
// connection's reader blocks the checkpoint, a full disk fails the VACUUM)
// does not undo the reset: every other step completes, the fresh UniqueID
// included, and the error wraps [ErrScrubIncomplete] — the rows are
// gone, their bytes may remain in the file until a later [store.Scrub] of
// it succeeds. A [Store].Endpoints override is erased row by row and
// not scrubbed: when it keeps its records in a file of the host's own,
// scrubbing that file is the host's ([store.Scrub]).
//
// Before the store's own erase, a Wi-Fi driver that can ([contract.WiFiDisconnector])
// leaves the network the commissioning joined, so a node reached over that network
// alone is offline afterwards. The reset waits 10 s for it at most, and one that
// fails or takes longer undoes nothing: the error wraps [ErrWiFiNotLeft].
//
// A reset that began is finished, whatever cuts it short: before the first fabric
// goes the store is marked, the mark goes with the store's rows in the erase's one
// write, and a [New] on a marked store finishes the reset before it builds
// anything, or fails. So a node never comes back with part of what it held. A store
// that refuses the mark leaves the node as it was. matter.js erases without one
// (packages/node/src/node/ServerNode.ts:243-258 at 2fc8945be).
//
// A Go node is single-use — [Node.Stop] ends it, as [ErrStopped] says —
// so the reset does not bring the node back: the host comes back by
// building a new node on the same store and starting it if the old one
// ran, exactly as after a restart (fabrictest.Device.FactoryReset does).
// The new node starts uncommissioned, with a fresh random UniqueID pinned
// (unless UniqueID rotation is on) and a device-type validation that
// reports every endpoint again. A host's own
// [Config].EndpointState is the host's to erase.
//
// A reset whose stop does not complete — its context ends while a bridge
// Start or Stop the host runs holds the bridge's lifecycle, or while a call into
// the host's code does not return ([ErrStopIncomplete]) — erases and
// closes nothing and returns the stop's error: the fabrics are removed,
// the node keeps its store, and a later FactoryReset, or the next New on the
// store, finishes the reset.
//
// FactoryReset is serialised with Start and Stop: it waits for one in
// progress until ctx ends, and then returns an error wrapping ctx.Err()
// without resetting anything. Mirrors matter.js
// ServerNode.erase / eraseWithMutex (packages/node/src/node/ServerNode.ts:
// 159-200: go offline, reset, erase the storage, come back online if the
// node was) and resetStorage (:243-258, peers first, then the sessions,
// fabrics, occurrences, credentials and the node store); the node that
// comes back is a new one here (BD-Matter-FactoryResetEndsTheNode).
func (n *Node) FactoryReset(ctx context.Context) error {
	if err := n.enterLifecycle(ctx); err != nil {
		return err
	}
	defer n.leaveLifecycle()
	stores, err := n.storesToReset()
	if err != nil {
		return err
	}
	defer stores.close()
	if err := stores.credentials.SetSetting(ctx, factoryResetPendingSetting, "1"); err != nil {
		return fmt.Errorf("node: factory reset: nothing is reset: %w", err)
	}
	var errs []error
	// A node whose stop was cut short serves nothing and has no fabric to take
	// leave of; the rest of its stop is waited for again.
	if !n.stopped {
		recs, err := n.st.ListFabrics(ctx)
		if err != nil {
			errs = append(errs, fmt.Errorf("node: factory reset: list fabrics: %w", err))
		}
		for i := range recs {
			idx := recs[i].FabricIndex
			// A host call: the removal runs entered, so a request's values on ctx
			// take no share in it; the wait above keeps the caller's cancellation.
			if err := n.root.OperationalCredentials.RemoveFabric(hostcall.Enter(ctx), idx); err != nil && !errors.Is(err, store.ErrFabricNotFound) {
				errs = append(errs, fmt.Errorf("node: factory reset: remove fabric %d: %w", idx, err))
			}
		}
	}
	if !n.stopDone {
		n.keepOwnedDB = true
		err := n.stopLocked(ctx)
		n.keepOwnedDB = false
		if err != nil {
			// The bridge still serves on the store, or the host's code may
			// still write to it, so nothing is erased or closed under it.
			// The node stays stoppable; a later FactoryReset or Stop
			// finishes the work.
			return errors.Join(append(errs, err)...)
		}
	}
	left, err := n.eraseStores(ctx, stores)
	errs = append(errs, left, err)
	n.closeOwnedDB()
	return errors.Join(errs...)
}

// factoryResetPendingSetting marks a store whose factory reset began and has not
// erased it yet ([Node.FactoryReset]).
const factoryResetPendingSetting = store.Setting("node.factory_reset_pending")

// finishFactoryReset finishes, at New, the reset a former run began on the store.
func (n *Node) finishFactoryReset(ctx context.Context) error {
	_, pending, err := n.st.GetSetting(ctx, factoryResetPendingSetting)
	if err != nil {
		return fmt.Errorf("node: load %s: %w", factoryResetPendingSetting, err)
	}
	if !pending {
		return nil
	}
	left, err := n.eraseStores(ctx, resetStores{credentials: n.st, endpoints: n.store.Endpoints, db: n.store.DB})
	if left != nil {
		n.logger.WarnContext(ctx, "node.factory_reset.left", slog.Any("err", left))
	}
	if err != nil {
		return fmt.Errorf("node: finish the factory reset an earlier run began: %w", err)
	}
	n.logger.WarnContext(ctx, "node.factory_reset.finished",
		slog.String("detail", "a factory reset was cut short before it erased the store; it is erased now, and the node starts new"))
	return nil
}

// resetStores are the stores a reset erases, with the file they are on, nil when
// the host's own hold both.
type resetStores struct {
	credentials store.Port
	endpoints   EndpointStore
	db          *sql.DB
	reopened    bool
}

// storesToReset are the stores the node used: a host override as it is, and a store
// New built on a file the stop closed on the file reopened for it.
func (n *Node) storesToReset() (resetStores, error) {
	r := resetStores{credentials: n.st, endpoints: n.store.Endpoints, db: n.store.DB}
	if n.ownedDB != nil || n.store.Path == "" || !n.builtCredentials && !n.builtEndpoints {
		return r, nil
	}
	db, err := openStorePath(n.store.Path, false)
	if err != nil {
		return r, fmt.Errorf("node: factory reset: %w", err)
	}
	r.db, r.reopened = db, true
	if n.builtCredentials {
		r.credentials = store.New(db)
	}
	if n.builtEndpoints {
		r.endpoints = sqlitestore.New(db)
	}
	return r, nil
}

func (r resetStores) close() {
	if r.reopened {
		_ = r.db.Close()
	}
}

// eraseStores erases what the node kept in r, in the operational keystore of a
// host and in its Wi-Fi driver. The credential store goes last, and with it the
// mark of the reset: what the process does not survive before it is made again.
// Its Erase ends with the scrub that leaves no erased byte in the file
// ([store.Scrub]), the endpoint records' included when they are on the same one;
// those on a file whose credential store is a host override get a scrub of their own
// (TestFactoryResetLeavesNoEndpointRecordResidue).
//
// err is a store that is not erased: the mark stays. left is what an erased node
// left behind and no longer uses: a key its keystore does not give up, a network its
// radio did not leave, bytes a scrub did not reach.
func (n *Node) eraseStores(ctx context.Context, r resetStores) (left, err error) {
	lefts := []error{n.eraseOperationalKeys(ctx, r.credentials)}
	if r.endpoints != nil {
		if err := eraseEndpointRecords(ctx, r.endpoints); err != nil {
			return errors.Join(lefts...), err
		}
	}
	if n.builtEndpoints && !n.builtCredentials && r.db != nil {
		if err := store.Scrub(ctx, r.db); err != nil {
			lefts = append(lefts, fmt.Errorf("node: factory reset: scrub the endpoint records: %w", err))
		}
	}
	lefts = append(lefts, n.leaveWiFi(ctx))
	if err = r.credentials.Erase(ctx, n.freshSettings()); err != nil {
		err = fmt.Errorf("node: factory reset: erase the store: %w", err)
	}
	if errors.Is(err, store.ErrScrubIncomplete) { // the erase is committed
		lefts, err = append(lefts, err), nil
	}
	return errors.Join(lefts...), err
}

// eraseOperationalKeys removes the keys of every stored fabric from the host's
// keystore ([Config.OperationalKeystore]); the module's own go with their rows.
func (n *Node) eraseOperationalKeys(ctx context.Context, st store.Fabrics) error {
	keys := n.cfg.OperationalKeystore
	if keys == nil {
		return nil
	}
	fabrics, err := st.ListFabrics(ctx)
	if err != nil {
		return fmt.Errorf("node: factory reset: list fabrics: %w", err)
	}
	var errs []error
	for i := range fabrics {
		idx := fabrics[i].FabricIndex
		if err := keys.Remove(context.WithoutCancel(ctx), idx); err != nil && !errors.Is(err, contract.ErrKeystoreFabric) {
			errs = append(errs, fmt.Errorf("node: factory reset: remove the operational key of fabric %d: %w", idx, err))
		}
	}
	return errors.Join(errs...)
}

// freshSettings is what the erased store starts with: a fresh random UniqueID — 16
// random bytes in hex, DeriveUniqueID's shape — so the node that comes back
// serves another one (persisted.uniqueID reads a stored pin first). matter.js
// draws one when the erased state holds none (BasicInformationServer.ts:89-91,
// createUniqueId :161-170 at 2fc8945be), so its reset node serves a new
// UniqueID (testing/node-helpers.ts:171-172). With UniqueID rotation on the
// pin is never read, and none is written.
func (n *Node) freshSettings() map[store.SettingKey]string {
	if n.cfg.RotateUniqueIDs {
		return nil
	}
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails: crypto/rand.Read crashes the program instead
	return map[store.SettingKey]string{store.SettingUniqueID: hex.EncodeToString(b[:])}
}

// eraseEndpointRecords erases every endpoint record and restarts the
// numbering at the first bridged number, so the node that comes back
// numbers as a fresh install. Mirrors matter.js
// packages/node/src/storage/server/ServerNodeStore.ts erase (:137-142),
// which erases the endpoint stores, and ServerEndpointStores.ts erase
// (:63-80 at 2fc8945be): storage.clearAll(), a fresh holder map, #nextNumber = 1.
func eraseEndpointRecords(ctx context.Context, s EndpointStore) error {
	if err := s.EraseEndpoints(ctx); err != nil {
		return fmt.Errorf("node: factory reset: erase endpoints: %w", err)
	}
	return nil
}
