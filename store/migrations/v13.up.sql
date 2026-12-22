-- SPDX-License-Identifier: Apache-2.0
-- Copyright (C) 2026 The go-fabric Authors.
--
-- Migration v13 (CHIP harness lift 043d5633, TC-SC-5.1 step 12b): a group
-- table entry records whether it carries a GroupName. group_name_absent is
-- 1 for an entry without one — a group Groupcast JoinGroup created, as
-- matter.js leaves the name out there (GroupKeyManagementServer.ts
-- addEndpointForGroup) — and 0 for an entry the Groups cluster named,
-- whose group_name may be ''. A row an earlier release stored was written
-- with its name, which every release before v13 reported, and takes 0.
-- The statement is store/schema.sql's.

ALTER TABLE matter_group_table ADD COLUMN group_name_absent INTEGER NOT NULL DEFAULT 0 CHECK(group_name_absent IN (0, 1));
