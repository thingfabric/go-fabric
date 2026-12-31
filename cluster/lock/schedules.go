// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

// Structure: parallel to packages/node/src/behaviors/door-lock/LockSchedule.ts (matter.js) — pin lifts are followed function by function.

package lock

import (
	"cmp"
	"context"
	"slices"
	"time"

	"thingfabric.dev/go-fabric/cluster/spec"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/store"
)

// LocalInstant is a time on the lock's clock in the units of the schedules:
// EpochS for the year day ones, whose start and end count local time as if it
// were UTC, MinuteOfDay and DayOfWeek for the week day ones.
type LocalInstant struct {
	EpochS      int64
	MinuteOfDay int
	DayOfWeek   time.Weekday
}

// LocalInstantOf is t, a time in the lock's zone, as the schedules read it.
func LocalInstantOf(t time.Time) LocalInstant {
	year, month, day := t.Date()
	hour, minute, second := t.Clock()
	return LocalInstant{
		EpochS:      time.Date(year, month, day, hour, minute, second, 0, time.UTC).Unix(),
		MinuteOfDay: hour*60 + minute,
		DayOfWeek:   t.Weekday(),
	}
}

const lastMinuteOfDay = 23*60 + 59

// matchesWeekDay reports whether w is open at now: from its start minute on,
// before its end minute; an end of 23:59 includes that minute. A stored row with
// an hour or a minute no clock shows is never open: its end would otherwise
// stand for the end of the day. The request gate refuses such a value (§ 5.2.10.4).
func matchesWeekDay(w store.DoorLockWeekDaySchedule, now LocalInstant) bool {
	if max(w.StartHour, w.EndHour) > 23 || max(w.StartMinute, w.EndMinute) > 59 || w.DaysMask&(1<<uint(now.DayOfWeek)) == 0 {
		return false
	}
	start := int(w.StartHour)*60 + int(w.StartMinute)
	end := int(w.EndHour)*60 + int(w.EndMinute)
	return now.MinuteOfDay >= start && (now.MinuteOfDay < end || end == lastMinuteOfDay)
}

// matchesYearDay reports whether y is open at now, both its ends included.
func matchesYearDay(y store.DoorLockYearDaySchedule, now LocalInstant) bool {
	return now.EpochS >= int64(y.LocalStartTime) && now.EpochS <= int64(y.LocalEndTime)
}

// IsAccessGranted reports whether the schedules of userIndex let its user open
// the lock at now. Only the types a schedule restricts can be refused: a week
// day or a year day user without a schedule of its kind that is open now, a
// schedule-restricted one unless it has schedules and one is open now of each
// kind it has. matter.js decides the same table
// (packages/node/src/behaviors/door-lock/LockSchedule.ts:135-167 at 2fc8945be).
func IsAccessGranted(userType lockdef.UserTypeEnum, userIndex uint16, weekDay []store.DoorLockWeekDaySchedule,
	yearDay []store.DoorLockYearDaySchedule, now LocalInstant,
) bool {
	hasWeekDay, inWeekDay := standing(weekDays, weekDay, userIndex, func(w store.DoorLockWeekDaySchedule) bool { return matchesWeekDay(w, now) })
	hasYearDay, inYearDay := standing(yearDays, yearDay, userIndex, func(y store.DoorLockYearDaySchedule) bool { return matchesYearDay(y, now) })
	switch userType {
	case lockdef.UserTypeWeekDayScheduleUser:
		return inWeekDay
	case lockdef.UserTypeYearDayScheduleUser:
		return inYearDay
	case lockdef.UserTypeScheduleRestrictedUser:
		return (hasWeekDay || hasYearDay) && hasWeekDay == inWeekDay && hasYearDay == inYearDay
	default:
		return true
	}
}

// standing reports whether the user has schedules among list, and whether one
// of them is open.
func standing[R any](kind *scheduleKind[R], list []R, userIndex uint16, open func(R) bool) (has, in bool) {
	for _, r := range list {
		if kind.slot(r).user == userIndex {
			has, in = true, in || open(r)
		}
	}
	return has, in
}

// scheduleSlot is where a schedule stands: its index, and the user it is for,
// 0 for one of the whole lock.
type scheduleSlot struct {
	user  uint16
	index uint8
}

// scheduleKind is one of the three kinds of schedules: how its records R are
// kept and counted. Its methods are the commands of every kind; what a kind
// checks and answers beside them is its handlers'.
//
// The order of the checks, a Get that answers its status in the response, and a
// replaced schedule that moves to the end of the list are matter.js's
// (packages/node/src/behaviors/door-lock/DoorLockServer.ts:653-931 at
// 2fc8945be).
type scheduleKind[R any] struct {
	dataType lockdef.LockDataTypeEnum
	// count is the attribute with the number of slots, of each user when
	// perUser, else of the lock.
	count   datatype.AttributeID
	perUser bool
	list    func(d *store.DoorLockAuth) *[]R
	slot    func(r R) scheduleSlot
}

var (
	weekDays = &scheduleKind[store.DoorLockWeekDaySchedule]{
		dataType: lockdef.LockDataTypeWeekDaySchedule, count: lockdef.AttrNumberOfWeekDaySchedulesSupportedPerUser, perUser: true,
		list: func(d *store.DoorLockAuth) *[]store.DoorLockWeekDaySchedule { return &d.WeekDaySchedules },
		slot: func(w store.DoorLockWeekDaySchedule) scheduleSlot { return scheduleSlot{w.UserIndex, w.WeekDayIndex} },
	}
	yearDays = &scheduleKind[store.DoorLockYearDaySchedule]{
		dataType: lockdef.LockDataTypeYearDaySchedule, count: lockdef.AttrNumberOfYearDaySchedulesSupportedPerUser, perUser: true,
		list: func(d *store.DoorLockAuth) *[]store.DoorLockYearDaySchedule { return &d.YearDaySchedules },
		slot: func(y store.DoorLockYearDaySchedule) scheduleSlot { return scheduleSlot{y.UserIndex, y.YearDayIndex} },
	}
	holidays = &scheduleKind[store.DoorLockHolidaySchedule]{
		dataType: lockdef.LockDataTypeHolidaySchedule, count: lockdef.AttrNumberOfHolidaySchedulesSupported,
		list: func(d *store.DoorLockAuth) *[]store.DoorLockHolidaySchedule { return &d.HolidaySchedules },
		slot: func(h store.DoorLockHolidaySchedule) scheduleSlot { return scheduleSlot{index: h.HolidayIndex} },
	}
)

// setLocked puts r into its slot, in the place of the one there; a replaced schedule
// moves to the end of the list. ordered says that r ends after it starts. The
// index is judged first, then the user, then the order.
//
// The user has to exist, not to be the accessing fabric's: an administrator of
// another fabric with the command's privilege sets a user's schedules, as in
// matter.js, where it clears them too
// (packages/node/src/behaviors/door-lock/DoorLockServer.ts:1365-1373 and
// DoorLockServer.ts:734-757 at 2fc8945be), and in connectedhomeip's set
// handler (src/app/clusters/door-lock-server/CodegenIntegration.cpp:1059-1143
// at 043d5633).
func (k *scheduleKind[R]) setLocked(ctx context.Context, s *DoorLockServer, r R, ordered bool) error {
	slot := k.slot(r)
	if !k.hasIndexLocked(s, slot.index) {
		return errScheduleIndex(slot.index)
	}
	if err := k.checkUserLocked(s, slot.user); err != nil {
		return err
	}
	if !ordered {
		return spec.Errorf(contract.StatusInvalidCommand, "lock: the end is not after the start")
	}
	list := k.list(&s.data)
	*list = append(slices.DeleteFunc(*list, func(o R) bool { return k.slot(o) == slot }), r)
	return k.changedLocked(ctx, s, lockdef.DataOperationTypeAdd, slot)
}

// clearLocked empties slot, or every slot of its user, or of the lock, for the index
// [clearAllSchedules]. The user is judged before the index. Clearing an empty
// slot is a change like any other.
func (k *scheduleKind[R]) clearLocked(ctx context.Context, s *DoorLockServer, slot scheduleSlot) error {
	if err := k.checkUserLocked(s, slot.user); err != nil {
		return err
	}
	all := slot.index == clearAllSchedules
	if !all && !k.hasIndexLocked(s, slot.index) {
		return errScheduleIndex(slot.index)
	}
	list := k.list(&s.data)
	*list = slices.DeleteFunc(*list, func(r R) bool {
		at := k.slot(r)
		return at == slot || all && at.user == slot.user
	})
	return k.changedLocked(ctx, s, lockdef.DataOperationTypeClear, slot)
}

// findLocked is the schedule in slot. The Get commands answer the status in their
// response, INVALID_COMMAND for a slot there cannot be included.
func (k *scheduleKind[R]) findLocked(s *DoorLockServer, slot scheduleSlot) (r R, status contract.Status) {
	switch {
	case !k.hasIndexLocked(s, slot.index), k.perUser && !s.hasUserIndexLocked(slot.user):
		return r, contract.StatusInvalidCommand
	case k.perUser && s.findUser(slot.user) == nil:
		return r, contract.StatusNotFound
	}
	list := *k.list(&s.data)
	i := slices.IndexFunc(list, func(o R) bool { return k.slot(o) == slot })
	if i < 0 {
		return r, contract.StatusNotFound
	}
	return list[i], contract.StatusSuccess
}

func (k *scheduleKind[R]) hasIndexLocked(s *DoorLockServer, index uint8) bool {
	count, _ := s.uint8Attr(k.count)
	return index >= 1 && index <= count
}

func errScheduleIndex(index uint8) error {
	return spec.Errorf(contract.StatusInvalidCommand, "lock: invalid schedule index %d", index)
}

// checkUserLocked refuses a user index the lock does not have and a user that
// is not there; a schedule of the whole lock has none.
func (k *scheduleKind[R]) checkUserLocked(s *DoorLockServer, userIndex uint16) error {
	switch {
	case !k.perUser:
		return nil
	case !s.hasUserIndexLocked(userIndex):
		return spec.Errorf(contract.StatusInvalidCommand, "lock: invalid user index %d", userIndex)
	case s.findUser(userIndex) == nil:
		return spec.Errorf(contract.StatusFailure, "lock: user %d not found", userIndex)
	}
	return nil
}

func (s *DoorLockServer) hasUserIndexLocked(userIndex uint16) bool {
	count, _ := s.uint16Attr(lockdef.AttrNumberOfTotalUsersSupported)
	return userIndex >= 1 && userIndex <= count
}

// changedLocked marks the change of slot and reports it. A command of no fabric
// is refused here, after its checks, and [DoorLockServer.commit] takes its
// change back.
func (k *scheduleKind[R]) changedLocked(ctx context.Context, s *DoorLockServer, op lockdef.DataOperationTypeEnum, slot scheduleSlot) error {
	s.dirty = true
	if _, err := requestFabric(ctx); err != nil {
		return err
	}
	var user *uint16
	if k.perUser {
		user = &slot.user
	}
	index := uint16(slot.index)
	s.emitLockUserChangeLocked(ctx, k.dataType, op, user, &index)
	return nil
}

// changeSchedules runs a Set or Clear command: change, under op and mu, as one
// transaction.
func changeSchedules[Q any](ctx context.Context, s *DoorLockServer, fields any, change func(req Q) error) (any, error) {
	req, err := requestAs[Q](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	return nil, s.commit(ctx, func() error { return change(req) })
}

// readSchedules runs a Get command: read, under op and mu.
func readSchedules[Q, A any](ctx context.Context, s *DoorLockServer, fields any, read func(req Q) A) (any, error) {
	req, err := requestAs[Q](fields)
	if err != nil {
		return nil, err
	}
	if err := s.enter(ctx); err != nil {
		return nil, err
	}
	defer s.op.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	return read(req), nil
}

// ── Week day schedules (WDSCH) ──────────────────────────────────────────

func (s *DoorLockServer) handleSetWeekDaySchedule(ctx context.Context, fields any) (any, error) {
	return changeSchedules(ctx, s, fields, func(req lockdef.SetWeekDayScheduleRequest) error {
		ordered := cmp.Or(cmp.Compare(req.StartHour, req.EndHour), cmp.Compare(req.StartMinute, req.EndMinute)) < 0
		return weekDays.setLocked(ctx, s, store.DoorLockWeekDaySchedule{
			WeekDayIndex: req.WeekDayIndex, UserIndex: req.UserIndex, DaysMask: uint8(req.DaysMask),
			StartHour: req.StartHour, StartMinute: req.StartMinute, EndHour: req.EndHour, EndMinute: req.EndMinute,
		}, ordered)
	})
}

func (s *DoorLockServer) handleGetWeekDaySchedule(ctx context.Context, fields any) (any, error) {
	return readSchedules(ctx, s, fields, func(req lockdef.GetWeekDayScheduleRequest) lockdef.GetWeekDayScheduleResponse {
		w, status := weekDays.findLocked(s, scheduleSlot{req.UserIndex, req.WeekDayIndex})
		resp := lockdef.GetWeekDayScheduleResponse{Status: status, WeekDayIndex: req.WeekDayIndex, UserIndex: req.UserIndex}
		if status == contract.StatusSuccess {
			days := lockdef.DaysMaskBitmap(w.DaysMask)
			resp.DaysMask, resp.StartHour, resp.StartMinute, resp.EndHour, resp.EndMinute = &days, &w.StartHour, &w.StartMinute, &w.EndHour, &w.EndMinute
		}
		return resp
	})
}

func (s *DoorLockServer) handleClearWeekDaySchedule(ctx context.Context, fields any) (any, error) {
	return changeSchedules(ctx, s, fields, func(req lockdef.ClearWeekDayScheduleRequest) error {
		return weekDays.clearLocked(ctx, s, scheduleSlot{req.UserIndex, req.WeekDayIndex})
	})
}

// ── Year day schedules (YDSCH) ──────────────────────────────────────────

func (s *DoorLockServer) handleSetYearDaySchedule(ctx context.Context, fields any) (any, error) {
	return changeSchedules(ctx, s, fields, func(req lockdef.SetYearDayScheduleRequest) error {
		return yearDays.setLocked(ctx, s, store.DoorLockYearDaySchedule{
			YearDayIndex: req.YearDayIndex, UserIndex: req.UserIndex, LocalStartTime: req.LocalStartTime, LocalEndTime: req.LocalEndTime,
		}, req.LocalStartTime < req.LocalEndTime)
	})
}

func (s *DoorLockServer) handleGetYearDaySchedule(ctx context.Context, fields any) (any, error) {
	return readSchedules(ctx, s, fields, func(req lockdef.GetYearDayScheduleRequest) lockdef.GetYearDayScheduleResponse {
		y, status := yearDays.findLocked(s, scheduleSlot{req.UserIndex, req.YearDayIndex})
		resp := lockdef.GetYearDayScheduleResponse{Status: status, YearDayIndex: req.YearDayIndex, UserIndex: req.UserIndex}
		if status == contract.StatusSuccess {
			resp.LocalStartTime, resp.LocalEndTime = &y.LocalStartTime, &y.LocalEndTime
		}
		return resp
	})
}

func (s *DoorLockServer) handleClearYearDaySchedule(ctx context.Context, fields any) (any, error) {
	return changeSchedules(ctx, s, fields, func(req lockdef.ClearYearDayScheduleRequest) error {
		return yearDays.clearLocked(ctx, s, scheduleSlot{req.UserIndex, req.YearDayIndex})
	})
}

// ── Holiday schedules (HDSCH) ───────────────────────────────────────────

func (s *DoorLockServer) handleSetHolidaySchedule(ctx context.Context, fields any) (any, error) {
	return changeSchedules(ctx, s, fields, func(req lockdef.SetHolidayScheduleRequest) error {
		return holidays.setLocked(ctx, s, store.DoorLockHolidaySchedule{
			HolidayIndex: req.HolidayIndex, LocalStartTime: req.LocalStartTime, LocalEndTime: req.LocalEndTime, OperatingMode: uint8(req.OperatingMode),
		}, req.LocalStartTime < req.LocalEndTime)
	})
}

func (s *DoorLockServer) handleGetHolidaySchedule(ctx context.Context, fields any) (any, error) {
	return readSchedules(ctx, s, fields, func(req lockdef.GetHolidayScheduleRequest) lockdef.GetHolidayScheduleResponse {
		h, status := holidays.findLocked(s, scheduleSlot{index: req.HolidayIndex})
		resp := lockdef.GetHolidayScheduleResponse{Status: status, HolidayIndex: req.HolidayIndex}
		if status == contract.StatusSuccess {
			start, end, mode := spec.ValueOf(h.LocalStartTime), spec.ValueOf(h.LocalEndTime), spec.ValueOf(lockdef.OperatingModeEnum(h.OperatingMode))
			resp.LocalStartTime, resp.LocalEndTime, resp.OperatingMode = &start, &end, &mode
		}
		return resp
	})
}

func (s *DoorLockServer) handleClearHolidaySchedule(ctx context.Context, fields any) (any, error) {
	return changeSchedules(ctx, s, fields, func(req lockdef.ClearHolidayScheduleRequest) error {
		return holidays.clearLocked(ctx, s, scheduleSlot{index: req.HolidayIndex})
	})
}
