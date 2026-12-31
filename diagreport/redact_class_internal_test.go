// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// eachField calls f for every field below typ that is no struct, with its
// path, the struct it stands in and its kind under pointers and lists.
func eachField(typ reflect.Type, path string, f func(path string, field reflect.StructField, elem reflect.Type)) {
	for i := range typ.NumField() {
		field := typ.Field(i)
		elem := field.Type
		for elem.Kind() == reflect.Pointer || elem.Kind() == reflect.Slice {
			elem = elem.Elem()
		}
		at := path + "." + field.Name
		if elem.Kind() == reflect.Struct && elem != timeType {
			eachField(elem, at, f)
			continue
		}
		f(at, field, elem)
	}
}

// TestEveryFieldIsClassified walks every struct a report can carry: each
// field states in its `public` tag what the public variant makes of it, by
// a class that fits its type. A boolean and a time name nothing and need
// none.
func TestEveryFieldIsClassified(t *testing.T) {
	t.Parallel()
	seen, used := 0, map[string]bool{}
	eachField(reflect.TypeFor[Report](), "Report", func(path string, field reflect.StructField, elem reflect.Type) {
		seen++
		if elem.Kind() == reflect.Bool || elem == timeType {
			return
		}
		name := field.Tag.Get(tagPublic)
		c, ok := fieldClasses[name]
		if !ok {
			t.Errorf("%s has no class: add a `public:\"…\"` tag (fieldClasses); until then the public variant empties it", path)
			return
		}
		used[name] = true
		switch elem.Kind() {
		case reflect.String:
			if c.field == nil && c.attr == nil && c.text == nil {
				t.Errorf("%s is a string, and class %q replaces none", path, name)
			}
		case reflect.Map:
			if name != "txt" {
				t.Errorf("%s is a map of class %q, which the public variant empties", path, name)
			}
		default:
			if !c.keep && name != "drop" && name != "pid" {
				t.Errorf("%s is a %s of class %q, which is for text", path, elem.Kind(), name)
			}
		}
	})
	if seen < 300 {
		t.Fatalf("only %d fields walked", seen)
	}
	for name := range fieldClasses {
		if !used[name] {
			t.Errorf("no field has the class %q", name)
		}
	}
}

// TestUnclassifiedFieldIsHidden: a field without a class, or with one that
// does not exist, does not reach the public variant.
func TestUnclassifiedFieldIsHidden(t *testing.T) {
	t.Parallel()
	n := 4711
	v := struct {
		Text  string
		Typo  string `public:"nodes"`
		List  []string
		Num   int
		Ptr   *int
		Map   map[string]string
		Bytes []byte
		OK    bool
		Kept  string `public:"keep"`
	}{"secret", "secret", []string{"secret"}, n, &n, map[string]string{"a": "secret"}, []byte("secret"), true, "kept"}
	p := newPublicizer(&Report{})
	for _, ps := range []pass{passFields, passAttrs, passText} {
		p.walk(reflect.ValueOf(&v).Elem(), reflect.Value{}, "", ps, p.scrubber())
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret") || v.Num != 0 || v.Ptr != nil || v.Map != nil || v.Bytes != nil {
		t.Errorf("an unclassified value is left: %s", b)
	}
	if !v.OK || v.Kept != "kept" {
		t.Errorf("a classified value is gone: %s", b)
	}
}

// fill sets every field below v: a text to text(class), a number to 77, a
// boolean to true, a list to one element.
func fill(v reflect.Value, class string, text func(class string) string) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), class, text)
	case reflect.Struct:
		if v.Type() == timeType {
			v.Set(reflect.ValueOf(time.Unix(1_800_000_000, 0).UTC()))
			return
		}
		for f, fv := range v.Fields() {
			fill(fv, f.Tag.Get(tagPublic), text)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), class, text)
	case reflect.Map:
		v.Set(reflect.ValueOf(map[string]string{"VP": text(class), "DN": text(class), "ZZ": text(class)}))
	case reflect.String:
		v.SetString(text(class))
	case reflect.Bool:
		v.SetBool(true)
	default:
		v.Set(reflect.ValueOf(77).Convert(v.Type()))
	}
}

// TestPublicOfAFullReport: with the same name in every text field of a
// report, the public variant holds it nowhere but in the fields whose class
// keeps the module's own vocabulary; nor does the Markdown.
func TestPublicOfAFullReport(t *testing.T) {
	t.Parallel()
	const name = "Anna's flat"
	var r Report
	fill(reflect.ValueOf(&r).Elem(), "", func(class string) string {
		if class == "keep" || class == "event" {
			return "kept"
		}
		return name
	})
	r.Variant = Full
	b, err := r.JSON(Public)
	if err != nil {
		t.Fatal(err)
	}
	for what, out := range map[string]string{"JSON": string(b), "Markdown": r.Markdown(Public)} {
		if i := strings.Index(out, "Anna"); i >= 0 {
			t.Errorf("the public %s holds the name: …%s…", what, out[max(0, i-200):min(len(out), i+80)])
		}
	}
	if !strings.Contains(string(b), "kept") || !strings.Contains(string(b), "77") {
		t.Error("the kept fields are gone")
	}
}

// TestAttributeKeysClassified: every attribute key of the module's log
// records has a class. The keys are those of docs/guides/observability.md,
// which script/slogkeys generates from its table and holds the tree to.
func TestAttributeKeysClassified(t *testing.T) {
	t.Parallel()
	page, err := os.ReadFile(filepath.Join("..", "docs", "guides", "observability.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(page), "<!-- BEGIN slogkeys")
	sec, _, ended := strings.Cut(sec, "<!-- END slogkeys")
	table, area, both := strings.Cut(sec, "The keys one area uses")
	if !ok || !ended || !both {
		t.Fatal("the guide has no key section")
	}
	keys := make([]string, 0, 400)
	for _, m := range regexp.MustCompile("(?m)^\\| `([a-z0-9_]+)` \\|").FindAllStringSubmatch(table, -1) {
		keys = append(keys, m[1])
	}
	for _, m := range regexp.MustCompile("`([a-z0-9_]+)`").FindAllStringSubmatch(area, -1) {
		keys = append(keys, m[1])
	}
	if len(keys) < 300 {
		t.Fatalf("only %d keys read", len(keys))
	}
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		if _, ok := attrKeys[k]; !ok {
			t.Errorf("the attribute key %q has no class (attrKeys)", k)
		}
	}
}

// TestMarkdownRendersText: whatever a report's fields hold, Markdown shows
// it as text: no field ends its line, opens a heading, a link, an HTML tag
// or a code span, or sends a control character to a terminal.
func TestMarkdownRendersText(t *testing.T) {
	t.Parallel()
	const hostile = "a`b](c)\r\n# h\n![i](https://e.invalid/x)<img src=x>|\x1b[2J\x07\u202e\u2028- z"
	var r Report
	fill(reflect.ValueOf(&r).Elem(), "", func(string) string { return hostile })
	r.Variant = Full
	inFence := false
	for i, line := range strings.Split(r.Markdown(Full), "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if strings.ContainsFunc(line, unprintable) {
			t.Errorf("line %d holds a control character: %q", i, line)
		}
		if strings.HasPrefix(line, "# h") || strings.HasPrefix(line, "- z") || strings.HasPrefix(line, "![") {
			t.Errorf("a field starts line %d: %q", i, line)
		}
		if inFence {
			continue
		}
		// What stands between backticks shows as it is.
		text := regexp.MustCompile("(^|[^\\\\])`[^`]*`").ReplaceAllString(line, "$1")
		if regexp.MustCompile("(^|[^\\\\])(\\[i\\]|<img|`)").MatchString(text) {
			t.Errorf("a field opens markup in line %d: %q", i, line)
		}
	}
	if inFence {
		t.Error("the log's block does not end")
	}
	for in, want := range map[string]string{
		"# a": `\# a`, "  > a": `  \> a`, "---": `\---`, "a # b": "a # b", `C:\a|b`: `C:\\a\|b`, "caf\u00e9 \U0001F468\u200d\U0001F469": "caf\u00e9 \U0001F468\u200d\U0001F469",
	} {
		if got := escaped(in); got != want {
			t.Errorf("escaped(%q) = %q, want %q", in, got, want)
		}
	}
}
