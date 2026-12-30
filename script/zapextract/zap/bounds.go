// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"encoding/json"
	"fmt"
	"math/big"

	"thingfabric.dev/go-fabric/parity/preview"
)

// bounds are the numbers a value lies between; a nil bound is none stated.
type bounds struct{ min, max *int64 }

// nodeBounds are the bounds the XML states: min and max of a number, minLength
// and length of a string or a list. On an enum, a bitmap, a boolean or a struct
// they repeat the type and say nothing.
func nodeBounds(n *Node, v *preview.Value) bounds {
	low, high := "min", "max"
	switch v.Metatype {
	case "integer", "float":
	case "string", "bytes", "array":
		low, high = "minLength", "length"
	default:
		return bounds{}
	}
	var b bounds
	if x, ok := n.Number(low); ok {
		b.min = &x
	}
	if x, ok := n.Number(high); ok {
		b.max = &x
	}
	return b
}

// constraint renders bounds as the snapshot does.
func (b bounds) constraint() json.RawMessage {
	switch {
	case b.min == nil && b.max == nil:
		return nil
	case b.min == nil:
		return json.RawMessage(fmt.Sprintf(`{"text":"max %d","max":%d}`, *b.max, *b.max))
	case b.max == nil:
		return json.RawMessage(fmt.Sprintf(`{"text":"min %d","min":%d}`, *b.min, *b.min))
	case *b.min == *b.max:
		return json.RawMessage(fmt.Sprintf(`{"text":"%d","value":%d}`, *b.min, *b.min))
	}
	return json.RawMessage(fmt.Sprintf(`{"text":"%d to %d","min":%d,"max":%d}`, *b.min, *b.max, *b.min, *b.max))
}

// baseConstraint is the part of a constraint of the base that is compared.
type baseConstraint struct {
	CpMax json.RawMessage `json:"cpMax"`
	Desc  bool            `json:"desc"`
	Entry json.RawMessage `json:"entry"`
	In    json.RawMessage `json:"in"`
	Max   json.RawMessage `json:"max"`
	Min   json.RawMessage `json:"min"`
	None  bool            `json:"none"`
	Parts json.RawMessage `json:"parts"`
	Text  string          `json:"text"`
	Value json.RawMessage `json:"value"`
}

// literal reads a bound that is a number, or a power of two numbers.
func literal(raw json.RawMessage) (*big.Int, bool) {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		v, ok := new(big.Int).SetString(n.String(), 10)
		return v, ok
	}
	var p struct {
		Type     string
		LHS, RHS int64
	}
	if json.Unmarshal(raw, &p) == nil && p.Type == "^" {
		neg := p.LHS < 0
		if neg {
			p.LHS = -p.LHS
		}
		v := new(big.Int).Exp(big.NewInt(p.LHS), big.NewInt(p.RHS), nil)
		if neg {
			v.Neg(v)
		}
		return v, true
	}
	return nil, false
}

// readConstraint reads a constraint of the base.
func readConstraint(raw json.RawMessage) (baseConstraint, error) {
	var c baseConstraint
	if len(raw) == 0 {
		return c, nil
	}
	err := preview.DecodeStrict(raw, &c)
	return c, err
}

// changed compares the bounds with a constraint of the base and returns the
// constraint with the numbers that differ, nil when none does. Only a bound that
// is a number on both sides is compared, or a number where the base has no
// constraint: the XML cannot state one that refers to another element, and a
// bound it leaves out is no statement.
func (b bounds) changed(base json.RawMessage) (json.RawMessage, error) {
	c, err := readConstraint(base)
	if err != nil {
		return nil, err
	}
	if c.Desc || c.In != nil || c.Parts != nil || c.CpMax != nil || c.None {
		return nil, nil
	}
	if c.Value != nil {
		c.Min, c.Max = c.Value, c.Value
	}
	next, differs := bounds{}, false
	for _, side := range []struct {
		base      json.RawMessage
		zap       *int64
		into      **int64
		otherBase json.RawMessage
	}{{c.Min, b.min, &next.min, c.Max}, {c.Max, b.max, &next.max, c.Min}} {
		if side.base == nil {
			if side.zap == nil {
				continue
			}
			if _, ok := literal(side.otherBase); side.otherBase != nil && !ok {
				return nil, nil
			}
			*side.into, differs = side.zap, true
			continue
		}
		v, ok := literal(side.base)
		if !ok {
			return nil, nil
		}
		if side.zap != nil && v.Cmp(big.NewInt(*side.zap)) != 0 {
			*side.into, differs = side.zap, true
			continue
		}
		if v.IsInt64() {
			n := v.Int64()
			*side.into = &n
		}
	}
	if !differs {
		return nil, nil
	}
	out := next.constraint()
	if c.Entry == nil {
		return out, nil
	}
	var entry struct{ Text string }
	var m map[string]json.RawMessage
	if err := json.Unmarshal(c.Entry, &entry); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, err
	}
	var text string
	if err := json.Unmarshal(m["text"], &text); err != nil {
		return nil, err
	}
	if m["text"], err = json.Marshal(text + "[" + entry.Text + "]"); err != nil {
		return nil, err
	}
	m["entry"] = c.Entry
	return json.Marshal(m)
}

// constraintText is the text of a constraint, empty without one.
func constraintText(raw json.RawMessage) string {
	c, _ := readConstraint(raw)
	return c.Text
}
