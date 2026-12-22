// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// packageMove is a release's move of identifiers from one package of the
// module to another, with the renames of the move. Across it every
// signature that names a moved type changes its type identity, and apidiff
// reports each as "changed from A to B" — hundreds of lines for one
// announced break. A change that only follows the move is announced by
// one CHANGELOG line that names To in backticks; the removed identifiers
// of From are named one by one as before, so the migration note keeps the
// table.
type packageMove struct {
	// From and To are module-relative package paths.
	From, To string
	// Renames maps a moved identifier's name in From to its name in To;
	// a moved identifier not listed keeps its name.
	Renames map[string]string
}

// packageMoves are the moves this guard knows; each stays until the
// release after its own, when the base tag no longer predates it.
var packageMoves = []packageMove{{
	// ADR 0033, issue 683: the server runtime leaves cluster/spec for
	// cluster/specserver, with the ADR's rename table (15 renamed).
	From: "cluster/spec",
	To:   "cluster/specserver",
	Renames: map[string]string{
		"Instance":         "Elements",
		"New":              "NewElements",
		"Options":          "Selection",
		"Peers":            "Siblings",
		"NewServer":        "New",
		"ServerConfig":     "Config",
		"PatchValuer":      "Patch",
		"OnChangedOf":      "OnChanged",
		"OnChangedAsyncOf": "OnChangedAsync",
		"OnWriteOf":        "OnWrite",
		"HandleOn":         "Handle",
		"ChangesOf":        "Changes",
		"MarkChangedOf":    "MarkChanged",
		"AdmitRequest":     "CheckRequest",
		"CheckWritten":     "CheckWrite",
	},
}}

// movedNames are the names in m.From of the identifiers m moved: each
// rename's old name, and every exported top-level name declared in
// m.To's non-test files (under root) that is no rename's new name — read
// from the source, so a name m.To declares afresh maps to itself and
// matches nothing of the base.
func movedNames(m packageMove, root string) (map[string]string, error) {
	out := map[string]string{}
	renamed := map[string]bool{}
	for old, name := range m.Renames {
		out[old] = name
		renamed[name] = true
	}
	files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(m.To), "*.go"))
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		src, err := os.ReadFile(fn) //nolint:gosec // a file of the module's own tree
		if err != nil {
			return nil, err
		}
		f, err := parser.ParseFile(fset, fn, src, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, name := range topLevel(f) {
			if ast.IsExported(name) && !renamed[name] {
				if _, ok := out[name]; !ok {
					out[name] = name
				}
			}
		}
	}
	return out, nil
}

// topLevel are the names f declares at package level (methods excluded).
func topLevel(f *ast.File) []string {
	var names []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				names = append(names, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					names = append(names, s.Name.Name)
				case *ast.ValueSpec:
					for _, n := range s.Names {
						names = append(names, n.Name)
					}
				}
			}
		}
	}
	return names
}

// followsMove reports whether line ("subject: changed from A to B") only
// follows the move: B is A with every From.X of a moved X written as
// To.<its new name>. A and B are split at each " to " in turn, as moved
// splits them.
func followsMove(line, module string, m packageMove, names map[string]string) bool {
	_, msg, ok := strings.Cut(line, ": changed from ")
	if !ok {
		return false
	}
	from := regexp.MustCompile(regexp.QuoteMeta(module+"/"+m.From+".") + `(\w+)`)
	for i := 0; ; {
		j := strings.Index(msg[i:], " to ")
		if j < 0 {
			return false
		}
		a, b := msg[:i+j], msg[i+j+len(" to "):]
		moved := from.ReplaceAllStringFunc(a, func(s string) string {
			x := strings.TrimPrefix(s, module+"/"+m.From+".")
			if name, ok := names[x]; ok {
				return module + "/" + m.To + "." + name
			}
			return s
		})
		if moved != a && moved == b {
			return true
		}
		i += j + 1
	}
}

// embeddedRename reports whether c, "<pkg>.<Type>.<Old>: removed", is the
// promoted field of an embedded moved type renamed by the move — Old a
// renamed type of m whose new name apidiff reports added on the same
// type among the compatible changes (added).
func embeddedRename(c change, m packageMove, added map[string]bool) bool {
	subject, msg, ok := strings.Cut(c.Line, ": ")
	if !ok || msg != "removed" {
		return false
	}
	dot := strings.LastIndex(subject, ".")
	if dot < 0 {
		return false
	}
	name, ok := m.Renames[subject[dot+1:]]
	return ok && added[subject[:dot+1]+name]
}

// splitPackageMoves separates the changes that only follow a package
// move of packageMoves from the rest; compatible are apidiff's compatible
// lines, whose additions prove an embedded field's rename. A move is
// announced when its To is named in backticks under [Unreleased].
func splitPackageMoves(changes []change, compatible []string, module, root string) (rest, moves []change, to []string, err error) {
	added := map[string]bool{}
	for _, l := range compatible {
		if subject, ok := strings.CutSuffix(l, ": added"); ok {
			added[subject] = true
		}
	}
	type known struct {
		m     packageMove
		names map[string]string
	}
	var ms []known
	for _, m := range packageMoves {
		names, err := movedNames(m, root)
		if err != nil {
			return nil, nil, nil, err
		}
		ms = append(ms, known{m, names})
	}
	seen := map[string]bool{}
	for _, c := range changes {
		matched := false
		for _, k := range ms {
			if followsMove(c.Line, module, k.m, k.names) || embeddedRename(c, k.m, added) {
				matched = true
				if !seen[k.m.To] {
					seen[k.m.To] = true
					to = append(to, k.m.To)
				}
				break
			}
		}
		if matched {
			moves = append(moves, c)
		} else {
			rest = append(rest, c)
		}
	}
	return rest, moves, to, nil
}

// sections splits apidiff's full report into its incompatible and its
// compatible lines, each without its "- ".
func sections(out string) (incompatible, compatible []string) {
	var cur *[]string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "Incompatible changes:":
			cur = &incompatible
		case line == "Compatible changes:":
			cur = &compatible
		case strings.HasPrefix(line, "- ") && cur != nil:
			*cur = append(*cur, strings.TrimPrefix(line, "- "))
		}
	}
	return incompatible, compatible
}
