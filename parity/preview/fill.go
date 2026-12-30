// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package preview

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// qualityLetters are the snapshot's quality flags with their letters. The order
// is consistent with every combination the text layer of the snapshot has
// ("X N S Q" and the like, TestQualityText); where no combination decides it is
// this package's own.
var qualityLetters = []struct{ flag, letter string }{
	{"nullable", "X"},
	{"nonvolatile", "N"},
	{"scene", "S"},
	{"fixed", "F"},
	{"quieter", "Q"},
	{"changesOmitted", "C"},
	{"atomic", "T"},
	{"largeMessage", "L"},
}

// QualityText renders quality flags as the text layer does.
func QualityText(q map[string]bool) (string, error) {
	var out []string
	known := 0
	for _, l := range qualityLetters {
		if set, ok := q[l.flag]; ok {
			known++
			if set {
				out = append(out, l.letter)
			}
		}
	}
	if known != len(q) {
		return "", fmt.Errorf("preview: a quality of %v has no letter", q)
	}
	return strings.Join(out, " "), nil
}

func (b *Base) fill(f *Fill) error {
	c := b.Cluster(f.Cluster)
	if c == nil {
		return fmt.Errorf("preview: no cluster %s", f.Cluster)
	}
	if f.Element == "" {
		target := map[string]*string{"base": &c.Base, "classification": &c.Classification}[f.Aspect]
		if target == nil {
			return fmt.Errorf("preview: unknown aspect %q of a cluster", f.Aspect)
		}
		return json.Unmarshal(f.Value, target)
	}
	parts := strings.Split(f.Element, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return fmt.Errorf("preview: element %q is not <kind>.<name>[.<member>]", f.Element)
	}
	var v *Value
	var raw *Element
	var fields []*Value
	find := func(list []*Element) {
		for _, e := range list {
			if e.Name == parts[1] {
				v, raw, fields = e.Effective, e, e.Effective.Fields
			}
		}
	}
	switch parts[0] {
	case "attribute":
		find(c.Attributes)
	case "command":
		find(c.Commands)
	case "event":
		find(c.Events)
	case "datatype":
		for _, d := range c.Datatypes {
			if d.Name == parts[1] {
				fields = d.Fields
			}
		}
	default:
		return fmt.Errorf("preview: unknown kind %q", parts[0])
	}
	if len(parts) == 3 {
		v, raw = nil, nil
		for _, m := range fields {
			if m.Name == parts[2] {
				v = m
			}
		}
	}
	if v == nil {
		return fmt.Errorf("preview: no element %s", f.Element)
	}
	return v.fill(raw, f)
}

// fill sets one aspect; raw is the element's text layer, nil for a member.
func (v *Value) fill(raw *Element, f *Fill) error {
	aspect, flag, _ := strings.Cut(f.Aspect, ".")
	switch aspect {
	case "quality":
		var set bool
		if err := json.Unmarshal(f.Value, &set); err != nil {
			return err
		}
		q := map[string]bool{}
		for k, on := range v.Quality {
			q[k] = on
		}
		if set {
			q[flag] = true
		} else {
			delete(q, flag)
		}
		text, err := QualityText(q)
		if err != nil {
			return err
		}
		v.Quality = q
		if raw != nil {
			raw.Quality = text
		}
		return nil
	case "default":
		v.Default = f.Value
		if raw != nil {
			raw.Default = f.Value
		}
		return nil
	case "conformance":
		var c Conformance
		if err := DecodeStrict(f.Value, &c); err != nil {
			return err
		}
		v.Conformance = &c
		if raw != nil {
			raw.Conformance = c.Text
		}
		return nil
	case "response":
		if raw == nil || v.Direction != "request" {
			return errors.New("preview: only a request command's response is filled")
		}
		if err := json.Unmarshal(f.Value, &v.Response); err != nil {
			return err
		}
		raw.Response = v.Response
		return nil
	case "access":
		if raw != nil || flag != "fabric" {
			return errors.New("preview: only a member's access.fabric is filled")
		}
		if v.Access == nil {
			v.Access = &Access{}
		}
		return json.Unmarshal(f.Value, &v.Access.Fabric)
	}
	return fmt.Errorf("preview: unknown aspect %q", f.Aspect)
}
