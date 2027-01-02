// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fabrictest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/device"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
	"thingfabric.dev/go-fabric/store"
	"thingfabric.dev/go-fabric/store/backup"
	"thingfabric.dev/go-fabric/surface"
)

const (
	nodeStore, controllerStore, settingsFile = "node.db", "controller.db", "settings.json"
	// archiveChild names the directory a child process of TestAnArchiveStarts serves in.
	archiveChild = "GO_FABRIC_ARCHIVE_CHILD_DIR"
	endpointsOf  = "endpoints"
)

var archiveSet = backup.Set{
	Stores: []backup.Store{{Name: nodeStore}, {Name: controllerStore}},
	Files:  []backup.File{{Name: settingsFile}},
}

// daemon is a node and the controller that paired it, with their stores in one
// directory.
type daemon struct {
	t    *testing.T
	site *fabrictest.Site
	dir  string
	data *backup.Directory
	dev  *fabrictest.Device
	c    *controller.Controller
	stop func()
}

func (d *daemon) run(what string, fn func(ctx context.Context) error) {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := d.site.Run(ctx, fn); err != nil {
		d.t.Fatalf("%s: %v", what, err)
	}
}

// startDaemon starts on dir as a host does: it decides, opens, and reports each store.
func startDaemon(t *testing.T, dir string) (d *daemon, decisions []backup.Decision) {
	t.Helper()
	d = &daemon{t: t, site: fabrictest.NewSite(t, fabrictest.Options{}), dir: dir}
	data, decisions, err := backup.Begin(t.Context(), dir, archiveSet)
	if err != nil {
		t.Fatal(err)
	}
	d.data = data
	cfg := daemonConfig()
	cfg.Store = node.StorePath{Path: filepath.Join(dir, nodeStore)}
	d.dev = d.site.AddNode(cfg)
	db, err := controller.OpenDB(filepath.Join(dir, controllerStore))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctl := d.site.ControllerConfig(fabrictest.ControllerOptions{})
	ctl.DB = db
	d.run("controller", func(ctx context.Context) (err error) { d.c, err = controller.New(ctx, ctl); return err })
	stopped := false
	d.stop = func() {
		t.Helper()
		if stopped {
			return
		}
		stopped = true
		d.run("close the controller", d.c.Close)
		if err := db.Close(); err != nil {
			t.Error(err)
		}
		d.run("stop the node", d.dev.Stop)
	}
	for _, name := range []string{nodeStore, controllerStore} {
		if _, err := data.Opened(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	return d, decisions
}

// add adds the plugs of keys to the node and returns the numbers they serve under.
func (d *daemon) add(keys ...string) map[string]datatype.EndpointNumber {
	d.t.Helper()
	ctx, numbers := d.t.Context(), map[string]datatype.EndpointNumber{}
	for _, key := range keys {
		plug, err := device.NewOnOffPlugInUnit(ctx, device.Options{Surface: surface.Policies{Version: surface.Matter16}, StableKey: device.StringKey(key), Name: key})
		if err != nil {
			d.t.Fatal(err)
		}
		if err := d.dev.Act(func(n *node.Node) error { return n.Aggregator().Add(ctx, plug) }); err != nil {
			d.t.Fatal(err)
		}
		id, ok := plug.EndpointNumber()
		if !ok {
			d.t.Fatalf("%s is not served", key)
		}
		numbers[key] = id
	}
	return numbers
}

// firstRun sets a daemon up in dir, paired and with two plugs, and returns their
// numbers.
func firstRun(t *testing.T, dir string) (d *daemon, numbers map[string]datatype.EndpointNumber) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, settingsFile), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d, _ = startDaemon(t, dir)
	numbers = d.add("light", "door")
	code, err := setup.ManualCode(d.dev.Discriminator(), d.dev.Passcode())
	if err != nil {
		t.Fatal(err)
	}
	d.run("pair", func(ctx context.Context) error {
		_, err := d.c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.AcceptUnjudged}})
		return err
	})
	return d, numbers
}

// archive copies dir file by file into an empty directory, without what the package
// says to leave out.
func archive(t *testing.T, dir string) string {
	t.Helper()
	to := t.TempDir()
	out := func(rel string) bool {
		names := strings.Split(filepath.ToSlash(rel), "/")
		for _, p := range backup.Excludes() {
			if n := strings.Count(p, "/") + 1; n <= len(names) {
				if ok, _ := path.Match(p, strings.Join(names[len(names)-n:], "/")); ok {
					return true
				}
			}
		}
		return false
	}
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		switch {
		case out(rel) && e.IsDir():
			return fs.SkipDir
		case out(rel):
			return nil
		case e.IsDir():
			return os.Mkdir(filepath.Join(to, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(to, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return to
}

// TestTheServingChild is the daemon TestAnArchiveStarts kills.
func TestTheServingChild(t *testing.T) {
	dir := os.Getenv(archiveChild)
	if dir == "" {
		return
	}
	d, numbers := firstRun(t, dir)
	b, err := json.Marshal(numbers)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		if err := d.dev.Act(func(n *node.Node) error {
			return n.Store().SetSetting(t.Context(), store.Setting("host.write"), strconv.Itoa(i))
		}); err != nil {
			t.Fatal(err)
		}
		if i == 20 { // the parent kills from here on
			if err := os.WriteFile(filepath.Join(dir, endpointsOf), b, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// An archive of a daemon in any state starts in an empty directory with the fabric, the
// paired node and the endpoint numbers it had.
func TestAnArchiveStarts(t *testing.T) {
	t.Parallel()
	for state, tc := range map[string]struct {
		leave  func(t *testing.T) (archived string, numbers map[string]datatype.EndpointNumber)
		reason backup.Reason
	}{
		"serving": {reason: backup.Restored, leave: func(t *testing.T) (string, map[string]datatype.EndpointNumber) {
			t.Helper()
			d, numbers := firstRun(t, t.TempDir())
			defer d.stop()
			d.run("take", func(ctx context.Context) error {
				missed, err := d.data.Take(ctx, map[string]backup.Snapshotter{
					nodeStore:       func(ctx context.Context, path string) error { return d.dev.Node().SnapshotStore(ctx, path) },
					controllerStore: d.c.SnapshotStore,
				}, []backup.File{{Name: "settings.json"}})
				if len(missed) > 0 {
					t.Errorf("missed: %+v", missed)
				}
				return err
			})
			to := archive(t, d.dir)
			if err := d.data.Remove(); err != nil {
				t.Fatal(err)
			}
			// The archiver read the live stores while they were written.
			for _, name := range []string{nodeStore, controllerStore} {
				if err := os.Truncate(filepath.Join(to, name), 5000); err != nil {
					t.Fatal(err)
				}
			}
			return to, numbers
		}},
		"stopped": {reason: backup.AtRest, leave: func(t *testing.T) (string, map[string]datatype.EndpointNumber) {
			t.Helper()
			d, numbers := firstRun(t, t.TempDir())
			d.stop()
			return archive(t, d.dir), numbers
		}},
		"start failed": {reason: backup.AtRest, leave: func(t *testing.T) (string, map[string]datatype.EndpointNumber) {
			t.Helper()
			d, numbers := firstRun(t, t.TempDir())
			d.stop()
			if _, _, err := backup.Begin(t.Context(), d.dir, archiveSet); err != nil {
				t.Fatal(err)
			}
			cfg := daemonConfig()
			cfg.Store = node.StorePath{Path: filepath.Join(d.dir, nodeStore), Sealer: refusingSealer{}}
			if n, err := node.New(t.Context(), cfg); err == nil {
				_ = n.Stop(t.Context())
				t.Fatal("the start did not fail")
			}
			return archive(t, d.dir), numbers
		}},
		"killed": {reason: backup.AtRest, leave: killedDaemon},
	} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			dir, numbers := tc.leave(t)
			d, decisions := startDaemon(t, dir)
			defer d.stop()
			for _, got := range decisions {
				if got.Reason != tc.reason || got.Err != nil {
					t.Errorf("%s: %v, %v, want %v", got.Name, got.Reason, got.Err, tc.reason)
				}
			}
			// In another order than at first, which a new store would number so.
			if got := d.add("door", "light"); !maps.Equal(got, numbers) {
				t.Errorf("the endpoints are %v, and were %v", got, numbers)
			}
			nodes := d.c.Nodes()
			if len(nodes) != 1 {
				t.Fatalf("%d nodes, want the paired one", len(nodes))
			}
			d.run("read", func(ctx context.Context) error {
				rep, err := nodes[0].Read(ctx, client.ReadRequest{Attributes: []client.AttributePath{client.AttributeAt(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)}})
				if err != nil {
					return err
				}
				if v, _ := rep.Value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel); v.El.String != "the daemon" {
					t.Errorf("NodeLabel %q", v.El.String)
				}
				return nil
			})
			if standing, err := backup.Standing(dir); err != nil || standing {
				t.Errorf("a snapshot is left after both stores opened (%v)", err)
			}
		})
	}
}

// killedDaemon is the archive of a daemon in a process of its own that was killed while
// it wrote.
func killedDaemon(t *testing.T) (archived string, numbers map[string]datatype.EndpointNumber) {
	t.Helper()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestTheServingChild$", "-test.timeout=4m") //nolint:gosec // this test's own binary
	child.Env = append(os.Environ(), archiveChild+"="+dir)
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(3 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	serving := filepath.Join(dir, endpointsOf)
	for late := false; ; {
		if _, err := os.Stat(serving); err == nil || late {
			break
		}
		select {
		case <-deadline.C:
			late = true
		case <-tick.C:
		}
	}
	_ = child.Process.Kill()
	_ = child.Wait()
	b, err := os.ReadFile(serving)
	if err != nil {
		t.Fatalf("the child did not serve: %v", err)
	}
	if err := json.Unmarshal(b, &numbers); err != nil {
		t.Fatal(err)
	}
	return archive(t, dir), numbers
}

// refusingSealer makes a start fail after it has opened the store.
type refusingSealer struct{}

func (refusingSealer) Seal(_, _ []byte) ([]byte, error) { return nil, errRefused }
func (refusingSealer) Open(_, _ []byte) ([]byte, error) { return nil, errRefused }

var errRefused = errors.New("refused")
