// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package node_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	mattercore "thingfabric.dev/go-fabric/cluster/core"
	provdef "thingfabric.dev/go-fabric/cluster/spec/otasoftwareupdateprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/node"
)

// otaDenied is a consent port that denies every update.
type otaDenied struct{}

func (otaDenied) RequestConsent(context.Context, mattercore.OTAPeer, provdef.QueryImageRequest, mattercore.OTAImage) (mattercore.OTAConsentState, time.Duration, error) {
	return mattercore.OTAConsentDenied, 0, nil
}

// otaRefusingManager is the standalone manager that refuses every apply.
type otaRefusingManager struct{ mattercore.OTAUpdateManager }

func (otaRefusingManager) ApplyUpdate(context.Context, mattercore.OTAPeer, []byte, uint32, time.Duration) bool {
	return false
}

// otaReportNode is a started node whose provider offers version 2,
// edited by edit, and the context of a CASE requestor on fabric 1.
func otaReportNode(t *testing.T, edit func(*node.OTAProviderConfig)) (*node.Node, context.Context) {
	t.Helper()
	cfg := minimalConfig(openDB(t, filepath.Join(t.TempDir(), "node.db")))
	cfg.OTAProvider = &node.OTAProviderConfig{
		ImageSource: &oneImage{img: mattercore.OTAImage{FileDesignator: bdx.FileDesignator("img.ota"), SoftwareVersion: 2, SoftwareVersionString: "2"}},
		Manager:     mattercore.NewOTAStandaloneManager(mattercore.OTAStandaloneManagerConfig{}),
	}
	if edit != nil {
		edit(cfg.OTAProvider)
	}
	n := newNode(t, cfg)
	// A listener that holds the provider at an ending status until the
	// report the status cuts is kept: a signal sent after the status
	// reaches the recorder only after the cut.
	kept := make(chan struct{})
	var once sync.Once
	n.OnDiagnosticReport(func(_ context.Context, s node.DiagnosticReportSummary) {
		if s.Kind == diagreport.KindOTA {
			once.Do(func() { close(kept) })
		}
	})
	n.OnOTAProviderStatus(func(_ context.Context, _ node.OTAPeer, s node.OTAUpdateStatus, _ uint32) {
		if s == mattercore.OTAUpdateCancelled || s == mattercore.OTAUpdateDone {
			hold, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			select {
			case <-kept:
			case <-hold.Done():
			}
		}
	})
	if err := n.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := contract.WithSubject(context.Background(), contract.Subject{AuthMode: datatype.AuthModeCASE, Fabric: 1, NodeID: 0x55})
	return n, mattercore.WithInvokeSessionID(ctx, 7)
}

// otaQuery is a requestor's QueryImage for version 1 over BDX.
var otaQuery = provdef.QueryImageRequest{
	VendorId: 0xFFF1, ProductId: 0x8001, SoftwareVersion: 1,
	ProtocolsSupported: []provdef.DownloadProtocolEnum{provdef.DownloadProtocolBdxSynchronous},
}

// keptOTAReport waits for the node's one kept ota report: the signals
// queued before the call have run (node.SettleOTAReports) when it reads.
func keptOTAReport(t *testing.T, n *node.Node) *diagreport.Report {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	node.SettleOTAReports(ctx, n)
	l := n.DiagnosticReports(diagreport.KindOTA)
	switch {
	case len(l) == 0:
		t.Fatal("no ota report kept")
	case len(l) != 1:
		t.Fatalf("%d ota reports, want 1: a signal after the cut started a second record", len(l))
	}
	r, ok := n.DiagnosticReport(l[0].ID)
	if !ok {
		t.Fatal("listed, not kept")
	}
	return r
}

// TestOTAReportProviderEndsAfterItsReason: the provider hands the
// recorder an answer's reason before the status that ends the attempt's
// record, so the report the end cuts holds it — a denied consent, a
// refused apply, a notified version — and no signal opens a stray record
// after the cut (wave E review M2).
func TestOTAReportProviderEndsAfterItsReason(t *testing.T) {
	t.Parallel()
	t.Run("consent denied", func(t *testing.T) {
		t.Parallel()
		n, ctx := otaReportNode(t, func(c *node.OTAProviderConfig) {
			c.Consent = otaDenied{}
			c.ImageSource.(*oneImage).img.ConsentRequired = true
		})
		resp, err := n.OTAProvider().QueryImage(ctx, otaQuery)
		if err != nil || resp.Status != provdef.StatusNotAvailable {
			t.Fatalf("QueryImage %+v %v", resp, err)
		}
		r := keptOTAReport(t, n)
		q := r.OTA.Queries
		if len(q) != 1 || q[0].Reason != diagreport.ReasonConsentDenied || r.Diagnosis.Code != diagreport.CodeOTAConsentMissing {
			t.Errorf("%q; queries %+v", r.Diagnosis.Code, q)
		}
		keptOTAReport(t, n)
	})
	t.Run("apply refused", func(t *testing.T) {
		t.Parallel()
		n, ctx := otaReportNode(t, func(c *node.OTAProviderConfig) { c.Manager = otaRefusingManager{c.Manager} })
		resp, err := n.OTAProvider().QueryImage(ctx, otaQuery)
		if err != nil || resp.UpdateToken == nil {
			t.Fatalf("QueryImage %+v %v", resp, err)
		}
		ar, err := n.OTAProvider().ApplyUpdateRequest(ctx, provdef.ApplyUpdateRequestRequest{UpdateToken: *resp.UpdateToken, NewVersion: 2})
		if err != nil || ar.Action != provdef.ApplyUpdateActionDiscontinue {
			t.Fatalf("ApplyUpdateRequest %+v %v", ar, err)
		}
		r := keptOTAReport(t, n)
		a := r.OTA.Applies
		if len(a) != 1 || a[0].Reason != diagreport.ReasonApplyRefused || r.Diagnosis.Code != diagreport.CodeOTAApplyRefused {
			t.Errorf("%q; applies %+v", r.Diagnosis.Code, a)
		}
		keptOTAReport(t, n)
	})
	t.Run("update applied", func(t *testing.T) {
		t.Parallel()
		n, ctx := otaReportNode(t, nil)
		resp, err := n.OTAProvider().QueryImage(ctx, otaQuery)
		if err != nil || resp.UpdateToken == nil {
			t.Fatalf("QueryImage %+v %v", resp, err)
		}
		if err := n.OTAProvider().NotifyUpdateApplied(ctx, provdef.NotifyUpdateAppliedRequest{UpdateToken: *resp.UpdateToken, SoftwareVersion: 2}); err != nil {
			t.Fatal(err)
		}
		r := keptOTAReport(t, n)
		notified := false
		for _, e := range r.OTA.Events {
			notified = notified || (e.Kind == diagreport.OTAEventNotifyApplied && e.Version == 2)
		}
		if !notified {
			t.Errorf("events %+v: want the notified version", r.OTA.Events)
		}
		keptOTAReport(t, n)
	})
}

// TestOTAReportAnswersWithoutARecord: the node's two update reports
// answer the shared sentinels — no recorder for a node New did not build,
// no record for a peer the provider has not heard from and for a node
// without a requestor (wave E review L10).
func TestOTAReportAnswersWithoutARecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if _, err := (&node.Node{}).DiagnoseOwnUpdate(ctx); !errors.Is(err, diagreport.ErrNoRecorder) {
		t.Errorf("own update, no recorder: %v", err)
	}
	if _, err := (&node.Node{}).DiagnoseUpdate(ctx, node.OTAPeer{FabricIndex: 1, NodeID: 0x55}); !errors.Is(err, diagreport.ErrNoRecorder) {
		t.Errorf("served update, no recorder: %v", err)
	}
	n, _ := otaReportNode(t, nil)
	if _, err := n.DiagnoseOwnUpdate(ctx); !errors.Is(err, diagreport.ErrNoRecord) {
		t.Errorf("own update without a requestor: %v", err)
	}
	if _, err := n.DiagnoseUpdate(ctx, node.OTAPeer{FabricIndex: 1, NodeID: 0x99}); !errors.Is(err, diagreport.ErrNoRecord) {
		t.Errorf("served update of an unknown peer: %v", err)
	}
}
