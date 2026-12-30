// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package zap

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"thingfabric.dev/go-fabric/parity/preview"
)

// ast is a conformance's syntax tree in the snapshot's form.
type ast struct {
	Type  string `json:"type"`
	Param any    `json:"param,omitempty"`
}

type binary struct {
	LHS *ast `json:"lhs"`
	RHS *ast `json:"rhs"`
}

type choice struct {
	Name   string `json:"name"`
	Expr   *ast   `json:"expr"`
	Num    int    `json:"num"`
	OrMore bool   `json:"orMore,omitempty"`
	OrLess bool   `json:"orLess,omitempty"`
}

var conformTags = []string{
	"deprecateConform", "describedConform", "disallowConform", "mandatoryConform",
	"obsoleteConform", "optionalConform", "otherwiseConform", "provisionalConform",
}

// conformNode is the conformance element of a node, nil where the file states
// only the optional flag.
func conformNode(n *Node) *Node {
	for _, k := range n.Kids {
		if slices.Contains(conformTags, k.Tag) {
			return k
		}
	}
	return nil
}

// conformance translates a conformance element.
func conformance(n *Node) (*preview.Conformance, error) {
	tree, err := conform(n)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", n.Source(), err)
	}
	return conformanceOf(tree)
}

func conformanceOf(tree *ast) (*preview.Conformance, error) {
	raw, err := json.Marshal(tree)
	if err != nil {
		return nil, err
	}
	return &preview.Conformance{Text: tree.text(0), AST: raw}, nil
}

// flagConformance is the conformance of an element whose file states only the
// optional flag.
func flagConformance(optional bool) *preview.Conformance {
	t := "M"
	if optional {
		t = "O"
	}
	return &preview.Conformance{Text: t, AST: json.RawMessage(`{"type":"` + t + `"}`)}
}

func conform(n *Node) (*ast, error) {
	switch n.Tag {
	case "provisionalConform":
		return &ast{Type: "P"}, nil
	case "deprecateConform", "obsoleteConform":
		return &ast{Type: "D"}, nil
	case "disallowConform":
		return &ast{Type: "X"}, nil
	case "describedConform":
		return &ast{Type: "desc"}, nil
	case "otherwiseConform":
		var list []*ast
		for _, k := range n.Kids {
			a, err := conform(k)
			if err != nil {
				return nil, err
			}
			list = append(list, a)
		}
		return &ast{Type: "otherwise", Param: list}, nil
	case "mandatoryConform":
		if len(n.Kids) == 0 {
			return &ast{Type: "M"}, nil
		}
		return term(n)
	case "optionalConform":
		out := &ast{Type: "O"}
		if len(n.Kids) > 0 {
			inner, err := term(n)
			if err != nil {
				return nil, err
			}
			out = &ast{Type: "optionalIf", Param: inner}
		}
		if n.Attr["choice"] == "" {
			return out, nil
		}
		c := &choice{Name: n.Attr["choice"], Expr: out, Num: 1}
		low, hasLow := n.Small("min")
		high, hasHigh := n.Small("max")
		switch more := n.Attr["more"] == "true"; {
		case !hasLow && n.Attr["min"] != "" || !hasHigh && n.Attr["max"] != "":
			return nil, fmt.Errorf("a choice of %q to %q is no number", n.Attr["min"], n.Attr["max"])
		case hasLow && hasHigh:
			return nil, fmt.Errorf("a choice of %d to %d is not handled", low, high)
		case more && hasHigh:
			return nil, fmt.Errorf("a choice of more and of %d at most", high)
		case hasHigh:
			c.Num, c.OrLess = high, true
		case hasLow:
			c.Num, c.OrMore = low, more
		default:
			c.OrMore = more
		}
		return &ast{Type: "choice", Param: c}, nil
	}
	return nil, fmt.Errorf("unknown conformance <%s>", n.Tag)
}

// term translates the one expression below a conformance element.
func term(n *Node) (*ast, error) {
	if len(n.Kids) != 1 {
		return nil, fmt.Errorf("<%s> holds %d expressions", n.Tag, len(n.Kids))
	}
	return expr(n.Kids[0])
}

func expr(n *Node) (*ast, error) {
	switch n.Tag {
	case "feature", "condition":
		return &ast{Type: "name", Param: n.Attr["name"]}, nil
	case "attribute", "command", "event":
		return &ast{Type: "name", Param: elementName(n.Attr["name"])}, nil
	case "literal":
		v, ok := n.Number("value")
		if !ok {
			return nil, fmt.Errorf("literal %q is no number", n.Attr["value"])
		}
		return &ast{Type: "value", Param: v}, nil
	case "notTerm":
		inner, err := term(n)
		if err != nil {
			return nil, err
		}
		return &ast{Type: "!", Param: inner}, nil
	case "andTerm":
		return fold("&", n)
	case "orTerm":
		return fold("|", n)
	case "greaterTerm":
		return fold(">", n)
	case "greaterOrEqualTerm":
		if len(n.Kids) == 2 && n.Kids[0].Tag == "revision" && n.Kids[0].Attr["value"] == "current" && n.Kids[1].Tag == "revision" {
			if v, ok := n.Kids[1].Number("value"); ok {
				return &ast{Type: "revision", Param: v}, nil
			}
		}
	}
	return nil, fmt.Errorf("expression <%s> is not handled", n.Tag)
}

func fold(op string, n *Node) (*ast, error) {
	if len(n.Kids) < 2 {
		return nil, fmt.Errorf("<%s> holds %d expressions", n.Tag, len(n.Kids))
	}
	out, err := expr(n.Kids[0])
	if err != nil {
		return nil, err
	}
	for _, k := range n.Kids[1:] {
		rhs, err := expr(k)
		if err != nil {
			return nil, err
		}
		out = &ast{Type: op, Param: &binary{LHS: out, RHS: rhs}}
	}
	return out, nil
}

// binding is how tightly an operator binds, for the parentheses of [ast.text].
var binding = map[string]int{"|": 1, "&": 2, ">": 3, "!": 4}

// text writes the tree in matter.js's notation, as the snapshot's texts are.
func (a *ast) text(outer int) string {
	b := binding[a.Type]
	var out string
	switch p := a.Param.(type) {
	case nil:
		return a.Type
	case string:
		return p
	case int64:
		if a.Type == "revision" {
			return "Rev >= v" + strconv.FormatInt(p, 10)
		}
		return strconv.FormatInt(p, 10)
	case *binary:
		out = p.LHS.text(b) + " " + a.Type + " " + p.RHS.text(b)
	case []*ast:
		parts := make([]string, len(p))
		for i, x := range p {
			parts[i] = x.text(0)
		}
		return strings.Join(parts, ", ")
	case *choice:
		out = p.Expr.text(0) + "." + p.Name
		if p.Num != 1 {
			out += strconv.Itoa(p.Num)
		}
		if p.OrMore {
			out += "+"
		}
		if p.OrLess {
			out += "-"
		}
		return out
	case *ast:
		if a.Type == "optionalIf" {
			return "[" + p.text(0) + "]"
		}
		out = a.Type + p.text(b)
	}
	if b < outer {
		return "(" + out + ")"
	}
	return out
}

// conformanceKey is a form of a snapshot's tree in which two notations of one
// conformance are equal: names without case and punctuation, the operands of
// "|" and "&" as a set.
func conformanceKey(c *preview.Conformance) (string, error) {
	if c == nil {
		return "", nil
	}
	var tree any
	if err := json.Unmarshal(c.AST, &tree); err != nil {
		return "", fmt.Errorf("conformance %q: %w", c.Text, err)
	}
	return treeKey(tree), nil
}

func treeKey(v any) string {
	n, ok := v.(map[string]any)
	if !ok {
		return fmt.Sprint(v)
	}
	op, _ := n["type"].(string)
	switch p := n["param"].(type) {
	case nil:
		return op
	case string:
		return canonical(p)
	case []any:
		parts := make([]string, len(p))
		for i, x := range p {
			parts[i] = treeKey(x)
		}
		return strings.Join(parts, ",")
	case map[string]any:
		if p["lhs"] != nil {
			var operands []string
			var walk func(any)
			walk = func(x any) {
				if m, ok := x.(map[string]any); ok && m["type"] == op && (op == "|" || op == "&") {
					q, _ := m["param"].(map[string]any)
					walk(q["lhs"])
					walk(q["rhs"])
					return
				}
				operands = append(operands, treeKey(x))
			}
			if op == "|" || op == "&" {
				walk(v)
				slices.Sort(operands)
			} else {
				operands = []string{treeKey(p["lhs"]), treeKey(p["rhs"])}
			}
			return "(" + strings.Join(operands, op) + ")"
		}
		if e := p["expr"]; e != nil {
			more := ""
			if p["orMore"] == true {
				more = "+"
			}
			if p["orLess"] == true {
				more = "-"
			}
			return fmt.Sprintf("%s.%v%v%s", treeKey(e), p["name"], p["num"], more)
		}
		return op + "<" + treeKey(p) + ">"
	default:
		return fmt.Sprintf("%s=%v", op, p)
	}
}
