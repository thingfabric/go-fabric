// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPairNetworkOptions: --wifi-ssid / --wifi-credentials and
// --thread-dataset become the commissioner's network options.
func TestPairNetworkOptions(t *testing.T) {
	wifi, thread, err := networkOptions("lab", "secret", "0e080000000000010000")
	if err != nil || wifi == nil || wifi.SSID != "lab" || wifi.Credentials != "secret" || thread == nil || !bytes.Equal(thread.OperationalDataset, []byte{0x0e, 0x08, 0, 0, 0, 0, 0, 1, 0, 0}) {
		t.Fatalf("networkOptions = %+v %+v %v", wifi, thread, err)
	}
	if wifi, thread, err := networkOptions("", "", ""); wifi != nil || thread != nil || err != nil {
		t.Fatalf("no network: %+v %+v %v", wifi, thread, err)
	}
	if _, _, err := networkOptions("", "secret", ""); err == nil || !strings.Contains(err.Error(), "--wifi-ssid") {
		t.Fatalf("credentials without SSID: %v", err)
	}
	if _, _, err := networkOptions("", "", "zz"); err == nil || !strings.Contains(err.Error(), "--thread-dataset") {
		t.Fatalf("bad dataset: %v", err)
	}
	stderr = &bytes.Buffer{}
	if err := run([]string{"--db", t.TempDir() + "/x.db", "pair", "--passcode", "20202021", "--wifi-credentials", "x"}, strings.NewReader(""), &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "--wifi-ssid") {
		t.Fatalf("pair: %v", err)
	}
}

// TestNetworkSecretSources: a network secret comes from its flag, from the
// file an "@" flag names, or from the environment when the flag is empty,
// so it need not be on the command line.
//
//nolint:paralleltest // sets the environment
func TestNetworkSecretSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "psk")
	if err := os.WriteFile(path, []byte("from-a-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(wifiCredentialsEnv, "from-the-env")
	for _, c := range []struct{ value, want string }{
		{"on-the-line", "on-the-line"},
		{"@" + path, "from-a-file"},
		{"", "from-the-env"},
	} {
		if got, err := secret("--wifi-credentials", c.value, wifiCredentialsEnv); err != nil || got != c.want {
			t.Errorf("secret(%q) = %q, %v; want %q", c.value, got, err, c.want)
		}
	}
	if _, err := secret("--thread-dataset", "@"+filepath.Join(t.TempDir(), "missing"), threadDatasetEnv); err == nil || !strings.Contains(err.Error(), "--thread-dataset") {
		t.Errorf("a missing file: %v, want the flag named", err)
	}
}

// TestPairMalformedPasscodeIsNotEchoed: a --passcode that is not a
// decimal number is refused with a message that names the flag and not
// the value, neither in the error nor on stderr — package flag, which
// prints a failing value, parses it as text.
func TestPairMalformedPasscodeIsNotEchoed(t *testing.T) {
	const secret = "2468135x"
	var log bytes.Buffer
	stderr = &log
	err := run([]string{"--db", t.TempDir() + "/x.db", "pair", "--passcode", secret, "--discriminator", "3840"}, strings.NewReader(""), &bytes.Buffer{})
	if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(log.String(), secret) || !strings.Contains(err.Error(), "--passcode") {
		t.Fatalf("pair --passcode %s = %v, stderr %q: want a refusal that names the flag and not the value", secret, err, log.String())
	}
}

// TestSetupSecretSources: the setup code, the passcode, the proxies' API keys
// and the group key come from a file or the environment as the network secrets
// do; a flag counts before a variable.
//
//nolint:paralleltest // sets the environment
func TestSetupSecretSources(t *testing.T) {
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return "@" + path
	}
	codeFile, passcodeFile, keyFile := file("code", "34970112332"), file("passcode", "20202021"), file("key", "S0VZ=")
	for _, c := range []struct {
		name, code, passcode, codeEnv, passcodeEnv string
		wantCode                                   string
		wantPasscode                               uint
	}{
		{name: "code file", code: codeFile, passcodeEnv: "20202024", wantCode: "34970112332"},
		{name: "code variable", codeEnv: "MT:X", passcodeEnv: "20202024", wantCode: "MT:X"},
		{name: "passcode file", passcode: passcodeFile, codeEnv: "MT:X", wantPasscode: 20202021},
		{name: "passcode variable", passcodeEnv: "20202024", wantPasscode: 20202024},
		{name: "none"},
	} {
		t.Setenv(pairingCodeEnv, c.codeEnv)
		t.Setenv(passcodeEnv, c.passcodeEnv)
		if code, passcode, err := setupSecrets(c.code, c.passcode); err != nil || code != c.wantCode || passcode != c.wantPasscode {
			t.Errorf("%s: %q, %d, %v", c.name, code, passcode, err)
		}
	}

	t.Setenv(proxyKeysEnv, "kitchen=K1  hall="+keyFile)
	pf, err := ProxyFlags{Discover: true, Proxies: []string{"a.local", "b.local:6054,K2", "c.local," + keyFile}}.withKeys()
	if err != nil || strings.Join(pf.Proxies, " ") != "a.local b.local:6054,K2 c.local,S0VZ=" || strings.Join(pf.Keys, " ") != "kitchen=K1 hall=S0VZ=" {
		t.Errorf("proxies %q, keys %q, %v", pf.Proxies, pf.Keys, err)
	}
	if pf, err = (ProxyFlags{Discover: true, Keys: []string{"hall=K3"}}).withKeys(); err != nil || strings.Join(pf.Keys, " ") != "hall=K3" {
		t.Errorf("a key flag beside the variable: %q, %v", pf.Keys, err)
	}
	if pf, err = (ProxyFlags{Proxies: []string{"a.local"}}).withKeys(); err != nil || len(pf.Keys) != 0 {
		t.Errorf("the variable without discovery: %q, %v", pf.Keys, err)
	}
	if _, err := (ProxyFlags{Proxies: []string{"a.local,@" + dir + "/missing"}}).withKeys(); err == nil || !strings.Contains(err.Error(), "--bluetooth-proxy") {
		t.Errorf("a missing key file: %v", err)
	}

	const hexKey = "000102030405060708090a0b0c0d0e0f"
	t.Setenv(groupKeyEnv, hexKey)
	for _, arg := range []string{"", hexKey, "hex:" + hexKey, file("group", hexKey)} {
		if key, err := epochKey(arg); err != nil || !bytes.Equal(key, []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}) {
			t.Errorf("--key %q: %x, %v", arg, key, err)
		}
	}
	if key, err := epochKey("random"); err != nil || len(key) != 16 || key[0] == 0 && key[1] == 1 && key[2] == 2 {
		t.Errorf("--key random beside the variable: %x, %v", key, err)
	}
	t.Setenv(groupKeyEnv, "")
	if key, err := epochKey(""); err != nil || len(key) != 16 {
		t.Errorf("no key: %x, %v", key, err)
	}
	if _, err := epochKey("0badkey"); err == nil || strings.Contains(err.Error(), "0badkey") {
		t.Errorf("a malformed key: %v, want a refusal without the value", err)
	}
}
