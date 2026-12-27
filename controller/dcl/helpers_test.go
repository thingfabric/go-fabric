// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2020-2026 Project CHIP Authors, Apache-2.0.

package dcl

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // key identifiers are SHA-1 of the key, as chip derives them
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/clock/clocktest"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/internal/dclguard"
	"thingfabric.dev/go-fabric/internal/dclseam"
)

var (
	oidVID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 2, 1}
	oidPID = asn1.ObjectIdentifier{1, 3, 6, 1, 4, 1, 37244, 2, 2}
	oidCN  = asn1.ObjectIdentifier{2, 5, 4, 3}
)

func keyID(pub *ecdsa.PublicKey) []byte {
	b, _ := pub.Bytes()
	s := sha1.Sum(b) //nolint:gosec // see the import
	return s[:]
}

func matterName(cn string, vid *datatype.VendorID, pid *uint16) pkix.Name {
	extra := []pkix.AttributeTypeAndValue{{Type: oidCN, Value: cn}}
	if vid != nil {
		extra = append(extra, pkix.AttributeTypeAndValue{Type: oidVID, Value: fmt.Sprintf("%04X", *vid)})
	}
	if pid != nil {
		extra = append(extra, pkix.AttributeTypeAndValue{Type: oidPID, Value: fmt.Sprintf("%04X", *pid)})
	}
	return pkix.Name{ExtraNames: extra}
}

func u16(v uint16) *uint16 { return &v }

// testCert is a minted certificate and its key.
type testCert struct {
	der  []byte
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func (c testCert) skid() []byte    { return c.cert.SubjectKeyId }
func (c testCert) skidHex() string { return hexUpper(c.cert.SubjectKeyId) }

func (c testCert) pem() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.der}))
}

// certSpec describes a certificate to mint.
type certSpec struct {
	cn       string
	vid      *datatype.VendorID
	pid      *uint16
	ca       bool
	usage    x509.KeyUsage
	serial   int64
	akid     []byte
	skid     []byte
	key      *ecdsa.PrivateKey
	noAKID   bool
	notAfter time.Time
	// pathLen0 sets a CA's pathLen to 0, as the PAI profile requires.
	pathLen0 bool
}

// mint signs spec with parent (nil: self-signed).
func mint(t *testing.T, spec certSpec, parent *testCert) testCert {
	t.Helper()
	key := spec.key
	if key == nil {
		key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	}
	skid := spec.skid
	if skid == nil {
		skid = keyID(&key.PublicKey)
	}
	usage := spec.usage
	if usage == 0 {
		usage = x509.KeyUsageCertSign | x509.KeyUsageCRLSign
	}
	serial := spec.serial
	if serial == 0 {
		serial = 0x1001
	}
	notAfter := spec.notAfter
	if notAfter.IsZero() {
		notAfter = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(serial),
		Subject:               matterName(spec.cn, spec.vid, spec.pid),
		NotBefore:             time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC),
		NotAfter:              notAfter,
		KeyUsage:              usage,
		BasicConstraintsValid: true,
		IsCA:                  spec.ca,
		MaxPathLenZero:        spec.pathLen0,
		SubjectKeyId:          skid,
		SignatureAlgorithm:    x509.ECDSAWithSHA256,
	}
	signer, parentCert := key, tmpl
	if parent != nil {
		signer, parentCert = parent.key, parent.cert
	}
	akid := spec.akid
	if akid == nil && !spec.noAKID {
		akid = parentCert.SubjectKeyId
	}
	tmpl.AuthorityKeyId = akid
	// crypto/x509 takes the AKID from the parent's SKID: a parent copy
	// carries the override.
	p := *parentCert
	p.SubjectKeyId = akid
	der, err := x509.CreateCertificate(rand.Reader, tmpl, &p, &key.PublicKey, signer)
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCert{der: der, cert: c, key: key}
}

// crlSpec describes a CRL to sign.
type crlSpec struct {
	revoked    []*big.Int
	extensions []pkix.Extension
	number     int64
	nextUpdate time.Time
}

// signCRL signs a CRL with signer: crypto/x509 sets the authority key
// identifier from the signer's SKID and its subject as the issuer.
func signCRL(t *testing.T, signer testCert, spec crlSpec) []byte {
	t.Helper()
	entries := make([]x509.RevocationListEntry, 0, len(spec.revoked))
	for _, s := range spec.revoked {
		entries = append(entries, x509.RevocationListEntry{SerialNumber: s, RevocationTime: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)})
	}
	next := spec.nextUpdate
	if next.IsZero() {
		next = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	number := spec.number
	if number == 0 {
		number = 1
	}
	der, err := x509.CreateRevocationList(rand.Reader, &x509.RevocationList{
		Number: big.NewInt(number), ThisUpdate: time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC), NextUpdate: next,
		RevokedCertificateEntries: entries, ExtraExtensions: spec.extensions,
	}, signer.cert, signer.key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

// idpExtension is a critical Issuing Distribution Point naming uri as its
// one fullName.
func idpExtension(t *testing.T, uri string) pkix.Extension {
	t.Helper()
	gn := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(uri)}
	gnDER, _ := asn1.Marshal(gn)
	fullName := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: gnDER}
	fnDER, _ := asn1.Marshal(fullName)
	dp := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 0, IsCompound: true, Bytes: fnDER}
	dpDER, _ := asn1.Marshal(dp)
	seq, err := asn1.Marshal(asn1.RawValue{Class: asn1.ClassUniversal, Tag: asn1.TagSequence, IsCompound: true, Bytes: dpDER})
	if err != nil {
		t.Fatal(err)
	}
	return pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 28}, Critical: true, Value: seq}
}

// fakeDCL is the ledger's REST API with DclRestApiTypes.ts's shapes, plus
// the CRL distribution points and a GitHub tree.
type fakeDCL struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	hits   map[string]int
	routes map[string]func(w http.ResponseWriter, r *http.Request)
	roots  []fakeRoot
	// stall holds every answer until the request's context ends.
	stall    bool
	failPath map[string]int
}

type fakeRoot struct {
	cert    testCert
	subject string
}

func newFakeDCL(t *testing.T) *fakeDCL {
	t.Helper()
	f := &fakeDCL{t: t, hits: map[string]int{}, routes: map[string]func(http.ResponseWriter, *http.Request){}, failPath: map[string]int{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// newMemoryDCL is newFakeDCL without a socket, for a synctest bubble: a request
// is answered in the goroutine that makes it.
func newMemoryDCL(t *testing.T) *fakeDCL {
	t.Helper()
	return &fakeDCL{t: t, hits: map[string]int{}, routes: map[string]func(http.ResponseWriter, *http.Request){}, failPath: map[string]int{}}
}

// RoundTrip implements http.RoundTripper for newMemoryDCL. A request whose
// context ended has no answer.
func (f *fakeDCL) RoundTrip(r *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	f.serve(w, r)
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	return w.Result(), nil
}

func (f *fakeDCL) client() *dcl.Client {
	if f.srv == nil {
		return &dcl.Client{BaseURL: f.url(""), HTTPClient: &http.Client{Transport: f}}
	}
	return &dcl.Client{BaseURL: f.srv.URL, HTTPClient: f.srv.Client()}
}

func (f *fakeDCL) url(path string) string {
	if f.srv == nil {
		return "https://ledger.test" + path
	}
	return f.srv.URL + path
}

func (f *fakeDCL) hit(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[path]
}

// route answers a path (RequestURI) with fn.
func (f *fakeDCL) route(path string, fn func(w http.ResponseWriter, r *http.Request)) {
	f.mu.Lock()
	f.routes[path] = fn
	f.mu.Unlock()
}

// json answers a path with a JSON body.
func (f *fakeDCL) json(path string, status int, body any) {
	f.route(path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	})
}

// bytes answers a path with raw bytes.
func (f *fakeDCL) bytes(path string, body []byte) {
	f.route(path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
}

func (f *fakeDCL) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.RequestURI()]++
	fn := f.routes[r.URL.RequestURI()]
	stall := f.stall
	status := f.failPath[r.URL.RequestURI()]
	f.mu.Unlock()
	if stall {
		<-r.Context().Done()
		return
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"code":13,"message":"internal","details":[]}`))
		return
	}
	if fn == nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":5,"message":"not found","details":[]}`))
		return
	}
	fn(w, r)
}

func colonHex(b []byte) string {
	h := hexUpper(b)
	var parts []string
	for i := 0; i < len(h); i += 2 {
		parts = append(parts, h[i:i+2])
	}
	return strings.Join(parts, ":")
}

func certRecord(c testCert, subject string, root bool) map[string]any {
	return map[string]any{
		"pemCert": c.pem(), "serialNumber": c.cert.SerialNumber.String(), "issuer": "", "authorityKeyId": "",
		"rootSubject": "", "rootSubjectKeyId": "", "isRoot": root, "owner": "cosmos1owner",
		"subject": subject, "subjectAsText": c.cert.Subject.String(), "subjectKeyId": colonHex(c.skid()),
		"approvals": []any{}, "rejects": []any{}, "certificateType": "DeviceAttestationPKI", "vid": 0, "schemaVersion": 0,
	}
}

// addRoot publishes c as an approved root: in the root list and under its
// subject and key identifier.
func (f *fakeDCL) addRoot(c testCert) {
	subject := base64.StdEncoding.EncodeToString(c.cert.RawSubject)
	f.mu.Lock()
	f.roots = append(f.roots, fakeRoot{cert: c, subject: subject})
	roots := append([]fakeRoot(nil), f.roots...)
	f.mu.Unlock()
	certs := make([]map[string]any, 0, len(roots))
	for _, r := range roots {
		certs = append(certs, map[string]any{"subject": r.subject, "subjectKeyId": colonHex(r.cert.skid())})
	}
	f.json("/dcl/pki/root-certificates", 200, map[string]any{
		"approvedRootCertificates": map[string]any{"certs": certs, "schemaVersion": 0},
	})
	f.json("/dcl/pki/certificates/"+encodeURIComponent(subject)+"/"+encodeURIComponent(colonHex(c.skid())), 200, map[string]any{
		"approvedCertificates": map[string]any{
			"subject": subject, "subjectKeyId": colonHex(c.skid()), "schemaVersion": 0,
			"certs": []any{certRecord(c, subject, true)},
		},
	})
}

// addBySKID publishes c under /dcl/pki/all-certificates?subjectKeyId=.
func (f *fakeDCL) addBySKID(c testCert) {
	subject := base64.StdEncoding.EncodeToString(c.cert.RawSubject)
	f.json("/dcl/pki/all-certificates?subjectKeyId="+encodeURIComponent(colonHex(c.skid())), 200, map[string]any{
		"certificates": []any{map[string]any{
			"subject": subject, "subjectKeyId": colonHex(c.skid()), "schemaVersion": 0,
			"certs": []any{certRecord(c, subject, false)},
		}},
	})
}

// revocationPoint is a raw distribution point record.
func revocationPoint(issuer, signer testCert, delegator *testCert, isPAA bool, vid datatype.VendorID, pid uint16, dataURL string, crl []byte) map[string]any {
	digest := sha256.Sum256(crl)
	p := map[string]any{
		"vid": vid, "pid": pid, "isPAA": isPAA, "label": "crl", "crlSignerDelegator": "",
		"crlSignerCertificate": signer.pem(), "issuerSubjectKeyID": issuer.skidHex(), "dataURL": dataURL,
		"dataFileSize": strconv.Itoa(len(crl)), "dataDigest": base64.StdEncoding.EncodeToString(digest[:]),
		"dataDigestType": 1, "revocationType": 1, "schemaVersion": 0,
	}
	if delegator != nil {
		p["crlSignerDelegator"] = delegator.pem()
	}
	return p
}

// publishPoints publishes the distribution points of issuer.
func (f *fakeDCL) publishPoints(issuer testCert, points ...map[string]any) {
	f.json("/dcl/pki/revocation-points/"+issuer.skidHex(), 200, map[string]any{
		"pkiRevocationDistributionPointsByIssuerSubjectKeyID": map[string]any{
			"issuerSubjectKeyID": issuer.skidHex(), "points": points, "schemaVersion": 0,
		},
	})
}

// manualClock is the test clock, a [clocktest.Fake]: timers fire when the
// test advances it.
type manualClock struct{ *clocktest.Fake }

func newManualClock() *manualClock {
	return &manualClock{clocktest.New(time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC))}
}

// advance moves the clock by d and runs the timers due, in order.
func (c *manualClock) advance(d time.Duration) { c.Advance(d) }

// pending is the number of armed timers.
func (c *manualClock) pending() int { return c.Pending() }

// logLine is one record: its level, its name and its message attribute.
type logLine struct {
	level slog.Level
	name  string
	text  string
}

// logRecorder keeps the lines it receives and their error attributes.
type logRecorder struct {
	mu    sync.Mutex
	errs  []string
	msgs  []string
	lines []logLine
}

func (l *logRecorder) Enabled(context.Context, slog.Level) bool { return true }

func (l *logRecorder) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	l.msgs = append(l.msgs, r.Message)
	i := len(l.lines)
	l.lines = append(l.lines, logLine{level: r.Level, name: r.Message})
	l.mu.Unlock()
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "message" {
			l.mu.Lock()
			l.lines[i].text = a.Value.String()
			l.mu.Unlock()
		}
		if a.Key == "err" {
			l.mu.Lock()
			l.errs = append(l.errs, r.Message+": "+a.Value.String())
			l.mu.Unlock()
		}
		return true
	})
	return nil
}

func (l *logRecorder) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logRecorder) WithGroup(string) slog.Handler      { return l }

// has reports whether a logged error contains s.
func (l *logRecorder) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.errs {
		if strings.Contains(e, s) {
			return true
		}
	}
	return false
}

// hasMessage reports whether a line with message msg was logged.
func (l *logRecorder) hasMessage(msg string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Contains(l.msgs, msg)
}

// named are the lines of the name name, in order.
func (l *logRecorder) named(name string) []logLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []logLine
	for _, line := range l.lines {
		if line.name == name {
			out = append(out, line)
		}
	}
	return out
}

func (l *logRecorder) all() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.errs, "\n")
}

// testPKI is a PAA, a PAI under it and a DAC under the PAI.
type testPKI struct {
	paa, pai, dac testCert
}

func newTestPKI(t *testing.T) testPKI {
	t.Helper()
	paa := mint(t, certSpec{cn: "Test PAA", vid: new(datatype.VendorID(0xFFF1)), ca: true, noAKID: true}, nil)
	pai := mint(t, certSpec{cn: "Test PAI", vid: new(datatype.VendorID(0xFFF1)), pid: u16(0x8000), ca: true, pathLen0: true, serial: 0x2002}, &paa)
	dac := mint(t, certSpec{cn: "Test DAC", vid: new(datatype.VendorID(0xFFF1)), pid: u16(0x8000), usage: x509.KeyUsageDigitalSignature, serial: 0xC0FFEE}, &pai)
	return testPKI{paa: paa, pai: pai, dac: dac}
}

// csaKey001 is the CSA "Certification Declaration Signing Key 001" of the
// embedded snapshot data, one of those the CSA CD root signed.
func csaKey001(t *testing.T) testCert {
	t.Helper()
	der, err := os.ReadFile(filepath.Join("snapshot", "data", "cd-signers", "FE343F959947763B61EE4539131338494FE67D8E.der"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCert{der: der, cert: c}
}

// futureSKID names the stand-in for a future CSA CD signing key.
const futureSKID = "C0FFEE00C0FFEE00C0FFEE00C0FFEE00C0FFEE00"

// csaFutureSigner is a CD signer this build does not know
// (DclCertificateServiceTest.ts:1744-1763 at 2fc8945be). It is made from
// signing key 001 by changing the subject key identifier, which breaks the
// root's signature; standInCSA lets exactly this DER pass.
func csaFutureSigner(t *testing.T) testCert {
	t.Helper()
	k := csaKey001(t)
	future, _ := hex.DecodeString(futureSKID)
	der := bytes.Replace(k.der, k.cert.SubjectKeyId, future, 1)
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return testCert{der: der, cert: c}
}

// standInCSA is a check that takes signer as CSA-issued, as the matter.js
// test's crypto accepts the root's signature over its TBSCertificate; every
// other certificate is checked as attestation.VerifyCDSignerCertificate
// checks it.
func standInCSA(signer testCert) cdSignerCheck {
	return func(der, skid []byte) (*ecdsa.PublicKey, error) {
		if bytes.Equal(der, signer.der) && bytes.Equal(skid, signer.cert.SubjectKeyId) {
			return attestation.P256Key(signer.cert)
		}
		return attestation.VerifyCDSignerCertificate(der, skid)
	}
}

// guardedClient is a ledger client whose ledger-named downloads go through
// a destination guard built from cfg (dclseam.Client.SetTestGuard): the guard is
// dcl's, reached through the seam.
func guardedClient(t *testing.T, cfg dclguard.GuardConfig) *dcl.Client {
	t.Helper()
	c := &dcl.Client{}
	dclseam.Of(c).SetTestGuard(cfg)
	return c
}

// encodeURIComponent is JavaScript's, as the fake ledger's paths are
// spelled: every byte but A-Z a-z 0-9 and - _ . ! ~ * ' ( )
// percent-encoded.
func encodeURIComponent(s string) string {
	var b strings.Builder
	for i := range len(s) {
		ch := s[i]
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.IndexByte("-_.!~*'()", ch) >= 0 {
			b.WriteByte(ch)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", ch)
	}
	return b.String()
}
