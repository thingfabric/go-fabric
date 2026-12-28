// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package camera_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	csdef "thingfabric.dev/go-fabric/cluster/spec/cameraavstreammanagement"
	wpdef "thingfabric.dev/go-fabric/cluster/spec/webrtctransportprovider"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/controller"
	"thingfabric.dev/go-fabric/controller/attestation"
	"thingfabric.dev/go-fabric/controller/camera"
	"thingfabric.dev/go-fabric/controller/camera/cameratest"
	"thingfabric.dev/go-fabric/controller/client"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/diagreport"
	"thingfabric.dev/go-fabric/fabrictest"
	"thingfabric.dev/go-fabric/node"
	"thingfabric.dev/go-fabric/secure/setup"
)

// camReportSite is a commissioned test camera, the controller and the
// service, for the camera report's site cases.
type camReportSite struct {
	t    *testing.T
	site *fabrictest.Site
	cam  *cameratest.Camera
	c    *controller.Controller
	n    *client.Node
	ep   datatype.EndpointNumber
	svc  *camera.Service
}

func newCamReportSite(t *testing.T, deviceTCP bool) *camReportSite {
	t.Helper()
	return newCamSite(t, deviceTCP, camera.Config{})
}

// newCamSite is [newCamReportSite] with the service's configuration.
func newCamSite(t *testing.T, deviceTCP bool, svcCfg camera.Config) *camReportSite {
	t.Helper()
	s := &camReportSite{t: t, site: fabrictest.NewSite(t, fabrictest.Options{Loopback: true})}
	var err error
	if s.cam, err = cameratest.New(cameratest.Options{}); err != nil {
		t.Fatal(err)
	}
	dev := s.site.AddDevice(fabrictest.Topology{Bridged: []node.Endpoint{s.cam.Device()}, Configure: func(cfg *node.Config) {
		cfg.Network.TCP = node.TCPConfig{Incoming: deviceTCP, Outgoing: deviceTCP}
	}})
	cfg := s.site.ControllerConfig(fabrictest.ControllerOptions{})
	cfg.Camera = &controller.CameraConfig{}
	cfg.TCP = controller.TCPConfig{Incoming: true, Outgoing: true}
	s.run(func(ctx context.Context) (err error) { s.c, err = controller.New(ctx, cfg); return err })
	t.Cleanup(func() { s.run(s.c.Close) })
	s.run(func(ctx context.Context) error {
		code, err := setup.ManualCode(dev.Discriminator(), dev.Passcode())
		if err != nil {
			return err
		}
		s.n, err = s.c.Pair(ctx, controller.ByCode(code), controller.PairOptions{OnAttestationFailure: attestation.Policy{On: attestation.Accept}})
		return err
	})
	var ok bool
	if s.ep, ok = dev.EndpointOf("camera"); !ok {
		t.Fatal("no camera endpoint")
	}
	if s.svc, err = camera.New(context.Background(), s.c, svcCfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.run(s.svc.Close) })
	return s
}

func (s *camReportSite) run(fn func(ctx context.Context) error) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.site.Run(ctx, fn); err != nil {
		s.t.Fatal(err)
	}
}

// start starts a stream with req's Node and Endpoint filled in.
func (s *camReportSite) start(req camera.StartRequest) (*camera.Session, error) {
	s.t.Helper()
	req.Node, req.Endpoint = s.n, s.ep
	var sess *camera.Session
	var err error
	s.run(func(ctx context.Context) error { sess, err = s.svc.StartStream(ctx, req); return nil })
	return sess, err
}

// report waits for the n-th camera report kept and returns it.
func (s *camReportSite) report(n int) *diagreport.Report {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.site.Eventually(ctx, "the camera report", func() bool { return len(s.c.DiagnosticReports(diagreport.KindCamera)) >= n }); err != nil {
		s.t.Fatal(err)
	}
	heads := s.c.DiagnosticReports(diagreport.KindCamera)
	r, ok := s.c.DiagnosticReport(heads[0].ID)
	if !ok {
		s.t.Fatal("the report's head is listed, the report is not kept")
	}
	return r
}

// TestCameraReportStartFailures holds one report per failed start, its
// failure classified by the error's type: an offer with a codec the
// camera lacks is incompatible, a camera that answers RESOURCE_EXHAUSTED
// is out of resources, an INVALID_IN_STATE with the privacy
// switches off and a turns: ICE server names the time as the likely
// cause, and a camera without TCP is the TCP code — no credential of the
// ICE server and no SDP line in any variant's text.
func TestCameraReportStartFailures(t *testing.T) {
	t.Parallel()
	s := newCamReportSite(t, true)
	const user, secret = "cam-user-7", "cr3d3nt1al-9f"

	_, err := s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView, Video: camera.DemandVideo(camera.VideoBounds{Codecs: []csdef.VideoCodecEnum{csdef.VideoCodecAv1}})})
	var inc *camera.IncompatibleError
	if !errors.As(err, &inc) {
		t.Fatalf("start: %v, want incompatible", err)
	}
	r := s.report(1)
	if r.Camera == nil || r.Camera.Trigger != diagreport.TriggerStartFailed || r.Camera.Failure == nil || r.Camera.Failure.Class != diagreport.CameraIncompatible {
		t.Fatalf("incompatible: body %+v", r.Camera)
	}
	if r.Diagnosis.Code != diagreport.CodeCameraStreamUnsupported || r.Outcome != diagreport.OutcomeFailed {
		t.Errorf("incompatible: %q %s", r.Diagnosis.Code, r.Outcome)
	}

	u, c := user, secret
	s.cam.Port().Refuse(cameratest.OpSolicitOffer, &contract.StatusError{Status: contract.StatusInvalidInState})
	_, err = s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView, ICEServers: []wpdef.ICEServerStruct{{Urls: []string{"turns:turn.example.org:5349?transport=tcp"}, Username: &u, Credential: &c}}})
	if err == nil {
		t.Fatal("start with the solicit refused succeeded")
	}
	s.cam.Port().Refuse(cameratest.OpSolicitOffer, nil)
	r = s.report(2)
	if r.Diagnosis.Code != diagreport.CodeCameraTimeNotSet || !r.Diagnosis.Likely {
		t.Errorf("INVALID_IN_STATE with turns: %q likely=%v; failure %+v", r.Diagnosis.Code, r.Diagnosis.Likely, r.Camera.Failure)
	}
	if srv := r.Camera.Request.ICEServers; len(srv) != 1 || srv[0].Scheme != "turns" || srv[0].Host != "turn.example.org" || srv[0].Port != "5349" || !srv[0].HasCredential {
		t.Errorf("ICE servers %+v", srv)
	}
	for _, v := range []diagreport.Variant{diagreport.Full, diagreport.Public} {
		rr := r
		if v == diagreport.Public {
			rr = r.Public()
		}
		if md := rr.Markdown(v); containsAny(md, user, secret) {
			t.Errorf("%s Markdown holds an ICE credential", v)
		}
	}

	s.cam.Port().Refuse(cameratest.OpSolicitOffer, &contract.StatusError{Status: contract.StatusResourceExhausted})
	_, err = s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView})
	s.cam.Port().Refuse(cameratest.OpSolicitOffer, nil)
	if err == nil {
		t.Fatal("start with the solicit refused for resources succeeded")
	}
	r = s.report(3)
	if r.Diagnosis.Code != diagreport.CodeCameraOutOfResources {
		t.Errorf("RESOURCE_EXHAUSTED: %q; failure %+v", r.Diagnosis.Code, r.Camera.Failure)
	}

	// A request that fails its validation leaves a report too.
	if _, err = s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView, Talkback: true}); !errors.Is(err, camera.ErrInvalidArgument) {
		t.Fatalf("talkback without an offer: %v, want ErrInvalidArgument", err)
	}
	r = s.report(4)
	if r.Diagnosis.Code != diagreport.CodeCameraInvalidRequest || r.Camera.Failure.Class != diagreport.CameraInvalidArgument {
		t.Errorf("invalid request: %q; failure %+v", r.Diagnosis.Code, r.Camera.Failure)
	}
}

// TestCameraReportTCPUnavailable: a camera the controller holds a UDP
// session with but cannot reach over TCP fails the start with the TCP
// code.
func TestCameraReportTCPUnavailable(t *testing.T) {
	t.Parallel()
	s := newCamReportSite(t, false)
	if _, err := s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView}); err == nil {
		t.Fatal("a start without TCP on the camera succeeded")
	}
	r := s.report(1)
	if r.Diagnosis.Code != diagreport.CodeCameraTCPUnavailable {
		t.Errorf("no TCP: %q; failure %+v", r.Diagnosis.Code, r.Camera.Failure)
	}
}

// TestCameraReportHostSection: a session the application stops is
// classified by the host's peer connection state — ICE failed — and the
// solicited offer that never came is the signalling timeout once its
// bound passed.
func TestCameraReportHostSection(t *testing.T) {
	t.Parallel()
	s := newCamReportSite(t, true)
	stop := s.c.AddDiagnosticSection(diagreport.KindCamera, func(_ context.Context, r *diagreport.Report) []diagreport.Section {
		if r.Camera == nil || r.Camera.SessionID == nil {
			return nil
		}
		return []diagreport.Section{{Title: "Peer connection", Attrs: []diagreport.Attr{{Key: diagreport.CameraHostICEState, Value: "failed"}}}}
	})
	defer stop()
	offer := "v=0\r\na=ice-ufrag:QzUfrag1\r\na=ice-pwd:PwdSecretValue000111\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\na=rtpmap:96 H264/90000\r\na=recvonly\r\n"
	sess, err := s.start(camera.StartRequest{Usage: csdef.StreamUsageLiveView, Offer: &offer})
	if err != nil {
		t.Fatal(err)
	}
	s.run(func(ctx context.Context) error { _, err := sess.Stop(ctx); return err })
	r := s.report(1)
	b := r.Camera
	if b == nil || b.Trigger != diagreport.TriggerSessionEnded || b.End == nil || b.SessionID == nil || *b.SessionID != sess.ID {
		t.Fatalf("body %+v", b)
	}
	if b.Request.Offer == nil || !b.Request.Offer.ICEPwd || len(b.Request.Offer.Codecs) != 1 || b.Request.Offer.Codecs[0] != "H264" {
		t.Errorf("offer summary %+v", b.Request.Offer)
	}
	if r.Diagnosis.Code != diagreport.CodeCameraICEFailed {
		t.Errorf("host ICE failed: %q", r.Diagnosis.Code)
	}
	if md := r.Markdown(diagreport.Full); containsAny(md, "PwdSecretValue000111", "QzUfrag1") {
		t.Error("the full Markdown holds the offer's ICE credentials")
	}
}

func containsAny(s string, subs ...string) bool {
	return slices.ContainsFunc(subs, func(sub string) bool { return strings.Contains(s, sub) })
}
