-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- Reverts v13. The group table entries stay; one without a GroupName
-- reads as named '' in a v12 store.

ALTER TABLE matter_group_table DROP COLUMN group_name_absent;
