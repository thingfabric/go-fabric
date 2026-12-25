// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2022 Project CHIP Authors, Apache-2.0.

package mdns_test

import (
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/mdns"
)

// ---- helpers ----

func validService(t *testing.T) mdns.Service {
	t.Helper()
	return mdns.Service{
		InstanceName: "9C71D38FBE48F2E5-0000000012345678",
		ServiceType:  mdns.ServiceTypeOperational,
		Port:         5540,
		HostName:     "go-fabric",
		Addresses:    []net.IP{net.ParseIP("192.168.1.1")},
		TXT: []mdns.TXTRecord{
			{Key: "SII", Value: "5000"},
			{Key: "SAI", Value: "300"},
			{Key: "T", Value: "6"},
		},
	}
}

func operationalCfg() mdns.OperationalServiceConfig {
	return mdns.OperationalServiceConfig{
		CompressedFabricID:    [8]byte{0x9C, 0x71, 0xD3, 0x8F, 0xBE, 0x48, 0xF2, 0xE5},
		NodeID:                0x0000000012345678,
		Port:                  5540,
		HostName:              "go-fabric",
		Addresses:             []net.IP{net.ParseIP("fd11::1")},
		SessionIdleInterval:   5000,
		SessionActiveInterval: 300,
	}
}

func commissionableCfg() mdns.CommissionableServiceConfig {
	return mdns.CommissionableServiceConfig{
		InstanceID:        [8]byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x11, 0x22},
		Discriminator:     0xA5C, // long=2652, short=(2652>>8)&0x0F = 0x0A = 10
		VendorID:          0x1234,
		ProductID:         0x5678,
		CommissioningMode: 1,
		DeviceTypeID:      0x000E,
		Port:              5540,
		HostName:          "go-fabric",
		Addresses:         []net.IP{net.ParseIP("fd11::1")},
	}
}

// ---- Service.Validate success ----

func TestService_Validate_Success(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate on valid service: %v", err)
	}
}

// ---- Service.Validate failures ----

func TestService_Validate_EmptyInstanceName(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.InstanceName = ""
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for empty InstanceName, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

func TestService_Validate_InstanceNameTooLong(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.InstanceName = strings.Repeat("x", 64)
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for InstanceName > 63 chars, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

func TestService_Validate_UnknownServiceType(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.ServiceType = "_unknown._tcp"
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for unknown ServiceType, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

func TestService_Validate_ZeroPort(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.Port = 0
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for Port=0, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

func TestService_Validate_EmptyHostName(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.HostName = ""
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for empty HostName, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

func TestService_Validate_EmptyTXTKey(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.TXT = append(svc.TXT, mdns.TXTRecord{Key: "", Value: "val"})
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for empty TXT key, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

func TestService_Validate_TXTKeyValueExceeds255(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.TXT = append(svc.TXT, mdns.TXTRecord{
		Key:   "KEY",
		Value: strings.Repeat("v", 253),
	})
	err := svc.Validate()
	if err == nil {
		t.Fatal("expected error for TXT key+value > 255, got nil")
	}
	if !errors.Is(err, mdns.ErrInvalidService) {
		t.Fatalf("expected ErrInvalidService, got %v", err)
	}
}

// ---- MarshalTXT ----

func TestService_MarshalTXT_SortedAlphabetically(t *testing.T) {
	t.Parallel()
	svc := mdns.Service{
		TXT: []mdns.TXTRecord{
			{Key: "T", Value: "6"},
			{Key: "SAI", Value: "300"},
			{Key: "SII", Value: "5000"},
		},
	}
	got := svc.MarshalTXT()
	want := []string{"SAI=300", "SII=5000", "T=6"}
	if len(got) != len(want) {
		t.Fatalf("MarshalTXT len=%d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("MarshalTXT[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestService_MarshalTXT_CaseInsensitiveOrder(t *testing.T) {
	t.Parallel()
	// Keys out of order: check the sorted output.
	svc := mdns.Service{
		TXT: []mdns.TXTRecord{
			{Key: "VP", Value: "1+2"},
			{Key: "D", Value: "42"},
			{Key: "DT", Value: "14"},
			{Key: "CM", Value: "1"},
		},
	}
	got := svc.MarshalTXT()
	// Case-insensitive: cm < d < dt < vp
	want := []string{"CM=1", "D=42", "DT=14", "VP=1+2"}
	if len(got) != len(want) {
		t.Fatalf("MarshalTXT len=%d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("MarshalTXT[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// ---- FQDN ----

func TestService_FQDN_EmptyDomain_UsesLocal(t *testing.T) {
	t.Parallel()
	svc := mdns.Service{
		InstanceName: "INST",
		ServiceType:  mdns.ServiceTypeOperational,
		Domain:       "",
	}
	got := svc.FQDN()
	want := "INST._matter._tcp.local."
	if got != want {
		t.Fatalf("FQDN = %q, want %q", got, want)
	}
}

func TestService_FQDN_ExplicitDomain(t *testing.T) {
	t.Parallel()
	svc := mdns.Service{
		InstanceName: "INST",
		ServiceType:  mdns.ServiceTypeOperational,
		Domain:       "example.com",
	}
	got := svc.FQDN()
	want := "INST._matter._tcp.example.com."
	if got != want {
		t.Fatalf("FQDN = %q, want %q", got, want)
	}
}

// ---- HostFQDN ----

func TestService_HostFQDN_EmptyDomain_UsesLocal(t *testing.T) {
	t.Parallel()
	svc := mdns.Service{
		HostName: "bridge",
		Domain:   "",
	}
	got := svc.HostFQDN()
	want := "bridge.local."
	if got != want {
		t.Fatalf("HostFQDN = %q, want %q", got, want)
	}
}

func TestService_HostFQDN_ExplicitDomain(t *testing.T) {
	t.Parallel()
	svc := mdns.Service{
		HostName: "bridge",
		Domain:   "home",
	}
	got := svc.HostFQDN()
	want := "bridge.home."
	if got != want {
		t.Fatalf("HostFQDN = %q, want %q", got, want)
	}
}

// ---- BuildOperationalService ----

func TestBuildOperationalService_InstanceName(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	svc := mdns.BuildOperationalService(cfg)
	// CompressedFabricID = 9C71D38FBE48F2E5, NodeID = 0x0000000012345678
	want := "9C71D38FBE48F2E5-0000000012345678"
	if svc.InstanceName != want {
		t.Fatalf("InstanceName = %q, want %q", svc.InstanceName, want)
	}
}

func TestBuildOperationalService_ServiceType(t *testing.T) {
	t.Parallel()
	svc := mdns.BuildOperationalService(operationalCfg())
	if svc.ServiceType != mdns.ServiceTypeOperational {
		t.Fatalf("ServiceType = %q, want %q", svc.ServiceType, mdns.ServiceTypeOperational)
	}
}

func TestBuildOperationalService_TXTContainsSIISAISAT(t *testing.T) {
	t.Parallel()
	svc := mdns.BuildOperationalService(operationalCfg())
	keys := make(map[string]string, len(svc.TXT))
	for _, r := range svc.TXT {
		keys[r.Key] = r.Value
	}
	for _, k := range []string{"SII", "SAI", "SAT"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("TXT missing key %q", k)
		}
	}
	if got := keys["SAT"]; got != "4000" {
		t.Errorf("SAT default = %q, want \"4000\" (matter.js SessionIntervals.ts:48)", got)
	}
}

func TestBuildOperationalService_TCPFlags_BothFalse(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.TCPClient = false
	cfg.TCPServer = false
	svc := mdns.BuildOperationalService(cfg)
	// No mode, no key: matter.js writes T only when the description has tcp
	// (SupportedTransportsSchema, MdnsAdvertisement.ts:212-215), which is set only
	// with TCP configured (supportedTransports, ServerNetworkRuntime.ts:342-346);
	// connectedhomeip only for a mode other than kNone
	// (GetTCPSupportModes, Advertiser_ImplMinimalMdns.cpp:290-297).
	if hasTXTKey(svc, "T") {
		t.Fatalf("operational record without TCP carries T: %v", svc.TXT)
	}
}

// TestBuildCommissionableService_NeverCarriesT: the T key is operational
// only (MdnsAdvertisement.ts:212-214 `this.isOperational()`).
func TestBuildCommissionableService_NeverCarriesT(t *testing.T) {
	t.Parallel()
	svc := mdns.BuildCommissionableService(commissionableCfg())
	if hasTXTKey(svc, "T") {
		t.Fatalf("commissionable record carries T: %v", svc.TXT)
	}
}

// The `T` (TCP Support) bitmap per Matter §4.3.4 / chip Advertiser.h:
// bit0 reserved, bit1 = TCP client (0x02), bit2 = TCP server (0x04).
func TestBuildOperationalService_TCPFlags_ClientOnly(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.TCPClient = true
	cfg.TCPServer = false
	svc := mdns.BuildOperationalService(cfg)
	assertTXTValue(t, svc, "T", "2") // client = bit1
}

func TestBuildOperationalService_TCPFlags_ServerOnly(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.TCPClient = false
	cfg.TCPServer = true
	svc := mdns.BuildOperationalService(cfg)
	assertTXTValue(t, svc, "T", "4") // server = bit2
}

func TestBuildOperationalService_TCPFlags_Both(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.TCPClient = true
	cfg.TCPServer = true
	svc := mdns.BuildOperationalService(cfg)
	assertTXTValue(t, svc, "T", "6") // both bits set: 0x02 + 0x04
}

func TestBuildOperationalService_Subtypes(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	svc := mdns.BuildOperationalService(cfg)
	if len(svc.Subtypes) != 1 {
		t.Fatalf("Subtypes len=%d, want 1", len(svc.Subtypes))
	}
	// Operational `_I<…>` subtype carries the COMPRESSED FABRIC ID
	// (8 bytes uppercase hex), as matter.js names it
	// (getFabricQname, MdnsConsts.ts:34-35): a browse for
	// `_I<compressed fabric>._sub._matter._tcp.local` lists the nodes of
	// one fabric, so a node id in its place would hide the node from it.
	want := "_I9C71D38FBE48F2E5"
	if svc.Subtypes[0] != want {
		t.Fatalf("Subtypes[0] = %q, want %q", svc.Subtypes[0], want)
	}
}

func TestBuildOperationalService_ValidateNil(t *testing.T) {
	t.Parallel()
	svc := mdns.BuildOperationalService(operationalCfg())
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate on built operational service: %v", err)
	}
}

// ---- BuildCommissionableService ----

func TestBuildCommissionableService_InstanceName(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	svc := mdns.BuildCommissionableService(cfg)
	// InstanceID = AABBCCDDEEFF1122 → uppercase hex 16 chars
	want := "AABBCCDDEEFF1122"
	if svc.InstanceName != want {
		t.Fatalf("InstanceName = %q, want %q", svc.InstanceName, want)
	}
	if len(svc.InstanceName) != 16 {
		t.Fatalf("InstanceName length=%d, want 16", len(svc.InstanceName))
	}
}

func TestBuildCommissionableService_ServiceType(t *testing.T) {
	t.Parallel()
	svc := mdns.BuildCommissionableService(commissionableCfg())
	if svc.ServiceType != mdns.ServiceTypeCommissionable {
		t.Fatalf("ServiceType = %q, want %q", svc.ServiceType, mdns.ServiceTypeCommissionable)
	}
}

func TestBuildCommissionableService_TXTDiscriminator(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	svc := mdns.BuildCommissionableService(cfg)
	// long discriminator = 0xA5C = 2652
	assertTXTValue(t, svc, "D", "2652")
}

func TestBuildCommissionableService_TXTVendorProduct(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "VP", "4660+22136")
}

func TestBuildCommissionableService_TXTCommissioningMode(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "CM", "1")
}

func TestBuildCommissionableService_TXTDeviceType(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "DT", "14")
}

func TestBuildCommissionableService_DeviceName_SetsDN(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.DeviceName = "My Bridge"
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "DN", "My Bridge")
}

func TestBuildCommissionableService_DeviceName_Empty_NoDN(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.DeviceName = ""
	svc := mdns.BuildCommissionableService(cfg)
	if hasTXTKey(svc, "DN") {
		t.Fatal("expected no DN key when DeviceName is empty")
	}
}

func TestBuildCommissionableService_PairingHint_NonZero_SetsPH(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.Hints = 33
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "PH", "33")
}

// TestBuildCommissionableService_PairingHint_Zero_EmitsDefault verifies
// that Hints=0 emits PH=PairingHintsDefault (0x21) matching
// matter.js CommissionableMdnsAdvertisement.ts DEFAULT_PAIRING_HINT: the
// key is always in the record.
func TestBuildCommissionableService_PairingHint_Zero_EmitsDefault(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.Hints = 0
	svc := mdns.BuildCommissionableService(cfg)
	if !hasTXTKey(svc, "PH") {
		t.Fatal("expected PH key to be emitted with default when Hints is 0")
	}
	assertTXTValue(t, svc, "PH", strconv.FormatUint(uint64(mdns.PairingHintsDefault), 10))
}

// TestPairingHintDefault_MatchesMatterJS pins the numeric value of
// [mdns.PairingHintsDefault] to matter.js's DEFAULT_PAIRING_HINT
// (packages/protocol/src/mdns/MdnsConsts.ts:15-18 —
// { powerCycle: true, deviceManual: true }). Per
// packages/protocol/src/advertisement/PairingHintBitmap.ts, powerCycle
// is bit 0 (0x01) and deviceManual is bit 5 (0x20); the combined
// bitmap is 0x21, NOT 0x33 (which would additionally set
// deviceManufacturerUrl (bit 1) and customInstruction (bit 4) —
// customInstruction needs a pairing instruction, which a default cannot
// supply).
func TestPairingHintDefault_MatchesMatterJS(t *testing.T) {
	t.Parallel()
	const wantPowerCycle = 1 << 0
	const wantDeviceManual = 1 << 5
	want := mdns.PairingHints(wantPowerCycle | wantDeviceManual)
	if mdns.PairingHintsDefault != want {
		t.Fatalf("PairingHintsDefault = 0x%02X, want 0x%02X (powerCycle|deviceManual)", mdns.PairingHintsDefault, want)
	}
}

func TestBuildCommissionableService_PairingInstruction_SetsPI(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.PairingInstruction = "enter code on display"
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "PI", "enter code on display")
}

func TestBuildCommissionableService_Subtypes(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	// Discriminator = 0xA5C = 2652; short = (2652 >> 8) & 0x0F = 0x0A = 10
	// DeviceTypeID = 0x000E = 14.
	svc := mdns.BuildCommissionableService(cfg)
	if len(svc.Subtypes) != 5 {
		t.Fatalf("Subtypes len=%d, want 5", len(svc.Subtypes))
	}
	want := map[string]bool{
		"_L2652": false,
		"_S10":   false,
		"_V4660": false,
		"_CM":    false, // commissioning-mode subtype per §4.3.1.3
		"_T14":   false, // device-type subtype per §4.3.1.3 (0x000E = 14)
	}
	for _, s := range svc.Subtypes {
		if _, ok := want[s]; ok {
			want[s] = true
		} else {
			t.Errorf("unexpected subtype %q", s)
		}
	}
	for k, found := range want {
		if !found {
			t.Errorf("subtype %q missing", k)
		}
	}
}

func TestBuildCommissionableService_ShortDiscriminator(t *testing.T) {
	t.Parallel()
	// Discriminator 0xA5C = 2652; short = (2652 >> 8) & 0x0F = 10
	cfg := commissionableCfg()
	svc := mdns.BuildCommissionableService(cfg)
	found := false
	for _, s := range svc.Subtypes {
		if s == "_S10" {
			found = true
		}
	}
	if !found {
		t.Fatalf("short discriminator subtype _S10 not found in %v", svc.Subtypes)
	}
}

func TestBuildCommissionableService_ValidateNil(t *testing.T) {
	t.Parallel()
	svc := mdns.BuildCommissionableService(commissionableCfg())
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate on built commissionable service: %v", err)
	}
}

// ---- small assertion helpers ----

func assertTXTValue(t *testing.T, svc mdns.Service, key, wantValue string) {
	t.Helper()
	for _, r := range svc.TXT {
		if r.Key == key {
			if r.Value != wantValue {
				t.Fatalf("TXT[%s] = %q, want %q", key, r.Value, wantValue)
			}
			return
		}
	}
	t.Fatalf("TXT key %q not found", key)
}

func hasTXTKey(svc mdns.Service, key string) bool {
	for _, r := range svc.TXT {
		if r.Key == key {
			return true
		}
	}
	return false
}

// TestBuildOperationalService_SII_SAI_Floor: the operational `_matter._tcp`
// TXT record never carries `SII=0` or `SAI=0`, the MRP retry intervals of
// Matter §4.3.4; an interval left zero goes out at its default, 500 ms idle
// and 300 ms active, as matter.js has them (SessionIntervals.defaults,
// packages/protocol/src/session/SessionIntervals.ts:45-49 at effbe2151).
func TestBuildOperationalService_SII_SAI_Floor(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.SessionIdleInterval = 0
	cfg.SessionActiveInterval = 0
	svc := mdns.BuildOperationalService(cfg)

	got := map[string]string{}
	for _, r := range svc.TXT {
		got[r.Key] = r.Value
	}
	if got["SII"] == "0" || got["SII"] == "" {
		t.Errorf("SII = %q on the wire, want the default interval", got["SII"])
	}
	if got["SAI"] == "0" || got["SAI"] == "" {
		t.Errorf("SAI = %q on the wire, want the default interval", got["SAI"])
	}
	// matter.js's SessionIntervals.defaults.
	if got["SII"] != "500" {
		t.Errorf("SII = %q, want 500 (matter.js SessionIntervals.defaults.idleInterval)", got["SII"])
	}
	if got["SAI"] != "300" {
		t.Errorf("SAI = %q, want 300 (matter.js SessionIntervals.defaults.activeInterval)", got["SAI"])
	}
}

// TestBuildOperationalService_SII_SAI_RespectsCaller verifies that a
// non-zero caller value within the bound goes out as set — the default
// replaces zero only.
func TestBuildOperationalService_SII_SAI_RespectsCaller(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.SessionIdleInterval = 2000
	cfg.SessionActiveInterval = 100
	svc := mdns.BuildOperationalService(cfg)

	got := map[string]string{}
	for _, r := range svc.TXT {
		got[r.Key] = r.Value
	}
	if got["SII"] != "2000" {
		t.Errorf("SII = %q, want 2000 (caller value, not floored)", got["SII"])
	}
	if got["SAI"] != "100" {
		t.Errorf("SAI = %q, want 100 (caller value, not floored)", got["SAI"])
	}
}

// ---- RotatingID / RI TXT key ----

// TestBuildCommissionableService_RotatingID_Emitted verifies that a
// non-empty RotatingID is emitted as the `RI` TXT key.
// connectedhomeip writes it only when the platform supplies one
// (GetRotatingDeviceId, Advertiser_ImplMinimalMdns.cpp:890-894); matter.js
// writes none and reads it from a discovered device (RI, Scanner.ts:47).
func TestBuildCommissionableService_RotatingID_Emitted(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.RotatingID = "AABBCCDD11223344"
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "RI", "AABBCCDD11223344")
}

// TestBuildCommissionableService_RotatingID_Empty_NoRI verifies that an
// empty RotatingID suppresses the `RI` key (correct — not a mandatory
// TXT field).
func TestBuildCommissionableService_RotatingID_Empty_NoRI(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.RotatingID = ""
	svc := mdns.BuildCommissionableService(cfg)
	if hasTXTKey(svc, "RI") {
		t.Fatal("expected no RI key when RotatingID is empty")
	}
}

// ---- ICD TXT key ----

// TestBuildCommissionableService_ICD_Emitted verifies that a non-nil ICD
// pointer emits the `ICD` TXT key.
// Mirrors matter.js MdnsAdvertisement.ts:218 at effbe2151.
func TestBuildCommissionableService_ICD_Emitted(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	v := uint8(1)
	cfg.ICD = &v
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "ICD", "1")
}

// TestBuildCommissionableService_ICD_Nil_NoKey verifies that a nil ICD
// field suppresses the `ICD` key (non-ICD bridge).
func TestBuildCommissionableService_ICD_Nil_NoKey(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.ICD = nil
	svc := mdns.BuildCommissionableService(cfg)
	if hasTXTKey(svc, "ICD") {
		t.Fatal("expected no ICD key when ICD is nil")
	}
}

// TestBuildOperationalService_ICD_Emitted verifies the `ICD` TXT key
// on the operational record.
func TestBuildOperationalService_ICD_Emitted(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	v := uint8(0)
	cfg.ICD = &v
	svc := mdns.BuildOperationalService(cfg)
	assertTXTValue(t, svc, "ICD", "0")
}

// TestBuildOperationalService_ICD_Nil_NoKey verifies that nil ICD
// suppresses the key on the operational record.
func TestBuildOperationalService_ICD_Nil_NoKey(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.ICD = nil
	svc := mdns.BuildOperationalService(cfg)
	if hasTXTKey(svc, "ICD") {
		t.Fatal("expected no ICD key when ICD is nil")
	}
}

// ---- defaultHostName fallback ----

// TestBuildOperationalService_EmptyHostName_UsesDefault exercises defaultHostName indirectly through
// BuildOperationalService when HostName is left empty.
func TestBuildOperationalService_EmptyHostName_UsesDefault(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.HostName = ""
	svc := mdns.BuildOperationalService(cfg)
	// The builders' default is the MAC-derived name on every platform; on
	// macOS the Responder may keep the OS host name in its place at
	// publish time (notes/parity/by_design.md L7-D03, issue 465), which
	// this builder test does not reach.
	// 16 uppercase hex digits — the MAC plus "0000", as matter.js names
	// its host (hostnameForMac, MdnsServer.ts:620-622); TC-SC-4.3 rejects
	// any other shape (12 or 16 uppercase hexadecimal characters).
	if !regexp.MustCompile(`^[0-9A-F]{16}$`).MatchString(svc.HostName) {
		t.Fatalf("default HostName %q is not 16 uppercase hex digits", svc.HostName)
	}
}

// TestBuildCommissionableService_EmptyHostName_UsesDefault exercises the
// commissionable path through defaultHostName.
func TestBuildCommissionableService_EmptyHostName_UsesDefault(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.HostName = ""
	svc := mdns.BuildCommissionableService(cfg)
	if svc.HostName == "" {
		t.Fatal("expected non-empty HostName from defaultHostName fallback")
	}
}

// TestEnsureTrailingDot_Via_SubtypeHelpers: the FQDN of a service with a
// domain and a subtype ends in a dot.
func TestEnsureTrailingDot_Via_SubtypeHelpers(t *testing.T) {
	t.Parallel()
	// The domain has no dot of its own.
	svc := mdns.Service{
		InstanceName: "INST",
		ServiceType:  mdns.ServiceTypeCommissionable,
		Domain:       "local",
		Subtypes:     []string{"_CM"},
	}
	// FQDN adds it.
	fqdn := svc.FQDN()
	if !strings.HasSuffix(fqdn, ".") {
		t.Fatalf("FQDN missing trailing dot: %q", fqdn)
	}
}

// ---- SAT floor + SII/SAI commissionable floor ----

// TestBuildCommissionableService_SII_SAI_Floor mirrors the operational
// floor test for the commissionable record — zero values must be replaced
// by the defaults (500/300).
func TestBuildCommissionableService_SII_SAI_Floor(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.SessionIdleInterval = 0
	cfg.SessionActiveInterval = 0
	svc := mdns.BuildCommissionableService(cfg)
	m := make(map[string]string)
	for _, r := range svc.TXT {
		m[r.Key] = r.Value
	}
	if m["SII"] == "0" || m["SII"] == "" {
		t.Errorf("SII = %q — commissionable zero should default to 500", m["SII"])
	}
	if m["SAI"] == "0" || m["SAI"] == "" {
		t.Errorf("SAI = %q — commissionable zero should default to 300", m["SAI"])
	}
	if m["SII"] != "500" {
		t.Errorf("SII = %q, want 500 (matter.js SessionIntervals idle default, §4.3.4)", m["SII"])
	}
	if m["SAI"] != "300" {
		t.Errorf("SAI = %q, want 300 (commissionable default per §4.3.4)", m["SAI"])
	}
}

// TestBuildCommissionableService_SAT_Floor verifies the SAT TXT key
// defaults to 4000 ms when SessionActiveThreshold is zero.
func TestBuildCommissionableService_SAT_Floor(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.SessionActiveThreshold = 0
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "SAT", "4000")
}

// TestBuildOperationalService_SAT_Floor verifies the operational SAT key.
func TestBuildOperationalService_SAT_Floor(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.SessionActiveThreshold = 0
	svc := mdns.BuildOperationalService(cfg)
	assertTXTValue(t, svc, "SAT", "4000")
}

// TestBuildOperationalService_SAT_RespectsCaller verifies a non-zero SAT
// within its bound goes out as set.
func TestBuildOperationalService_SAT_RespectsCaller(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	cfg.SessionActiveThreshold = 8000
	svc := mdns.BuildOperationalService(cfg)
	assertTXTValue(t, svc, "SAT", "8000")
}

// TestService_Validate_Commissionable_ServiceType verifies Validate accepts the
// commissionable service type.
func TestService_Validate_Commissionable_ServiceType(t *testing.T) {
	t.Parallel()
	svc := validService(t)
	svc.ServiceType = mdns.ServiceTypeCommissionable
	if err := svc.Validate(); err != nil {
		t.Fatalf("Validate on commissionable service type: %v", err)
	}
}

// TestService_MarshalTXT_Empty returns empty slice for empty TXT list.
func TestService_MarshalTXT_Empty(t *testing.T) {
	t.Parallel()
	svc := mdns.Service{}
	got := svc.MarshalTXT()
	if len(got) != 0 {
		t.Fatalf("MarshalTXT on empty TXT: len=%d, want 0", len(got))
	}
}

// TestBuildOperationalService_Addresses_Copied verifies that the built
// service keeps its addresses when the caller's config drops its own.
func TestBuildOperationalService_Addresses_Copied(t *testing.T) {
	t.Parallel()
	cfg := operationalCfg()
	before := len(cfg.Addresses)
	svc := mdns.BuildOperationalService(cfg)
	// Truncate caller's slice — must not affect svc.
	cfg.Addresses = nil
	if len(svc.Addresses) != before {
		t.Fatalf("Addresses not defensively copied: len=%d after caller clear, want %d", len(svc.Addresses), before)
	}
}

// TestBuildCommissionableService_SII_SAI_RespectsCaller verifies non-zero
// caller values are kept.
func TestBuildCommissionableService_SII_SAI_RespectsCaller(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.SessionIdleInterval = 3000
	cfg.SessionActiveInterval = 150
	svc := mdns.BuildCommissionableService(cfg)
	assertTXTValue(t, svc, "SII", "3000")
	assertTXTValue(t, svc, "SAI", "150")
}

// TestBuildCommissionableService_NoVendorOmitsVP verifies VP and the _V
// subtype are omitted when VendorID is 0 — VendorID 0 is reserved, so
// "VP=0+0" / "_V0" would be non-conformant (chip gates both on a present
// vendor id).
func TestBuildCommissionableService_NoVendorOmitsVP(t *testing.T) {
	t.Parallel()
	cfg := commissionableCfg()
	cfg.VendorID = 0
	cfg.ProductID = 0
	svc := mdns.BuildCommissionableService(cfg)
	for _, r := range svc.TXT {
		if r.Key == "VP" {
			t.Errorf("VP must be omitted when VendorID is 0, got %q", r.Value)
		}
	}
	for _, s := range svc.Subtypes {
		if strings.HasPrefix(s, "_V") {
			t.Errorf("_V subtype must be omitted when VendorID is 0, got %q", s)
		}
	}
}
