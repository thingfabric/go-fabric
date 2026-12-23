-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- The DDL for the matter_client_* tables controller/client/sqlstore reads
-- and writes: the images, settings and commissioning records of a
-- controller's client nodes. It is embedded and reachable as
-- sqlstore.Schema(); a host with its own migration tool feeds it (or
-- sqlstore.Migrations()) through that tool, a host without one calls
-- sqlstore.Apply. Every statement is idempotent.

-- matter_client_values holds one attribute value per row of a node's
-- image: its endpoint, cluster and attribute id, and the value's TLV
-- encoding. sealed (migration v2) marked a secret value a sealed store
-- sealed until migration v4 moved the node's own entries out of the
-- image; a row it still marks is one sqlstore.NewSealed moves.
CREATE TABLE IF NOT EXISTS matter_client_values (
    node_id     TEXT     NOT NULL,
    endpoint    INTEGER  NOT NULL CHECK(endpoint BETWEEN 0 AND 65535),
    cluster     INTEGER  NOT NULL CHECK(cluster BETWEEN 0 AND 4294967295),
    attribute   INTEGER  NOT NULL CHECK(attribute BETWEEN 0 AND 4294967295),
    value       BLOB     NOT NULL,
    sealed INTEGER NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    PRIMARY KEY(node_id, endpoint, cluster, attribute)
);

-- matter_client_versions holds one row per stored cluster: its DataVersion,
-- NULL when unknown. The row exists for every cluster a Save wrote, so a
-- cluster without values loads as client.MemoryStore keeps it.
CREATE TABLE IF NOT EXISTS matter_client_versions (
    node_id     TEXT     NOT NULL,
    endpoint    INTEGER  NOT NULL CHECK(endpoint BETWEEN 0 AND 65535),
    cluster     INTEGER  NOT NULL CHECK(cluster BETWEEN 0 AND 4294967295),
    version     INTEGER  CHECK(version BETWEEN 0 AND 4294967295),
    PRIMARY KEY(node_id, endpoint, cluster)
);

-- matter_client_entries holds the node's own entries (migration v4): its
-- settings, its commissioning record, its ICD registration and its
-- onboarding code, one field per row under the entry's name — a key space
-- of their own, which no attribute of the image can reach. sealed marks a
-- field a sealed store sealed: every field of an entry whose key is a
-- store.SecretSetting.
CREATE TABLE IF NOT EXISTS matter_client_entries (
    node_id     TEXT     NOT NULL,
    entry       TEXT     NOT NULL,
    field       INTEGER  NOT NULL CHECK(field BETWEEN 0 AND 4294967295),
    value       BLOB     NOT NULL,
    sealed      INTEGER  NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    PRIMARY KEY(node_id, entry, field)
);

-- matter_client_metadata holds the store's own counters and marks
-- (migration v2): sqlstore.seal_scrub_owed while a sealing's scrub of the
-- file has not finished (sqlstore.NewSealed); and the seal canary
-- sqlstore.seal_canary, whose data (migration v3) is a known value sealed
-- under the registry's sealer; and sqlstore.entries_moved, which migration
-- v4 writes with its move of the node's own entries out of the image.
-- Every other row leaves data NULL.
CREATE TABLE IF NOT EXISTS matter_client_metadata (
    key         TEXT     PRIMARY KEY NOT NULL,
    value       INTEGER  NOT NULL,
    data        BLOB
);
