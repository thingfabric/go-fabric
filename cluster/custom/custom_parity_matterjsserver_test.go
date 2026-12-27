// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from matterjs-server, Copyright 2025-2026 Open Home Foundation, Apache-2.0.

package custom_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	effectsdef "thingfabric.dev/go-fabric/cluster/custom/yeelightenhancedcoloreffectconfigv2"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/tlv"
)

// The tests of matterjs-server's packages/custom-clusters/test at 9df552b,
// each case under the source's title. The source reads its model; these read
// the generated definitions, written as one line per element.

func defOf(t *testing.T, id datatype.ClusterID, revision uint16) *spec.Cluster {
	t.Helper()
	def := spec.Lookup(id)
	if def == nil {
		t.Fatalf("cluster 0x%08X is not registered", id)
	}
	if def.Revision != revision {
		t.Errorf("%s: revision %d, want %d", def.Name, def.Revision, revision)
	}
	return def
}

func typeOf(ty spec.Type) string {
	if ty.Entry != nil {
		return "list[" + typeOf(ty.Entry.Type) + "]"
	}
	return ty.Name
}

// lines is one line per element of list.
func lines[E any](list []E, line func(*E) string) []string {
	out := make([]string, len(list))
	for i := range list {
		out[i] = line(&list[i])
	}
	return out
}

// attributeLines are the attributes as "id name type write", with a "?" behind
// a nullable type; write is the privilege a write needs, "W" for a writable
// attribute without a stated one and "-" for a read-only one.
func attributeLines(def *spec.Cluster) []string {
	return lines(def.Attributes, func(a *spec.Attribute) string {
		ty, write := typeOf(a.Type), "-"
		if a.Quality.Nullable {
			ty += "?"
		}
		if a.Writable() {
			write = map[datatype.Privilege]string{datatype.PrivilegeManage: "M", datatype.PrivilegeOperate: "O"}[a.Access.Write]
			if write == "" {
				write = "W"
			}
		}
		return fmt.Sprintf("%04x %s %s %s", a.ID, a.Name, ty, write)
	})
}

// commandLines are the commands as "id name field…", a response with "<"
// before its id, a field with its id.
func commandLines(def *spec.Cluster) []string {
	return lines(def.Commands, func(c *spec.Command) string {
		name := fmt.Sprintf("%02x %s", c.ID, c.Name)
		if c.Direction == spec.Response {
			name = "<" + name
		}
		ids := lines(c.Fields, func(f *spec.Field) string { return strconv.FormatUint(uint64(f.ID), 16) })
		return strings.Join(append([]string{name}, ids...), " ")
	})
}

func featureLines(def *spec.Cluster) []string {
	return lines(def.Features, func(f *spec.Feature) string { return fmt.Sprintf("%d %s", f.Bit, f.Name) })
}

func eventLines(def *spec.Cluster) []string {
	return lines(def.Events, func(e *spec.Event) string { return fmt.Sprintf("%02x %s", e.ID, e.Name) })
}

func fieldNames(fields []spec.Field) []string {
	return lines(fields, func(f *spec.Field) string { return f.Name })
}

func same(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %s\nwant %s", what, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
	}
}

func contains(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("%s: no %q in\n%s", what, w, strings.Join(got, "\n"))
		}
	}
}

func attribute(t *testing.T, def *spec.Cluster, name string) *spec.Attribute {
	t.Helper()
	a := def.AttributeByName(name)
	if a == nil {
		t.Fatalf("%s: no attribute %s", def.Name, name)
	}
	return a
}

func command(t *testing.T, def *spec.Cluster, name string) *spec.Command {
	t.Helper()
	c := def.CommandByName(name)
	if c == nil {
		t.Fatalf("%s: no command %s", def.Name, name)
	}
	return c
}

func constraints(t *testing.T, def *spec.Cluster, want map[string]string) {
	t.Helper()
	for name, text := range want {
		if got := attribute(t, def, name).Constraint.Text; got != text {
			t.Errorf("%s: constraint %q, want %q", name, got, text)
		}
	}
}

func tlvOf(t *testing.T, f client.Field, value string) []byte {
	t.Helper()
	v, err := client.EncodeJSON(f, json.RawMessage(value))
	if err != nil {
		t.Fatalf("encode %s: %v", value, err)
	}
	enc := tlv.NewEncoder()
	v.EncodeTLV(enc, tlv.AnonymousTag())
	b, err := enc.Bytes()
	if err != nil {
		t.Fatalf("encode %s: %v", value, err)
	}
	return b
}

// request is a request's fields, given by their names, as they go out.
func request(t *testing.T, def *spec.Cluster, name, value string) []byte {
	t.Helper()
	return tlvOf(t, client.CommandField(def.ID, command(t, def, name).ID), value)
}

func encodes(t *testing.T, def *spec.Cluster, name, value, want string) {
	t.Helper()
	if got := hex.EncodeToString(request(t, def, name, value)); got != want {
		t.Errorf("%s %s: %s, want %s", name, value, got, want)
	}
}

func decode(t *testing.T, dec func(spec.Node) (any, error), b []byte) (any, error) {
	t.Helper()
	n, err := spec.ReadElement(tlv.NewDecoder(b))
	if err != nil {
		t.Fatal(err)
	}
	return dec(n)
}

// judge reads a request through the definition's decoder, which holds it to
// the field constraints; want is part of the refusal, "" for none.
func judge(t *testing.T, def *spec.Cluster, name, value, want string) {
	t.Helper()
	refusal(t, name+" "+value, command(t, def, name).Decode, request(t, def, name, value), want)
}

// incomplete is [judge] for a payload keyed by field id: by name, a mandatory
// field left out would be filled with its fallback.
func incomplete(t *testing.T, name string, dec func(spec.Node) (any, error), value, want string) {
	t.Helper()
	refusal(t, name+" "+value, dec, tlvOf(t, client.Field{}, value), want)
}

func refusal(t *testing.T, what string, dec func(spec.Node) (any, error), b []byte, want string) {
	t.Helper()
	_, err := decode(t, dec, b)
	if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
		t.Errorf("%s: %v, want a refusal with %q", what, err, want)
	}
}

// Mirrors matterjs-server packages/custom-clusters/test/AqaraClusterTest.ts at
// 9df552b.
func TestAqaraClustersParityMatterjsServer(t *testing.T) {
	t.Parallel()
	t.Run("models the configuration cluster from the ambient sensing extension", func(t *testing.T) {
		t.Parallel()
		config := defOf(t, 0x115FFC0A, 2)
		same(t, "features", featureLines(config), "0 ZONE", "1 INSTALL", "2 Fall", "3 SMODE")
		attrs := lines(config.Attributes, func(a *spec.Attribute) string { return fmt.Sprintf("%02x %s", a.ID, a.Name) })
		contains(t, "attributes", attrs,
			"00 installModeSelection", "02 sideInstallSelection", "04 installHeightSetting", "07 installStatus",
			"10 zones", "11 maxDetectionZones", "15 interferenceSourceRecognitionReportingTimeout",
			"16 aiSpaceBackgroundLearningReportingTimeout", "27 enableActivityDetection",
			"2f proximityDistanceLevelSetting", "30 enableFallDetection", "40 detectionRangeBitmask", "50 sensingMode")
		var requests []string
		for _, c := range config.Commands {
			if c.Direction == spec.Request {
				requests = append(requests, fmt.Sprintf("%02x %s", c.ID, c.Name))
			}
		}
		same(t, "requests", requests,
			"00 subscribeAutoInterferenceSourceRecognitionData", "01 subscribeAutoEdgeRecognitionData",
			"02 subscribeAiEntryExitRegionData", "03 enableAiSpaceBackgroundLearning", "04 appendZone",
			"06 updateZone", "08 removeZone", "0a setZones", "0c subscribeDetectionRangeTargetPosition")
		same(t, "events", eventLines(config),
			"00 autoInterferenceSourceRecognition", "01 autoEdgeRecognition", "02 aiEntryExitRegion",
			"03 aiSpaceBackgroundLearningComplete", "04 detectionRangeTargetPosition")
	})
	t.Run("types a zone as ZoneID, ZoneType, a 40-byte bitmask and proximity enable", func(t *testing.T) {
		t.Parallel()
		zone := attribute(t, defOf(t, 0x115FFC0A, 2), "zones").Type.Entry.Type
		if zone.Name != "AqaraZoneInfoStruct" || zone.Struct == nil {
			t.Fatalf("an entry is %+v", zone)
		}
		same(t, "fields", fieldNames(zone.Struct.Fields), "zoneId", "zoneType", "zoneBitmask", "zoneProximityDetectionEnable")
		if ty := zone.Struct.Fields[1].Type; ty.Kind != spec.KindEnum || ty.Bits != 8 {
			t.Errorf("zoneType is %+v, want an enum8", ty)
		}
	})
	t.Run("splits the union cluster into leader and child features", func(t *testing.T) {
		t.Parallel()
		union := defOf(t, 0x115FFC0B, 2)
		if union.Name != "AqaraAmbientSensingUnionCluster" {
			t.Errorf("name %s", union.Name)
		}
		same(t, "features", featureLines(union), "0 LEADER", "1 CHILD")
		contains(t, "attributes", attributeLines(union), "0002 "+union.Attribute(2).Name+" uint16? -")
		same(t, "events", eventLines(union),
			"00 motionState", "01 visitCountDelta", "02 occupancyDurationDelta",
			"03 walkingDistanceDelta", "04 humanEntryCountDelta", "05 humanExitCountDelta")
		first := map[string]spec.Type{}
		for _, e := range union.Events {
			first[e.Name] = e.Fields[0].Type
		}
		if first["occupancyDurationDelta"].Name != "uint16" || first["walkingDistanceDelta"].Name != "uint32" {
			t.Errorf("the deltas are %s and %s", first["occupancyDurationDelta"].Name, first["walkingDistanceDelta"].Name)
		}
		motions := lines(first["motionState"].Enum.Values, func(v *spec.EnumValue) string { return v.Name })
		same(t, "motions", motions, "Enter", "Leave", "LeftIn", "RightOut", "RightIn", "LeftOut", "Approach", "Depart")
	})
	t.Run("reports a target as coordinates, point counts, tracking state, type and posture", func(t *testing.T) {
		t.Parallel()
		location := defOf(t, 0x115FFC0C, 2)
		if e := location.Event(0); e == nil || e.Name != "location" {
			t.Fatalf("event 0 is %+v", e)
		}
		target := location.Event(0).Fields[0].Type.Entry.Type.Struct
		same(t, "fields", fieldNames(target.Fields),
			"targetId", "targetXCoordinate", "targetYCoordinate", "dynPnts", "mmsPnts",
			"trackingState", "targetType", "targetPosture", "targetZoneId")
		for _, f := range target.Fields {
			mandatory := f.Conformance.Text == "M"
			switch f.Name {
			case "dynPnts", "mmsPnts", "trackingState":
				if !mandatory {
					t.Errorf("%s is not mandatory", f.Name)
				}
			case "targetZoneId":
				if mandatory {
					t.Error("targetZoneId is mandatory")
				}
			}
		}
		var requests, attrs []string
		for _, c := range location.Commands {
			if c.Direction == spec.Request {
				requests = append(requests, c.Name)
			}
		}
		same(t, "requests", requests, "subscribeLocationData", "removeDetectionTarget")
		for _, a := range location.Attributes {
			if a.ID < 0x1000 {
				attrs = append(attrs, a.Name)
			}
		}
		same(t, "attributes", attrs, "maxDetectionTargets", "walkingState", "sittingState", "standingState",
			"lyingState", "largeMotionState", "fallState", "activityState")
	})
}

// Mirrors "Aqara lighting cluster" of the same file.
func TestAqaraLightingParityMatterjsServer(t *testing.T) {
	t.Parallel()
	lighting := defOf(t, 0x115FFC0F, 10)
	t.Run("follows revision 10 of the lighting extension", func(t *testing.T) {
		t.Parallel()
		if lighting.Name != "AqaraLightingCluster" {
			t.Errorf("name %s", lighting.Name)
		}
		same(t, "features", featureLines(lighting),
			"0 DL", "1 NL", "2 LSM", "3 LGC", "4 MS", "5 IC", "6 SE", "7 DIM", "8 EO", "9 EC", "10 LL")
		var attrs []string
		for i, a := range lighting.Attributes {
			if a.ID >= 0x1000 {
				continue
			}
			if a.ID != datatype.AttributeID(i) { //nolint:gosec // an index below 0x23
				t.Errorf("%s has the id 0x%04X, want 0x%04X", a.Name, a.ID, i)
			}
			attrs = append(attrs, a.Name)
		}
		same(t, "attributes", attrs,
			"xCode", "maxBrightness", "minBrightness", "initialBrightness", "lightingCurvePower", "builtInEffects",
			"currentEffectId", "maxUserDefinedEffects", "userDefinedEffects", "maxEffectNameLength",
			"effectOperationState", "supportedActionTypes", "supportedDynamicEffectIds", "supportedSegmentPatterns",
			"lightStripModel", "supportedLightStripModels", "lightType", "ledGridEnableMask", "supportedLedGridMask",
			"enableMusicSync", "supportedMusicSyncEffects", "musicSyncEffect", "musicSyncSensitivity",
			"musicSyncColorList", "maxMusicSyncColors", "installationConfiguration", "shortcutEffects",
			"maxShortcutEffects", "maxOnTransitionTime", "maxOffTransitionTime", "wireReversed", "endpointList",
			"supportedNaturalEffectIds", "ledLayoutPositions", "colorTemperatureMode")
		requests := []string{
			"startEffect", "getEffectData", "addUserDefinedEffect", "updateUserDefinedEffect", "removeUserDefinedEffect",
			"previewEffect", "stopPreview", "previewTransition", "enterConfigurationMode", "removeUserDefinedEffects",
		}
		got := lines(lighting.Commands, func(c *spec.Command) string {
			return fmt.Sprintf("%d %s %t", c.ID, c.Name, c.Direction == spec.Request)
		})
		want := make([]string, 0, 2*len(requests))
		for i, name := range requests {
			want = append(want, fmt.Sprintf("%d %s true", 2*i, name), fmt.Sprintf("%d %sResponse false", 2*i+1, name))
		}
		same(t, "commands", got, want...)
	})
	t.Run("bounds brightness by the other brightness limit and requires Manage to write it", func(t *testing.T) {
		t.Parallel()
		constraints(t, lighting, map[string]string{"maxBrightness": "minBrightness to 100", "minBrightness": "1 to maxBrightness"})
		contains(t, "attributes", attributeLines(lighting),
			"0001 maxBrightness uint8 M", "0002 minBrightness uint8 M", "0004 lightingCurvePower single W")
	})
	t.Run("types effects as built-in labels, nullable user-defined names and a nullable current id", func(t *testing.T) {
		t.Parallel()
		builtIn := attribute(t, lighting, "builtInEffects").Type.Entry.Type
		if builtIn.Name != "AqaraBuiltInEffectStruct" {
			t.Errorf("a built-in effect is a %s", builtIn.Name)
		}
		same(t, "built-in effect", fieldNames(builtIn.Struct.Fields), "effectId", "builtInEffectLabelId")
		label := builtIn.Struct.Fields[1].Type
		if label.Bits != 16 || label.Enum == nil {
			t.Fatalf("the label is %+v, want an enum16", label)
		}
		names := map[string]bool{}
		for _, v := range label.Enum.Values {
			names[v.Name] = true
		}
		if len(names) != len(label.Enum.Values) {
			t.Errorf("%d names of %d labels", len(names), len(label.Enum.Values))
		}
		if a := lighting.Attribute(6); !a.Quality.Nullable || a.Writable() {
			t.Errorf("the current effect: %+v", a)
		}
		user := attribute(t, lighting, "userDefinedEffects")
		if !user.Quality.Nullable || user.Type.Entry.Type.Name != "AqaraUserDefinedEffectStruct" {
			t.Errorf("the user-defined effects: %+v", user)
		}
		same(t, "user-defined effect", fieldNames(user.Type.Entry.Type.Struct.Fields), "effectId", "effectName")
	})
	t.Run("keeps music sync engine IDs, write privileges and constraints", func(t *testing.T) {
		t.Parallel()
		engine := attribute(t, lighting, "musicSyncEffect").Type
		if engine.Name != "MusicSyncEffectIdEnum" || attribute(t, lighting, "supportedMusicSyncEffects").Type.Entry.Type.Enum != engine.Enum {
			t.Errorf("the engine is a %s, not that of the supported ones", engine.Name)
		}
		same(t, "engines", enumLines(engine.Enum), "0 Undefined", "1 Stretch", "2 Pulse", "3 Running", "4 Blink")
		for _, name := range []string{"enableMusicSync", "musicSyncEffect", "musicSyncSensitivity", "musicSyncColorList"} {
			if a := attribute(t, lighting, name); a.Access.Write != datatype.PrivilegeManage {
				t.Errorf("%s needs %v to write", name, a.Access.Write)
			}
		}
		constraints(t, lighting, map[string]string{
			"musicSyncSensitivity": "1 to 100", "musicSyncColorList": "max maxMusicSyncColors", "maxMusicSyncColors": "1 to 32",
		})
	})
	t.Run("leaves every installation configuration field optional and nullable", func(t *testing.T) {
		t.Parallel()
		fields := attribute(t, lighting, "installationConfiguration").Type.Struct.Fields
		same(t, "fields", fieldNames(fields),
			"eavesWhiteLightCount", "eavesBlueLightCount", "stringLightLengthSelection", "lightStripTrimSegmentCount")
		for _, f := range fields {
			if f.Conformance.Text == "M" || !f.Quality.Nullable {
				t.Errorf("%s: conformance %q, nullable %t", f.Name, f.Conformance.Text, f.Quality.Nullable)
			}
		}
	})
	t.Run("answers effect commands with a StatusCodeEnum and requires Manage to edit user-defined effects", func(t *testing.T) {
		t.Parallel()
		start := command(t, lighting, "startEffectResponse").Fields
		same(t, "startEffectResponse", fieldNames(start), "status", "effectId")
		if start[0].Type.Name != "StatusCodeEnum" || start[1].Conformance.Text != "M" {
			t.Errorf("status is a %s, effectId is %q", start[0].Type.Name, start[1].Conformance.Text)
		}
		if f := command(t, lighting, "addUserDefinedEffectResponse").Fields[1]; f.Conformance.Text == "M" {
			t.Errorf("%s is mandatory", f.Name)
		}
		for _, name := range []string{"removeUserDefinedEffects", "removeUserDefinedEffectsResponse"} {
			if got := command(t, lighting, name).Fields[0].Constraint.Text; got != "max 32" {
				t.Errorf("%s: %q, want max 32", name, got)
			}
		}
		var manage []string
		for _, c := range lighting.Commands {
			if c.Direction == spec.Request && c.Access.Write == datatype.PrivilegeManage {
				manage = append(manage, c.Name)
			}
		}
		same(t, "manage", manage, "addUserDefinedEffect", "updateUserDefinedEffect", "removeUserDefinedEffect", "removeUserDefinedEffects")
	})
}

func enumLines(e *spec.Enum) []string {
	return lines(e.Values, func(v *spec.EnumValue) string { return fmt.Sprintf("%d %s", v.Value, v.Name) })
}

// Mirrors matterjs-server packages/custom-clusters/test/HeimanClusterTest.ts at
// 9df552b. Where the source refuses to encode an attribute out of its range,
// the test reads the constraint: the controller does not hold a value it writes
// to one.
func TestHeimanClustersParityMatterjsServer(t *testing.T) {
	t.Parallel()
	heiman, climate, smoke := defOf(t, 0x120BFC01, 0), defOf(t, 0x120BFE90, 1), defOf(t, 0x120BFE91, 1)
	indicator, sound, system := defOf(t, 0x120BFE92, 1), defOf(t, 0x120BFE93, 1), defOf(t, 0x120BFEFF, 1)
	t.Run("encodes the mutingSensor field with tag 0 (characterization)", func(t *testing.T) {
		t.Parallel()
		encodes(t, heiman, "mutingSensor", `{"mutingTime":30}`, "1524001e18")
	})
	t.Run("refuses a mutingSensor request without mutingTime", func(t *testing.T) {
		t.Parallel()
		incomplete(t, "mutingSensor", command(t, heiman, "mutingSensor").Decode, `{}`, "mutingTime")
	})
	t.Run("encodes each sirenActivate field with its own tag", func(t *testing.T) {
		t.Parallel()
		if id := command(t, heiman, "sirenActivate").ID; id != 1 {
			t.Errorf("id %d, want 1", id)
		}
		encodes(t, heiman, "sirenActivate", `{"sirenType":1,"volume":50,"duration":60}`, "1524000124013224023c18")
	})
	t.Run("refuses a sirenActivate request without duration", func(t *testing.T) {
		t.Parallel()
		incomplete(t, "sirenActivate", command(t, heiman, "sirenActivate").Decode, `{"0":1,"1":50}`, "duration")
	})
	t.Run("models the temperature and humidity cluster", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(climate),
			"0000 temperatureOffset int16 M", "0001 humidityOffset int16 M", "0002 dewPointTemperature int16? -",
			"0003 dewPointHighThreshold int16 M", "0004 dewPointLowThreshold int16 M",
			"0005 temperatureHumidityIndex int16? -", "0006 thiLowThreshold int16 M", "0007 thiHighThreshold int16 M",
			"0008 heatIndex int16? -", "0009 heatIndexHighThreshold int16 M", "000a heatIndexLowThreshold int16 M",
			"000b temperatureHighThreshold int16 M", "000c humidityHighThreshold uint16 M",
			"000d temperatureLowThreshold int16 M", "000e humidityLowThreshold uint16 M", "000f vpd uint16? -",
			"0010 vpdHighThreshold uint16 M", "0011 vpdLowThreshold uint16 M")
	})
	t.Run("declares a range of 0 to 100.00 for both humidity thresholds, of -15.00 to 15.00 for both offsets", func(t *testing.T) {
		t.Parallel()
		constraints(t, climate, map[string]string{
			"humidityHighThreshold": "0 to 10000", "humidityLowThreshold": "0 to 10000",
			"temperatureOffset": "-1500 to 1500", "humidityOffset": "-1500 to 1500",
		})
	})
	t.Run("models the smoke and CO cluster", func(t *testing.T) {
		t.Parallel()
		same(t, "features", featureLines(smoke), "0 SMOKE", "1 CO")
		for _, f := range smoke.Features {
			if f.Conformance.Text != "O.a+" {
				t.Errorf("%s: %q, want O.a+", f.Name, f.Conformance.Text)
			}
		}
		same(t, "attributes", attributeLines(smoke), "0000 smokeRawValue octstr? -", "0001 smokeParticleType SmokeParticleTypeEnum? -")
		constraints(t, smoke, map[string]string{"smokeRawValue": "max 512"})
		f := client.AttributeField(smoke.ID, 0)
		if got := hex.EncodeToString(tlvOf(t, f, `"Af8="`)) + " " + hex.EncodeToString(tlvOf(t, f, `null`)); got != "100201ff 14" {
			t.Errorf("0x01ff and null: %s", got)
		}
	})
	t.Run("models the visual indicator cluster", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(indicator), "0000 indicatorLightOnOffControl bool M", "0001 indicatorLightLevelControl uint8 M")
	})
	t.Run("models the sound cluster", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(sound), "0000 volumePercent percent M", "0001 volumeLevel VolumeLevelEnum M", "0002 supportedSounds SoundBitmap -")
		same(t, "commands", commandLines(sound), "00 startSiren 0 1", "01 stopSiren", "02 mute 0 1")
		// The source reads Operate, its model's default for an access the
		// cluster does not state; here it stays unstated.
		for _, c := range sound.Commands {
			if c.Access != (spec.Access{}) {
				t.Errorf("%s states the access %+v", c.Name, c.Access)
			}
		}
		constraints(t, sound, map[string]string{"volumePercent": "max 100"})
	})
	t.Run("maps each sound to its published mask", func(t *testing.T) {
		t.Parallel()
		bits := lines(attribute(t, sound, "supportedSounds").Type.Bitmap.Members, func(m *spec.BitmapMember) string {
			return fmt.Sprintf("%s %02x", strings.ToLower(m.Name), m.Mask())
		})
		same(t, "sounds", bits, "smokealarm 01", "coalarm 02", "doorbell 04", "tone110 08", "tone119 10", "tone120 20", "tone911 40")
	})
	t.Run("encodes startSiren with field tags 0 and 1", func(t *testing.T) {
		t.Parallel()
		encodes(t, sound, "startSiren", `{"sound":4,"duration":60}`, "1524000424013c18")
		judge(t, sound, "startSiren", `{"sound":4,"duration":0}`, "duration")
	})
	t.Run("encodes mute with field tags 0 and 1", func(t *testing.T) {
		t.Parallel()
		encodes(t, sound, "mute", `{"muted":true,"duration":60}`, "15290024013c18")
		encodes(t, sound, "mute", `{"muted":false,"duration":0}`, "15280024010018")
	})
	t.Run("models the system settings cluster", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(system),
			"0000 doNotDisturbEnabled bool M", "0001 doNotDisturbSchedule HeimanDoNotDisturbScheduleStruct M", "0002 diagnosticsEnable bool M")
		same(t, "commands", commandLines(system), "00 permitChildDeviceJoin 0")
		if got := system.Commands[0].Access.Write; got != datatype.PrivilegeAdminister {
			t.Errorf("permitChildDeviceJoin needs %v", got)
		}
	})
	schedule := attribute(t, system, "doNotDisturbSchedule")
	t.Run("declares the minutes of a day as range of the Do Not Disturb schedule", func(t *testing.T) {
		t.Parallel()
		f := client.AttributeField(system.ID, schedule.ID)
		if got := hex.EncodeToString(tlvOf(t, f, `{"startMinute":1200,"endMinute":480}`)); got != "152500b0042501e00118" {
			t.Errorf("encoded %s", got)
		}
		refusal(t, "startMinute", schedule.Decode, tlvOf(t, f, `{"startMinute":1440,"endMinute":480}`), "startMinute")
		refusal(t, "endMinute", schedule.Decode, tlvOf(t, f, `{"startMinute":1200,"endMinute":1440}`), "endMinute")
	})
	t.Run("refuses an unlimited child device join window", func(t *testing.T) {
		t.Parallel()
		encodes(t, system, "permitChildDeviceJoin", `{"duration":254}`, "152400fe18")
		judge(t, system, "permitChildDeviceJoin", `{"duration":254}`, "")
		judge(t, system, "permitChildDeviceJoin", `{"duration":255}`, "duration")
	})
	t.Run("uses the published enum values", func(t *testing.T) {
		t.Parallel()
		same(t, "particles", enumLines(attribute(t, smoke, "smokeParticleType").Type.Enum), "0 Normal", "1 WaterMist", "2 CookingFumes", "3 Wood", "4 Foam")
		same(t, "volumes", enumLines(attribute(t, sound, "volumeLevel").Type.Enum), "0 Low", "1 Medium", "2 High")
	})
	t.Run("refuses a value with any field missing", func(t *testing.T) {
		t.Parallel()
		startSiren, mute := command(t, sound, "startSiren").Decode, command(t, sound, "mute").Decode
		incomplete(t, "startSiren", startSiren, `{"0":4,"1":60}`, "")
		incomplete(t, "startSiren", startSiren, `{"1":60}`, "sound")
		incomplete(t, "startSiren", startSiren, `{"0":4}`, "duration")
		incomplete(t, "mute", mute, `{"0":true,"1":60}`, "")
		incomplete(t, "mute", mute, `{"1":60}`, "muted")
		incomplete(t, "mute", mute, `{"0":true}`, "duration")
		incomplete(t, "permitChildDeviceJoin", command(t, system, "permitChildDeviceJoin").Decode, `{}`, "duration")
		incomplete(t, "schedule", schedule.Decode, `{"0":1200,"1":480}`, "")
		incomplete(t, "schedule", schedule.Decode, `{"1":480}`, "startMinute")
		incomplete(t, "schedule", schedule.Decode, `{"0":1200}`, "endMinute")
	})
	t.Run("accepts the full range of both sound durations", func(t *testing.T) {
		t.Parallel()
		judge(t, sound, "startSiren", `{"sound":4,"duration":4294967295}`, "")
		judge(t, sound, "mute", `{"muted":true,"duration":65535}`, "")
		if _, err := client.EncodeJSON(client.CommandField(sound.ID, 2), json.RawMessage(`{"muted":true,"duration":65536}`)); err == nil {
			t.Error("a duration of 65536 was encoded")
		}
	})
}

// Mirrors "registers the read-only status attributes and the calibration
// command" (matterjs-server packages/custom-clusters/test/IkeaClusterTest.ts at
// 9df552b).
func TestIkeaValveCalibrationParityMatterjsServer(t *testing.T) {
	t.Parallel()
	valve := defOf(t, 0x117CFC01, 0)
	same(t, "attributes", attributeLines(valve), "0000 calibrationStatus enum8 -", "0001 lastCalibrationError enum8 -")
	same(t, "commands", commandLines(valve), "00 triggerCalibration")
}

// Mirrors matterjs-server packages/custom-clusters/test/YeelightClusterTest.ts
// at 9df552b.
func TestYeelightClustersParityMatterjsServer(t *testing.T) {
	t.Parallel()
	basic, config, cube := defOf(t, 0x1312FC00, 0), defOf(t, 0x1312FC01, 0), defOf(t, 0x1312FC02, 0)
	effects, update := defOf(t, 0x1312FC05, 0), defOf(t, 0x1312FC11, 0)
	writable := func(def *spec.Cluster) []string {
		return lines(def.Attributes, func(a *spec.Attribute) string { return fmt.Sprintf("%08x %s %t", a.ID, a.Name, a.Writable()) })
	}
	t.Run("registers the basic information and configuration clusters", func(t *testing.T) {
		t.Parallel()
		same(t, "basic", writable(basic), "13120000 yeelightId false", "13120001 softwareVersion false", "13120002 softwareVersionString false")
		same(t, "configuration", writable(config), "13120001 lanControl true", "13120002 micMusicOnOff false", "13120003 micMusicEffectId false")
		same(t, "commands", commandLines(config), "13120000 setMicMusicMode 0 1 2")
	})
	t.Run("registers the writable rotation of the cube control cluster", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", writable(cube), "13120000 cubeTopology false", "13120001 rotationAngle true")
		same(t, "commands", commandLines(cube), "13120002 updateTopology 0")
	})
	t.Run("registers the effect commands with their responses", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", writable(effects), "13120000 effectId false", "13120001 customId false")
		// The source lists a response behind its request; the snapshot is in
		// the order of the ids, so the lines are compared as a set.
		got, want := commandLines(effects), []string{
			"13120000 setEffect 0 1", "13120002 setRate 0", "13120006 setMixer 0", "13120007 setData 0",
			"13120008 setDirection 0", "13120009 resetEffect", "1312000a updatePersistEffectList 0 1",
			"1312000b getPersistEffectList", "<13120001 getPersistEffectListResponse 0", "1312000d getCurrentEffect",
			"<13120003 getCurrentEffectResponse 0", "1312000e setPresetsEffect 0 1 2 3 4 5 6",
			"1312000f sendGifDataFragment 0", "<13120004 sendGifDataFragmentResponse 0",
		}
		slices.Sort(got)
		slices.Sort(want)
		same(t, "commands", got, want...)
		for _, c := range effects.Commands {
			if c.Direction == spec.Request && strings.HasPrefix(c.Name, "get") && effects.ResponseOf(&c) == nil {
				t.Errorf("%s names no response", c.Name)
			}
		}
	})
	t.Run("registers the firmware update state without its update command", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", writable(update), "13120000 yeeUpdateState false", "13120001 progress false")
		same(t, "commands", commandLines(update))
	})
	t.Run("types an effect as a struct with a list of effect configs", func(t *testing.T) {
		t.Parallel()
		effect := command(t, effects, "setEffect").Fields[1]
		if effect.Name != "effect" {
			t.Fatalf("field 1 is %s", effect.Name)
		}
		same(t, "effect", fieldNames(effect.Type.Struct.Fields), "effectId", "customId", "effectParams")
		params := effect.Type.Struct.Fields[2].Type.Entry.Type.Struct.Fields
		same(t, "config", fieldNames(params), "start", "end", "onoff", "mode", "intensity", "speed", "color", "data", "mixer", "direction")
		for i, f := range params {
			if f.ID != uint32(i) { //nolint:gosec // an index below 10
				t.Errorf("%s has the id %d, want %d", f.Name, f.ID, i)
			}
		}
	})
	colors := func(n int) string {
		return "[" + strings.TrimSuffix(strings.Repeat("4294901760,", n), ",") + "]"
	}
	t.Run("refuses color lists the device's buffers cannot take, before sending them", func(t *testing.T) {
		t.Parallel()
		// Here the definition's decoder refuses them: it is what a served
		// cluster is held to, and nothing holds the controller's requests.
		for name, value := range map[string]string{
			"setPresetsEffect":        `{"apply":1,"effectId":42,"color":%s}`,
			"setEffect":               `{"apply":1,"effect":{"effectId":42,"effectParams":[{"mode":42,"color":%s}]}}`,
			"updatePersistEffectList": `{"index":0,"effect":{"effectId":42,"effectParams":[{"mode":42,"color":%s}]}}`,
		} {
			judge(t, effects, name, fmt.Sprintf(value, colors(4)), "")
			judge(t, effects, name, fmt.Sprintf(value, colors(3)), "color")
			judge(t, effects, name, fmt.Sprintf(value, colors(5)), "color")
		}
		judge(t, effects, "setPresetsEffect", `{"apply":1,"effectId":42}`, "")
		judge(t, config, "setMicMusicMode", `{"on":true,"effectId":85,"palette":`+colors(16)+`}`, "")
		judge(t, config, "setMicMusicMode", `{"on":true,"effectId":85,"palette":`+colors(17)+`}`, "palette")
	})
	t.Run("refuses a topology with a module type the device cannot read back, before sending it", func(t *testing.T) {
		t.Parallel()
		judge(t, cube, "updateTopology", `{"topology":[2,2,2,3]}`, "")
		judge(t, cube, "updateTopology", `{"topology":[2,2,2,4]}`, "topology")
		judge(t, cube, "updateTopology", `{"topology":[2,2,2,5]}`, "topology")
	})
	t.Run("decodes a reply with any number of colors, as the controller does", func(t *testing.T) {
		t.Parallel()
		b, err := hex.DecodeString("15350024002a36021524032a3606040104021818181818")
		if err != nil {
			t.Fatal(err)
		}
		n, err := spec.ReadElement(tlv.NewDecoder(b))
		if err != nil {
			t.Fatal(err)
		}
		reply := command(t, effects, "getCurrentEffectResponse")
		got, err := client.DecodeJSON(client.ResponseField(effects.ID, reply.ID), n, client.NameBased)
		if want := `{"effect":{"effectId":42,"effectParams":[{"color":[1,2],"mode":42}]}}`; err != nil || string(got) != want {
			t.Errorf("%s, %v; want %s", got, err, want)
		}
		typed, err := spec.DecodeStruct[effectsdef.GetCurrentEffectResponse](spec.Received(n, spec.InResponse))
		if err != nil {
			t.Fatal(err)
		}
		params := *typed.Effect.EffectParams
		if typed.Effect.EffectId != 42 || len(params) != 1 || !slices.Equal(*params[0].Color, []uint32{1, 2}) {
			t.Errorf("%+v; want effect 42 with the 2 colors", typed)
		}
		if got, err := spec.DecodeStruct[effectsdef.GetCurrentEffectResponse](n); err == nil {
			t.Errorf("a value nobody sent decoded with 2 colors: %+v", got)
		}
	})
	t.Run("encodes requests as the device decodes them", func(t *testing.T) {
		t.Parallel()
		encodes(t, effects, "setPresetsEffect", `{"apply":1,"effectId":39,"rate":200,"direction":2}`, "152400012401272404c824060218")
		encodes(t, config, "setMicMusicMode", `{"on":true,"effectId":85}`, "15290024015518")
		encodes(t, effects, "setEffect",
			`{"apply":1,"effect":{"effectId":36,"customId":0,"effectParams":[{"mode":36,"speed":50,"color":[4294901760,0,0,0],"data":"AA=="}]}}`,
			"1524000135012400242401003602152403242405323606060000ffff040004000400183007010018181818")
	})
}

// Mirrors matterjs-server packages/custom-clusters/test/ZimiClusterTest.ts at
// 9df552b.
func TestZimiClustersParityMatterjsServer(t *testing.T) {
	t.Parallel()
	senoa, sw := defOf(t, 0x1522FC00, 0), defOf(t, 0x1522FC01, 0)
	t.Run("models the device-wide Senoa settings", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(senoa),
			"0001 proxEnable bool W", "0002 proxIdleBrightness percent W", "0010 ledMode LedModeEnum W",
			"0012 minBrightness percent W", "0013 maxBrightness percent W", "0020 onColor uint8 W",
			"0021 onSoftTone uint8 W", "0022 offColor uint8 W", "0023 offSoftTone uint8 W")
	})
	t.Run("models the per-endpoint Switch settings with nullable button colors", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(sw),
			"0010 powerLockEnable bool W", "0011 autoOffEnable bool W", "0012 autoOffTimeSecond uint32 W",
			"0020 onColor uint8? W", "0021 onSoftTone uint8? W", "0022 offColor uint8? W", "0023 offSoftTone uint8? W")
	})
	t.Run("names the LED modes", func(t *testing.T) {
		t.Parallel()
		same(t, "modes", enumLines(attribute(t, senoa, "ledMode").Type.Enum), "0 Ambient", "1 Fixed")
	})
	t.Run("refuses a brightness above 100 percent, limits the auto-off time to 1 second to 1 day", func(t *testing.T) {
		t.Parallel()
		constraints(t, senoa, map[string]string{"proxIdleBrightness": "max 100", "minBrightness": "max 100", "maxBrightness": "max 100"})
		constraints(t, sw, map[string]string{"autoOffTimeSecond": "1 to 86400"})
	})
}

// Mirrors "registered extensions" of matterjs-server
// packages/custom-clusters/test/ClusterExtensionTest.ts at 9df552b. The
// refusals of its extension function are cluster/spec's
// TestRegisterExtensionRefuses.
func TestClusterExtensionParityMatterjsServer(t *testing.T) {
	t.Parallel()
	added := func(t *testing.T, id datatype.ClusterID) *spec.Cluster {
		t.Helper()
		all := spec.ExtensionsOf(id)
		if len(all) != 1 {
			t.Fatalf("%d extensions of 0x%04X, want 1", len(all), id)
		}
		x := all[0]
		for i := range x.Attributes {
			if a := &x.Attributes[i]; a.Conformance.Text != "O" {
				t.Errorf("%s: conformance %q, want O", a.Name, a.Conformance.Text)
			}
		}
		return &spec.Cluster{ID: id, Name: x.Name, Attributes: x.Attributes, Commands: x.Commands}
	}
	t.Run("adds the WAGO attributes to the Window Covering cluster as optional writable attributes", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(added(t, 0x0102)),
			"15340001 WagoTravelTimeUp uint32 M", "15340002 WagoTravelTimeDown uint32 M",
			"15340003 WagoSlatRotationTime uint32 M", "15340004 WagoManualMode bool M", "15340005 WagoBlindType uint8 M")
	})
	t.Run("adds the Apple Adaptive Temperature attributes, nullable where a device reports null, the structs by name", func(t *testing.T) {
		t.Parallel()
		same(t, "attributes", attributeLines(added(t, 0x0201)),
			"13490002 AppleAdaptiveTemperatureEnabled bool O", "13490009 AppleScheduledPresetHandle octstr? -",
			"1349000a AppleNextScheduledPresetHandle octstr? -", "1349000b AppleScheduledPresetHoldExpiry epoch-s? -",
			"1349000c AppleManualHoldState uint8? -", "1349000d AppleAdaptiveTemperatureVersion uint8? -",
			"1349000e AppleAutoResumeToSchedule bool O", "1349000f AppleLastPresetChangeReason uint8? -",
			"13490010 ApplePresetParticipationList list[ApplePresetParticipationStruct] O",
			"13490011 AppleAdaptiveTemperatureState AppleAdaptiveTemperatureStateStruct O",
			"13490012 AppleAllowSystemModeChange bool O", "13490013 AppleArrivalPredictionDisabled bool O")
	})
	t.Run("decodes the fields of the Apple Thermostat structs", func(t *testing.T) {
		t.Parallel()
		for id, value := range map[datatype.AttributeID]string{
			0x13490010: `[{"enabled":true,"presetHandle":"AQ==","systemMode":4}]`,
			0x13490011: `{"field0":true,"field1":3}`,
		} {
			f := client.AttributeField(0x0201, id)
			n, err := spec.ReadElement(tlv.NewDecoder(tlvOf(t, f, value)))
			if err != nil {
				t.Fatal(err)
			}
			if got, err := client.DecodeJSON(f, n, client.NameBased); err != nil || string(got) != value {
				t.Errorf("0x%08X: %s, %v; want %s", id, got, err, value)
			}
		}
	})
}
