// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package controller_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	otadef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdaterequestor"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/controller/softwareupdate"
	"thingfabric.dev/go-fabric/dcl"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/node"
)

// announce has the device query the controller's provider now.
func (r *otaRig) announce(t *testing.T) {
	t.Helper()
	r.run(t, func(ctx context.Context) error {
		_, err := r.n.Invoke(ctx, 0, otadef.AnnounceOtaProviderRequest{
			ProviderNodeId: r.c.Fabric().RootNodeID, VendorId: r.c.Fabric().RootVendorID,
			AnnouncementReason: otadef.AnnouncementReasonUrgentUpdateAvailable, Endpoint: controller.OTAProviderEndpoint,
		}, client.InvokeOptions{})
		return err
	})
}

// diagnoseAfterQuery waits until the provider recorded a query of the
// device and returns the on-demand report.
func (r *otaRig) diagnoseAfterQuery(t *testing.T) *diagreport.Report {
	t.Helper()
	var rep *diagreport.Report
	r.eventually(t, "the device's query in the provider's record", func() bool {
		var err error
		ctx, cancel := context.WithTimeout(context.Background(), 5e9)
		defer cancel()
		rep, err = r.c.DiagnoseUpdate(ctx, r.n)
		if errors.Is(err, diagreport.ErrNoRecord) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return len(rep.OTA.Queries) > 0
	})
	return rep
}

// TestOTAReportNoImageVersusLedgerUnreachable: a device the provider
// answers NotAvailable is told nothing apart either way; the report is —
// nothing published is ota-no-image, a ledger that failed its check is
// ota-dcl-unreachable — and a device whose image waits for a consent is
// ota-consent-missing.
func TestOTAReportNoImageVersusLedgerUnreachable(t *testing.T) {
	t.Parallel()
	t.Run("no image", func(t *testing.T) {
		t.Parallel()
		r := newOTARig(t, nil)
		r.announce(t)
		rep := r.diagnoseAfterQuery(t)
		if rep.Diagnosis.Code != diagreport.CodeOTANoImage || rep.OTA.Side != diagreport.OTASideProvider {
			t.Errorf("%q on side %s; queries %+v", rep.Diagnosis.Code, rep.OTA.Side, rep.OTA.Queries)
		}
	})
	t.Run("ledger unreachable", func(t *testing.T) {
		t.Parallel()
		ledger := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
		defer ledger.Close()
		r := newOTARig(t, func(o *controller.OTAConfig) {
			o.Images = softwareupdate.NewImages(softwareupdate.ImagesConfig{Ledger: &dcl.OTAVersions{Client: dcl.NewClient(ledger.URL)}})
		})
		r.run(t, func(ctx context.Context) error {
			_ = r.c.SoftwareUpdates().CheckForUpdates(ctx)
			return nil
		})
		r.announce(t)
		rep := r.diagnoseAfterQuery(t)
		if rep.Diagnosis.Code != diagreport.CodeOTADCLUnreachable {
			t.Fatalf("%q; lookups %+v", rep.Diagnosis.Code, rep.OTA.Lookups)
		}
		l := rep.OTA.Lookups[len(rep.OTA.Lookups)-1]
		if l.Outcome != diagreport.LookupError || l.HTTPStatus == nil || l.BoundMS != dcl.DefaultTimeout.Milliseconds() {
			t.Errorf("lookup %+v", l)
		}
	})
	t.Run("consent missing", func(t *testing.T) {
		t.Parallel()
		r := newOTARigWith(t, nil, &node.OTAConfig{Dir: filepath.Join(t.TempDir(), "ota")})
		r.storeImage(t, 2)
		r.announce(t)
		rep := r.diagnoseAfterQuery(t)
		if rep.Diagnosis.Code != diagreport.CodeOTAConsentMissing {
			t.Errorf("%q; queries %+v", rep.Diagnosis.Code, rep.OTA.Queries)
		}
	})
}

// TestOTAReportPushedUpdate: a pushed update that ran through is one
// report the controller cut on its own when the attempt ended — the
// answer with the offered version, the transfer finished with its blocks,
// the apply allowed, Done — with nothing to diagnose; the device's
// requestor reports its side too.
func TestOTAReportPushedUpdate(t *testing.T) {
	t.Parallel()
	r := newOTARig(t, nil)
	r.storeImage(t, 2)
	r.run(t, func(ctx context.Context) error {
		_, err := r.c.SoftwareUpdates().AddUpdateConsent(ctx, r.peer(t), softwareupdate.Target{VendorID: 0xFFF1, ProductID: 0x8001, TargetSoftwareVersion: 2})
		return err
	})
	r.eventually(t, "the update done", r.updateDone)
	r.eventually(t, "the update's report", func() bool { return len(r.c.DiagnosticReports(diagreport.KindOTA)) > 0 })
	head := r.c.DiagnosticReports(diagreport.KindOTA)[0]
	rep, ok := r.c.DiagnosticReport(head.ID)
	if !ok {
		t.Fatal("listed, not kept")
	}
	b := rep.OTA
	if b.Trigger != diagreport.TriggerUpdateEnded || rep.Outcome != diagreport.OutcomeSucceeded || rep.Diagnosis.Code != "" {
		t.Errorf("trigger %s outcome %s code %q; evidence %q", b.Trigger, rep.Outcome, rep.Diagnosis.Code, rep.Diagnosis.Evidence)
	}
	if len(b.Transfers) == 0 || b.Transfers[0].Result != diagreport.TransferFinished || b.Transfers[0].Blocks == 0 || b.Transfers[0].BlockSize == 0 {
		t.Errorf("transfers %+v", b.Transfers)
	}
	if len(b.Applies) == 0 || b.Applies[0].Action != diagreport.ApplyProceed {
		t.Errorf("applies %+v", b.Applies)
	}
	if b.Token == nil || b.Token.Bytes != 32 || len(b.Token.ID) != 8 {
		t.Errorf("token %+v: want its size and fingerprint only", b.Token)
	}
	if b.ImageURI == "" || b.TargetVersion == nil || *b.TargetVersion != 2 {
		t.Errorf("image %q target %v", b.ImageURI, b.TargetVersion)
	}
	r.eventually(t, "the requestor's report", func() bool { return len(r.dev.Node().DiagnosticReports(diagreport.KindOTA)) > 0 })
}
