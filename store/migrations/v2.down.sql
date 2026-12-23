-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- Reverts v2: drops its three tables (the index goes with its table).

DROP TABLE IF EXISTS matter_server_subscriptions;
DROP TABLE IF EXISTS matter_groupcast_groups;
DROP TABLE IF EXISTS matter_group_table;
