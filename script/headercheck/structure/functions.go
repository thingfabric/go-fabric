// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package structure

import (
	"strings"
)

// Function is one function of a file, or one case of a test file.
type Function struct {
	Name string
	Line int
	// End is the last line of its body.
	End int
	// Private is set for a name its file keeps to itself.
	Private bool
	// nested is set for a function in another one, and for a test case.
	nested bool
	body   []token
}

// Functions reads the functions of the file called name; a file of a language
// this package does not read has none.
func Functions(name, src string) []Function {
	out := functionsOf(languageOf(name), src)
	for i := range out {
		f := &out[i]
		if f.End = f.Line; len(f.body) > 0 {
			f.End = max(f.End, f.body[len(f.body)-1].line+1) // with its closing bracket
		}
	}
	return out
}

func functionsOf(lang language, src string) []Function {
	toks := tokenize(src, lang)
	switch lang {
	case goLang:
		return goFunctions(toks, closings(toks))
	case typeScript:
		return tsFunctions(toks, closings(toks))
	case cFamily:
		return cFunctions(toks, closings(toks))
	case python:
		return pyFunctions(src)
	case noLanguage:
	}
	return nil
}

// closings is the index of the closing bracket for that of each opening one;
// 0 for one without.
func closings(toks []token) []int {
	out := make([]int, len(toks))
	var stack []int
	for i, t := range toks {
		if t.kind != mark {
			continue
		}
		switch t.s {
		case "(", "[", "{":
			stack = append(stack, i)
		case ")", "]", "}":
			open := map[string]string{")": "(", "]": "[", "}": "{"}[t.s]
			// A bracket without its partner, as conditional compilation
			// leaves some, closes nothing but what it can.
			for n := len(stack) - 1; n >= 0 && n >= len(stack)-3; n-- {
				if toks[stack[n]].s == open {
					out[stack[n]] = i
					stack = stack[:n]
					break
				}
			}
		}
	}
	return out
}

func at(toks []token, i int) token {
	if i < 0 || i >= len(toks) {
		return token{kind: mark}
	}
	return toks[i]
}

func lowerFirst(s string) bool { return s != "" && ('a' <= s[0] && s[0] <= 'z' || s[0] == '_') }

func goFunctions(toks []token, closing []int) []Function {
	var out []Function
	end := -1 // of the declaration read
	for i, t := range toks {
		switch {
		case t.is("func") && t.first && i > end:
			at0 := i + 1
			if at(toks, at0).is("(") {
				at0 = closing[at0] + 1
			}
			name := at(toks, at0)
			params := at0 + 1
			if at(toks, params).is("[") {
				params = closing[params] + 1
			}
			if name.kind != ident || !at(toks, params).is("(") {
				continue
			}
			if open := goBody(toks, closing, params); open > 0 {
				end = closing[open]
				out = append(out, Function{Name: name.s, Line: t.line, Private: lowerFirst(name.s), body: toks[open+1 : end]})
			}
		case t.is("Run") && at(toks, i-1).is(".") && at(toks, i+1).is("(") && closing[i+1] > 0:
			for k := i + 2; k < closing[i+1]; k++ {
				if toks[k].is("func") && at(toks, k+1).is("(") {
					if open := goBody(toks, closing, k+1); open > 0 && open < closing[i+1] {
						name := ""
						if toks[i+2].kind == text {
							name = toks[i+2].s
						}
						out = append(out, Function{Name: name, Line: t.line, nested: true, body: toks[open+1 : closing[open]]})
					}
					break
				}
			}
		}
	}
	return out
}

// goBody is the index of the "{" that opens the body of the function whose
// parameters open at params, 0 for none.
func goBody(toks []token, closing []int, params int) int {
	for i := closing[params] + 1; i > 1 && i < len(toks); i++ {
		switch t := toks[i]; {
		case t.is("{") && (toks[i-1].is("struct") || toks[i-1].is("interface")), t.is("("), t.is("["):
			if closing[i] == 0 {
				return 0
			}
			i = closing[i]
		case t.is("{"):
			if closing[i] == 0 {
				return 0
			}
			return i
		case t.is("func") && t.first, t.is("}"), t.is(")"):
			return 0
		}
	}
	return 0
}

var (
	tsModifiers = words("export public private protected static override async readonly abstract default declare get set function *")
	noFunction  = words("if for while switch catch return super function await new throw typeof else do try case yield import export delete void " +
		"sizeof defined static_cast reinterpret_cast const_cast dynamic_cast decltype alignof constructor using operator with assert in of and or not lambda except")
	testCases = words("it test TEST TEST_F TEST_P")
)

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

func tsFunctions(toks []token, closing []int) []Function {
	var out []Function
	end := -1
	add := func(name string, line int, private bool, open, i int) {
		out = append(out, Function{Name: name, Line: line, Private: private || i < end, nested: i < end, body: toks[open+1 : closing[open]]})
		end = max(end, closing[open])
	}
	for i, t := range toks {
		if t.kind != ident {
			continue
		}
		if testCases[t.s] {
			if f, ok := testCase(toks, closing, i); ok {
				out = append(out, f)
			}
			continue
		}
		if t.s == "const" || t.s == "let" {
			if open := arrowBody(toks, closing, i); open > 0 {
				add(toks[i+1].s, t.line, !at(toks, i-1).is("export"), open, i)
			}
			continue
		}
		if noFunction[t.s] || tsModifiers[t.s] && !at(toks, i+1).is("(") {
			continue
		}
		start, private, plain := i, strings.HasPrefix(t.s, "#"), false
		exported := false
		for !toks[start].first && tsModifiers[at(toks, start-1).s] {
			start--
			private = private || toks[start].is("private") || toks[start].is("protected")
			plain = plain || toks[start].is("function")
			exported = exported || toks[start].is("export")
		}
		if !toks[start].first {
			continue
		}
		params := typeParameters(toks, i+1)
		if !at(toks, params).is("(") || closing[params] == 0 {
			continue
		}
		if open := typedBody(toks, closing, closing[params]+1); open > 0 {
			add(t.s, t.line, private || plain && !exported, open, i)
		}
	}
	return out
}

// testCase is the case the call it("name", … => { … }) at i is.
func testCase(toks []token, closing []int, i int) (Function, bool) {
	k := i + 1
	for at(toks, k).is(".") && at(toks, k+1).kind == ident {
		k += 2
	}
	if !at(toks, k).is("(") || closing[k] == 0 || at(toks, k+1).kind != text {
		return Function{}, false
	}
	for j := k + 2; j < closing[k]; j++ {
		if toks[j].is("=>") && toks[j+1].is("{") && closing[j+1] > 0 {
			return Function{Name: toks[k+1].s, Line: toks[i].line, nested: true, body: toks[j+2 : closing[j+1]]}, true
		}
	}
	return Function{}, false
}

// typeParameters is the index behind the type parameters that open at i, i for
// none.
func typeParameters(toks []token, i int) int {
	if !at(toks, i).is("<") {
		return i
	}
	depth := 0
	for k := i; k < len(toks) && k < i+60; k++ {
		if toks[k].is("<") {
			depth++
		} else if toks[k].is(">") {
			depth--
			if depth == 0 {
				return k + 1
			}
		}
	}
	return i
}

// typedBody is the index of the "{" that opens a body after an optional
// result type at i, 0 for none.
func typedBody(toks []token, closing []int, i int) int {
	if at(toks, i).is("{") && closing[i] > 0 {
		return i
	}
	if !at(toks, i).is(":") {
		return 0
	}
	for i++; i < len(toks); i++ {
		switch t := toks[i]; {
		case t.is("{") && toks[i-1].kind == mark && !toks[i-1].is(")") && !toks[i-1].is("]") && !toks[i-1].is("}") && !toks[i-1].is(">"), t.is("("), t.is("["):
			if closing[i] == 0 {
				return 0
			}
			i = closing[i]
		case t.is("{"):
			if closing[i] == 0 {
				return 0
			}
			return i
		case t.is(";"), t.is("="), t.is("}"), t.is(")"), t.is(","):
			return 0
		}
	}
	return 0
}

// arrowBody is the index of the "{" that opens the body of the function
// "const name = (…) => {" that begins at i, 0 for none.
func arrowBody(toks []token, closing []int, i int) int {
	if at(toks, i+1).kind != ident {
		return 0
	}
	for i += 2; i < len(toks) && !toks[i].is("="); i++ {
		if toks[i].is(";") || toks[i].is("}") || toks[i].is(",") {
			return 0
		}
		if (toks[i].is("(") || toks[i].is("{")) && closing[i] > 0 {
			i = closing[i]
		}
	}
	i++
	if at(toks, i).is("async") {
		i++
	}
	if at(toks, i).is("(") && closing[i] > 0 {
		i = closing[i] + 1
	} else if at(toks, i).kind == ident {
		i++
	}
	for n := 0; i < len(toks) && n < 40; n++ {
		switch {
		case toks[i].is("=>"):
			if at(toks, i+1).is("{") && closing[i+1] > 0 {
				return i + 1
			}
			return 0
		case n == 0 && !toks[i].is(":"), toks[i].is(";"), toks[i].is("="):
			return 0
		}
		i++
	}
	return 0
}

func cFunctions(toks []token, closing []int) []Function {
	var out []Function
	end := -1
	for i, t := range toks {
		if i <= end || t.kind != ident || !at(toks, i+1).is("(") || closing[i+1] == 0 || noFunction[t.s] {
			continue
		}
		name := t.s
		if testCases[name] {
			name = ""
			for _, a := range toks[i+2 : closing[i+1]] {
				if a.kind == ident {
					name = a.s
				}
			}
		} else if name == strings.ToUpper(name) {
			continue
		}
		if open := cBody(toks, closing, closing[i+1]+1); open > 0 {
			end = closing[open]
			out = append(out, Function{Name: name, Line: t.line, nested: testCases[t.s], body: toks[open+1 : end]})
		}
	}
	return out
}

// cBody is the index of the "{" that opens the body of a function whose
// parameters end before i, 0 for none: qualifiers, a result type or the
// initializers of a constructor may stand between.
func cBody(toks []token, closing []int, i int) int {
	initializers := false
	for n := 0; i < len(toks) && n < 400; n++ {
		switch t := toks[i]; {
		case t.is("{"):
			if closing[i] == 0 {
				return 0
			}
			if initializers && toks[i-1].kind == ident {
				i = closing[i]
				break
			}
			return i
		case t.is("(") && initializers:
			if closing[i] == 0 {
				return 0
			}
			i = closing[i]
		case t.is(":"):
			initializers = true
		case initializers:
			if t.is(";") {
				return 0
			}
		case t.kind == ident, t.is("->"), t.is("&"), t.is("*"), t.is("<"), t.is(">"), t.is("::"), t.is("&&"):
		default:
			return 0
		}
		i++
	}
	return 0
}

func pyFunctions(src string) []Function {
	var out []Function
	lines := strings.Split(src, "\n")
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	for i, l := range lines {
		rest := strings.TrimPrefix(strings.TrimSpace(l), "async ")
		if !strings.HasPrefix(rest, "def ") {
			continue
		}
		name, _, ok := strings.Cut(rest[4:], "(")
		if !ok {
			continue
		}
		j := i + 1
		for j < len(lines) && (strings.TrimSpace(lines[j]) == "" || indent(lines[j]) > indent(l) || strings.HasPrefix(strings.TrimSpace(lines[j]), ")")) {
			j++
		}
		out = append(out, Function{Name: name, Line: i + 1, Private: strings.HasPrefix(name, "_"), body: bodyAt(i+1, tokenize(strings.Join(lines[i+1:j], "\n"), python))})
	}
	return out
}

// bodyAt sets the lines of a body read by itself, which begins behind the line
// called after.
func bodyAt(after int, toks []token) []token {
	for i := range toks {
		toks[i].line += after
	}
	return toks
}
