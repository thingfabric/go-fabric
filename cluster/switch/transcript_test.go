// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package switchserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	swdef "thingfabric.dev/go-fabric/cluster/spec/switchcluster"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// transcriptInputs are what the sequences of TestSwitchTranscripts are made of.
var transcriptInputs = []transcriptInput{
	{"0", func(s *Server, _ *clocktest.Fake) { _ = s.SetCurrentPosition(context.Background(), 0) }},
	{"1", func(s *Server, _ *clocktest.Fake) { _ = s.SetCurrentPosition(context.Background(), 1) }},
	{"2", func(s *Server, _ *clocktest.Fake) { _ = s.SetCurrentPosition(context.Background(), 2) }},
	{"g", func(_ *Server, clk *clocktest.Fake) { clk.Advance(DefaultMultiPressDelay) }},
	{"h", func(_ *Server, clk *clocktest.Fake) { clk.Advance(DefaultLongPressDelay) }},
	{"r", func(s *Server, _ *clocktest.Fake) { s.ResetState(context.Background()) }},
	{"p", func(s *Server, _ *clocktest.Fake) { _ = s.FireInitialPress(context.Background(), 1) }},
	{"s", func(s *Server, _ *clocktest.Fake) { _ = s.FireShortRelease(context.Background(), 1) }},
}

type transcriptInput struct {
	name string
	do   func(s *Server, clk *clocktest.Fake)
}

// transcriptWriter writes what a server tells.
type transcriptWriter struct{ w io.Writer }

func (t transcriptWriter) MatterEmitEvent(_ context.Context, _ datatype.EndpointNumber, _ datatype.ClusterID, id datatype.EventID, data any, _ contract.EventPriority) {
	fmt.Fprintf(t.w, " %d%v", uint32(id), data)
}

// transcript writes what the inputs seq (indexes into transcriptInputs) make a
// server with features tell: per input its events and position changes, then
// what the timers still bring.
func transcript(t *testing.T, w io.Writer, features swdef.Feature, seq []int) {
	t.Helper()
	clk := clocktest.New(time.Unix(0, 0))
	s, err := New(Config{Version: versiontest.Profile(), Features: features, NumberOfPositions: 3, Clock: clk, Endpoint: 1})
	if err != nil {
		t.Fatal(err)
	}
	s.SetMatterEventEmitter(transcriptWriter{w})
	s.observe = func(kind changeKind, oldValue, newValue uint8) { fmt.Fprintf(w, " %d:%d>%d", kind, oldValue, newValue) }
	for _, i := range seq {
		fmt.Fprintf(w, " |%s", transcriptInputs[i].name)
		transcriptInputs[i].do(s, clk)
	}
	fmt.Fprint(w, " |")
	clk.Advance(DefaultLongPressDelay)
	clk.Advance(DefaultLongPressDelay)
	fmt.Fprintln(w)
}

const transcriptDigests = "testdata/transcripts.golden"

var updateTranscripts = flag.Bool("update-transcripts", false, "rewrite "+transcriptDigests+" from what the server tells")

// readTranscriptDigests is the recorded digest of each kind of switch.
func readTranscriptDigests(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile(transcriptDigests)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for line := range strings.Lines(string(b)) {
		digest, name, _ := strings.Cut(strings.TrimSpace(line), "  ")
		out[name] = digest
	}
	return out
}

// TestSwitchTranscripts holds what the server tells for every sequence of
// transcriptDepth inputs under every kind of switch: a change of the press
// logic, however small, moves a digest. TestSwitchTranscriptSamples has some of
// the sequences in clear.
//
// The digests were recorded from the press logic before the [recogniser], in
// cluster/switch/server.go at 281f08ee4d, so they hold the two to one another.
// To record them again, from this code or, with this file and testdata/ copied
// there, from that one:
//
//	go test ./cluster/switch -run TestSwitchTranscripts -update-transcripts
func TestSwitchTranscripts(t *testing.T) {
	t.Parallel()
	const (
		ms, msr, msl, msm, as = swdef.FeatureMomentarySwitch, swdef.FeatureMomentarySwitchRelease, swdef.FeatureMomentarySwitchLongPress, swdef.FeatureMomentarySwitchMultiPress, swdef.FeatureActionSwitch
	)
	want := readTranscriptDigests(t)
	var (
		mu       sync.Mutex
		recorded []string
	)
	if *updateTranscripts {
		t.Cleanup(func() {
			slices.SortFunc(recorded, func(a, b string) int { return strings.Compare(a[18:], b[18:]) })
			if err := os.WriteFile(transcriptDigests, []byte(strings.Join(recorded, "")), 0o644); err != nil { //nolint:gosec // a tracked file
				t.Error(err)
			}
		})
	}
	for name, features := range map[string]swdef.Feature{
		"latching":              swdef.FeatureLatchingSwitch,
		"MS":                    ms,
		"MS MSR":                ms | msr,
		"MS MSR MSL":            ms | msr | msl,
		"MS MSR MSM":            ms | msr | msm,
		"MS MSR MSL MSM":        ms | msr | msl | msm,
		"MS MSM and AS":         ms | msm | as,
		"MS MSL MSM and action": ms | msl | msm | as,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := sha256.New()
			seq := make([]int, transcriptDepth)
			for {
				transcript(t, h, features, seq)
				i := len(seq) - 1
				for i >= 0 && seq[i] == len(transcriptInputs)-1 {
					seq[i] = 0
					i--
				}
				if i < 0 {
					break
				}
				seq[i]++
			}
			got := hex.EncodeToString(h.Sum(nil))[:16]
			mu.Lock()
			defer mu.Unlock()
			recorded = append(recorded, got+"  "+name+"\n")
			if got != want[name] && !*updateTranscripts {
				t.Errorf("digest %s, want %s", got, want[name])
			}
		})
	}
}

// transcriptDepth is the length of the sequences of TestSwitchTranscripts.
const transcriptDepth = 5

// TestSwitchTranscriptSamples: some sequences in clear, as inputs and what each
// brought: an event as its id and fields, a change of CurrentPosition as
// 1:from>to, of the raw position as 2:from>to.
func TestSwitchTranscriptSamples(t *testing.T) {
	t.Parallel()
	const (
		multi  = swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchRelease | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress
		action = swdef.FeatureMomentarySwitch | swdef.FeatureMomentarySwitchLongPress | swdef.FeatureMomentarySwitchMultiPress | swdef.FeatureActionSwitch
	)
	for _, tc := range []struct {
		name     string
		features swdef.Feature
		inputs   string
		want     string
	}{
		{"one press over the maximum, and a silent one after it", multi, "10101010g", "|1 1{1} 1:0>1 |0 3{1} 1:1>0 |1 1{1} 5{1 2} 1:0>1 |0 3{1} 1:1>0 |1 1{1} 1:0>1 |0 3{1} 1:1>0 |1 1:0>1 |0 1:1>0 |g 6{1 0} |"},
		{"a move after a long press", multi, "1h20", "|1 1{1} 1:0>1 |h 2{1} |2 1:1>2 |0 4{2} 1:2>0 |"},
		{"a reset under a pressed switch", multi, "1r2h0", "|1 1{1} 1:0>1 |r 2:0>1 |2 1{2} 1:1>2 |h 2{2} |0 4{2} 1:2>0 |"},
		{"an action switch moved while held", action, "12h0", "|1 1{1} 1:0>1 |2 1:1>2 |h 2{2} |0 4{2} 1:2>0 |"},
		{"an action switch pressed twice", action, "1010g", "|1 1{1} 1:0>1 |0 1:1>0 |1 1:0>1 |0 1:1>0 |g 6{1 2} |"},
	} {
		var seq []int
		for _, c := range tc.inputs {
			seq = append(seq, slices.IndexFunc(transcriptInputs, func(in transcriptInput) bool { return in.name == string(c) }))
		}
		var b strings.Builder
		transcript(t, &b, tc.features, seq)
		if got := strings.TrimSpace(b.String()); got != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}
