// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package smalldisk

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// patience is how long hdiutil may take. It answers in a second; while the system's disk
// image service is stuck it never does.
const patience = time.Minute

// New mounts an empty disk of 8 MiB, which macOS lets a user without rights of its
// own do (hdiutil). It is detached at the end of the test, and the one of a test
// that was killed with the next New.
func New(tb testing.TB) *Disk {
	tb.Helper()
	detachLeft()
	// Not in tb.TempDir, whose removal would not wait for the detach.
	dir, err := os.MkdirTemp("", prefix+strconv.Itoa(os.Getpid())+"-")
	if err != nil {
		tb.Fatal(err)
	}
	image, mount := filepath.Join(dir, "disk.dmg"), filepath.Join(dir, "disk")
	tb.Cleanup(func() {
		if err := remove(dir); err != nil {
			tb.Error(err)
		}
	})
	err = os.Mkdir(mount, 0o700)
	if err == nil {
		err = hdiutil("create", "-quiet", "-size", strconv.Itoa(imageMiB)+"m", "-fs", "HFS+", "-volname", filepath.Base(dir), image)
	}
	if err == nil {
		err = hdiutil("attach", "-quiet", "-nobrowse", "-mountpoint", mount, image)
	}
	if err == nil {
		err = checkSmall(mount)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		tb.Skipf("the disk image service of this machine does not answer: %v", err)
	}
	if err != nil {
		tb.Fatal(err)
	}
	return &Disk{Dir: mount, tb: tb}
}

// remove detaches the disk of dir, if it is mounted, and removes dir.
func remove(dir string) error {
	mount := filepath.Join(dir, "disk")
	if own, _, err := fileSystem(mount); err == nil {
		if parent, _, err := fileSystem(dir); err != nil || own != parent {
			if err := hdiutil("detach", "-quiet", "-force", mount); err != nil {
				return err
			}
		}
	}
	return os.RemoveAll(dir)
}

func hdiutil(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	cmd := exec.CommandContext(ctx, "hdiutil", args...) //nolint:gosec // the arguments above
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return errors.Join(errors.New("hdiutil "+args[0]+": "+string(out)), err, ctx.Err())
	}
	return nil
}
