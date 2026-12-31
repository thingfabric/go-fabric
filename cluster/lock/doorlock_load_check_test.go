// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package lock_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/cluster/lock"
	lockdef "thingfabric.dev/go-fabric/cluster/spec/doorlock"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/store"
)

// TestNewRefusesRecordsTheModelDoesNotKnow: a user or a credential with a
// value its enum does not define refuses the start, whether the AuthStore or
// the configuration holds it. The refusal names the record, is logged and
// leaves the stored records as they are.
func TestNewRefusesRecordsTheModelDoesNotKnow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(d *store.DoorLockAuth)
		want string
	}{
		"UserStatus":     {func(d *store.DoorLockAuth) { d.Users[0].UserStatus = 9 }, "user 1: lock: UserStatus: 9"},
		"UserType":       {func(d *store.DoorLockAuth) { d.Users[0].UserType = 77 }, "user 1: lock: UserType: 77"},
		"CredentialRule": {func(d *store.DoorLockAuth) { d.Users[0].CredentialRule = 9 }, "user 1: lock: CredentialRule: 9"},
		"CredentialType of a user": {
			func(d *store.DoorLockAuth) { d.Users[0].Credentials[0].Type = 99 }, "user 1: lock: Credentials.CredentialType: 99",
		},
		"CredentialType": {func(d *store.DoorLockAuth) { d.Credentials[0].Type = 99 }, "credential 1: lock: CredentialType: 99"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			refused := func(from string, cfg lock.Config) {
				t.Helper()
				var log bytes.Buffer
				cfg.Logger = slog.New(slog.NewTextHandler(&log, nil))
				_, err := lock.New(ctx, cfg)
				if !errors.Is(err, lock.ErrConfig) || !errors.Is(err, specserver.ErrUnknownEnumValue) || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s: New = %v, want ErrConfig for %q", from, err, tc.want)
				}
				if !strings.Contains(log.String(), "matter.doorlock.records_refused") {
					t.Errorf("%s: the refusal is not logged: %q", from, log.String())
				}
			}

			cfg := scheduledLockState(scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
			tc.edit(&cfg.Initial)
			refused("configuration", cfg)

			st, _ := openStore(t)
			cfg = scheduledLockState(scheduledUser(lockdef.UserTypeUnrestrictedUser, nil))
			cfg.Auth, cfg.AuthKey = st, "lock:front"
			srv, err := lock.New(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := srv.MatterInvoke(withPairFabric(), lockdef.CmdSetCredential, addPin(2, "4711", user1)); err != nil {
				t.Fatal(err)
			}
			saved, _, err := st.LoadDoorLockAuth(ctx, "lock:front")
			if err != nil {
				t.Fatal(err)
			}
			tc.edit(&saved)
			if err := st.SaveDoorLockAuth(ctx, "lock:front", saved); err != nil {
				t.Fatal(err)
			}
			refused("AuthStore", cfg)
			if after, _, err := st.LoadDoorLockAuth(ctx, "lock:front"); err != nil || len(after.Users) != 1 || len(after.Credentials) != 2 {
				t.Errorf("records after the refusal: %+v, %v", after, err)
			}
		})
	}
}

// TestNewTakesAUserItsFeaturesRuleOut: a user type the model defines is taken
// at load although the lock's features do not meet its conformance, as after a
// feature was taken away.
func TestNewTakesAUserItsFeaturesRuleOut(t *testing.T) {
	t.Parallel()
	cfg := scheduledLockState(scheduledUser(lockdef.UserTypeRemoteOnlyUser, nil))
	cfg.Features &^= lockdef.FeatureCredentialOverTheAirAccess
	if _, err := lock.New(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
}

// TestAWeekDayScheduleOutsideTheClockIsNeverOpen: a row with an hour or a
// minute no clock shows opens at no time, and still restricts its user.
func TestAWeekDayScheduleOutsideTheClockIsNeverOpen(t *testing.T) {
	t.Parallel()
	now := lock.LocalInstant{MinuteOfDay: 12 * 60, DayOfWeek: time.Monday}
	open := store.DoorLockWeekDaySchedule{WeekDayIndex: 1, UserIndex: 1, DaysMask: uint8(lockdef.DaysMaskMonday), StartHour: 8, EndHour: 23, EndMinute: 59}
	granted := func(w store.DoorLockWeekDaySchedule) bool {
		return lock.IsAccessGranted(lockdef.UserTypeScheduleRestrictedUser, 1, []store.DoorLockWeekDaySchedule{w}, nil, now)
	}
	if !granted(open) {
		t.Fatal("a schedule open all day is closed at noon")
	}
	for name, edit := range map[string]func(*store.DoorLockWeekDaySchedule){
		"end hour":     func(w *store.DoorLockWeekDaySchedule) { w.EndHour = 77 },
		"end minute":   func(w *store.DoorLockWeekDaySchedule) { w.EndMinute = 60 },
		"start minute": func(w *store.DoorLockWeekDaySchedule) { w.StartMinute = 60 },
		"start hour":   func(w *store.DoorLockWeekDaySchedule) { w.StartHour = 24 },
	} {
		w := open
		edit(&w)
		if granted(w) {
			t.Errorf("%s: %+v is open", name, w)
		}
	}
}
