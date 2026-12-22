// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// opaque is value's hash (class "v") like [publicizer.token], without
// remembering it for free text: a payload value or an attribute state
// ("true", "128") is no identifier, and scrubbing every occurrence of it
// from the evidence would garble the sentences.
func (p *publicizer) opaque(value string) string {
	if value == "" {
		return ""
	}
	m := hmac.New(sha256.New, p.salt)
	m.Write([]byte("v\x00" + value))
	return "v-" + hex.EncodeToString(m.Sum(nil)[:4])
}

// composition replaces a composition body's identifiers
// (notes/reads/2026-12-14-fact-composition-command-report.md §C): the
// host keys, the UniqueIDs and the names (NodeLabel, a host's name, a
// written label) are hashed; endpoint numbers, device type ids, PartsLists,
// ConfigurationVersions and fabric indexes stay — they are the diagnosis.
func (p *publicizer) composition(b *Composition) {
	for i := range b.Endpoints {
		p.compEndpoint(&b.Endpoints[i])
	}
	for i := range b.Changes {
		c := &b.Changes[i]
		for j := range c.Before {
			p.compEndpoint(&c.Before[j])
		}
		for j := range c.After {
			p.compEndpoint(&c.After[j])
		}
		for j := range c.Identity {
			id := &c.Identity[j]
			class := "uid"
			if id.Kind == IdentityReused {
				class = "key"
			}
			id.Before, id.After = p.token(class, id.Before), p.token(class, id.After)
		}
	}
	for i := range b.Events {
		b.Events[i].Text = p.token("name", b.Events[i].Text)
	}
}

func (p *publicizer) compEndpoint(e *CompEndpoint) {
	e.Key = p.token("key", e.Key)
	e.UniqueID = p.token("uid", e.UniqueID)
	e.NodeLabel = p.token("name", e.NodeLabel)
}

// command replaces a command body's identifiers and drops its values
// (fact note §C, §E.1): the requester's node id is hashed; a payload
// keeps its field names and size, its value is dropped and its hash
// hashed again with the report's salt; the target attribute's values are
// hashed alike ("same / different" stays readable); the handler's error
// text is dropped — free text a host writes may name anything.
func (p *publicizer) command(b *CommandRecord) {
	for i := range b.Entries {
		e := &b.Entries[i]
		e.Subject = p.token("node", e.Subject)
		e.Text = ""
		p.payload(e.Request)
		p.payload(e.Response)
		if t := e.Target; t != nil {
			t.Before, t.Expect, t.After = p.opaque(t.Before), p.opaque(t.Expect), p.opaque(t.After)
		}
	}
}

func (p *publicizer) payload(s *PayloadSummary) {
	if s == nil {
		return
	}
	s.Value = ""
	s.Hash = p.opaque(s.Hash)
}
