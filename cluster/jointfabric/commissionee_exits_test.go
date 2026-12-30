// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// The exits of the administrator's trust verification: which result each
// refusal has, what the announcement answers for it, and that nothing but a
// whole successful run marks the fabric verified. The cases reach the
// verification through its result and the command only, so they hold for any
// shape of the stages.
package jointfabric

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"thingfabric.dev/go-fabric/client/jcm"
	jfadef "thingfabric.dev/go-fabric/cluster/spec/jointfabricadministrator"
	opcreds "thingfabric.dev/go-fabric/cluster/spec/operationalcredentials"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/store"
)

// recordingReach is a fakeReach that names every call in calls and lets a
// case change what a call answers; a nil edit leaves the answer.
type recordingReach struct {
	*fakeReach
	calls   []string
	fabrics func([]opcreds.FabricDescriptorStruct) ([]opcreds.FabricDescriptorStruct, error)
	roots   func([][]byte) ([][]byte, error)
	nocs    func([]opcreds.NOCStruct) ([]opcreds.NOCStruct, error)
	sign    func() error
	// onCall runs at each call's start.
	onCall func(name string)
}

func (r *recordingReach) called(name string) {
	r.calls = append(r.calls, name)
	if r.onCall != nil {
		r.onCall(name)
	}
}

func (r *recordingReach) ReadAdministratorFabricIndex(ctx context.Context, p jfadef.Peer, ep datatype.EndpointNumber) (fabricIndex datatype.FabricIndex, null bool, err error) {
	r.called("AdministratorFabricIndex")
	return r.fakeReach.ReadAdministratorFabricIndex(ctx, p, ep)
}

func (r *recordingReach) ReadFabrics(ctx context.Context, p jfadef.Peer) ([]opcreds.FabricDescriptorStruct, error) {
	r.called("Fabrics")
	v, err := r.fakeReach.ReadFabrics(ctx, p)
	if err != nil || r.fabrics == nil {
		return v, err
	}
	return r.fabrics(v)
}

func (r *recordingReach) ReadTrustedRootCertificates(ctx context.Context, p jfadef.Peer) ([][]byte, error) {
	r.called("TrustedRootCertificates")
	v, err := r.fakeReach.ReadTrustedRootCertificates(ctx, p)
	if err != nil || r.roots == nil {
		return v, err
	}
	return r.roots(v)
}

func (r *recordingReach) ReadNOCs(ctx context.Context, p jfadef.Peer) ([]opcreds.NOCStruct, error) {
	r.called("NOCs")
	v, err := r.fakeReach.ReadNOCs(ctx, p)
	if err != nil || r.nocs == nil {
		return v, err
	}
	return r.nocs(v)
}

func (r *recordingReach) SignVIDVerification(ctx context.Context, p jfadef.Peer, idx datatype.FabricIndex, challenge []byte) (opcreds.SignVidVerificationResponse, []byte, error) {
	r.called("SignVIDVerification")
	if r.sign != nil {
		if err := r.sign(); err != nil {
			return opcreds.SignVidVerificationResponse{}, nil, err
		}
	}
	return r.fakeReach.SignVIDVerification(ctx, p, idx, challenge)
}

// recordingFabrics names the cross-check's read of the node's fabric table
// in the reach's calls.
type recordingFabrics struct {
	*fakeFabrics
	reach *recordingReach
}

func (f recordingFabrics) GetFabric(ctx context.Context, idx datatype.FabricIndex) (store.FabricRecord, error) {
	f.reach.called("GetFabric")
	return f.fakeFabrics.GetFabric(ctx, idx)
}

// exitFixture is an administrator whose verification succeeds as it stands.
type exitFixture struct {
	*adminFixture
	reach  *recordingReach
	fabric datatype.FabricIndex
	// records is the node's fabric table; dropTable leaves none.
	records   []store.FabricRecord
	dropTable bool
	endpoint  datatype.EndpointNumber
}

func newExitFixture(t *testing.T) *exitFixture {
	t.Helper()
	fx := &exitFixture{adminFixture: newAdminFixture(t, AdministratorConfig{Version: versiontest.Profile()}), fabric: 3, endpoint: 1}
	fx.reach = &recordingReach{fakeReach: &fakeReach{f: fx.f, adminIndex: 3}}
	fx.records = []store.FabricRecord{fx.f.record()}
	return fx
}

// attach puts the fixture's reach and table in place.
func (fx *exitFixture) attach() {
	fx.a.reach = fx.reach
	if fx.reach == nil {
		fx.a.reach = nil
	}
	var table FabricTable
	if !fx.dropTable {
		table = recordingFabrics{&fakeFabrics{fabrics: fx.records}, fx.reach}
	}
	fx.a.mu.Lock()
	fx.a.fabrics = table
	fx.a.mu.Unlock()
}

// TestCommissioneeStageOrder: the endpoint is kept first, then the index is
// read, then the fabric's data in three reads and the signature, and the
// node's own fabric is compared last.
func TestCommissioneeStageOrder(t *testing.T) {
	fx := newExitFixture(t)
	fx.endpoint = 55
	endpointAtFirstRead := jcm.InvalidEndpointID
	fx.reach.onCall = func(name string) {
		if name == "AdministratorFabricIndex" {
			endpointAtFirstRead = fx.a.PeerAdministratorEndpoint()
		}
	}
	fx.attach()
	if r := fx.a.newCommissionee(fx.fabric, fx.endpoint).run(t.Context()); r != jcm.Success {
		t.Fatalf("result %s", r)
	}
	want := []string{"AdministratorFabricIndex", "Fabrics", "TrustedRootCertificates", "NOCs", "SignVIDVerification", "GetFabric"}
	if !slices.Equal(fx.reach.calls, want) {
		t.Errorf("calls %v, want %v", fx.reach.calls, want)
	}
	if endpointAtFirstRead != 55 {
		t.Errorf("the endpoint at the first read is %d, want it kept before", endpointAtFirstRead)
	}
}

// commissioneeExit is one way the verification ends.
type commissioneeExit struct {
	name string
	set  func(t *testing.T, fx *exitFixture, cancel context.CancelFunc)
	want jcm.Result
	// last is the last call the run made, "" for none: nothing runs after
	// a refusal.
	last string
}

var errRead = errors.New("read")

func commissioneeExits() []commissioneeExit {
	fabrics := func(fn func(f []opcreds.FabricDescriptorStruct) ([]opcreds.FabricDescriptorStruct, error)) func(*testing.T, *exitFixture, context.CancelFunc) {
		return func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.fabrics = fn }
	}
	roots := func(fn func(f [][]byte) ([][]byte, error)) func(*testing.T, *exitFixture, context.CancelFunc) {
		return func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.roots = fn }
	}
	nocs := func(fn func(n []opcreds.NOCStruct) ([]opcreds.NOCStruct, error)) func(*testing.T, *exitFixture, context.CancelFunc) {
		return func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.nocs = fn }
	}
	cancelAt := func(call string) func(*testing.T, *exitFixture, context.CancelFunc) {
		return func(_ *testing.T, fx *exitFixture, cancel context.CancelFunc) {
			fx.reach.onCall = func(name string) {
				if name == call {
					cancel()
				}
			}
		}
	}
	return []commissioneeExit{
		{"no failure", func(*testing.T, *exitFixture, context.CancelFunc) {}, jcm.Success, "GetFabric"},

		{"the invalid endpoint", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.endpoint = jcm.InvalidEndpointID }, jcm.InvalidAdministratorEndpointID, ""},

		{"no reach", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach = nil }, jcm.ReadAdminAttributeFailed, ""},
		{"the index not read", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.readErr = errRead }, jcm.ReadAdminAttributeFailed, "AdministratorFabricIndex"},
		{"a null index", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.null = true }, jcm.ReadAdminAttributeFailed, "AdministratorFabricIndex"},
		{"index 0", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.adminIndex = 0 }, jcm.InvalidAdministratorFabricIndex, "AdministratorFabricIndex"},
		{"index 255", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.adminIndex = 0xFF }, jcm.InvalidAdministratorFabricIndex, "AdministratorFabricIndex"},

		{"Fabrics not read", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.reach.fabricsErr = errRead }, jcm.VendorIDVerificationFailed, "Fabrics"},
		{"no fabric of the index", fabrics(func(f []opcreds.FabricDescriptorStruct) ([]opcreds.FabricDescriptorStruct, error) {
			f[0].FabricIndex = 9
			return f, nil
		}), jcm.VendorIDVerificationFailed, "Fabrics"},
		{"a root key of 64 bytes", fabrics(func(f []opcreds.FabricDescriptorStruct) ([]opcreds.FabricDescriptorStruct, error) {
			f[0].RootPublicKey = f[0].RootPublicKey[:64]
			return f, nil
		}), jcm.VendorIDVerificationFailed, "Fabrics"},

		{"TrustedRootCertificates not read", roots(func([][]byte) ([][]byte, error) { return nil, errRead }), jcm.VendorIDVerificationFailed, "TrustedRootCertificates"},
		{"a root that does not decode, before the fabric's", roots(func(r [][]byte) ([][]byte, error) { return append([][]byte{{0x15}}, r...), nil }), jcm.VendorIDVerificationFailed, "TrustedRootCertificates"},
		{"no root of the fabric's key", roots(func([][]byte) ([][]byte, error) { return nil, nil }), jcm.VendorIDVerificationFailed, "TrustedRootCertificates"},

		{"NOCs not read", nocs(func([]opcreds.NOCStruct) ([]opcreds.NOCStruct, error) { return nil, errRead }), jcm.VendorIDVerificationFailed, "NOCs"},
		{"no NOC of the index", nocs(func(n []opcreds.NOCStruct) ([]opcreds.NOCStruct, error) { n[0].FabricIndex = 9; return n, nil }), jcm.VendorIDVerificationFailed, "NOCs"},
		{"an empty NOC", nocs(func(n []opcreds.NOCStruct) ([]opcreds.NOCStruct, error) { n[0].Noc = nil; return n, nil }), jcm.VendorIDVerificationFailed, "NOCs"},
		{"a null ICAC", nocs(func(n []opcreds.NOCStruct) ([]opcreds.NOCStruct, error) { n[0].Icac.Null = true; return n, nil }), jcm.VendorIDVerificationFailed, "NOCs"},
		{"an empty ICAC", nocs(func(n []opcreds.NOCStruct) ([]opcreds.NOCStruct, error) { n[0].Icac.Value = nil; return n, nil }), jcm.VendorIDVerificationFailed, "NOCs"},

		{"the signing refused", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) {
			fx.reach.sign = func() error { return errRead }
		}, jcm.VendorIDVerificationFailed, "SignVIDVerification"},
		{"no trust anchors", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.a.trustAnchors = nil }, jcm.VendorIDVerificationFailed, "SignVIDVerification"},
		{"no anchor of the vendor", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) {
			fx.a.trustAnchors = func(context.Context, datatype.VendorID, []byte) ([]byte, error) { return nil, jcm.ErrNoTrustAnchor }
		}, jcm.VendorIDVerificationFailed, "SignVIDVerification"},

		{"no fabric table", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.dropTable = true }, jcm.InternalError, "SignVIDVerification"},
		{"no accessing fabric", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.records = nil }, jcm.InternalError, "GetFabric"},
		{"another fabric id", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) { fx.records[0].FabricID++ }, jcm.AdministratorIDMismatched, "GetFabric"},
		{"an accessing root key of 64 bytes", func(_ *testing.T, fx *exitFixture, _ context.CancelFunc) {
			fx.records[0].RootPublicKey = fx.records[0].RootPublicKey[:64]
		}, jcm.InternalError, "GetFabric"},
		{"another root key", func(t *testing.T, fx *exitFixture, _ context.CancelFunc) {
			t.Helper()
			fx.records[0].RootPublicKey = newJFFabric(t, 3).rootPub
		}, jcm.AdministratorIDMismatched, "GetFabric"},

		{"the run ended before it began", func(_ *testing.T, _ *exitFixture, cancel context.CancelFunc) { cancel() }, jcm.InternalError, ""},
		{"the run ended with the index read", cancelAt("AdministratorFabricIndex"), jcm.InternalError, "AdministratorFabricIndex"},
		{"the run ended with the signature", cancelAt("SignVIDVerification"), jcm.InternalError, "SignVIDVerification"},
		{"the run ended with the last check", cancelAt("GetFabric"), jcm.InternalError, "GetFabric"},
	}
}

// TestCommissioneeEveryExit: the result of each exit, and the status and the
// text the announcement answers with it.
func TestCommissioneeEveryExit(t *testing.T) {
	for _, c := range commissioneeExits() {
		t.Run(c.name, func(t *testing.T) {
			fx := newExitFixture(t)
			ctx, cancel := context.WithCancel(caseCtx(t.Context(), fx.fabric))
			defer cancel()
			c.set(t, fx, cancel)
			fx.attach()
			if r := fx.a.newCommissionee(fx.fabric, fx.endpoint).run(ctx); r != c.want {
				t.Errorf("result %s, want %s", r, c.want)
			}
			last := ""
			if fx.reach != nil && len(fx.reach.calls) > 0 {
				last = fx.reach.calls[len(fx.reach.calls)-1]
			}
			if last != c.last {
				t.Errorf("the last call is %q, want %q", last, c.last)
			}

			// The same exit through the command, on a fixture of its own.
			fx = newExitFixture(t)
			ctx, cancel = context.WithCancel(caseCtx(t.Context(), fx.fabric))
			defer cancel()
			c.set(t, fx, cancel)
			fx.attach()
			_, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(fx.endpoint))
			switch {
			case c.want == jcm.Success:
				if err != nil || fx.a.VIDVerifiedFabric() != fx.fabric {
					t.Errorf("the announcement: %v, verified %d", err, fx.a.VIDVerifiedFabric())
				}
				return
			case fx.endpoint == jcm.InvalidEndpointID: // refused before the verification
				if statusOf(err) != contract.StatusConstraintError {
					t.Errorf("the announcement: %v, want CONSTRAINT_ERROR", err)
				}
			case statusOf(err) != contract.StatusFailure || !strings.Contains(err.Error(), "trust verification: "+c.want.String()):
				t.Errorf("the announcement: %v, want FAILURE with %s", err, c.want)
			}
			if got := fx.a.VIDVerifiedFabric(); got != 0 {
				t.Errorf("fabric %d is marked verified", got)
			}
		})
	}
}

// TestCommissioneeVerifiedOnlyAfterSuccess: a fabric verified before is not
// while its next announcement runs, and is again only when that one
// succeeds.
func TestCommissioneeVerifiedOnlyAfterSuccess(t *testing.T) {
	for _, c := range commissioneeExits() {
		t.Run(c.name, func(t *testing.T) {
			fx := newExitFixture(t)
			fx.attach()
			mustOK(t, announceOn(fx.adminFixture, fx.fabric, 1))
			if got := fx.a.VIDVerifiedFabric(); got != fx.fabric {
				t.Fatalf("verified %d after a success", got)
			}
			ctx, cancel := context.WithCancel(caseCtx(t.Context(), fx.fabric))
			defer cancel()
			c.set(t, fx, cancel)
			if fx.reach != nil {
				set := fx.reach.onCall
				fx.reach.onCall = func(name string) {
					if got := fx.a.VIDVerifiedFabric(); got != 0 {
						t.Errorf("fabric %d is marked verified at %s", got, name)
					}
					if set != nil {
						set(name)
					}
				}
			}
			fx.attach()
			_, err := fx.a.MatterInvoke(ctx, AdministratorCmdAnnounce, announce(fx.endpoint))
			want := datatype.FabricIndex(0)
			if c.want == jcm.Success {
				want = fx.fabric
			}
			if got := fx.a.VIDVerifiedFabric(); got != want || (err == nil) != (want != 0) {
				t.Errorf("verified %d after %v, want %d", got, err, want)
			}
		})
	}
}

// TestCommissioneeCrossCheckUsesTheAccessingFabric: the commissioner's data
// is compared with the fabric its session is on, whatever the index the
// commissioner's own node gives that fabric.
func TestCommissioneeCrossCheckUsesTheAccessingFabric(t *testing.T) {
	fx := newExitFixture(t)
	other := newJFFabric(t, 4, adminCAT)
	fx.records = append(fx.records, other.record())
	fx.reach.adminIndex = 4 // on the commissioner's node; fabric 4 here is another
	fx.attach()
	mustOK(t, announceOn(fx.adminFixture, 3, 1))
	if got := fx.a.VIDVerifiedFabric(); got != 3 {
		t.Fatalf("verified %d, want the accessing fabric 3", got)
	}
	fx.a.OnFailSafeExpired(t.Context(), 3) // ends fabric 3's attempt
	if r := fx.a.newCommissionee(4, 1).run(t.Context()); r != jcm.AdministratorIDMismatched {
		t.Errorf("accessed on fabric 4: %s", r)
	}
	if err := announceOn(fx.adminFixture, 4, 1); statusOf(err) != contract.StatusFailure || fx.a.VIDVerifiedFabric() != 0 {
		t.Errorf("announced on fabric 4: %v, verified %d", err, fx.a.VIDVerifiedFabric())
	}
}
