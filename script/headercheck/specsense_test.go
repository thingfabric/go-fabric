// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/script/headercheck/fileheader"
)

// sensePlants are obligations of a stand-in text, about a library, each with
// the same told again: rearranged has its words in another order, terms its
// terms with other words around them. own says something else of the same
// things.
var sensePlants = []struct{ sentence, rearranged, terms, own string }{
	{
		"The librarian shall stamp every returned book before it goes back to its shelf.",
		"before a returned book goes back to its shelf the librarian stamps it",
		"each book a reader brings gets its stamp from the librarian on the way to the shelf",
		"the shelf mark of a book has three letters",
	},
	{
		"A reader shall not borrow more than seven volumes on one library card.",
		"more than seven volumes on one library card are not borrowed by a reader",
		"seven volumes is all that a library card gives its reader at a time",
		"the reader's name is printed on the back of the library card",
	},
	{
		"If the reading room is full, the porter shall refuse further visitors until a chair becomes free.",
		"the porter refuses further visitors of a full reading room until a chair is free",
		"visitors wait for a chair while the porter keeps a full reading room shut",
		"the porter has the keys of the reading room and the cellar",
	},
	{
		"The catalogue shall list each manuscript with its century, its language and its place of origin.",
		"each manuscript is listed in the catalogue with its language and place of origin and century",
		"language, century and origin of a manuscript stand beside its title in the catalogue",
		"a manuscript of the catalogue without a digital copy is marked with a star",
	},
	{
		"A damaged binding must be reported to the workshop within three working days.",
		"within three working days a damaged binding is reported to the workshop",
		"the workshop hears of a damaged binding no later than three working days on",
		"the workshop repairs a binding in the order of the shelf marks",
	},
	{
		"The reading lamp should be switched off when the last visitor leaves the hall.",
		"when the last visitor leaves the hall the reading lamp is switched off",
		"no reading lamp burns in the hall once the last visitor is out",
		"the hall has one reading lamp for each pair of visitors",
	},
	{
		"An overdue notice may be sent by letter if the reader has no electronic address.",
		"by letter an overdue notice is sent if a reader has no electronic address",
		"a reader without electronic address finds the overdue notice in a letter",
		"the reader's address is the one of the last overdue payment",
	},
	{
		"The archive shall keep the original deed and hand out a certified copy only.",
		"only a certified copy is handed out and the original deed kept by the archive",
		"the original deed never leaves the archive, whoever asks holds a certified copy",
		"the archive counts the copies of a deed by year",
	},
}

// senseRates are how many of the plants the measure finds: every sentence
// rearranged, most of those whose terms alone were kept, and one that says
// something else of the same things. Exact, as the rates of plantsFile are.
var senseRates = struct{ rearranged, terms, own int }{8, 6, 1}

// TestSensePlants measures the measure of clauses.
func TestSensePlants(t *testing.T) {
	t.Parallel()
	x := newSenseIndex()
	var text strings.Builder
	text.WriteString(" 1.1. Rules\n\n")
	for _, p := range sensePlants {
		text.WriteString(" " + p.sentence + "\n\n")
	}
	x.addDocument("stand-in", text.String())
	found := func(s string) int {
		c := x.clauses([]fileheader.Block{{Line: 1, Text: s}}, senseBound)
		if len(c) == 0 {
			return 0
		}
		if c[0].number != "§1.1" || c[0].title != "stand-in" {
			t.Errorf("%q is of %s %s", s, c[0].title, c[0].number)
		}
		return 1
	}
	got := senseRates
	got.rearranged, got.terms, got.own = 0, 0, 0
	for _, p := range sensePlants {
		if found(p.sentence) == 0 {
			t.Errorf("not found as it stands: %q", p.sentence)
		}
		got.rearranged += found(p.rearranged)
		got.terms += found(p.terms)
		got.own += found(p.own)
	}
	if got != senseRates {
		t.Errorf("found %+v of %d each, want %+v", got, len(sensePlants), senseRates)
	}
}

// TestSpecSense: a clause close to a sentence of the documents is listed until
// it is recorded as read, wherever it stands then; it fails nothing, a record
// drops the row whose clause no text has, and the output names no word of either.
func TestSpecSense(t *testing.T) {
	t.Parallel()
	root, _, put, _ := fixture(t)
	dir := standIn(t)
	run := func(write bool, want ...string) {
		t.Helper()
		var out bytes.Buffer
		if err := runSense(&out, root, dir, write); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "shade") || strings.Contains(out.String(), "colour") {
			t.Errorf("the output has the words:\n%s", out.String())
		}
		for _, w := range want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("no %q in %s", w, out.String())
			}
		}
	}
	run(true)
	const told = "with the word grey a lamp answers questions about colour, its shade lost"
	put("a/a.go", goHead+"package a\n\n// "+told+"\n")
	hash := fileheader.HashWords(contentWords(told))
	run(false, " a/a.go:", "§4.2 ("+hash+")", " 1 not read")
	if err := runSpecText(&bytes.Buffer{}, root, dir, true); err != nil {
		t.Errorf("the clause fails the check of the runs: %v", err)
	}
	run(true, " 1 not read")
	run(false, " 0 not read")
	put("a/b.go", goHead+"package a\n\n// "+told+"\n")
	put("a/a.go", goHead+"package a\n")
	run(true, " 0 not read")
	if known, err := senseRead(root); err != nil || known[hash] != "a/a.go" {
		t.Errorf("the row names %q, %v", known[hash], err)
	}
	put("a/b.go", goHead+"package a\n")
	run(true)
	if known, err := senseRead(root); err != nil || known[hash] != "" {
		t.Errorf("a row without its clause stays: %v, %v", known, err)
	}
	put(senseFile, "a/a.go\t"+hash+"\ta reason\n")
	if err := runSense(&bytes.Buffer{}, root, dir, false); err == nil || !strings.Contains(err.Error(), "want file and hash") {
		t.Errorf("a row of three columns: %v", err)
	}
	if err := runSense(&bytes.Buffer{}, root, "", false); !errors.Is(err, errEnv) {
		t.Errorf("without the documents: %v, want errEnv", err)
	}
}

// TestCapitals: a keyword of an obligation in capitals is found in a comment
// and in a string, not in the quotation of an RFC the text names.
func TestCapitals(t *testing.T) {
	t.Parallel()
	must, may := strings.ToUpper("must"), strings.ToUpper("may")
	for text, want := range map[string]bool{
		"A caller " + must + " hold the lock.":                                   true,
		"A caller must hold the lock.":                                           false,
		"RFC 6762 §6: \"a responder " + must + " NOT answer\ntwice\"":            false,
		"RFC 6762 §6 says that a responder " + must + " answer.":                 true,
		"The document says \"it " + may + " be sent\".":                          true,
		"The month of " + "MAYBE" + ", and " + "MUSTER":                          false,
		"RFC 1122: \"it " + must + " NOT be sent\", and the caller " + may + ".": true,
	} {
		if got := len(capitals([]fileheader.Block{{Line: 3, Text: text}})) > 0; got != want {
			t.Errorf("%q: %t, want %t", text, got, want)
		}
	}
	if got := capitals([]fileheader.Block{{Line: 3, Text: must}, {Line: 5}, {Line: 7, Text: may}}); !slices.Equal(got, []int{3, 7}) {
		t.Errorf("lines %v", got)
	}
}
