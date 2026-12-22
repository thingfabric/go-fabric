// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
)

// identifierPackage is the package of the Matter identifier types (wave
// v0.35.0, A1): a change that only replaces a plain integer by one of its
// types of the same width is a typing, announced as a class.
const identifierPackage = module + "/datatype"

// identifierTypes reads, from the package source in dir, every defined
// type whose underlying type is a predeclared integer type: its name and
// that type ("ClusterID" → "uint32"), as the declaration states it. The
// guard never carries its own table, so a type added or widened there is
// classified by what the source declares.
func identifierTypes(dir string) (map[string]string, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return nil, err
	}
	under := map[string]string{}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range file.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, s := range g.Specs {
				ts, ok := s.(*ast.TypeSpec)
				if !ok {
					continue
				}
				id, ok := ts.Type.(*ast.Ident)
				if ok && ts.Assign == 0 && integer[id.Name] {
					under[ts.Name.Name] = id.Name
				}
			}
		}
	}
	if len(under) == 0 {
		return nil, fmt.Errorf("%s declares no integer type", dir)
	}
	return under, nil
}

// integer is the set of Go's predeclared integer types.
var integer = map[string]bool{
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true, "uintptr": true,
}

// splitTyping separates the changes that only type an identifier from
// the rest. Such a change reads "changed from A to B" where B, with every
// pkg.T of the identifier package replaced by T's underlying type, is A
// verbatim: the same signature, the same width, only the type's name is
// new. Anything else — a width that moved (schema.DeviceTypeID was
// uint16, datatype.DeviceTypeID is uint32), a dropped parameter name, a
// type of another package — stays a change of its own.
func splitTyping(changes []change, pkg string, under map[string]string) (rest, typed []change) {
	re := regexp.MustCompile(regexp.QuoteMeta(pkg) + `\.([A-Za-z_]\w*)`)
	for _, c := range changes {
		if typedOnly(c.Line, re, under) {
			typed = append(typed, c)
		} else {
			rest = append(rest, c)
		}
	}
	return rest, typed
}

// typedOnly reports whether line is a typing; A and B are split at each
// " to " in turn, as moved splits them.
func typedOnly(line string, re *regexp.Regexp, under map[string]string) bool {
	_, msg, ok := strings.Cut(line, ": changed from ")
	if !ok {
		return false
	}
	for i := 0; ; {
		j := strings.Index(msg[i:], " to ")
		if j < 0 {
			return false
		}
		from, to := msg[:i+j], msg[i+j+len(" to "):]
		if from != to && re.MatchString(to) {
			plain := re.ReplaceAllStringFunc(to, func(m string) string {
				if u, ok := under[re.FindStringSubmatch(m)[1]]; ok {
					return u
				}
				return m
			})
			if plain == from {
				return true
			}
		}
		i += j + 1
	}
}

// typingAnnounced splits the typings off the root module's changes and,
// with check, requires one CHANGELOG line that names the identifier
// package; it returns the changes left to name symbol by symbol.
func typingAnnounced(t target, base string, changes []change, check bool, changelog string) ([]change, bool, error) {
	under, err := identifierTypes(filepath.Join(t.Dir, "datatype"))
	if err != nil {
		return nil, false, fmt.Errorf("identifier types: %w", err)
	}
	rest, typed := splitTyping(changes, identifierPackage, under)
	if len(typed) == 0 {
		return rest, true, nil
	}
	fmt.Printf("apidiff: %s: %d change(s) against %s only type an identifier as %s\n", t.Path, len(typed), base, identifierPackage)
	if !check {
		return rest, true, nil
	}
	text, err := unreleased(changelog, base)
	if err != nil {
		return nil, false, err
	}
	if !word(identifierPackage).MatchString(text) {
		fmt.Printf("apidiff: %s: the typing as %s is not named under [Unreleased] or a release newer than %s (### Changed, ### Removed or ### Deprecated) in CHANGELOG.md\n", t.Path, identifierPackage, base)
		return nil, false, nil
	}
	return rest, true, nil
}

// rootClassesAnnounced takes the root module's two announced-as-a-class
// kinds off its changes: the typings, then the package moves.
func rootClassesAnnounced(t target, base string, changes []change, compatible []string, check bool, changelog string) ([]change, bool, error) {
	changes, ok, err := typingAnnounced(t, base, changes, check, changelog)
	if err != nil || !ok {
		return nil, ok, err
	}
	return packageMovesAnnounced(t, base, changes, compatible, check, changelog)
}
