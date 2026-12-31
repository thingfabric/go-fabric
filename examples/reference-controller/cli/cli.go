// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package cli is the reference controller's command line: the module's
// controller role as a tool that pairs Matter nodes over IP or BLE, reads,
// writes, invokes and subscribes, creates groups and bindings and serves an
// OTA image. Its fabric — the CA, the fabric record, the client registry
// and the DCL trust store — lives in one SQLite database (--db), so every
// run is the same fabric and every node it paired still trusts it.
//
// Three programs run it: examples/reference-controller (no BLE),
// ble/bluez/cmd/reference-controller (BLE over BlueZ) and
// ble/esphome/cmd/reference-controller (BLE through ESPHome Bluetooth
// proxies), the last two modules of their own, so the main module never
// imports godbus or a Noise library — ADR 0024 decision 3. They differ only
// in [Options.Central] and [Options.Proxies].
//
// It is an example, not API (README.md §API stability): copy from it, do
// not build against it. The README beside the program lists every command.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"

	"thingfabric.dev/go-fabric/controller/ble"
)

// Options is what the program that runs the command line supplies.
type Options struct {
	// Central opens the BLE central on an adapter (--ble-adapter) for
	// pair --ble; nil is a build without BLE. ctx bounds the opening,
	// not the central.
	Central func(ctx context.Context, adapter string) (Central, error)
	// Proxies opens the BLE central over ESPHome Bluetooth proxies
	// (--bluetooth-proxy host[:port][,key], repeatable;
	// --bluetooth-proxy-discover with --bluetooth-proxy-key name=key,
	// repeatable, and --bluetooth-proxy-allow-plaintext) for pair; nil is
	// a build without them. ctx bounds the opening, not the central.
	Proxies func(ctx context.Context, flags ProxyFlags, log *slog.Logger) (Central, error)
}

// Central is the BLE central [Options.Central] and [Options.Proxies] open:
// pair commissions over it and closes it when the pairing ended.
type Central interface {
	ble.Central
	io.Closer
}

// ProxyFlags are pair's ESPHome Bluetooth proxy flags.
type ProxyFlags struct {
	// Proxies are the --bluetooth-proxy specs, host[:port][,key].
	Proxies []string
	// Discover is --bluetooth-proxy-discover: find the proxies over
	// DNS-SD as well.
	Discover bool
	// Keys are the --bluetooth-proxy-key specs, name=key, the keys of
	// discovered proxies by name or MAC.
	Keys []string
	// AllowPlaintext is --bluetooth-proxy-allow-plaintext: a discovered
	// proxy without a key in Keys is dialled over the plaintext API
	// (esphome.DiscoverOptions.AllowPlaintext). Off by default: such a
	// proxy is skipped, since the plaintext API authenticates neither side.
	AllowPlaintext bool
}

// set reports whether a proxy flag is given.
func (f ProxyFlags) set() bool { return len(f.Proxies) > 0 || f.Discover }

// check validates the proxy flags against the build; true when they ask
// for BLE through proxies.
func (f ProxyFlags) check(e *env) (bool, error) {
	if len(f.Keys) > 0 && !f.Discover {
		return false, errors.New("--bluetooth-proxy-key needs --bluetooth-proxy-discover")
	}
	if f.AllowPlaintext && !f.Discover {
		return false, errors.New("--bluetooth-proxy-allow-plaintext needs --bluetooth-proxy-discover")
	}
	if !f.set() {
		return false, nil
	}
	if e.proxies == nil {
		return true, errNoProxies
	}
	return true, nil
}

// stderr is where the log and the usage go.
var stderr io.Writer = os.Stderr

// globalOptions are the flags every command takes.
type globalOptions struct {
	db          string
	dcl         string
	attestation string
	logLevel    string
	listen      string
	interfaces  stringsFlag
	nodeListen  string
	timeout     durationFlag
	caKey       string
	sealKey     string
	trust       string
	trustDir    string
}

// defaultOptions are the flags' defaults.
func defaultOptions() *globalOptions {
	return &globalOptions{db: "reference-controller.db", dcl: "off", logLevel: "warn", listen: "[::]:0", nodeListen: "[::]:0", trust: "development"}
}

// register defines the global flags on fs with o's current values as
// their defaults, so a command's own flag set — which defines them again,
// for flags after the command — keeps what was parsed before it.
func (o *globalOptions) register(fs *flag.FlagSet) {
	fs.StringVar(&o.db, "db", o.db, "the SQLite database holding the CA, the fabric, the paired nodes and the DCL trust store")
	fs.StringVar(&o.dcl, "dcl", o.dcl, "the online Distributed Compliance Ledger on top of the trust set: prod, testnet or off")
	fs.StringVar(&o.trust, "trust", o.trust, "the attestation trust set: development (DCL snapshot and CSA test PAAs), production (DCL snapshot) or none (no chain check)")
	fs.StringVar(&o.trustDir, "trust-dir", o.trustDir, "a DCL snapshot directory (paa/, cd-signers/, SOURCE) in place of the embedded one")
	fs.StringVar(&o.attestation, "attestation", o.attestation, "on an attestation finding: accept, reject or ask (default ask on a terminal, reject otherwise)")
	fs.StringVar(&o.logLevel, "log-level", o.logLevel, "log level: debug, info, warn or error")
	fs.StringVar(&o.listen, "listen", o.listen, "the controller's UDP address")
	fs.Var(&o.interfaces, "interface", "hold the controller to this network interface, by name (repeatable; default every interface)")
	// Read nowhere since the second node was retired (#416); kept until the
	// flag's removal so a script that passes it still runs.
	fs.StringVar(&o.nodeListen, "node-listen", o.nodeListen, "deprecated: no effect since v0.18.0, which retired the controller's second node (the group sender and the OTA provider use --listen); will be removed")
	fs.Var(&o.timeout, "timeout", "how long a command waits for the network (default 60s)")
	fs.StringVar(&o.caKey, "ca-key", o.caKey, "the CA root key outside the database: file:<path> (passphrase from "+passphraseEnv+")")
	fs.StringVar(&o.sealKey, "seal-key", o.sealKey, "seal the database's secrets under a key outside it: file:<path>, 64 hex digits (a missing file is created with a new key); every later run needs it")
}

// command is one subcommand: its usage line and its function.
type command struct {
	usage string
	run   func(e *env, args []string) error
}

// commands is every subcommand. "group", "ota" and "window" dispatch on
// their second word. It is filled in init: the commands' usage errors
// refer to it.
var commands map[string]command

func init() {
	commands = map[string]command{
		"pair":      {"pair --code <MT:… | 11 or 21 digits | @file> | --passcode <N | @file> --discriminator N [--node-id N] [--label L] [--wifi-ssid S --wifi-credentials C | --thread-dataset HEX] [--ble [--ble-adapter hci0 | --bluetooth-proxy host[:port][,key] … | --bluetooth-proxy-discover [--bluetooth-proxy-key name=key …] [--bluetooth-proxy-allow-plaintext]]]", cmdPair},
		"discover":  {"discover [--code <MT:… | 11 or 21 digits | @file> | --discriminator N] [--first]", cmdDiscover},
		"unpair":    {"unpair <node>", cmdUnpair},
		"nodes":     {"nodes", cmdNodes},
		"node":      {"node <node>", cmdNode},
		"read":      {"read <node> <ep>/<Cluster>/<Attribute>…", cmdRead},
		"write":     {"write <node> <ep>/<Cluster>/<Attribute> <json> [--timed ms]", cmdWrite},
		"invoke":    {"invoke <node> <ep>/<Cluster>/<Command> [<json>] [--timed ms]", cmdInvoke},
		"subscribe": {"subscribe <node> <path>… [--min s] [--max s] [--count n]", cmdSubscribe},
		"events":    {"events <node> <ep>/<Cluster>/<Event>…", cmdEvents},
		"group":     {"group create <id> [--key <hex|@file|random>] --nodes <n,n…> --endpoints <e,e…> [--address group|iana] | group send <id> <Cluster>/<Command> [<json>]", cmdGroup},
		"bind":      {"bind <node> <ep> --to <node>/<ep>[/<Cluster>] | --group <id>", cmdBind},
		"unbind":    {"unbind <node> <ep> --to <node>/<ep>[/<Cluster>]", cmdUnbind},
		"links":     {"links [--cached]", cmdLinks},
		"ota":       {"ota serve --image <file> [--version N] [--vendor N] [--product N] [--announce <node>] [--once] [--yes]", cmdOTA},
		"window":    {"window open <node> [--timeout s] [--basic] | window revoke <node>", cmdWindow},
	}
}

// env is what a command runs with.
type env struct {
	ctx    context.Context
	opts   *globalOptions
	stdin  io.Reader
	stdout io.Writer
	// outMu serialises stdout: the OTA provider's offer (asked on the
	// bridge's receive goroutine) and the serving command's own lines
	// write concurrently.
	outMu sync.Mutex
	log   *slog.Logger
	// attests is set by a command that commissions a device: only it
	// opens the DCL trust store.
	attests bool
	// central is Options.Central.
	central func(ctx context.Context, adapter string) (Central, error)
	// proxies is Options.Proxies.
	proxies func(ctx context.Context, flags ProxyFlags, log *slog.Logger) (Central, error)
	// ownNode is set by a command that needs the controller as a node of
	// its fabric — the group sender, the OTA provider (group, ota): the
	// stack opens the controller with its OTA push. The name is from the
	// time the tool ran a second node for it (self.go).
	ownNode bool
}

// Run is the tool: args without the program name. A command that fails
// returns its error, which the program prints before it exits 1; a usage
// request returns flag.ErrHelp.
func Run(args []string, stdin io.Reader, stdout io.Writer, o Options) error {
	opts := defaultOptions()
	fs := flag.NewFlagSet("reference-controller", flag.ContinueOnError)
	fs.SetOutput(stderr)
	opts.register(fs)
	fs.Usage = func() { usage(fs) }
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		usage(fs)
		return errors.New("no command")
	}
	name := fs.Arg(0)
	cmd, ok := commands[name]
	if !ok {
		usage(fs)
		return fmt.Errorf("unknown command %q", name)
	}
	log, err := newLogger(opts.logLevel)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(baseContext(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cmd.run(&env{ctx: ctx, opts: opts, stdin: stdin, stdout: stdout, log: log, central: o.Central, proxies: o.Proxies}, fs.Args()[1:])
}

// baseContext is the context every run derives from; a test replaces it.
var baseContext = context.Background

func newLogger(levelName string) (*slog.Logger, error) {
	var level slog.Level
	if err := level.UnmarshalText([]byte(levelName)); err != nil {
		return nil, fmt.Errorf("--log-level %q: %w", levelName, err)
	}
	return slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})), nil
}

func usage(fs *flag.FlagSet) {
	_, _ = fmt.Fprintln(stderr, "usage: reference-controller [flags] <command> [arguments]")
	_, _ = fmt.Fprintln(stderr, "\ncommands:")
	names := make([]string, 0, len(commands))
	for n := range commands {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		_, _ = fmt.Fprintln(stderr, "  "+commands[n].usage)
	}
	_, _ = fmt.Fprintln(stderr, "\nflags (before or after the command):")
	fs.PrintDefaults()
}

// parseArgs parses a command's flags wherever they appear among its
// positional arguments ("--" ends the flags) and returns the positionals.
func parseArgs(e *env, name string, args []string, define func(fs *flag.FlagSet)) ([]string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	e.opts.register(fs)
	if define != nil {
		define(fs)
	}
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			// A --log-level after the command applies too.
			log, err := newLogger(e.opts.logLevel)
			if err != nil {
				return nil, err
			}
			e.log = log
			return pos, nil
		}
		// flag stops at "--" too, having consumed it: everything after is
		// positional.
		if len(args) > len(rest) && args[len(args)-len(rest)-1] == "--" {
			return append(pos, rest...), nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

// wantArgs checks the number of positional arguments.
func wantArgs(cmd string, pos []string, minN, maxN int) error {
	if len(pos) < minN || (maxN >= 0 && len(pos) > maxN) {
		return fmt.Errorf("usage: %s", commands[cmd].usage)
	}
	return nil
}

// isTerminal reports whether r is a character device (an interactive
// stdin).
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// printf writes to the command's output; a failed write to stdout is
// not an error a command can do anything about.
func (e *env) printf(format string, args ...any) {
	e.outMu.Lock()
	defer e.outMu.Unlock()
	_, _ = fmt.Fprintf(e.stdout, format, args...)
}

func (e *env) println(args ...any) {
	e.outMu.Lock()
	defer e.outMu.Unlock()
	_, _ = fmt.Fprintln(e.stdout, args...)
}

// writeJSON encodes v as one line on stdout under the same lock.
func (e *env) writeJSON(v any) error {
	e.outMu.Lock()
	defer e.outMu.Unlock()
	return json.NewEncoder(e.stdout).Encode(v)
}

// confirm asks a yes/no question on the console.
func confirm(e *env, question string) bool {
	e.printf("%s [y/N] ", question)
	var b strings.Builder
	buf := make([]byte, 1)
	for {
		n, err := e.stdin.Read(buf)
		if n == 1 {
			if buf[0] == '\n' {
				break
			}
			b.WriteByte(buf[0])
		}
		if err != nil {
			break
		}
	}
	ans := strings.ToLower(strings.TrimSpace(b.String()))
	return ans == "y" || ans == "yes"
}
