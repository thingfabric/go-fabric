-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- Migration v4: the node's own entries leave the image's key space
-- (issue 36). Until v3 a client node kept its settings, its commissioning
-- record, its ICD registration and its onboarding code in
-- matter_client_values on endpoint 0 under cluster ids no cluster has
-- (0xFFFFFFFF, 0xFFFFFFFE, 0xFFFFFFFD, 0xFFFFFFFC). From v4 they live in
-- matter_client_entries, keyed by name; a field that was secret — the
-- onboarding code (0xFFFFFFFC attribute 0) and the ICD Check-In key and
-- pending key (0xFFFFFFFD attributes 0 and 1) — moves to an entry of its
-- own, onboarding.code and icd.keys. The step moves every clear row and
-- the versions rows go; a sealed row stays where it is, because its aad
-- names its old row, until sqlstore.NewSealed moves it under the sealer.

CREATE TABLE IF NOT EXISTS matter_client_entries (
    node_id     TEXT     NOT NULL,
    entry       TEXT     NOT NULL,
    field       INTEGER  NOT NULL CHECK(field BETWEEN 0 AND 4294967295),
    value       BLOB     NOT NULL,
    sealed      INTEGER  NOT NULL DEFAULT 0 CHECK(sealed IN (0, 1)),
    PRIMARY KEY(node_id, entry, field)
);

INSERT OR IGNORE INTO matter_client_entries (node_id, entry, field, value, sealed)
    SELECT node_id,
           CASE
               WHEN cluster = 4294967295 THEN 'settings'
               WHEN cluster = 4294967294 THEN 'record'
               WHEN cluster = 4294967293 AND attribute IN (0, 1) THEN 'icd.keys'
               WHEN cluster = 4294967293 THEN 'icd'
               WHEN cluster = 4294967292 AND attribute = 0 THEN 'onboarding.code'
               ELSE 'onboarding'
           END,
           attribute, value, 0
    FROM matter_client_values
    WHERE endpoint = 0 AND cluster BETWEEN 4294967292 AND 4294967295 AND sealed = 0;

DELETE FROM matter_client_values
    WHERE endpoint = 0 AND cluster BETWEEN 4294967292 AND 4294967295 AND sealed = 0;

DELETE FROM matter_client_versions
    WHERE endpoint = 0 AND cluster BETWEEN 4294967292 AND 4294967295;

-- The move ran: from here a row of endpoint 0 under those cluster ids is a
-- reported attribute of the image, and sqlstore.Upgrade does not move it.
INSERT OR IGNORE INTO matter_client_metadata (key, value) VALUES ('sqlstore.entries_moved', 1);
