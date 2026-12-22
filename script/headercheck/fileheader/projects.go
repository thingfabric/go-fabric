// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package fileheader

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ProjectsFile lists the projects the module's comments name, each with its
// licence. A project may be cited for facts whatever its licence; code comes
// only from one whose licence is accepted, so a statement of a port of
// another one fails, and no row of [DecidedFile] helps it. A repository a
// comment links that is not in the list fails too.
const ProjectsFile = "script/headercheck/licences.tsv"

// accepted are the licences code may be taken under (THIRD-PARTY-NOTICES.md).
var accepted = []string{"Apache-2.0", "MIT", "BSD-2-Clause", "BSD-3-Clause"}

// Projects is the read [ProjectsFile].
type Projects struct {
	licences map[string]string // by name, in lower case
	// refused and taken find a statement of a port of a project whose
	// licence is not accepted, and of one that is and is no [Source]; their
	// group is the project.
	refused, taken *ports
}

// ports finds statements of a port of some projects; names are theirs, in
// lower case.
type ports struct {
	statement *regexp.Regexp
	names     []string
}

// ReadProjects reads the list of the module at root.
func ReadProjects(root string) (*Projects, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(ProjectsFile))) //nolint:gosec // G304: a file of the checkout
	if err != nil {
		return nil, err
	}
	return ParseProjects(string(raw))
}

// ParseProjects reads the list from its text: a name, further names separated
// by commas or "-", and the SPDX name of the licence, separated by tabs.
func ParseProjects(text string) (*Projects, error) {
	p := &Projects{licences: map[string]string{}}
	var refused, taken []string
	for i, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 3 || slices.Contains(cols, "") {
			return nil, fmt.Errorf("%s:%d: want project, other names or -, and licence, separated by tabs", ProjectsFile, i+1)
		}
		names := []string{cols[0]}
		if cols[1] != "-" {
			names = append(names, strings.Split(cols[1], ",")...)
		}
		_, isSource := parseSource(cols[0])
		for _, name := range names {
			lower := strings.ToLower(name)
			if _, ok := p.licences[lower]; ok {
				return nil, fmt.Errorf("%s:%d: %s is there twice", ProjectsFile, i+1, name)
			}
			p.licences[lower] = cols[2]
			switch {
			case !slices.Contains(accepted, cols[2]):
				refused = append(refused, name)
			case !isSource:
				taken = append(taken, name)
			}
		}
	}
	for s := range projects {
		if name := projects[s].name; p.licences[strings.ToLower(name)] != projects[s].licence {
			return nil, fmt.Errorf("%s does not give %s the licence %s", ProjectsFile, name, projects[s].licence)
		}
	}
	p.refused, p.taken = portOf(refused), portOf(taken)
	return p, nil
}

// portOf finds a statement of a port of one of names, or of a program of one:
// up to two words may stand before the name.
func portOf(names []string) *ports {
	p := &ports{}
	quoted := make([]string, len(names))
	for i, n := range names {
		p.names, quoted[i] = append(p.names, strings.ToLower(n)), regexp.QuoteMeta(n)
	}
	p.statement = regexp.MustCompile(`(?i)\b(?:(?:` + takenOver + `|taken(?: over)?|based)` + manner + ` (?:of|from|after|on|upon) |` +
		`(?:ports|porting|translates|transcribes|transliterates) |follow(?:s|ed|ing)? )` +
		`(?:[\w-]+(?:'s)? ){0,2}\[?(` + strings.Join(quoted, "|") + `)(?:\W|$)`)
	return p
}

// followed is a statement that follows a source step by step: with the verb
// "follow" only that is one of a port.
var followed = regexp.MustCompile(`(?i)\b(?:line|step|statement|function) (?:by|for) (?:line|step|statement|function)\b`)

// find is the project the sentence states a port of, "" for none.
func (p *ports) find(sentence string) string {
	if lower := strings.ToLower(sentence); !containsAny(lower, p.names) || !containsAny(lower, verbHints) {
		return ""
	}
	for _, m := range p.statement.FindAllStringSubmatchIndex(sentence, -1) {
		if denied(sentence[:m[0]]) || strings.EqualFold(sentence[m[0]:m[0]+min(6, m[1]-m[0])], "follow") && !followed.MatchString(sentence) {
			continue
		}
		return sentence[m[2]:m[3]]
	}
	return ""
}

var (
	// repository is a link to one.
	repository = regexp.MustCompile(`(?i)\b(?:github|gitlab)\.com/([\w-][\w.-]*/[\w-][\w.-]*)`)
	// foreignFile is a statement of a port of a file of a language no source
	// but a listed one has.
	foreignFile = regexp.MustCompile(`(?i)\b` + takenOver + manner + ` (?:of|from|after) (?:the )?[\w./-]*\w\.(?:c|cc|py|rs|java|kt|cs|swift|lua)\b`)
)

// ownRepositories are the owners of the module's family.
var ownRepositories = []string{"sukramj/", "thingfabric/"}

// foreign finds what a comment of f says of a project the list refuses or
// does not know.
func (t *Tree) foreign(name string) string {
	if t.projects == nil {
		return ""
	}
	for _, b := range t.files[name].blocks {
		var links [][]string
		if lower := strings.ToLower(b.Text); strings.Contains(lower, "github.com/") || strings.Contains(lower, "gitlab.com/") {
			links = repository.FindAllStringSubmatch(plain(b.Text), -1)
		}
		for _, m := range links {
			repo := strings.ToLower(strings.TrimSuffix(strings.TrimRight(m[1], "."), ".git"))
			own := slices.ContainsFunc(ownRepositories, func(o string) bool { return strings.HasPrefix(repo, o) })
			if _, ok := t.projects.licences[repo]; !ok && !own {
				return fmt.Sprintf("line %d: %s is not in %s: add it with its licence", b.Line, m[1], ProjectsFile)
			}
		}
		if p := t.refusedPort(b); p != "" {
			return p
		}
	}
	return ""
}

// refusedPort finds a statement of a port of a project whose licence is not
// accepted.
func (t *Tree) refusedPort(b Block) string {
	if !containsAny(strings.ToLower(b.Text), t.projects.refused.names) {
		return ""
	}
	for _, sentence := range sentences(plain(b.Text)) {
		if p := t.projects.refused.find(sentence); p != "" {
			return fmt.Sprintf("line %d: %q states a port of %s, whose licence, %s, is not one code may be taken under (%s): cite it for facts only, and write the code from the standard",
				b.Line, sentence, p, t.projects.licences[strings.ToLower(p)], ProjectsFile)
		}
	}
	return ""
}

// otherOrigin is what a sentence states a port of that is no source of the
// module: a project of the list, or a file of another language.
func (t *Tree) otherOrigin(sentence string) string {
	if t.projects == nil || !containsAny(strings.ToLower(sentence), verbHints) {
		return ""
	}
	return cmp.Or(t.projects.taken.find(sentence), foreignFile.FindString(sentence))
}
