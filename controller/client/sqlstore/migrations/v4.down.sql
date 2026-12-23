-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- Migration v4 down: refused while a sealed entry exists — its aad names
-- its entry, so it would not open on the row it would move back to; the
-- registry is opened without the sealer's entries first (a factory reset
-- empties it). Every clear entry moves back to endpoint 0 under the
-- cluster id v3 kept it under, with a versions row of an unknown
-- DataVersion as v3's Save wrote one.

DROP TABLE IF EXISTS temp.matter_client_v4_down_guard;
CREATE TEMP TABLE matter_client_v4_down_guard (
    sealed_entries INTEGER CONSTRAINT v4_down_refuses_sealed_entries CHECK(sealed_entries = 0)
);
INSERT INTO matter_client_v4_down_guard (sealed_entries)
    SELECT COUNT(*) FROM matter_client_entries WHERE sealed <> 0;
DROP TABLE matter_client_v4_down_guard;

INSERT OR REPLACE INTO matter_client_values (node_id, endpoint, cluster, attribute, value, sealed)
    SELECT node_id, 0,
           CASE entry
               WHEN 'settings' THEN 4294967295
               WHEN 'record' THEN 4294967294
               WHEN 'icd' THEN 4294967293
               WHEN 'icd.keys' THEN 4294967293
               WHEN 'onboarding' THEN 4294967292
               WHEN 'onboarding.code' THEN 4294967292
           END,
           field, value, 0
    FROM matter_client_entries
    WHERE entry IN ('settings', 'record', 'icd', 'icd.keys', 'onboarding', 'onboarding.code');

INSERT OR IGNORE INTO matter_client_versions (node_id, endpoint, cluster, version)
    SELECT DISTINCT node_id, 0,
           CASE entry
               WHEN 'settings' THEN 4294967295
               WHEN 'record' THEN 4294967294
               WHEN 'icd' THEN 4294967293
               WHEN 'icd.keys' THEN 4294967293
               WHEN 'onboarding' THEN 4294967292
               WHEN 'onboarding.code' THEN 4294967292
           END,
           NULL
    FROM matter_client_entries
    WHERE entry IN ('settings', 'record', 'icd', 'icd.keys', 'onboarding', 'onboarding.code');

DROP TABLE matter_client_entries;
DELETE FROM matter_client_metadata WHERE key = 'sqlstore.entries_moved';
