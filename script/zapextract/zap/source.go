// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package zap reads connectedhomeip's ZAP XML (the files below Dir) and turns
// what it says differently from the matter.js snapshot into the overlay of a
// Matter version in preview (parity/preview, ADR 0039 decision 7).
//
// The rule per aspect: the XML proposes, the base holds. A value of the XML that
// differs from the base's goes into the overlay, unless it is on the list of
// those that are not taken over. What the
// XML does not carry is never derived from its silence: it keeps the base's
// value, or a fill or a gap names it.
//
// Not read: descriptions and summaries (dropped while parsing), a field's
// conformance beyond mandatory or not, an enum value's conformance, a bound that
// refers to another element, the qualities nonvolatile, quieter and scene, a
// cluster's classification and base, and the condition of a device type's cluster
// requirement. The XML has no place for them.
package zap

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/parity/preview"
)

// Dir is where connectedhomeip keeps the XML.
const Dir = "src/app/zap-templates/zcl/data-model/chip"

// Repository is the upstream the XML is read from.
const Repository = "https://github.com/project-chip/connectedhomeip"

// Node is an XML element. Its text and attributes are as written; elements and
// attributes that hold prose are not kept (isProse).
type Node struct {
	Tag  string
	Attr map[string]string
	Text string
	Kids []*Node

	// File and Line are where the start tag begins.
	File string
	Line int
}

// Source is the node's place, as an overlay's source names it.
func (n *Node) Source() string { return "zap:" + n.File + ":" + strconv.Itoa(n.Line) }

// Kid is the first child of a tag, nil without one.
func (n *Node) Kid(tag string) *Node {
	for _, k := range n.Kids {
		if k.Tag == tag {
			return k
		}
	}
	return nil
}

// All are the children of a tag.
func (n *Node) All(tag string) []*Node {
	var out []*Node
	for _, k := range n.Kids {
		if k.Tag == tag {
			out = append(out, k)
		}
	}
	return out
}

// Number reads an attribute as a number: hexadecimal behind 0x, else decimal,
// also with leading zeros ("08").
func (n *Node) Number(attr string) (int64, bool) {
	text, base := n.digits(attr)
	v, err := strconv.ParseInt(text, base, 64)
	return v, err == nil
}

// ID is Number for an id or a value of 32 bits; a wider or a negative one is
// none.
func (n *Node) ID(attr string) (uint32, bool) {
	text, base := n.digits(attr)
	v, err := strconv.ParseUint(text, base, 32)
	return uint32(v), err == nil
}

// Small is Number for a count, a bit or a revision; one that does not fit 32
// bits is none.
func (n *Node) Small(attr string) (int, bool) {
	text, base := n.digits(attr)
	v, err := strconv.ParseInt(text, base, 32)
	return int(v), err == nil
}

// digits are the digits of the attribute's number and their base; none, which
// parses as no number, without the attribute.
func (n *Node) digits(attr string) (text string, base int) {
	text = strings.TrimSpace(n.Attr[attr])
	if hex, ok := strings.CutPrefix(strings.ToLower(text), "0x"); ok {
		return hex, 16
	}
	return text, 10
}

// File is one XML file.
type File struct {
	Name string

	// Stamp is the specification build its comment names, empty for a file
	// that names none.
	Stamp string

	// Licensed is whether its head carries the Apache-2.0 notice.
	Licensed bool

	Root *Node
}

var stampLine = regexp.MustCompile(`(?m)^Git: (\S+)\s*$`)

// isApache reports the Apache-2.0 notice in the head of a file.
func isApache(data []byte) bool {
	head := data[:min(len(data), 1500)]
	return bytes.Contains(head, []byte("Licensed under the Apache License, Version 2.0"))
}

// Parse reads one XML file.
func Parse(name string, data []byte) (*File, error) {
	f := &File{Name: name, Licensed: isApache(data)}
	if m := stampLine.FindSubmatch(data); m != nil {
		f.Stamp = string(m[1])
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	var stack []*Node
	for {
		line, _ := d.InputPos()
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == "description" {
				if err := d.Skip(); err != nil {
					return nil, fmt.Errorf("%s: %w", name, err)
				}
				continue
			}
			n := &Node{Tag: t.Name.Local, Attr: map[string]string{}, File: name, Line: line}
			for _, a := range t.Attr {
				if a.Name.Local != "description" && a.Name.Local != "summary" {
					n.Attr[a.Name.Local] = a.Value
				}
			}
			if len(stack) == 0 {
				f.Root = n
			} else {
				top := stack[len(stack)-1]
				top.Kids = append(top.Kids, n)
			}
			stack = append(stack, n)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				top.Text = strings.TrimSpace(top.Text + string(t))
			}
		}
	}
	if f.Root == nil {
		return nil, fmt.Errorf("%s: no element", name)
	}
	return f, nil
}

// Tree is the XML at one commit.
type Tree struct {
	Commit string
	Files  []*File
}

const gitTimeout = 5 * time.Minute

func git(root string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...) //nolint:gosec // fixed program, this package's own arguments
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// Available reports whether the checkout holds the XML at the commit.
func Available(root, commit string) error {
	_, err := git(root, "rev-parse", "--verify", "--quiet", commit+":"+Dir)
	return err
}

// Read reads the XML at a commit out of a connectedhomeip checkout, whatever
// its HEAD and sparse set.
func Read(root, commit string) (*Tree, error) {
	archive, err := git(root, "archive", "--format=tar", commit, Dir)
	if err != nil {
		return nil, err
	}
	t := &Tree{Commit: commit}
	r := tar.NewReader(bytes.NewReader(archive))
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		name, ok := strings.CutPrefix(h.Name, Dir+"/")
		if !ok || h.Typeflag != tar.TypeReg || !strings.HasSuffix(name, ".xml") {
			continue
		}
		data, err := io.ReadAll(r)
		if err != nil {
			return nil, err
		}
		f, err := Parse(name, data)
		if err != nil {
			return nil, err
		}
		t.Files = append(t.Files, f)
	}
	if len(t.Files) == 0 {
		return nil, fmt.Errorf("no XML below %s at %s", Dir, commit)
	}
	return t, nil
}

// Show reads one file of the checkout at a commit.
func Show(root, commit, path string) ([]byte, error) {
	return git(root, "show", commit+":"+path)
}

// CheckSource holds a source "<path>:<lines>" to the checkout: the file exists
// at the commit, carries the Apache-2.0 notice and has the lines, given as
// numbers and ranges ("12", "12-14,30").
func CheckSource(root, commit, source string) error {
	path, lines, ok := strings.Cut(source, ":")
	if !ok {
		return fmt.Errorf("source %q names no line", source)
	}
	data, err := Show(root, commit, path)
	if err != nil {
		return err
	}
	if !isApache(data) {
		return fmt.Errorf("source %s: no Apache-2.0 notice in its head", path)
	}
	count := bytes.Count(data, []byte("\n")) + 1
	for part := range strings.SplitSeq(lines, ",") {
		from, to, isRange := strings.Cut(part, "-")
		if !isRange {
			to = from
		}
		a, errA := strconv.Atoi(from)
		b, errB := strconv.Atoi(to)
		if errA != nil || errB != nil || a < 1 || b < a || b > count {
			return fmt.Errorf("source %q: %s has %d lines", source, path, count)
		}
	}
	return nil
}

// Supply keeps the files that may supply a value: those with the expected
// stamp and those the list releases. A file with another stamp that is not
// listed, a listed file whose stamp is another than the list says or that is
// not there, and a file without the Apache-2.0 notice are errors.
func (t *Tree) Supply(stamps *preview.Stamps) ([]*File, error) {
	var errs []error
	var out []*File
	listed := map[string]bool{}
	for _, s := range stamps.Files {
		listed[s.File] = true
		if s.Reason == "" {
			errs = append(errs, fmt.Errorf("stamps: %s is listed without a reason", s.File))
		}
	}
	seen := map[string]bool{}
	for _, f := range t.Files {
		seen[f.Name] = true
		if !f.Licensed {
			errs = append(errs, fmt.Errorf("%s carries no Apache-2.0 notice", f.Name))
		}
		i := slices.IndexFunc(stamps.Files, func(s preview.Stamp) bool { return s.File == f.Name })
		switch {
		case f.Stamp == stamps.Expected && i < 0:
			out = append(out, f)
		case f.Stamp == stamps.Expected:
			errs = append(errs, fmt.Errorf("stamps: %s carries the expected stamp and is listed", f.Name))
		case i < 0:
			errs = append(errs, fmt.Errorf("%s carries the stamp %q, expected %q, and is not listed", f.Name, f.Stamp, stamps.Expected))
		case stamps.Files[i].Stamp != f.Stamp:
			errs = append(errs, fmt.Errorf("stamps: %s carries the stamp %q, the list says %q", f.Name, f.Stamp, stamps.Files[i].Stamp))
		case stamps.Files[i].Released:
			out = append(out, f)
		}
	}
	for name := range listed {
		if !seen[name] {
			errs = append(errs, fmt.Errorf("stamps: %s is listed and not there", name))
		}
	}
	return out, errors.Join(errs...)
}
