// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Public is r as fit for a public issue: every identifier that points at
// a home or a person replaced by a hash stable within the report — IP
// addresses keep their class, so "link-local" or "global" stays readable
// — and what identifies nothing useful dropped: interface MACs, the host
// name, the discriminators, the TXT keys DN, RI and PI. VID/PID stay.
//
// It fails closed. Every field a report can carry states its class in its
// `public` tag ([fieldClasses]), and a field without one is emptied; a log
// or section attribute has the class of its key ([attrKeys]), and of a key
// without one only what names nothing stays (a boolean, a duration, a
// number of up to three digits). Free text (errors, log messages,
// evidence) has every identifier the report names replaced by the same
// hash, and what has the shape of an identifier by a hash of its own.
// Secrets are absent from both variants already; Public removes the
// report's hash salt too. r is not changed.
func (r *Report) Public() *Report {
	out := r.Clone()
	if out.Variant == Public {
		return out
	}
	p := newPublicizer(r)
	p.report(out)
	out.Variant, out.Salt = Public, nil
	return out
}

// publicizer replaces a report's identifiers.
type publicizer struct {
	salt []byte
	// ids maps a class and an identifier in its canonical form to its hash.
	ids map[string]string
	// known maps an identifier's text, in each form a text may state it, to
	// its hash, for free text; words are the known texts replaced only as a
	// whole word, in lower case (a host's label, which may be a common word).
	known map[string]string
	words map[string]bool
	// hashes are the hashes given: free text the known identifiers already
	// replaced is not hashed a second time.
	hashes map[string]bool
	// own is the report's id, which free text may name.
	own string
}

func newPublicizer(r *Report) *publicizer {
	salt := r.Salt
	if len(salt) == 0 {
		// A report without its salt (one built by hand, or a public one
		// parsed back) gets a fresh random salt: its hashes then link to
		// nothing, never to a value anyone could derive from the report.
		salt = make([]byte, 16)
		_, _ = rand.Read(salt)
	}
	return &publicizer{salt: salt, ids: map[string]string{}, known: map[string]string{}, words: map[string]bool{}, hashes: map[string]bool{}, own: r.ID}
}

// The passes of [publicizer.report]: the typed fields first and the
// attributes after them, so the free text at the end finds every
// identifier they name.
type pass int

const (
	passFields pass = iota
	passAttrs
	passText
)

// report replaces r's identifiers in place.
func (p *publicizer) report(r *Report) {
	quoted := r.Camera != nil && r.Camera.Failure != nil && r.Camera.Failure.Text != ""
	v := reflect.ValueOf(r).Elem()
	p.walk(v, reflect.Value{}, "", passFields, nil)
	if quoted {
		// A camera start's error text can quote an SDP or an ICE server URL
		// with its credentials; the failure's class and typed fields carry
		// what the public variant needs. The evidence is read again from the
		// body without the text, so no quoting of it — verbatim or not —
		// survives.
		r.Diagnosis.Evidence = cameraClassifier{}.Classify(r).Evidence
	}
	p.walk(v, reflect.Value{}, "", passAttrs, nil)
	p.walk(v, reflect.Value{}, "", passText, p.scrubber())
}

// fieldClass is what the public variant makes of a field. A string field
// has one replacement: field in the first pass, attr in the second, or
// text, which gets the free-text scrubber, in the last. A field of another
// kind stays only when keep is set.
type fieldClass struct {
	keep  bool
	field func(p *publicizer, parent reflect.Value, v string) string
	attr  func(p *publicizer, parent reflect.Value, v string) string
	text  func(p *publicizer, scrub func(string) string, v string) string
}

// tagPublic is the struct tag that names a field's class.
const tagPublic = "public"

// hashed is the class of an identifier replaced by its hash in class.
func hashed(class string) fieldClass {
	return byValue(func(p *publicizer, v string) string { return p.token(class, v) })
}

// byValue is a class whose replacement needs the value only.
func byValue(f func(p *publicizer, v string) string) fieldClass {
	return fieldClass{field: func(p *publicizer, _ reflect.Value, v string) string { return f(p, v) }}
}

// dropped is the class of a value the public variant leaves out; note
// remembers it for free text first.
func dropped(note func(p *publicizer, v string)) fieldClass {
	return byValue(func(p *publicizer, v string) string {
		note(p, v)
		return ""
	})
}

// fieldClasses are the classes a `public` tag names. A field that holds an
// identifier takes the class of that identifier; "keep" is for a value of
// this module's own vocabulary, a status, a count, a time or a version;
// "text" for a sentence or an error that may quote an identifier; "word"
// for a term a peer or a host chose where a vocabulary is expected; "drop"
// for a value whose hash would say nothing.
var fieldClasses = map[string]fieldClass{
	"keep": {keep: true, field: func(_ *publicizer, _ reflect.Value, v string) string { return v }},
	"drop": dropped(func(*publicizer, string) {}),
	"text": {text: func(_ *publicizer, scrub func(string) string, v string) string { return scrub(v) }},
	"event": {text: func(_ *publicizer, scrub func(string) string, v string) string {
		if eventName.MatchString(v) {
			return v
		}
		return scrub(v)
	}},
	"word": {text: func(p *publicizer, scrub func(string) string, v string) string {
		if v != "" && !vocabulary.MatchString(v) {
			return p.token("v", v)
		}
		return scrub(v)
	}},
	"attr": {
		attr: func(p *publicizer, parent reflect.Value, v string) string {
			return p.attr(parent.FieldByName("Key").String(), v)
		},
		text: func(_ *publicizer, scrub func(string) string, v string) string { return scrub(v) },
	},
	// The walk replaces a section's reference as a whole ([publicizer.sectionRef]).
	"ref": {field: func(_ *publicizer, _ reflect.Value, v string) string { return v }},
	"identifier": {field: func(p *publicizer, parent reflect.Value, v string) string {
		return p.identifier(IdentifierKind(parent.FieldByName("Kind").String()), v)
	}},
	"identity": {field: func(p *publicizer, parent reflect.Value, v string) string {
		if parent.FieldByName("Kind").String() == IdentityReused {
			return p.token("key", v)
		}
		return p.token("uid", v)
	}},
	"candidate": {field: func(p *publicizer, parent reflect.Value, v string) string {
		if parent.FieldByName("MDNS").Bool() {
			return p.token("mdns", v)
		}
		return p.host(v)
	}},
	// txt is a TXT record's map ([publicizer.txt]).
	"txt":      {},
	"instance": byValue((*publicizer).instance),
	"node":     byValue(func(p *publicizer, v string) string { return p.id64("node", v) }),
	"fabric":   byValue(func(p *publicizer, v string) string { return p.id64("fabric", v) }),
	"host":     byValue((*publicizer).host),
	"hostname": dropped((*publicizer).hostname),
	"mac":      dropped(func(p *publicizer, v string) { p.mac(v) }),
	"ip":       byValue((*publicizer).ip),
	"peer":     byValue((*publicizer).peer),
	"iface":    byValue((*publicizer).iface),
	"group":    byValue((*publicizer).group),
	"listen":   byValue((*publicizer).listen),
	"path":     byValue((*publicizer).path),
	"uri":      byValue((*publicizer).imageURI),
	"opaque":   byValue((*publicizer).opaque),
	"pid":      dropped((*publicizer).pid),
	"ssid":     hashed("ssid"),
	"net":      hashed("net"),
	"subject":  hashed("subject"),
	"serial":   hashed("serial"),
	"key-id":   hashed("key-id"),
	"key":      hashed("key"),
	"uid":      hashed("uid"),
	"name":     hashed("name"),
	"token":    hashed("token"),
}

var (
	timeType    = reflect.TypeFor[time.Time]()
	sectionType = reflect.TypeFor[Section]()
)

// walk applies the pass ps to v, a field of parent with the class its tag
// names. A list's elements have the list's class. A boolean and a time name
// nothing and need none.
func (p *publicizer) walk(v, parent reflect.Value, class string, ps pass, scrub func(string) string) {
	switch v.Kind() {
	case reflect.Pointer:
		switch {
		case v.IsNil():
		case v.Elem().Kind() == reflect.Struct:
			p.walk(v.Elem(), parent, class, ps, scrub)
		case v.Elem().Kind() != reflect.Bool && ps == passFields && !fieldClasses[class].keep:
			v.SetZero()
		}
	case reflect.Struct:
		if v.Type() == timeType {
			return
		}
		if v.Type() == sectionType && ps == passFields {
			p.sectionRef(v.Addr().Interface().(*Section)) //nolint:errcheck // the type was compared
		}
		for f, fv := range v.Fields() {
			p.walk(fv, v, f.Tag.Get(tagPublic), ps, scrub)
		}
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 && !fieldClasses[class].keep {
			v.SetZero()
			return
		}
		for i := range v.Len() {
			p.walk(v.Index(i), parent, class, ps, scrub)
		}
	case reflect.String:
		p.walkString(v, parent, class, ps, scrub)
	case reflect.Bool:
	case reflect.Map:
		if txt, ok := v.Interface().(map[string]string); ok && class == "txt" {
			if ps == passFields {
				p.txt(txt)
			}
			return
		}
		v.SetZero()
	default:
		if ps == passFields && !fieldClasses[class].keep {
			if class == "pid" && v.CanInt() && !v.IsZero() {
				p.pid(strconv.FormatInt(v.Int(), 10))
			}
			v.SetZero()
		}
	}
}

// walkString is walk for a string: one of a class nobody named is hashed.
func (p *publicizer) walkString(v, parent reflect.Value, class string, ps pass, scrub func(string) string) {
	c, ok := fieldClasses[class]
	switch {
	case !ok:
		if ps == passFields {
			v.SetString(p.token("v", v.String()))
		}
	case ps == passFields && c.field != nil:
		v.SetString(c.field(p, parent, v.String()))
	case ps == passAttrs && c.attr != nil:
		v.SetString(c.attr(p, parent, v.String()))
	case ps == passText && c.text != nil:
		v.SetString(c.text(p, scrub, v.String()))
	}
}

// sum is value's keyed hash, 8 hex digits.
func (p *publicizer) sum(value string) string {
	m := hmac.New(sha256.New, p.salt)
	m.Write([]byte(value))
	return hex.EncodeToString(m.Sum(nil)[:4])
}

// know remembers that free text states an identifier as from, and as from
// is quoted with %q (a quote, a backslash or a character that does not
// print is escaped there). The first hash of a text stays.
func (p *publicizer) know(from, to string) {
	if from == "" {
		return
	}
	q := strconv.Quote(from)
	for _, form := range [...]string{from, q[1 : len(q)-1]} {
		if _, ok := p.known[form]; !ok {
			p.known[form] = to
		}
	}
}

// token is value's hash in class, remembered for free text. A value that
// already is a hash stays one.
func (p *publicizer) token(class, value string) string {
	if value == "" || p.hashes[value] {
		return value
	}
	if t, ok := p.known[value]; ok {
		return t
	}
	return p.canonical(class, value, value)
}

// canonical is the hash of an identifier whose canonical form is canon and
// which this report states as form: every form has the one hash.
func (p *publicizer) canonical(class, canon, form string) string {
	k := class + "\x00" + canon
	t, ok := p.ids[k]
	if !ok {
		t = class + "-" + p.sum(canon)
		p.ids[k] = t
		p.hashes[t] = true
		p.know(canon, t)
	}
	p.know(form, t)
	return t
}

// opaque is value's hash under the report's salt, not remembered for free
// text: a target value ("true") would otherwise rewrite unrelated text.
func (p *publicizer) opaque(value string) string {
	if value == "" {
		return ""
	}
	return "v-" + p.sum("v\x00"+value)
}

// minDecimalID is the shortest decimal form of an identifier free text is
// searched for besides the one the report states (this module's judgement:
// a shorter number is more often a count than the identifier).
const minDecimalID = 5

// id64 is the hash of a 64-bit identifier — a node or a fabric id — as a
// report states it: 16 hex digits in its bodies, decimal in log attributes,
// 0x and hex in some texts. All of them have one hash.
func (p *publicizer) id64(class, v string) string {
	n, ok := parseID64(v)
	if !ok {
		return p.token(class, v)
	}
	canon := strings.ToUpper(strconv.FormatUint(n, 16))
	canon = strings.Repeat("0", 16-len(canon)) + canon
	t := p.canonical(class, canon, v)
	if d := strconv.FormatUint(n, 10); len(d) >= minDecimalID {
		p.know(d, t)
		p.know("0x"+strconv.FormatUint(n, 16), t)
	}
	return t
}

// parseID64 reads a 64-bit identifier: 16 hex digits, 0x and hex, or
// decimal.
func parseID64(v string) (uint64, bool) {
	base := 10
	digits := v
	if h, ok := strings.CutPrefix(strings.ToLower(v), "0x"); ok {
		base, digits = 16, h
	} else if len(v) == 16 {
		base = 16
	}
	n, err := strconv.ParseUint(digits, base, 64)
	return n, err == nil
}

// opInstance is an operational instance name: the compressed fabric id and
// the node id.
var opInstance = regexp.MustCompile(`^([0-9A-Fa-f]{16})-([0-9A-Fa-f]{16})$`)

// instance is the hash of a DNS-SD instance or query name as a whole. Of a
// name under a service the instance is known to free text too, and of an
// operational instance its compressed fabric id and its node id.
func (p *publicizer) instance(v string) string {
	if p.hashes[v] {
		return v
	}
	canon := v
	if m := opInstance.FindStringSubmatch(v); m != nil {
		canon = strings.ToUpper(v)
		defer func() {
			p.canonical("cfid", strings.ToUpper(m[1]), m[1])
			p.id64("node", m[2])
		}()
	} else if i := strings.Index(v, "._"); i > 0 {
		p.instance(v[:i])
	}
	if v == "" {
		return ""
	}
	return p.canonical("instance", canon, v)
}

// host is the hash of a host name, known to free text with and without
// .local, or of the address that stands in its place.
func (p *publicizer) host(v string) string {
	name := strings.TrimSuffix(v, ".")
	if name == "" || p.hashes[name] || strings.EqualFold(name, "localhost") {
		return v
	}
	if a, err := netip.ParseAddr(strings.Trim(name, "[]")); err == nil {
		return p.ip(a.String())
	}
	t := p.canonical("host", strings.ToLower(name), name)
	label := name
	if n := len(name) - len(".local"); n > 0 && strings.EqualFold(name[n:], ".local") {
		label = name[:n]
	}
	if label == name {
		p.know(name+".local", t)
	} else {
		p.word(label, t)
	}
	return t
}

// hostname remembers this host's own name, whole and as its first label.
func (p *publicizer) hostname(v string) {
	if v == "" {
		return
	}
	t := p.host(v)
	if t == v {
		return
	}
	p.words[strings.ToLower(v)] = true
	label, _, _ := strings.Cut(v, ".")
	p.word(label, t)
	p.know(label+".local", t)
}

// word remembers a text free text replaces only as a whole word.
func (p *publicizer) word(from, to string) {
	if _, ok := p.known[from]; !ok {
		p.words[strings.ToLower(from)] = true
	}
	p.know(from, to)
}

// identifier is the hash of a [Finding]'s identifier.
func (p *publicizer) identifier(kind IdentifierKind, v string) string {
	switch kind {
	case IdentifierInstance:
		return p.instance(v)
	case IdentifierHost:
		return p.host(v)
	case IdentifierInterface:
		return p.iface(v)
	case IdentifierAddress:
		return p.peer(v)
	case IdentifierNode:
		return p.id64("node", v)
	}
	return p.token("v", v)
}

// ip is an address's hash, prefixed by its class; the zone is not part of
// it.
func (p *publicizer) ip(s string) string {
	a, err := netip.ParseAddr(strings.Trim(s, "[]"))
	if err != nil {
		return p.token("addr", s)
	}
	return p.canonical(string(ClassOf(a)), a.WithZone("").String(), s)
}

// peer is a "[ip]:port", an address alone or a BLE peripheral, hashed; a
// port stays.
func (p *publicizer) peer(s string) string {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		t := p.ip(ap.Addr().String()) + ":" + strconv.Itoa(int(ap.Port()))
		p.know(s, t)
		return t
	}
	if _, err := netip.ParseAddr(s); err == nil {
		return p.ip(s)
	}
	if macPattern.FindString(s) == s && s != "" {
		return p.mac(s)
	}
	return p.token("peer", s)
}

// mac is a MAC address's hash, one for every spelling.
func (p *publicizer) mac(v string) string {
	digits := strings.ToLower(strings.NewReplacer(":", "", "-", "", ".", "").Replace(v))
	if digits == "" {
		return ""
	}
	return p.canonical("mac", digits, v)
}

// txtNumber is the shape of the TXT values the public variant keeps: a
// number, or the two of VP.
var txtNumber = regexp.MustCompile(`^\d{1,10}(\+\d{1,10})?$`)

// txt keeps the keys of a commissionable TXT record that describe the
// product and its timing and removes
// every other, among them DN (a user-chosen name), RI (a rotating tracking
// identifier) and PI (a pairing instruction), remembering their values.
func (p *publicizer) txt(txt map[string]string) {
	for k, v := range txt {
		switch k {
		case "VP", "DT", "PH", "ICD", "SII", "SAI", "SAT":
			if txtNumber.MatchString(v) {
				continue
			}
		}
		if !txtNumber.MatchString(v) {
			p.token("txt", v)
		}
		delete(txt, k)
	}
}

// sectionRef replaces a section's reference to the host's report as
// [SectionRef] describes: a random-looking id stays, any other is hashed;
// a path that is not relative is dropped, and of one that is, a segment
// that is the id takes the id's public value, a segment without a digit
// or naming an API version (v1, v2, …: [apiVersionSegment]) stays and
// every other is hashed.
func (p *publicizer) sectionRef(sec *Section) {
	*sec = sec.Sanitized()
	ref := sec.Ref
	if ref == nil {
		return
	}
	id := ref.ID
	if !opaqueReportID.MatchString(id) {
		ref.ID = p.token("report", id)
	} else {
		p.hashes[id] = true
	}
	if ref.Path == "" {
		return
	}
	segs := strings.Split(ref.Path, "/")
	for i, seg := range segs {
		switch {
		case id != "" && seg == id:
			segs[i] = ref.ID
		case apiVersionSegment.MatchString(seg):
		case strings.ContainsAny(seg, "0123456789"):
			segs[i] = p.token("v", seg)
		}
	}
	ref.Path = strings.Join(segs, "/")
}

// apiVersionSegment is a path segment that names an API version — "v"
// and one to three digits, as api/v1/… — and with it no installation,
// so the public variant keeps it (issue 810).
var apiVersionSegment = regexp.MustCompile(`^v\d{1,3}$`)

// opaqueReportID is the shape of a random report id: an optional
// lower-case prefix and a hyphen, then 16 to 64 lower-case hex digits
// (64 bits at least) — [Report].ID's, and a host's that follows it.
var opaqueReportID = regexp.MustCompile(`^([a-z]{1,16}-)?[0-9a-f]{16,64}$`)

// ClassOf is a's class.
func ClassOf(a netip.Addr) AddressClass {
	a = a.Unmap()
	switch {
	case a.IsLoopback():
		return ClassLoopback
	case a.IsMulticast():
		return ClassMulticast
	case a.Is4() && a.IsLinkLocalUnicast():
		return ClassIPv4LinkLocal
	case a.Is4() && a.IsPrivate():
		return ClassIPv4Private
	case a.Is4():
		return ClassIPv4
	case a.IsLinkLocalUnicast():
		return ClassLinkLocal
	case a.IsPrivate():
		return ClassULA
	case a.IsGlobalUnicast():
		return ClassGlobal
	}
	return ClassOther
}
