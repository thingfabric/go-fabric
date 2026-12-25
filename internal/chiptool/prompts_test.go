// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2022-2026 Project CHIP Authors, Apache-2.0.

package chiptool

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// No build tag: how a prompt of a chip certification script is read and
// answered is held in every `go test ./...`; the chiptool-tagged runner
// (gocert_prompt_test.go) supplies the script and the device under test.
//
// The scripts here have the DUT act out of band: they print what a tester is
// to do and read a line from stdin (MatterBaseTest.wait_for_user_input,
// matter_testing.py:3318-3352 at 043d5633). The tester is this program, and
// the script believes it. So an answer states what was observed, and the ways
// to answer without having observed anything do not exist:
//
//   - promptAnswer can only be made from an observation (yes, no, enter,
//     typed), and the driver refuses one that carries none;
//   - a handler that observed nothing — a time limit, a tool's failure, an
//     ambiguous record — returns an error. The case fails; it is never the
//     answer "N", which some scripts want to hear;
//   - every prompt is accounted for: one no handler claims, or two do, or one
//     more or fewer than its handler declares, fails the case.

// observation is what an answer rests on.
type observation struct {
	// source says where it was observed: the DUT's return value, its signal
	// record, the other side's log.
	source string
	text   string
	at     time.Time
}

// observed is an observation made now.
func observed(source, format string, args ...any) observation {
	return observation{source: source, text: fmt.Sprintf(format, args...), at: time.Now()}
}

func (o observation) empty() bool { return o.source == "" || o.text == "" || o.at.IsZero() }

func (o observation) String() string {
	return fmt.Sprintf("%s: %s", o.source, o.text)
}

// promptAnswer is the line written to the script with what it rests on.
type promptAnswer struct {
	line string
	seen observation
}

// yes and no answer a script's Y/N question, enter one that only waits for
// the action, typed one that asks for a value.
func yes(o observation) (promptAnswer, error)   { return promptAnswer{"Y", o}, nil }
func no(o observation) (promptAnswer, error)    { return promptAnswer{"N", o}, nil }
func enter(o observation) (promptAnswer, error) { return promptAnswer{"", o}, nil }

// promptHandler answers one kind of prompt.
type promptHandler struct {
	// step names what the prompt is about, for the record.
	step string
	// match is found in the prompt's first line, and there only: the lines
	// below it repeat the action as the commands of chip's own tools.
	match *regexp.Regexp
	// min and max bound how often the script prints it.
	min, max int
	// answer carries the action out on the DUT and says what was observed.
	// prompt is the whole text. Its context ends with the script's time.
	answer func(ctx context.Context, prompt string) (promptAnswer, error)
}

// answeredPrompt is one entry of a run's record.
type answeredPrompt struct {
	step, prompt string
	answer       promptAnswer
}

// promptRun is what a script's run left: everything it printed and every
// prompt answered.
type promptRun struct {
	output   string
	answered []answeredPrompt
}

const (
	// promptMarker opens a prompt (matter_testing.py:3346 at 043d5633);
	// promptLead and promptTail are around its text (:3347).
	promptMarker = "========= USER PROMPT for Endpoint "
	promptLead   = ">>> "
	promptTail   = "(press enter to confirm)"
	// promptEOF is printed when the script read the end of stdin
	// (matter_testing.py:3351).
	promptEOF = "========= EOF on STDIN ========="
	// appLogPrefix opens a line of the app a script runs
	// (AppServerSubprocess, matter/testing/apps.py), which may fall between
	// a prompt's lines.
	appLogPrefix = "[SERVER]"
	// maxPromptLines bounds a prompt's text; the longest of a CCTRL
	// or MCORE_FS case has eight lines (wait_for_user_input,
	// TC_MCORE_FS_1_4.py:347-355 at 043d5633).
	maxPromptLines = 40
)

// promptScanner finds the prompts in a script's output.
type promptScanner struct {
	// lines are those of the prompt being read; nil outside one.
	lines []string
	// open is set from the marker to the prompt's last line.
	open bool
}

// add takes the script's next line and returns the prompt it completes, ""
// while none is complete.
func (s *promptScanner) add(line string) (string, error) {
	if strings.Contains(line, promptMarker) {
		if s.open {
			return "", fmt.Errorf("a prompt begins inside another (%q)", strings.Join(s.lines, "\n"))
		}
		s.open, s.lines = true, []string{}
		return "", nil
	}
	if !s.open || strings.HasPrefix(line, appLogPrefix) {
		return "", nil
	}
	if len(s.lines) == 0 {
		_, text, ok := strings.Cut(line, promptLead)
		if !ok {
			// A log line of another thread; the text follows the marker.
			return "", nil
		}
		line = text
	}
	s.lines = append(s.lines, line)
	if len(s.lines) > maxPromptLines {
		return "", fmt.Errorf("a prompt of more than %d lines does not end with %q", maxPromptLines, promptTail)
	}
	text, done := strings.CutSuffix(strings.TrimRight(line, " \r"), promptTail)
	if !done {
		return "", nil
	}
	s.lines[len(s.lines)-1] = text
	prompt := strings.TrimSpace(strings.Join(s.lines, "\n"))
	s.open, s.lines = false, nil
	return prompt, nil
}

// drivePrompts reads a script's output to its end and answers its prompts
// through handlers. It closes stdin and returns at the first prompt it cannot
// answer from an observation: the caller ends the script then. An error means
// the run proves nothing about the DUT, whatever the script printed.
//
// out is read on while a handler answers, and to its end after an error: the
// script forwards the log of the app it started, and an app nobody reads stops
// in the middle of what the handler waits for.
func drivePrompts(ctx context.Context, out io.Reader, stdin io.WriteCloser, handlers []promptHandler) (promptRun, error) {
	var run promptRun
	var text strings.Builder
	defer func() { _ = stdin.Close() }()
	fired := make([]int, len(handlers))
	var scan promptScanner
	ahead := readAhead(out)
	lines := bufio.NewReader(ahead)
	fail := func(err error) (promptRun, error) {
		if err != nil {
			// What the script printed while the handler waited is not read
			// yet, and the cause may stand there.
			rest := make([]byte, lines.Buffered())
			_, _ = io.ReadFull(lines, rest)
			text.WriteString(stripANSI(string(rest) + ahead.take()))
		}
		run.output = text.String()
		return run, err
	}
	var end error
	for end == nil {
		var line string
		line, end = lines.ReadString('\n')
		if line == "" {
			continue
		}
		line = stripANSI(strings.TrimRight(line, "\r\n"))
		text.WriteString(line + "\n")
		if strings.Contains(line, promptEOF) {
			return fail(errors.New("the script read the end of its stdin"))
		}
		prompt, err := scan.add(line)
		if err != nil {
			return fail(err)
		}
		if prompt == "" {
			continue
		}
		i, err := handlerFor(handlers, prompt)
		if err != nil {
			return fail(err)
		}
		h := handlers[i]
		fired[i]++
		if fired[i] > h.max {
			return fail(fmt.Errorf("step %s: prompt %d of at most %d: %q", h.step, fired[i], h.max, prompt))
		}
		a, err := h.answer(ctx, prompt)
		if err != nil {
			return fail(fmt.Errorf("step %s has no answer to %q: %w", h.step, headLine(prompt), err))
		}
		if a.seen.empty() {
			return fail(fmt.Errorf("step %s: the answer %q to %q names nothing that was observed", h.step, a.line, headLine(prompt)))
		}
		run.answered = append(run.answered, answeredPrompt{h.step, prompt, a})
		fmt.Fprintf(&text, "<<< %q — %s\n", a.line, a.seen)
		if _, err := io.WriteString(stdin, a.line+"\n"); err != nil {
			return fail(fmt.Errorf("step %s: the script takes no answer: %w", h.step, err))
		}
	}
	if !errors.Is(end, io.EOF) {
		return fail(end)
	}
	if scan.open {
		return fail(errors.New("the script ended inside a prompt"))
	}
	for i, h := range handlers {
		if fired[i] < h.min {
			return fail(fmt.Errorf("the script printed %d of at least %d prompts of step %s: nothing put the rest to the DUT", fired[i], h.min, h.step))
		}
	}
	return fail(nil)
}

// readAhead reads r to its end on a goroutine of its own and returns what it
// read, held until it is asked for.
func readAhead(r io.Reader) *aheadBuffer {
	b := new(aheadBuffer)
	b.more.L = &b.mu
	go func() {
		_, err := io.Copy(b, r)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.end = cmp.Or(err, io.EOF)
		b.more.Broadcast()
	}()
	return b
}

type aheadBuffer struct {
	mu   sync.Mutex
	more sync.Cond
	buf  bytes.Buffer
	end  error
}

func (b *aheadBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.more.Broadcast()
	return b.buf.Write(p)
}

func (b *aheadBuffer) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for b.buf.Len() == 0 {
		if b.end != nil {
			return 0, b.end
		}
		b.more.Wait()
	}
	return b.buf.Read(p)
}

// take is what was read ahead and not asked for, without a wait for more.
func (b *aheadBuffer) take() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	defer b.buf.Reset()
	return b.buf.String()
}

// openOutput is the output of a script that has printed its parts and runs on.
// A reader that comes back for more has stored what it got before, so taken is
// closed when all parts are: a pipe's Write returns earlier, once they are read.
type openOutput struct {
	parts      []string
	taken, end chan struct{}
}

func (o *openOutput) Read(p []byte) (int, error) {
	if len(o.parts) == 0 {
		close(o.taken)
		<-o.end
		return 0, io.EOF
	}
	n := copy(p, o.parts[0])
	if o.parts[0] = o.parts[0][n:]; o.parts[0] == "" {
		o.parts = o.parts[1:]
	}
	return n, nil
}

// TestDrivePromptsKeepsWhatTheScriptPrintedDuringTheWait: a handler that finds
// no answer leaves the script's output up to that moment, an unfinished line
// included, and the script still open.
func TestDrivePromptsKeepsWhatTheScriptPrintedDuringTheWait(t *testing.T) {
	t.Parallel()
	out := &openOutput{taken: make(chan struct{}), end: make(chan struct{}), parts: []string{
		fmt.Sprintf("%s0 =========\n%sgo%s\n", promptMarker, promptLead, promptTail),
		appLogPrefix + " nothing to send\n", "unfinished",
	}}
	defer close(out.end)
	var in strings.Builder
	run, err := drivePrompts(t.Context(), out, struct {
		io.Writer
		io.Closer
	}{&in, io.NopCloser(nil)}, []promptHandler{{
		step: "go", match: regexp.MustCompile("^go"), min: 1, max: 1,
		answer: func(context.Context, string) (promptAnswer, error) {
			<-out.taken
			return promptAnswer{}, errors.New("no answer")
		},
	}})
	if err == nil || !strings.HasSuffix(run.output, appLogPrefix+" nothing to send\nunfinished") {
		t.Errorf("error %v, output:\n%s", err, run.output)
	}
}

// TestDrivePromptsReadsOnWhileAnswering: a script that prints on during a
// prompt is not held up by the handler, which here answers only once the
// script has printed.
func TestDrivePromptsReadsOnWhileAnswering(t *testing.T) {
	t.Parallel()
	out, script := io.Pipe()
	in, stdin := io.Pipe()
	printed := make(chan struct{})
	go func() {
		defer func() { _ = script.Close() }()
		_, _ = fmt.Fprintf(script, "%s0 =========\n%sgo%s\n", promptMarker, promptLead, promptTail)
		_, _ = fmt.Fprintln(script, appLogPrefix+" commissioned")
		close(printed)
		_, _ = bufio.NewReader(in).ReadString('\n')
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	run, err := drivePrompts(ctx, out, stdin, []promptHandler{{
		step: "go", match: regexp.MustCompile("^go"), min: 1, max: 1,
		answer: func(ctx context.Context, _ string) (promptAnswer, error) {
			select {
			case <-printed:
				return enter(observed("the app", "commissioned"))
			case <-ctx.Done():
				return promptAnswer{}, errors.New("the script could not print on")
			}
		},
	}})
	if err != nil || len(run.answered) != 1 {
		t.Errorf("answered %d prompts: %v", len(run.answered), err)
	}
}

// handlerFor is the one handler whose match is in the prompt's first line.
func handlerFor(handlers []promptHandler, prompt string) (int, error) {
	at := -1
	for i, h := range handlers {
		if !h.match.MatchString(headLine(prompt)) {
			continue
		}
		if at >= 0 {
			return 0, fmt.Errorf("the prompt %q matches step %s and step %s", headLine(prompt), handlers[at].step, h.step)
		}
		at = i
	}
	if at < 0 {
		return 0, fmt.Errorf("no handler for the prompt %q", prompt)
	}
	return at, nil
}

// stripANSI removes ECMA-48 colour escape sequences, so a runner that reads
// TERM differently than expected cannot break a substring match.
func stripANSI(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1B && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && (s[j] < 0x40 || s[j] > 0x7E) {
				j++
			}
			if j < len(s) {
				i = j
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func headLine(s string) string {
	l, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(l)
}

// scriptOutput is a run of a script with two prompts as it reaches the
// runner: the log lines around the prompts, the first prompt's text on the
// lines after its lead, a line of the app between them.
const scriptOutput = `[MatterTest] 12-23 01:00:00.000 INFO ***** Test Step 1 : Commission
[MatterTest] 12-23 01:00:01.000 INFO ========= USER PROMPT for Endpoint None =========
[MatterTest] 12-23 01:00:01.000 INFO >>> 
Please commission the server app from DUT: manual code='34970112332' QR code='MT:X' :
[SERVER][1.2] [1:1] [DL] a log line
  pairing onnetwork 1 20202021
Input 'Y' if DUT successfully commissions without any warnings (press enter to confirm)
[MatterTest] 12-23 01:00:09.000 INFO ========= USER PROMPT for Endpoint 0 =========
[MatterTest] 12-23 01:00:09.000 INFO >>> 
Send 'SolicitOffer' command to the server app from DUT:
  webrtc establish-session 1 --offer-type 1 (press enter to confirm)
[MatterTest] 12-23 01:00:10.000 INFO Final result: PASS !
`

// script is a stand-in for a script: its output, and what it read.
type script struct {
	strings.Builder
	closed bool
}

func (s *script) Close() error { s.closed = true; return nil }

// TestDrivePrompts holds the driver to its rules, one row per way a prompt
// goes unanswered or an answer unfounded.
func TestDrivePrompts(t *testing.T) {
	t.Parallel()
	untilPairing, _, _ := strings.Cut(scriptOutput, "  pairing")
	seen := observed("the DUT", "node 0x1 commissioned")
	commission := promptHandler{
		step: "3", match: regexp.MustCompile(`commission the server app from DUT: manual code='\d+'`), min: 1, max: 1,
		answer: func(_ context.Context, prompt string) (promptAnswer, error) {
			if !strings.Contains(prompt, "pairing onnetwork 1 20202021") || strings.Contains(prompt, "log line") {
				return promptAnswer{}, fmt.Errorf("the prompt reached the handler as %q", prompt)
			}
			return yes(seen)
		},
	}
	solicit := promptHandler{
		step: "5", match: regexp.MustCompile(`Send 'SolicitOffer' command`), min: 1, max: 1,
		answer: func(context.Context, string) (promptAnswer, error) { return no(seen) },
	}
	with := func(h promptHandler, edit func(*promptHandler)) promptHandler { edit(&h); return h }

	for name, tc := range map[string]struct {
		output   string
		handlers []promptHandler
		wrote    string
		answered int
		err      string
	}{
		"every prompt answered":         {scriptOutput, []promptHandler{commission, solicit}, "Y\nN\n", 2, ""},
		"a prompt no handler claims":    {scriptOutput, []promptHandler{commission}, "Y\n", 1, "no handler for the prompt"},
		"a prompt two handlers claim":   {scriptOutput, []promptHandler{commission, solicit, with(solicit, func(h *promptHandler) { h.step = "6" })}, "Y\n", 1, "matches step 5 and step 6"},
		"a hint line is not the prompt": {scriptOutput, []promptHandler{commission, with(solicit, func(h *promptHandler) { h.match = regexp.MustCompile(`webrtc establish-session`) })}, "Y\n", 1, "no handler for the prompt"},
		"nothing was observed": {scriptOutput, []promptHandler{with(commission, func(h *promptHandler) {
			h.answer = func(context.Context, string) (promptAnswer, error) {
				return promptAnswer{}, errors.New("no answer within 60s")
			}
		}), solicit}, "", 0, "step 3 has no answer"},
		"an answer without an observation": {scriptOutput, []promptHandler{with(commission, func(h *promptHandler) {
			h.answer = func(context.Context, string) (promptAnswer, error) { return no(observation{}) }
		}), solicit}, "", 0, "names nothing that was observed"},
		"a zero answer": {scriptOutput, []promptHandler{with(commission, func(h *promptHandler) {
			h.answer = func(context.Context, string) (promptAnswer, error) { return promptAnswer{}, nil }
		}), solicit}, "", 0, "names nothing that was observed"},
		"a prompt more than declared":         {scriptOutput + scriptOutput, []promptHandler{commission, solicit}, "Y\nN\n", 2, "prompt 2 of at most 1"},
		"a prompt fewer than declared":        {scriptOutput, []promptHandler{commission, with(solicit, func(h *promptHandler) { h.min, h.max = 2, 3 })}, "Y\nN\n", 2, "printed 1 of at least 2"},
		"a script that never prompted":        {"Final result: PASS !\n", []promptHandler{commission}, "", 0, "printed 0 of at least 1"},
		"a script that ends inside a prompt":  {untilPairing, []promptHandler{commission, solicit}, "", 0, "ended inside a prompt"},
		"a script that read the end of stdin": {promptEOF + "\n", nil, "", 0, "read the end of its stdin"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var in script
			run, err := drivePrompts(t.Context(), strings.NewReader(tc.output), &in, tc.handlers)
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("error %v, want %q", err, tc.err)
			}
			if in.String() != tc.wrote {
				t.Errorf("the script read %q, want %q", in.String(), tc.wrote)
			}
			if len(run.answered) != tc.answered {
				t.Errorf("%d prompts answered, want %d", len(run.answered), tc.answered)
			}
			if !in.closed {
				t.Error("stdin stays open")
			}
			if tc.err == "" && !strings.Contains(run.output, `<<< "Y" — the DUT: node 0x1 commissioned`) {
				t.Errorf("the output does not record the answer and what it rests on:\n%s", run.output)
			}
		})
	}
}
