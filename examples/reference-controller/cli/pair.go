// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	basicinfo "thingfabric.dev/go-fabric/cluster/spec/basicinformation"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/commissioner"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/secure/setup"
)

const defaultTimeout = 60 * time.Second

// pairing is what a code or the passcode and discriminator flags give:
// the code controller.Pair takes, and how the error names the device.
type pairing struct {
	code string
	what string
}

// parseCode reads a QR code ("MT:…") or a manual code (11 or 21 digits)
// with the facade's decoder (controller.ParsePairingCode).
func parseCode(code string) (pairing, error) {
	p, err := controller.ParsePairingCode(code)
	if err != nil {
		return pairing{}, err
	}
	what := fmt.Sprintf("long discriminator %d", p.Discriminator)
	if p.Manual {
		what = fmt.Sprintf("short discriminator %d", p.Discriminator)
	}
	return pairing{code: code, what: what}, nil
}

// parsePasscode is --passcode's text as a number, 0 when it is empty. The
// value is not echoed in the error: it is the passcode of the device being
// paired, and the text reaches a log.
func parsePasscode(arg string) (uint, error) {
	if arg == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(arg, 10, 32)
	if err != nil {
		return 0, errors.New("--passcode is not a decimal number")
	}
	return uint(n), nil
}

// codeOf is the QR code of a passcode and a long discriminator, the code
// controller.Pair takes for --passcode and --discriminator: no vendor or
// product (0 is unspecified), discovery on the IP network.
func codeOf(passcode uint32, discriminator uint16) (pairing, error) {
	qr, err := setup.QRCode(setup.Payload{Discriminator: discriminator, Passcode: passcode, DiscoveryCaps: setup.DiscoveryOnIP})
	if err != nil {
		return pairing{}, err
	}
	return pairing{code: qr, what: fmt.Sprintf("long discriminator %d", discriminator)}, nil
}

// networkOptions are the operational network the device is to join
// (commissioner.Options.WiFiNetwork, ThreadNetwork): the flow's network
// steps configure it when the device advertises Wi-Fi or Thread
// (ControllerCommissioningFlow.ts:624-654 at 2fc8945be, which runs them over
// BLE only).
func networkOptions(ssid, credentials, dataset string) (*commissioner.WiFiNetwork, *commissioner.ThreadNetwork, error) {
	var wifi *commissioner.WiFiNetwork
	var thread *commissioner.ThreadNetwork
	if ssid != "" {
		wifi = &commissioner.WiFiNetwork{SSID: ssid, Credentials: credentials}
	} else if credentials != "" {
		return nil, nil, errors.New("--wifi-credentials needs --wifi-ssid")
	}
	if dataset != "" {
		b, err := hex.DecodeString(dataset)
		if err != nil || len(b) == 0 {
			return nil, nil, fmt.Errorf("--thread-dataset is not a hex operational dataset: %w", err)
		}
		thread = &commissioner.ThreadNetwork{OperationalDataset: b}
	}
	return wifi, thread, nil
}

// The environment variables the secrets come from when their flag is not
// given, so they need not be on the command line, where ps shows them to every
// user of the machine and the shell history keeps them. The passcode's is the
// reference bridge's too.
const (
	wifiCredentialsEnv = "GOFABRIC_WIFI_CREDENTIALS" //nolint:gosec // G101: the variable's name, not a credential
	threadDatasetEnv   = "GOFABRIC_THREAD_DATASET"
	pairingCodeEnv     = "GOFABRIC_PAIRING_CODE"
	passcodeEnv        = "GOFABRIC_PASSCODE" //nolint:gosec // G101: the variable's name, not a credential
	proxyKeysEnv       = "GOFABRIC_BLUETOOTH_PROXY_KEYS"
	groupKeyEnv        = "GOFABRIC_GROUP_KEY"
)

// argumentsAreVisible ends the help text of a flag that takes a secret.
const argumentsAreVisible = " (a value on the command line is visible to the machine's other users)"

// secret is a secret flag's value: the flag's, read from the file it
// names when it starts with "@" (a trailing newline dropped), or the
// environment variable env when the flag is empty.
func secret(flagName, value, env string) (string, error) {
	if value == "" {
		return os.Getenv(env), nil
	}
	path, ok := strings.CutPrefix(value, "@")
	if !ok {
		return value, nil
	}
	b, err := os.ReadFile(path) //nolint:gosec // the operator names the file
	if err != nil {
		return "", fmt.Errorf("%s: %w", flagName, err)
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}

// setupSecrets are pair's --code and --passcode over their sources
// ([secret]). A flag that is given counts before a variable, the code before
// the passcode.
func setupSecrets(codeArg, passcodeArg string) (code string, passcode uint, err error) {
	if codeArg != "" || passcodeArg == "" {
		if code, err = secret("--code", codeArg, pairingCodeEnv); err != nil {
			return "", 0, err
		}
		if code = strings.TrimSpace(code); code != "" {
			return code, 0, nil
		}
	}
	if passcodeArg, err = secret("--passcode", passcodeArg, passcodeEnv); err != nil {
		return "", 0, err
	}
	passcode, err = parsePasscode(strings.TrimSpace(passcodeArg))
	return "", passcode, err
}

// keysFromFiles are the specs of a proxy flag, <name><sep><key>, a key that is
// @file read from it.
func keysFromFiles(flagName, sep string, specs []string) ([]string, error) {
	out := make([]string, 0, len(specs))
	for _, spec := range specs {
		if name, key, ok := strings.Cut(spec, sep); ok && strings.HasPrefix(key, "@") {
			key, err := secret(flagName, key, "")
			if err != nil {
				return nil, err
			}
			spec = name + sep + key
		}
		out = append(out, spec)
	}
	return out, nil
}

// withKeys is f with its API keys from their sources: a flag's key may be
// @file, and the keys of discovered proxies come from the environment when
// none is given, name=key separated by white space.
func (f ProxyFlags) withKeys() (ProxyFlags, error) {
	if f.Discover && len(f.Keys) == 0 {
		f.Keys = strings.Fields(os.Getenv(proxyKeysEnv))
	}
	var err error
	if f.Proxies, err = keysFromFiles("--bluetooth-proxy", ",", f.Proxies); err != nil {
		return ProxyFlags{}, err
	}
	if f.Keys, err = keysFromFiles("--bluetooth-proxy-key", "=", f.Keys); err != nil {
		return ProxyFlags{}, err
	}
	return f, nil
}

// networkSecrets is networkOptions over the secrets' sources ([secret]).
func networkSecrets(ssid, credentials, dataset string) (*commissioner.WiFiNetwork, *commissioner.ThreadNetwork, error) {
	credentials, err := secret("--wifi-credentials", credentials, wifiCredentialsEnv)
	if err != nil {
		return nil, nil, err
	}
	if dataset, err = secret("--thread-dataset", dataset, threadDatasetEnv); err != nil {
		return nil, nil, err
	}
	return networkOptions(ssid, credentials, dataset)
}

// errNoBLE is pair --ble in a build without a BLE central.
var errNoBLE = errors.New("this build has no BLE; build ble/bluez/cmd/reference-controller")

// errNoProxies is --bluetooth-proxy in a build without the ESPHome proxies.
var errNoProxies = errors.New("this build has no ESPHome Bluetooth proxies; build ble/esphome/cmd/reference-controller")

// stringsFlag is a repeatable string flag.
type stringsFlag []string

func (f *stringsFlag) String() string { return strings.Join(*f, " ") }

func (f *stringsFlag) Set(s string) error { *f = append(*f, s); return nil }

// errBLENeedsNetwork is pair --ble without the network the device is to join.
var errBLENeedsNetwork = errors.New("pair --ble needs --wifi-ssid and --wifi-credentials, or --thread-dataset: a device on BLE has no network yet")

// cmdPair is controller.Pair: discovery over DNS-SD by the code's
// discriminator, PASE, attestation, NOC, the registry's record.
// --wifi-ssid / --wifi-credentials and --thread-dataset give the
// operational network the flow configures on a Wi-Fi or Thread device
// (PairOptions.WiFi, Thread). --ble finds the device by its BLE
// advertisement instead and runs PASE over BTP (PairOptions.BLE); the
// network steps then put it on the network, where operational discovery
// finds it over DNS-SD.
func cmdPair(e *env, args []string) error { //nolint:funlen // one flag per line: the command's whole surface, BLE adapter and proxies included
	var code, label string
	var passcode, discriminator uint
	var passcodeArg string
	var nodeIDArg string
	var wifiSSID, wifiCredentials, threadDataset string
	var useBLE bool
	var bleAdapter string
	var proxies, proxyKeys stringsFlag
	var discoverProxies, allowPlaintext bool
	pos, err := parseArgs(e, "pair", args, func(fs *flag.FlagSet) {
		fs.BoolVar(&useBLE, "ble", false, "find the device over BLE and commission it over BTP (needs the BLE build, and --wifi-ssid or --thread-dataset)")
		fs.StringVar(&bleAdapter, "ble-adapter", "hci0", "the Bluetooth adapter for --ble")
		fs.Var(&proxies, "bluetooth-proxy", "an ESPHome Bluetooth proxy for --ble instead of an adapter: host[:port][,key], the key or @file; repeatable (needs the ESPHome build)"+argumentsAreVisible)
		fs.BoolVar(&discoverProxies, "bluetooth-proxy-discover", false, "find ESPHome Bluetooth proxies over DNS-SD for --ble, beside any --bluetooth-proxy (needs the ESPHome build)")
		fs.Var(&proxyKeys, "bluetooth-proxy-key", "the API key of a discovered proxy: name=key, the name its device name or MAC, the key or @file; repeatable (with --bluetooth-proxy-discover); default $"+proxyKeysEnv+", separated by spaces"+argumentsAreVisible)
		fs.BoolVar(&allowPlaintext, "bluetooth-proxy-allow-plaintext", false, "dial a discovered proxy that has no --bluetooth-proxy-key over the plaintext API, which authenticates neither side; off, such a proxy is skipped (with --bluetooth-proxy-discover)")
		fs.StringVar(&wifiSSID, "wifi-ssid", "", "the SSID of the Wi-Fi network the device is to join")
		fs.StringVar(&wifiCredentials, "wifi-credentials", "", "the Wi-Fi network's passphrase (with --wifi-ssid), or @file; default $"+wifiCredentialsEnv+argumentsAreVisible)
		fs.StringVar(&threadDataset, "thread-dataset", "", "the Thread operational dataset the device is to join, as hex, or @file; default $"+threadDatasetEnv+argumentsAreVisible)
		fs.StringVar(&code, "code", "", "the QR code (MT:…) or the manual code (11 or 21 digits), or @file; default $"+pairingCodeEnv+argumentsAreVisible)
		// The passcode is parsed as text and converted below: package
		// flag reports a value its own parser refuses as `invalid value
		// "<value>"`, the passcode in the text that reaches a log.
		fs.StringVar(&passcodeArg, "passcode", "", "the setup passcode (with --discriminator, instead of --code), or @file; default $"+passcodeEnv+argumentsAreVisible)
		fs.UintVar(&discriminator, "discriminator", 0, "the 12-bit long discriminator")
		fs.StringVar(&nodeIDArg, "node-id", "", "the node id to assign (default random)")
		fs.StringVar(&label, "label", "", "writes the node's BasicInformation.NodeLabel after pairing")
	})
	if err != nil {
		return err
	}
	if err := wantArgs("pair", pos, 0, 0); err != nil {
		return err
	}
	if code, passcode, err = setupSecrets(code, passcodeArg); err != nil {
		return err
	}
	var pr pairing
	switch {
	case code != "":
		if pr, err = parseCode(code); err != nil {
			return err
		}
	case passcode != 0:
		if discriminator > setup.MaxDiscriminator || passcode > 0x7FFFFFF {
			return errors.New("--discriminator or --passcode out of range")
		}
		if !setup.IsValidPasscode(uint32(passcode)) {
			// The value is not echoed: it is the passcode of the device
			// being paired, and the text reaches a log.
			return errors.New("--passcode is not a valid setup passcode: zero, above 99999998 or one of the disallowed values")
		}
		if pr, err = codeOf(uint32(passcode), uint16(discriminator)); err != nil {
			return err
		}
	default:
		return fmt.Errorf("usage: %s", commands["pair"].usage)
	}
	wifi, thread, err := networkSecrets(wifiSSID, wifiCredentials, threadDataset)
	if err != nil {
		return err
	}
	pf := ProxyFlags{Proxies: proxies, Discover: discoverProxies, Keys: proxyKeys, AllowPlaintext: allowPlaintext}
	viaProxies, err := pf.check(e)
	if err != nil {
		return err
	}
	if pf, err = pf.withKeys(); err != nil {
		return err
	}
	useBLE = useBLE || viaProxies
	if useBLE {
		if !pf.set() && e.central == nil {
			return errNoBLE
		}
		if wifi == nil && thread == nil {
			return errBLENeedsNetwork
		}
	}
	var nodeID datatype.NodeID
	if nodeIDArg != "" {
		if nodeID, err = parseNodeID(nodeIDArg); err != nil {
			return err
		}
	}
	e.attests = true
	return withStack(e, func(s *stack) error {
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		opts := controller.PairOptions{
			AutoSubscribe: client.AutoSubscribeOff, OnAttestationFailure: s.policy, WiFi: wifi, Thread: thread,
			NodeID: nodeID,
		}
		over := ""
		if useBLE {
			var central Central
			var err error
			if pf.set() {
				if central, err = e.proxies(ctx, pf, e.log); err != nil {
					return fmt.Errorf("bluetooth proxies: %w", err)
				}
			} else if central, err = e.central(ctx, bleAdapter); err != nil {
				return fmt.Errorf("ble adapter %s: %w", bleAdapter, err)
			}
			defer func() { _ = central.Close() }()
			opts.BLE, over = central, " over BLE"
		}
		n, err := s.ctl.Pair(ctx, controller.ByCode(pr.code), opts)
		switch {
		case errors.Is(err, controller.ErrNoDevice):
			return fmt.Errorf("no commissionable device with %s answered%s: %w", pr.what, over, err)
		case err != nil:
			return fmt.Errorf("pairing: %w", err)
		}
		addr, _ := n.PeerAddress()
		if label != "" {
			if err := setNodeLabel(ctx, n, label); err != nil {
				e.log.Warn("controller.pair.label", "err", err)
			}
		}
		e.printf("paired node %d (0x%016X) as %s\n", addr.NodeID, addr.NodeID, n.ID())
		printDevice(e, n)
		return nil
	})
}

// setNodeLabel writes BasicInformation.NodeLabel.
func setNodeLabel(ctx context.Context, n *client.Node, label string) error {
	v, err := encodeArg(spec.AttributeField(basicinfo.Definition(n.Version()).Attribute(basicinfo.AttrNodeLabel)), fmt.Sprintf("%q", label))
	if err != nil {
		return err
	}
	st, err := n.Write(ctx, []interaction.WriteRequest{{
		Path:  im.ConcreteAttributePath{Endpoint: 0, Cluster: basicinfo.ClusterID, Attribute: basicinfo.AttrNodeLabel, HasEndpoint: true, HasCluster: true, HasAttribute: true},
		Value: interaction.Raw(v),
	}}, interaction.WriteOptions{})
	if err != nil {
		return err
	}
	return st.Err()
}

// printDevice prints the device view of the node's image: each endpoint,
// its device type and its clusters.
func printDevice(e *env, n *client.Node) {
	eps := n.Endpoints()
	sort.Slice(eps, func(i, j int) bool { return eps[i].Number() < eps[j].Number() })
	for _, ep := range eps {
		kind := fmt.Sprintf("device type 0x%04X", ep.DeviceType())
		if d := ep.Device(); d != nil {
			kind = fmt.Sprintf("%s (0x%04X)", d.Name, d.ID)
		}
		names := make([]string, 0, len(ep.Clusters()))
		for _, c := range ep.Clusters() {
			names = append(names, c.Name())
		}
		sort.Strings(names)
		e.printf("  endpoint %d: %s: %s\n", ep.Number(), kind, strings.Join(names, ", "))
	}
}

// cmdUnpair: RemoveFabric on the node, then the registry's record is
// deleted (client.Registry.Decommission).
func cmdUnpair(e *env, args []string) error {
	pos, err := parseArgs(e, "unpair", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs("unpair", pos, 1, 1); err != nil {
		return err
	}
	return withStack(e, func(s *stack) error {
		n, id, err := s.node(pos[0])
		if err != nil {
			return err
		}
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		if err := s.reg.Decommission(ctx, n); err != nil {
			return fmt.Errorf("unpair: %w", err)
		}
		e.printf("unpaired node %d (0x%016X)\n", id, id)
		return nil
	})
}

// verdict is the node's conformance: the worst of its endpoints'.
func verdict(n *client.Node) client.ConformanceStatus {
	worst := client.ConformanceClean
	rank := map[client.ConformanceStatus]int{client.ConformanceClean: 0, client.ConformanceUnknown: 1, client.ConformanceIncomplete: 2, client.ConformanceViolated: 3}
	eps := n.Endpoints()
	if len(eps) == 0 {
		return client.ConformanceUnknown
	}
	for _, ep := range eps {
		if st := ep.Conformance().Status; rank[st] > rank[worst] {
			worst = st
		}
	}
	return worst
}

// cmdNodes lists every record with reachability (a read of
// BasicInformation.NodeLabel within --timeout, 5s here by default) and the
// conformance verdict of its image.
func cmdNodes(e *env, args []string) error {
	pos, err := parseArgs(e, "nodes", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs("nodes", pos, 0, 0); err != nil {
		return err
	}
	return withStack(e, func(s *stack) error {
		nodes := s.reg.Nodes()
		sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID() < nodes[j].ID() })
		if len(nodes) == 0 {
			e.println("no paired nodes")
		}
		for _, n := range nodes {
			if err := n.LoadError(); err != nil {
				e.printf("%s: unavailable: %v\n", n.ID(), err)
				continue
			}
			addr, ok := n.PeerAddress()
			if !ok {
				e.printf("%s: not commissioned\n", n.ID())
				continue
			}
			reach := "reachable"
			ctx, cancel := context.WithTimeout(e.ctx, e.opts.timeout.or(5*time.Second))
			label, err := readNodeLabel(ctx, n)
			cancel()
			if err != nil {
				reach = "unreachable (" + err.Error() + ")"
			}
			e.printf("%d (0x%016X) %s label=%q %s conformance=%s\n", addr.NodeID, addr.NodeID, n.ID(), label, reach, verdict(n))
		}
		return nil
	})
}

func readNodeLabel(ctx context.Context, n *client.Node) (string, error) {
	rep, err := n.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{
		{Endpoint: 0, Cluster: basicinfo.ClusterID, Attribute: basicinfo.AttrNodeLabel, HasEndpoint: true, HasCluster: true, HasAttribute: true},
	}})
	if err != nil {
		return "", err
	}
	v, ok := rep.Value(0, basicinfo.ClusterID, basicinfo.AttrNodeLabel)
	if !ok {
		return "", errors.New("no NodeLabel")
	}
	return spec.DecodeString(v)
}

// cmdNode prints the node's full image after a wildcard read: every
// endpoint, its device type and conformance, every cluster and every
// attribute value.
func cmdNode(e *env, args []string) error {
	pos, err := parseArgs(e, "node", args, nil)
	if err != nil {
		return err
	}
	if err := wantArgs("node", pos, 1, 1); err != nil {
		return err
	}
	return withStack(e, func(s *stack) error {
		n, id, err := s.node(pos[0])
		if err != nil {
			return err
		}
		ctx, cancel := e.timeoutCtx()
		defer cancel()
		if _, err := n.Read(ctx, client.ReadRequest{Attributes: []im.ConcreteAttributePath{{}}, IncludeKnownVersions: true}); err != nil {
			return fmt.Errorf("read: %w", err)
		}
		e.printf("node %d (0x%016X) %s conformance=%s\n", id, id, n.ID(), verdict(n))
		eps := n.Endpoints()
		sort.Slice(eps, func(i, j int) bool { return eps[i].Number() < eps[j].Number() })
		for _, ep := range eps {
			kind := fmt.Sprintf("0x%04X", ep.DeviceType())
			if d := ep.Device(); d != nil {
				kind = fmt.Sprintf("%s (0x%04X)", d.Name, d.ID)
			}
			e.printf("endpoint %d: %s conformance=%s\n", ep.Number(), kind, ep.Conformance().Status)
			cls := ep.Clusters()
			sort.Slice(cls, func(i, j int) bool { return cls[i].ID() < cls[j].ID() })
			for _, c := range cls {
				e.printf("  %s (0x%04X) revision %d\n", c.Name(), c.ID(), c.Revision())
				for _, attr := range c.AttributeList() {
					v, ok := c.Value(attr)
					if !ok {
						continue
					}
					name, a := attributeName(c.Definition(), attr)
					var field *spec.Field
					if a != nil {
						field = spec.AttributeField(a)
					}
					e.printf("    %s = %s\n", name, valueJSON(field, v))
				}
			}
		}
		return nil
	})
}
