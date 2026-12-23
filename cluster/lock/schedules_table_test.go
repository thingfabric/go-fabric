// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/store"
)

// recordingAuth keeps the records as they were saved last.
type recordingAuth struct {
	*memoryAuth
	last store.DoorLockAuth
}

func (a *recordingAuth) SaveDoorLockAuth(ctx context.Context, key string, d store.DoorLockAuth) error {
	a.last = d
	return a.memoryAuth.SaveDoorLockAuth(ctx, key, d)
}

// TestScheduleCommandTable: every schedule command, in sequence on one lock
// with user 1 alone, by its status, the values of its answer, its event and
// the schedules saved after it. Where several checks fail, the first one
// answers.
func TestScheduleCommandTable(t *testing.T) {
	t.Parallel()
	const none = datatype.FabricIndex(0)
	week := func(index uint8, user uint16, from, to [2]uint8) lockdef.SetWeekDayScheduleRequest {
		return lockdef.SetWeekDayScheduleRequest{WeekDayIndex: index, UserIndex: user, DaysMask: lockdef.DaysMaskMonday, StartHour: from[0], StartMinute: from[1], EndHour: to[0], EndMinute: to[1]}
	}
	year := func(index uint8, user uint16, from, to uint32) lockdef.SetYearDayScheduleRequest {
		return lockdef.SetYearDayScheduleRequest{YearDayIndex: index, UserIndex: user, LocalStartTime: from, LocalEndTime: to}
	}
	holiday := func(index uint8, from, to uint32) lockdef.SetHolidayScheduleRequest {
		return lockdef.SetHolidayScheduleRequest{HolidayIndex: index, LocalStartTime: from, LocalEndTime: to, OperatingMode: lockdef.OperatingModeVacation}
	}
	type step struct {
		fabric datatype.FabricIndex
		cmd    datatype.CommandID
		req    any
		want   string
	}
	for kind, steps := range map[string][]step{
		"week day": {
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(0, 11, [2]uint8{9, 0}, [2]uint8{8, 0}), "85"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(11, 1, [2]uint8{8, 0}, [2]uint8{9, 0}), "85"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 11, [2]uint8{9, 0}, [2]uint8{8, 0}), "85"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 0, [2]uint8{8, 0}, [2]uint8{9, 0}), "85"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 2, [2]uint8{9, 0}, [2]uint8{8, 0}), "01"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 1, [2]uint8{9, 0}, [2]uint8{8, 59}), "85"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 1, [2]uint8{9, 5}, [2]uint8{9, 5}), "85"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 1, [2]uint8{9, 5}, [2]uint8{9, 4}), "85"},
			{none, lockdef.CmdSetWeekDaySchedule, week(1, 1, [2]uint8{9, 5}, [2]uint8{9, 6}), "7E"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(1, 1, [2]uint8{9, 5}, [2]uint8{9, 6}), "00 event type=3 op=0 user={Value:1,Null:false} fabric=1 index=1 [1.1 2 9:5-9:6]"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, week(10, 1, [2]uint8{8, 59}, [2]uint8{9, 0}), "00 event type=3 op=0 user={Value:1,Null:false} fabric=1 index=10 [1.1 2 9:5-9:6] [1.10 2 8:59-9:0]"},
			{pairFabric + 1, lockdef.CmdSetWeekDaySchedule, week(1, 1, [2]uint8{0, 0}, [2]uint8{23, 59}), "00 event type=3 op=0 user={Value:1,Null:false} fabric=2 index=1 [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{none, lockdef.CmdGetWeekDaySchedule, lockdef.GetWeekDayScheduleRequest{WeekDayIndex: 1, UserIndex: 1}, "00 {WeekDayIndex:1,UserIndex:1,Status:0,DaysMask:2,StartHour:0,StartMinute:0,EndHour:23,EndMinute:59} [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{none, lockdef.CmdGetWeekDaySchedule, lockdef.GetWeekDayScheduleRequest{WeekDayIndex: 2, UserIndex: 1}, "00 {WeekDayIndex:2,UserIndex:1,Status:139,DaysMask:null,StartHour:null,StartMinute:null,EndHour:null,EndMinute:null} [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{none, lockdef.CmdGetWeekDaySchedule, lockdef.GetWeekDayScheduleRequest{WeekDayIndex: 1, UserIndex: 2}, "00 {WeekDayIndex:1,UserIndex:2,Status:139,DaysMask:null,StartHour:null,StartMinute:null,EndHour:null,EndMinute:null} [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{none, lockdef.CmdGetWeekDaySchedule, lockdef.GetWeekDayScheduleRequest{WeekDayIndex: 0xFE, UserIndex: 1}, "00 {WeekDayIndex:254,UserIndex:1,Status:133,DaysMask:null,StartHour:null,StartMinute:null,EndHour:null,EndMinute:null} [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{none, lockdef.CmdGetWeekDaySchedule, lockdef.GetWeekDayScheduleRequest{WeekDayIndex: 1, UserIndex: 11}, "00 {WeekDayIndex:1,UserIndex:11,Status:133,DaysMask:null,StartHour:null,StartMinute:null,EndHour:null,EndMinute:null} [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{pairFabric, lockdef.CmdClearWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{WeekDayIndex: 11, UserIndex: 2}, "01 [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{pairFabric, lockdef.CmdClearWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{WeekDayIndex: 0, UserIndex: 1}, "85 [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{none, lockdef.CmdClearWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{WeekDayIndex: 1, UserIndex: 1}, "7E [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{pairFabric, lockdef.CmdClearWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{WeekDayIndex: 2, UserIndex: 1}, "00 event type=3 op=1 user={Value:1,Null:false} fabric=1 index=2 [1.10 2 8:59-9:0] [1.1 2 0:0-23:59]"},
			{pairFabric, lockdef.CmdClearWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{WeekDayIndex: 10, UserIndex: 1}, "00 event type=3 op=1 user={Value:1,Null:false} fabric=1 index=10 [1.1 2 0:0-23:59]"},
			{pairFabric, lockdef.CmdClearWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{WeekDayIndex: 0xFE, UserIndex: 1}, "00 event type=3 op=1 user={Value:1,Null:false} fabric=1 index=254"},
			{pairFabric, lockdef.CmdSetWeekDaySchedule, lockdef.ClearWeekDayScheduleRequest{}, "85"},
		},
		"year day": {
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(0, 11, 9, 8), "85"},
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(1, 11, 9, 8), "85"},
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(1, 2, 9, 8), "01"},
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(1, 1, 8, 8), "85"},
			{none, lockdef.CmdSetYearDaySchedule, year(1, 1, 8, 9), "7E"},
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(1, 1, 8, 9), "00 event type=4 op=0 user={Value:1,Null:false} fabric=1 index=1 [1.1 8-9]"},
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(2, 1, 0, 0xFFFFFFFF), "00 event type=4 op=0 user={Value:1,Null:false} fabric=1 index=2 [1.1 8-9] [1.2 0-4294967295]"},
			{pairFabric, lockdef.CmdSetYearDaySchedule, year(1, 1, 80, 90), "00 event type=4 op=0 user={Value:1,Null:false} fabric=1 index=1 [1.2 0-4294967295] [1.1 80-90]"},
			{none, lockdef.CmdGetYearDaySchedule, lockdef.GetYearDayScheduleRequest{YearDayIndex: 1, UserIndex: 1}, "00 {YearDayIndex:1,UserIndex:1,Status:0,From:80,To:90} [1.2 0-4294967295] [1.1 80-90]"},
			{none, lockdef.CmdGetYearDaySchedule, lockdef.GetYearDayScheduleRequest{YearDayIndex: 3, UserIndex: 1}, "00 {YearDayIndex:3,UserIndex:1,Status:139,From:null,To:null} [1.2 0-4294967295] [1.1 80-90]"},
			{none, lockdef.CmdGetYearDaySchedule, lockdef.GetYearDayScheduleRequest{YearDayIndex: 1, UserIndex: 2}, "00 {YearDayIndex:1,UserIndex:2,Status:139,From:null,To:null} [1.2 0-4294967295] [1.1 80-90]"},
			{none, lockdef.CmdGetYearDaySchedule, lockdef.GetYearDayScheduleRequest{YearDayIndex: 0, UserIndex: 2}, "00 {YearDayIndex:0,UserIndex:2,Status:133,From:null,To:null} [1.2 0-4294967295] [1.1 80-90]"},
			{pairFabric, lockdef.CmdClearYearDaySchedule, lockdef.ClearYearDayScheduleRequest{YearDayIndex: 11, UserIndex: 2}, "01 [1.2 0-4294967295] [1.1 80-90]"},
			{pairFabric, lockdef.CmdClearYearDaySchedule, lockdef.ClearYearDayScheduleRequest{YearDayIndex: 11, UserIndex: 1}, "85 [1.2 0-4294967295] [1.1 80-90]"},
			{pairFabric, lockdef.CmdClearYearDaySchedule, lockdef.ClearYearDayScheduleRequest{YearDayIndex: 2, UserIndex: 1}, "00 event type=4 op=1 user={Value:1,Null:false} fabric=1 index=2 [1.1 80-90]"},
			{pairFabric, lockdef.CmdClearYearDaySchedule, lockdef.ClearYearDayScheduleRequest{YearDayIndex: 0xFE, UserIndex: 1}, "00 event type=4 op=1 user={Value:1,Null:false} fabric=1 index=254"},
		},
		"holiday": {
			{pairFabric, lockdef.CmdSetHolidaySchedule, holiday(0, 9, 8), "85"},
			{pairFabric, lockdef.CmdSetHolidaySchedule, holiday(1, 8, 8), "85"},
			{none, lockdef.CmdSetHolidaySchedule, holiday(1, 8, 9), "7E"},
			{pairFabric, lockdef.CmdSetHolidaySchedule, holiday(1, 8, 9), "00 event type=5 op=0 user={Value:0,Null:true} fabric=1 index=1 [1 8-9 1]"},
			{pairFabric, lockdef.CmdSetHolidaySchedule, holiday(2, 1, 2), "00 event type=5 op=0 user={Value:0,Null:true} fabric=1 index=2 [1 8-9 1] [2 1-2 1]"},
			{pairFabric, lockdef.CmdSetHolidaySchedule, holiday(1, 80, 90), "00 event type=5 op=0 user={Value:0,Null:true} fabric=1 index=1 [2 1-2 1] [1 80-90 1]"},
			{none, lockdef.CmdGetHolidaySchedule, lockdef.GetHolidayScheduleRequest{HolidayIndex: 1}, "00 {HolidayIndex:1,Status:0,From:{Value:80,Null:false},To:{Value:90,Null:false},OperatingMode:{Value:1,Null:false}} [2 1-2 1] [1 80-90 1]"},
			{none, lockdef.CmdGetHolidaySchedule, lockdef.GetHolidayScheduleRequest{HolidayIndex: 3}, "00 {HolidayIndex:3,Status:139,From:null,To:null,OperatingMode:null} [2 1-2 1] [1 80-90 1]"},
			{none, lockdef.CmdGetHolidaySchedule, lockdef.GetHolidayScheduleRequest{HolidayIndex: 11}, "00 {HolidayIndex:11,Status:133,From:null,To:null,OperatingMode:null} [2 1-2 1] [1 80-90 1]"},
			{pairFabric, lockdef.CmdClearHolidaySchedule, lockdef.ClearHolidayScheduleRequest{HolidayIndex: 11}, "85 [2 1-2 1] [1 80-90 1]"},
			{none, lockdef.CmdClearHolidaySchedule, lockdef.ClearHolidayScheduleRequest{HolidayIndex: 1}, "7E [2 1-2 1] [1 80-90 1]"},
			{pairFabric, lockdef.CmdClearHolidaySchedule, lockdef.ClearHolidayScheduleRequest{HolidayIndex: 2}, "00 event type=5 op=1 user={Value:0,Null:true} fabric=1 index=2 [1 80-90 1]"},
			{pairFabric, lockdef.CmdClearHolidaySchedule, lockdef.ClearHolidayScheduleRequest{HolidayIndex: 0xFE}, "00 event type=5 op=1 user={Value:0,Null:true} fabric=1 index=254"},
		},
	} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			auth := &recordingAuth{memoryAuth: newMemoryAuth()}
			srv, em := newLocal(t, func(c *lock.Config) { c.Auth, c.AuthKey = auth, "lock" })
			for i, s := range steps {
				em.calls = nil
				ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: s.fabric})
				resp, err := srv.MatterInvoke(ctx, s.cmd, s.req)
				if got := scheduleStep(t, resp, err, em, auth.last); got != s.want {
					t.Errorf("%d %T %+v:\n got %s\nwant %s", i, s.req, s.req, got, s.want)
				}
			}
		})
	}
}

// scheduleStep renders what a schedule command left.
func scheduleStep(t *testing.T, resp any, err error, em *fakeEventEmitter, saved store.DoorLockAuth) string {
	t.Helper()
	text := func(v any) string {
		b, jerr := json.Marshal(v)
		if jerr != nil {
			t.Fatal(jerr)
		}
		return strings.NewReplacer(`"`, "", "Schedule", "", "LocalStartTime", "From", "LocalEndTime", "To").Replace(string(b))
	}
	status := contract.StatusSuccess
	if err != nil {
		var sc im.StatusCodeError
		if !errors.As(err, &sc) {
			t.Fatalf("%v carries no status", err)
		}
		status = sc.MatterStatusCode()
	}
	var out strings.Builder
	fmt.Fprintf(&out, "%02X", uint8(status))
	if resp != nil {
		fmt.Fprintf(&out, " %s", text(resp))
	}
	for _, c := range em.calls {
		ev := c.data.(lockdef.LockUserChangeEvent)
		fmt.Fprintf(&out, " event type=%d op=%d user=%s fabric=%d index=%d", ev.LockDataType, ev.DataOperationType, text(ev.UserIndex), ev.FabricIndex.Value, ev.DataIndex.Value)
	}
	for _, w := range saved.WeekDaySchedules {
		fmt.Fprintf(&out, " [%d.%d %d %d:%d-%d:%d]", w.UserIndex, w.WeekDayIndex, w.DaysMask, w.StartHour, w.StartMinute, w.EndHour, w.EndMinute)
	}
	for _, y := range saved.YearDaySchedules {
		fmt.Fprintf(&out, " [%d.%d %d-%d]", y.UserIndex, y.YearDayIndex, y.LocalStartTime, y.LocalEndTime)
	}
	for _, h := range saved.HolidaySchedules {
		fmt.Fprintf(&out, " [%d %d-%d %d]", h.HolidayIndex, h.LocalStartTime, h.LocalEndTime, h.OperatingMode)
	}
	return out.String()
}

// TestScheduledAccessTable: whether user 1 may open the door, for every user
// type and every state of the two kinds of schedules. A row is the week day
// state, a column the year day state, each in the order none, another user's
// open one, closed, closed and open, open.
func TestScheduledAccessTable(t *testing.T) {
	t.Parallel()
	now := lock.LocalInstant{EpochS: 1000, MinuteOfDay: 12 * 60, DayOfWeek: time.Wednesday}
	openWeek := store.DoorLockWeekDaySchedule{UserIndex: 1, DaysMask: uint8(lockdef.DaysMaskWednesday), StartHour: 12, EndHour: 13}
	closedWeek := openWeek
	closedWeek.DaysMask = ^openWeek.DaysMask
	otherWeek := openWeek
	otherWeek.UserIndex = 2
	openYear := store.DoorLockYearDaySchedule{UserIndex: 1, LocalStartTime: 1000, LocalEndTime: 1000}
	closedYear := store.DoorLockYearDaySchedule{UserIndex: 1, LocalStartTime: 1001, LocalEndTime: 2000}
	otherYear := openYear
	otherYear.UserIndex = 2
	weeks := [][]store.DoorLockWeekDaySchedule{nil, {otherWeek}, {closedWeek}, {closedWeek, openWeek}, {openWeek}}
	years := [][]store.DoorLockYearDaySchedule{nil, {otherYear}, {closedYear}, {closedYear, openYear}, {openYear}}
	for userType := range lockdef.UserTypeEnum(11) {
		want := "11111 11111 11111 11111 11111"
		switch userType {
		case lockdef.UserTypeWeekDayScheduleUser:
			want = "00000 00000 00000 11111 11111"
		case lockdef.UserTypeYearDayScheduleUser:
			want = "00011 00011 00011 00011 00011"
		case lockdef.UserTypeScheduleRestrictedUser:
			want = "00011 00011 00000 11011 11011"
		default: // no other type is held to a schedule
		}
		rows := make([]string, 0, len(weeks))
		for _, w := range weeks {
			var row strings.Builder
			for _, y := range years {
				if lock.IsAccessGranted(userType, 1, w, y, now) {
					row.WriteByte('1')
				} else {
					row.WriteByte('0')
				}
			}
			rows = append(rows, row.String())
		}
		if got := strings.Join(rows, " "); got != want {
			t.Errorf("user type %d: %s, want %s", userType, got, want)
		}
	}
}

// TestScheduleBounds: the first and the last instant of each kind.
func TestScheduleBounds(t *testing.T) {
	t.Parallel()
	week := func(from, to [2]uint8, minute int) bool {
		return lock.IsAccessGranted(lockdef.UserTypeWeekDayScheduleUser, 1, []store.DoorLockWeekDaySchedule{{
			UserIndex: 1, DaysMask: uint8(lockdef.DaysMaskSunday | lockdef.DaysMaskSaturday), StartHour: from[0], StartMinute: from[1], EndHour: to[0], EndMinute: to[1],
		}}, nil, lock.LocalInstant{MinuteOfDay: minute, DayOfWeek: time.Saturday})
	}
	year := func(from, to uint32, at int64) bool {
		return lock.IsAccessGranted(lockdef.UserTypeYearDayScheduleUser, 1, nil, []store.DoorLockYearDaySchedule{{UserIndex: 1, LocalStartTime: from, LocalEndTime: to}}, lock.LocalInstant{EpochS: at})
	}
	for name, open := range map[string]bool{
		"the start minute":             week([2]uint8{8, 5}, [2]uint8{9, 7}, 8*60+5),
		"the minute before the end":    week([2]uint8{8, 5}, [2]uint8{9, 7}, 9*60+6),
		"23:59 of an end at 23:59":     week([2]uint8{8, 5}, [2]uint8{23, 59}, 23*60+59),
		"the start second":             year(10, 20, 10),
		"the end second":               year(10, 20, 20),
		"the last second there may be": year(10, 0xFFFFFFFF, 0xFFFFFFFF),
	} {
		if !open {
			t.Errorf("%s: closed", name)
		}
	}
	for name, open := range map[string]bool{
		"the minute before the start": week([2]uint8{8, 5}, [2]uint8{9, 7}, 8*60+4),
		"the end minute":              week([2]uint8{8, 5}, [2]uint8{9, 7}, 9*60+7),
		"23:58 of an end at 23:58":    week([2]uint8{8, 5}, [2]uint8{23, 58}, 23*60+58),
		"before an end at 23:59":      week([2]uint8{8, 5}, [2]uint8{23, 59}, 8*60+4),
		"the second before the start": year(10, 20, 9),
		"the second after the end":    year(10, 20, 21),
		"before the epoch":            year(0, 20, -1),
	} {
		if open {
			t.Errorf("%s: open", name)
		}
	}
}
