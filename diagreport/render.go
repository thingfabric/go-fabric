// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// MaxBytes is the size a recorder keeps a report's JSON under: the middle
// of its messages and its log is dropped first, and the cut is named in
// [Report].Truncated.
const MaxBytes = 2 << 20

// The number of messages and log records Markdown shows, the last ones.
const (
	markdownMessages = 60
	markdownLog      = 120
)

// variant is r in the rendering v.
func (r *Report) variant(v Variant) *Report {
	if v == Public {
		return r.Public()
	}
	return r
}

// JSON is r in the rendering v, indented: the machine-readable report a
// host serves for download. [Parse] reads it back.
func (r *Report) JSON(v Variant) ([]byte, error) {
	out := r.variant(v)
	if v == Full && out.Variant == "" {
		out = out.Clone()
		out.Variant = Full
	}
	return json.MarshalIndent(out, "", "  ")
}

// Markdown is r in the rendering v as an issue text: the diagnosis, the
// guided steps and the evidence first, then the operation, its steps, its
// kind's body (a pairing's input and candidates), the host's environment, and — folded — the last messages
// and log records. The JSON of the same variant is its attachment.
func (r *Report) Markdown(v Variant) string {
	r = r.variant(v)
	var b strings.Builder
	w := func(format string, args ...any) {
		for i := range args {
			args[i] = markdownArg(args[i])
		}
		fmt.Fprintf(&b, format, args...)
	}
	r.markdownHead(w)
	r.markdownTimeline(w)
	r.markdownContext(w)
	r.markdownDetails(w)
	return b.String()
}

// writer is Markdown's formatted append. The format is markup and an
// argument is text: a string shows as it is, whatever it holds
// ([escaped]); one between backticks is a [code], the log's lines are
// [fenced].
type writer func(format string, args ...any)

// markdownHead is the diagnosis, its steps and evidence, and the attempt.
func (r *Report) markdownHead(w writer) {
	w("## Diagnostic report `%s` (%s)\n\n", code(r.ID), r.Kind)
	d := r.Diagnosis
	if r.Outcome == OutcomeSucceeded && d.Code == "" {
		w("**Outcome:** succeeded\n\n")
	} else {
		w("**Outcome:** %s — **Diagnosis:** `%s` (%s", r.Outcome, code(d.Code), d.Responsibility)
		if d.Shared != "" {
			w(", %s", d.Shared)
		}
		if d.Likely {
			w("; likely, not certain")
		}
		w(")\n\n> %s\n\n", d.Summary)
	}
	if len(d.Steps) > 0 {
		w("### What to try\n\n")
		for i, s := range d.Steps {
			w("%d. %s\n", i+1, s.Text)
		}
		w("\n")
	}
	if len(d.Evidence) > 0 {
		w("### Evidence\n\n")
		for _, e := range d.Evidence {
			w("- %s\n", e)
		}
		w("\n")
	}
	w("### Attempt\n\n| | |\n| --- | --- |\n")
	w("| Role | %s |\n", r.Role)
	w("| Report | `%s`, %s variant |\n", code(SchemaID), nonEmpty(string(r.Variant), string(Full)))
	w("| Module | %s, %s, %s/%s |\n", r.Module.Version, r.Module.GoVersion, r.Module.OS, r.Module.Arch)
	w("| Started | %s |\n", r.Start.UTC().Format(time.RFC3339))
	w("| Duration | %s |\n", r.End.Sub(r.Start).Round(time.Millisecond))
	w("| Kind | %s |\n", r.Kind)
	if r.Pairing != nil {
		w("| Input | %s |\n", inputLine(r.Pairing.Input))
	}
	if r.Error != "" {
		w("| Error | %s |\n", r.Error)
	}
	w("\n")
}

// markdownTimeline is the steps and the discovery.
func (r *Report) markdownTimeline(w writer) {
	if len(r.Steps) > 0 {
		w("### Steps\n\n| # | Step | Result | Duration | Error |\n| --- | --- | --- | --- | --- |\n")
		for _, s := range r.Steps {
			errText := ""
			if s.Error != nil {
				errText = s.Error.Text
			}
			w("| %d.%d | %s | %s | %d ms | %s |\n", s.Number, s.Sub, s.Name, s.Result, s.DurationMS, errText)
		}
		w("\n")
	}
	if c := r.Commissionee; c != nil {
		markdownCommissionee(w, c)
	}
	if b := r.Reachability; b != nil {
		markdownReachability(w, b)
	}
	if b := r.Composition; b != nil {
		markdownComposition(w, b)
	}
	if b := r.Command; b != nil {
		markdownCommand(w, b)
	}
	if b := r.OTA; b != nil {
		markdownOTA(w, b)
	}
	if b := r.Camera; b != nil {
		markdownCamera(w, b)
	}
	if b := r.Startup; b != nil {
		markdownStartup(w, b)
	}
	if r.Pairing != nil && (r.Pairing.Discovery.Searched || len(r.Pairing.Discovery.Candidates) > 0) {
		disc := r.Pairing.Discovery
		w("### Discovery\n\n")
		w("Searched: %t, %d ms, %d candidate(s)", disc.Searched, disc.DurationMS, len(disc.Candidates))
		if disc.Winner != "" {
			w(", won over %s", disc.Winner)
		}
		w(".\n\n")
		for i := range disc.Candidates {
			c := &disc.Candidates[i]
			cm := "?"
			if c.CommissioningMode != nil {
				cm = strconv.FormatUint(uint64(*c.CommissioningMode), 10)
			}
			addrs := make([]string, 0, len(c.Addresses))
			for _, a := range c.Addresses {
				addrs = append(addrs, a.IP+" ("+string(a.Class)+")")
			}
			d := "-"
			if c.Discriminator != nil {
				d = strconv.FormatUint(uint64(*c.Discriminator), 10)
			}
			w("- %s `%s` D=%s CM=%s %s → %s\n", c.Transport, code(c.Instance), d, cm, strings.Join(addrs, ", "), nonEmpty(c.Result, "running"))
		}
		w("\n")
	}
}

// markdownContext is the fabrics, the probe findings, the host's
// sections, the environment and the size cap's cuts.
func (r *Report) markdownContext(w writer) {
	if len(r.Fabrics) > 0 {
		w("### Fabrics\n\n")
		for _, f := range r.Fabrics {
			w("- index %d, admin vendor 0x%04X, root vendor 0x%04X, ecosystem %s", f.Index, f.AdminVendorID, f.RootVendorID, nonEmpty(f.Ecosystem, "unknown"))
			if f.Own {
				w(" (this controller)")
			}
			w("\n")
		}
		w("\nWhat an ecosystem decides internally is not visible to this report.\n\n")
	}
	for i := range r.Findings {
		f := &r.Findings[i]
		res := "ok"
		if !f.OK {
			res = string(f.Diagnosis.Code)
		}
		w("- Probe %s: %s\n", f.Probe, res)
	}
	for _, sec := range r.Sections {
		w("### %s (%s)\n\n", sec.Title, sec.Source)
		for _, a := range sec.Attrs {
			w("- %s: %s\n", a.Key, a.Value)
		}
		if ref := sec.Ref; ref != nil {
			w("- report: %s\n", strings.TrimSpace(ref.ID+" "+ref.Path))
		}
		if sec.Text != "" {
			w("\n")
			for line := range strings.Lines(sec.Text) {
				w("%s\n", strings.TrimRight(line, "\r\n"))
			}
		}
		w("\n")
	}
	env := r.Environment
	w("### Environment\n\nIPv6: %t, multicast: %t, mDNS: %s, BLE: %t, clock: %s.\n\n", env.IPv6, env.Multicast, nonEmpty(env.MDNS, "none"), env.BLE, nonEmpty(env.Clock, "?"))
	for _, in := range env.Interfaces {
		if in.Loopback {
			continue
		}
		classes := make([]string, 0, len(in.Addresses))
		for _, a := range in.Addresses {
			classes = append(classes, string(a.Class))
		}
		w("- %s: up=%t multicast=%t [%s]\n", in.Name, in.Up, in.Multicast, strings.Join(classes, ", "))
	}
	w("\n")
	for _, t := range r.Truncated {
		switch t.Section {
		case "over-limit":
			w("_The report is still %d bytes over the size cap after every cut._\n\n", t.Dropped)
		case "log", "messages":
			w("_The size cap dropped %d %s entries from the middle._\n\n", t.Dropped, t.Section)
		default:
			w("_The size cap dropped %d %s entries._\n\n", t.Dropped, t.Section)
		}
	}
}

// markdownDetails is the messages and the log, folded.
func (r *Report) markdownDetails(w writer) {
	if len(r.Messages) > 0 {
		msgs := r.Messages[max(0, len(r.Messages)-markdownMessages):]
		w("<details><summary>Messages (last %d of %d)</summary>\n\n", len(msgs), len(r.Messages))
		w("| Time | Dir | Session | Exchange | Message | Counter | Ack | Retx | Bytes |\n| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for i := range msgs {
			m := &msgs[i]
			ack := ""
			if m.HasAck {
				ack = strconv.FormatUint(uint64(m.AckFor), 10)
			}
			name := nonEmpty(m.Name, fmt.Sprintf("0x%04X/0x%02X", m.ProtocolID, m.Opcode))
			if m.Status != nil {
				name += fmt.Sprintf(" (general %d, code %d)", m.Status.General, m.Status.Code)
			}
			if m.IMStatus != nil {
				name += fmt.Sprintf(" (status 0x%02X)", *m.IMStatus)
			}
			w("| %s | %s | %s %d | %d | %s | %d | %s | %d | %d |\n", m.At.UTC().Format("15:04:05.000"), m.Direction, m.Session, m.SessionID, m.Exchange, name, m.Counter, ack, m.Retransmission, m.Size)
		}
		w("\n</details>\n\n")
	}
	if len(r.Log) > 0 {
		recs := r.Log[max(0, len(r.Log)-markdownLog):]
		w("<details><summary>Log (last %d of %d)</summary>\n\n```text\n", len(recs), len(r.Log))
		for _, l := range recs {
			w("%s %-5s %s", l.At.UTC().Format("15:04:05.000"), fenced(l.Level), fenced(l.Message))
			for _, a := range l.Attrs {
				w(" %s=%s", fenced(a.Key), fenced(a.Value))
			}
			w("\n")
		}
		w("```\n\n</details>\n")
	}
}

// inputLine is an [Input] in one line.
func inputLine(in Input) string {
	parts := []string{in.Entry}
	if in.CodeKind != "" {
		parts = append(parts, in.CodeKind+" code")
	}
	if in.Identifier == "any" {
		parts = append(parts, "any commissionable device")
	}
	if in.Instance != "" {
		parts = append(parts, "instance "+in.Instance)
	}
	if in.DeviceType != nil {
		parts = append(parts, fmt.Sprintf("device type 0x%04X", *in.DeviceType))
	}
	if in.Discriminator != nil {
		s := fmt.Sprintf("discriminator %d", *in.Discriminator)
		if in.ShortDiscriminator {
			s += " (short)"
		}
		parts = append(parts, s)
	}
	switch {
	case in.VendorID != nil && in.ProductID != nil:
		parts = append(parts, fmt.Sprintf("VID/PID 0x%04X/0x%04X", *in.VendorID, *in.ProductID))
	case in.VendorID != nil:
		parts = append(parts, fmt.Sprintf("VID 0x%04X", *in.VendorID))
	case in.ProductID != nil:
		parts = append(parts, fmt.Sprintf("PID 0x%04X", *in.ProductID))
	}
	parts = append(parts, "transport "+in.Transport)
	if in.BLE {
		parts = append(parts, "BLE")
	}
	net := "network " + in.Network
	if in.WiFiSSID != "" {
		net += " " + in.WiFiSSID
	}
	if in.ThreadChannel != nil {
		net += fmt.Sprintf(" channel %d", *in.ThreadChannel)
	}
	return strings.Join(append(parts, net), ", ")
}

// code is text that stands between backticks, fenced text that stands in a
// fenced block: neither knows an escape.
type (
	code   string
	fenced string
)

// markdownArg is an argument of a [writer], its text escaped.
func markdownArg(a any) any {
	switch v := a.(type) {
	case code:
		return strings.ReplaceAll(oneLine(string(v)), "`", "'")
	case fenced:
		return oneLine(string(v))
	}
	if v := reflect.ValueOf(a); v.Kind() == reflect.String {
		return escaped(v.String())
	}
	return a
}

// markdownEscapes are the characters that open a code span, an emphasis, a
// link, an image or an HTML tag, or end a table's cell.
var markdownEscapes = strings.NewReplacer(`\`, `\\`, "`", "\\`", "*", `\*`, "[", `\[`, "<", `\<`, "|", `\|`)

// escaped is s in one line that Markdown renders as the text it is, also
// at the start of a line.
func escaped(s string) string {
	s = markdownEscapes.Replace(oneLine(s))
	text := strings.TrimLeft(s, " ")
	if text != "" && strings.ContainsRune("#>=~", rune(text[0])) || strings.HasPrefix(text, "---") {
		return s[:len(s)-len(text)] + `\` + text
	}
	return s
}

// oneLine is s without a character that ends a line or moves the cursor:
// line breaks and tabs are spaces, any other control character and the
// ones that change the reading direction show as their code.
func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	if !strings.ContainsFunc(s, unprintable) {
		return s
	}
	var b strings.Builder
	for _, c := range s {
		switch {
		case c == '\n' || c == '\r' || c == '\t' || c == '\u2028' || c == '\u2029':
			b.WriteByte(' ')
		case unprintable(c):
			b.WriteString(strings.Trim(strconv.QuoteRuneToASCII(c), "'"))
		default:
			b.WriteRune(c)
		}
	}
	return b.String()
}

// unprintable reports a control or format character, or a line separator,
// but not the joiners emoji and some scripts are written with. A byte of a
// broken encoding arrives as the replacement character, which prints.
func unprintable(c rune) bool {
	return c != '\u200c' && c != '\u200d' && unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// markdownCommissionee is a device-side body: the window, the
// advertisement, the attempts, the fail-safe, the commands, the network,
// BLE and the operational step.
func markdownCommissionee(w writer, c *Commissionee) {
	win := c.Window
	w("### Commissioning window\n\n%s window, opened %s", nonEmpty(win.Kind, "?"), win.Opened.UTC().Format(time.RFC3339))
	if !win.Closed.IsZero() {
		w(", closed %s (%s)", win.Closed.UTC().Format(time.RFC3339), nonEmpty(win.CloseReason, "?"))
	}
	w(", transports %s, %d failed attempt(s).", strings.Join(win.Transports, "+"), win.Failures)
	if win.OpenerFabric != 0 {
		w(" Opened by fabric %d (vendor 0x%04X).", win.OpenerFabric, win.OpenerVendorID)
	}
	adv := c.Advertisement
	d := "-"
	if adv.Discriminator != nil {
		d = strconv.Itoa(int(*adv.Discriminator))
	}
	w("\n\nAdvertised: DNS-SD %t (CM=%d), BLE %t, D=%s.", adv.DNSSD, adv.CommissioningMode, adv.BLE, d)
	if q := adv.Queries; q != nil {
		w(" Queries for the commissionable service: %d.", q.Count)
	}
	w(" Controller ecosystem: %s.\n\n", nonEmpty(c.Ecosystem, "unknown"))
	if len(c.Attempts) > 0 {
		w("| Attempt | Transport | Last sent | Last received | Result | Reason |\n| --- | --- | --- | --- | --- | --- |\n")
		for i := range c.Attempts {
			a := &c.Attempts[i]
			w("| %s | %s | %s | %s | %s | %s |\n", a.Start.UTC().Format("15:04:05.000"), a.Transport, a.LastSent, a.LastReceived, a.Result, nonEmpty(a.Reason, a.FailSafeEnd))
		}
		w("\n")
	}
	if len(c.FailSafe)+len(c.Commands)+len(c.Network)+len(c.BLE)+len(c.WindowBLE) > 0 {
		w("| Time | Event | Detail |\n| --- | --- | --- |\n")
		for _, e := range c.FailSafe {
			w("| %s | fail-safe %s | %s |\n", e.At.UTC().Format("15:04:05.000"), e.Event, strings.TrimSpace(fmt.Sprintf("%s %s %ds", e.Via, e.Cause, e.Seconds)))
		}
		for i := range c.Commands {
			cmd := &c.Commands[i]
			w("| %s | %s | %s |\n", cmd.At.UTC().Format("15:04:05.000"), cmd.Name, commandStatus(cmd)+" "+cmd.DebugText)
		}
		for _, n := range c.Network {
			w("| %s | Wi-Fi connect | status %d, error value %s, %d ms %s |\n", n.At.UTC().Format("15:04:05.000"), n.Status, optInt(n.ErrorValue), n.DurationMS, n.DebugText)
		}
		for i := range c.BLE {
			b := &c.BLE[i]
			w("| %s | BLE %s | %s |\n", b.At.UTC().Format("15:04:05.000"), b.Kind, strings.TrimSpace(fmt.Sprintf("MTU %d/%d window %d %s", b.RequestMTU, b.LinkMTU, b.Window, b.Reason)))
		}
		for i := range c.WindowBLE {
			b := &c.WindowBLE[i]
			w("| %s | BLE %s (no BLE attempt) | %s |\n", b.At.UTC().Format("15:04:05.000"), b.Kind, b.Reason)
		}
		w("\n")
	}
	op := c.Operational
	if !op.Sigma1At.IsZero() || !op.CASEAt.IsZero() {
		w("Operational: Sigma1 %t, CASE on the new fabric %t, first subscription %t.\n\n", !op.Sigma1At.IsZero(), !op.CASEAt.IsZero(), !op.SubscriptionAt.IsZero())
	}
}
