// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package mattercert

import "slices"

// tagsOf is the order of dn's attributes.
func tagsOf(dn DistinguishedName) []DNTag {
	tags := make([]DNTag, 0, len(dn))
	for _, a := range dn {
		tags = append(tags, a.Tag)
	}
	return tags
}

// textsOf is the values of dn's standard attributes.
func textsOf(dn DistinguishedName) []string {
	var texts []string
	for _, a := range dn {
		if a.Tag.standard() {
			texts = append(texts, a.Text)
		}
	}
	return texts
}

// without is dn without the attributes of tag, in a slice of its own.
func without(dn DistinguishedName, tag DNTag) DistinguishedName {
	return slices.DeleteFunc(slices.Clone(dn), func(a RDN) bool { return a.Tag == tag })
}

// with is dn, in a slice of its own, with the attribute tag of the given
// values at its end, in place of those it had.
func with(dn DistinguishedName, tag DNTag, ids ...uint64) DistinguishedName {
	dn = without(dn, tag)
	for _, id := range ids {
		dn = append(dn, RDN{Tag: tag, ID: id})
	}
	return dn
}

// With is a copy of e with x in the place of the extension of its kind, or at
// the end without one.
func (e Extensions) With(x Extension) Extensions {
	out := slices.Clone(e)
	if i := slices.IndexFunc(out, func(have Extension) bool { return have.tag() == x.tag() }); i >= 0 {
		out[i] = x
		return out
	}
	return append(out, x)
}
