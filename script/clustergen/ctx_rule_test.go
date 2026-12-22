// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"
)

// ctxRuleExempt are the generated methods that take no context: the
// accessors and the configuration a host reads or sets with no follow-on
// work, the server's Close, and the readers fixed at assembly (concept
// v15 §B rule R, decision A8). Each is "<Cluster>.<Type>.<Method>"; a
// func-typed parameter is "<Cluster>.<Type>.<Method>(<param>)". An entry
// that no longer matches a generated method fails the guard, so the list
// shrinks with the surface.
var ctxRuleExempt = map[string]string{
	// The typed server: identity and the Host accessor.
	"*.Server.ClusterID": "the typed cluster's identity",
	"*.Server.Host":      "the accessor of the kit server's host methods",

	// Host accessors of module state and Close.
	"AmbientContextSensing.Host.Close":                                  "Close takes no context (ADR 0026 principle 5 is the server's Lifecycle)",
	"DeviceEnergyManagement.Host.Close":                                 "Close takes no context",
	"EnergyEvse.Host.Close":                                             "Close takes no context",
	"CameraAvStreamManagement.Host.ReusableVideoStreamID":               "an accessor of module state",
	"CameraAvStreamManagement.Host.ReusableSnapshotStreamID":            "an accessor of module state",
	"CameraAvStreamManagement.Host.ResourceAvailable":                   "an accessor of module state",
	"CameraAvStreamManagement.Host.PrivacyModes":                        "an accessor of module state",
	"EnergyEvse.Host.HardwareState":                                     "an accessor of module state",
	"EnergyEvse.Host.MaxHardwareChargeCurrent":                          "an accessor of module state",
	"EnergyEvse.Host.MaxHardwareDischargeCurrent":                       "an accessor of module state",
	"EnergyEvse.Host.CableAssemblyLimit":                                "an accessor of module state",
	"EnergyEvse.Host.NominalMainsVoltage":                               "an accessor of module state",
	"EnergyEvse.Host.IsPluggedIn":                                       "an accessor of module state",
	"EnergyEvse.Host.Targets":                                           "an accessor of module state",
	"DoorLock.Host.Users":                                               "an accessor of module state",
	"WiFiNetworkManagement.Host.Passphrase":                             "an accessor of module state",
	"Switch.Host.RawPosition":                                           "an accessor of module state",
	"Switch.Host.SetDebounceDelay":                                      "configuration: no attribute, no event, no follow-on work",
	"Switch.Host.SetLongPressDelay":                                     "configuration: no attribute, no event, no follow-on work",
	"Switch.Host.SetMultiPressDelay":                                    "configuration: no attribute, no event, no follow-on work",
	"Thermostat.Host.SetLocalTemperatureChangeThreshold":                "configuration only, no follow-on work (concept A17)",
	"Binding.Host.Entries":                                              "an accessor of module state",
	"Binding.Host.OnChange":                                             "a registration: fn takes the context",
	"WebRtcTransportProvider.Host.Sessions":                             "an accessor of module state",
	"TlsCertificateManagement.Host.RootCertificate":                     "an accessor of module state",
	"TlsCertificateManagement.Host.ClientCertificate":                   "an accessor of module state",
	"TlsCertificateManagement.DependencyChecker.RootCertificateInUse":   "module-to-module: TlsClientManagement answers it from its own state",
	"TlsCertificateManagement.DependencyChecker.ClientCertificateInUse": "module-to-module: TlsClientManagement answers it from its own state",
	"TlsClientManagement.Host.ProvisionedEndpoint":                      "an accessor of module state",
	"TlsClientManagement.Host.RootCertificateInUse":                     "an accessor of module state",
	"TlsClientManagement.Host.ClientCertificateInUse":                   "an accessor of module state",
	"JointFabricDatastore.Host.AnchorFabricIndex":                       "an accessor of module state",
	"JointFabricDatastore.Host.IsGroupKeySetEntryPresent":               "an accessor of module state",
	"JointFabricAdministrator.Host.PeerAdministratorEndpoint":           "an accessor of module state",
	"JointFabricAdministrator.Host.VIDVerifiedFabric":                   "an accessor of module state",

	// Ports answered by the module's own TLS servers, read in a command.
	"PushAvStreamTransport.TLSEndpoints.ProvisionedEndpoint":  "answered by the module's TlsClientManagement server from its own state",
	"PushAvStreamTransport.TLSCertificates.RootCertificate":   "answered by the module's TlsCertificateManagement server from its own state",
	"PushAvStreamTransport.TLSCertificates.ClientCertificate": "answered by the module's TlsCertificateManagement server from its own state",

	// Port readers fixed at assembly (decision A8).
	"ThreadNetworkDirectory.ThreadNetworkStore.Capacity": "a constant read at construction and per command",
	"CommodityTariff.TimeSource.Now":                     "a clock read: no host I/O, no request behind it",
	"ClosureControl.Latcher.LatchControlModes":           "a constant read at construction",
}

// TestGeneratedSurfaceTakesAContext holds every generated server_gen.go to
// rule R of concept v15 §B: every Host and port method takes a
// context.Context first, every func-typed parameter — an observer, a
// handler, a veto — takes one first, and every typed-server method that
// changes module state or reaches a Source takes one first, outside
// ctxRuleExempt. A new port or host method without a context fails here,
// so the rule cannot erode.
func TestGeneratedSurfaceTakesAContext(t *testing.T) {
	t.Parallel()
	snap := testSnapshot(t)
	used := map[string]bool{}
	var bad []string
	for _, name := range committed {
		o, err := generate(snap, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		bad = append(bad, ctxViolations(t, name, o.Server, used)...)
	}
	for key := range ctxRuleExempt {
		if !used[key] {
			bad = append(bad, key+": exempt, but no generated method matches; remove it from ctxRuleExempt")
		}
	}
	slices.Sort(bad)
	if len(bad) > 0 {
		t.Errorf("%d generated signature(s) break rule R (concept v15 §B):\n  %s", len(bad), strings.Join(bad, "\n  "))
	}
}

// ctxViolations reads one cluster's server_gen.go.
func ctxViolations(t *testing.T, cluster string, src []byte, used map[string]bool) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), cluster+"/server_gen.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("%s: %v", cluster, err)
	}
	var bad []string
	exempt := func(key string) bool {
		_, rest, _ := strings.Cut(key, ".")
		for _, k := range []string{key, "*." + rest} {
			if _, ok := ctxRuleExempt[k]; ok {
				used[k] = true
				return true
			}
		}
		return false
	}
	check := func(key string, ft *ast.FuncType, wantCtx bool) {
		if wantCtx && !takesContext(ft) && !exempt(key) {
			bad = append(bad, key+": no context.Context first")
		}
		funcParams(ft, func(param string, pt *ast.FuncType) {
			if !takesContext(pt) && !exempt(key+"("+param+")") {
				bad = append(bad, fmt.Sprintf("%s: func parameter %s takes no context.Context first", key, param))
			}
		})
	}
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				switch typ := ts.Type.(type) {
				case *ast.InterfaceType:
					for _, m := range typ.Methods.List {
						ft, ok := m.Type.(*ast.FuncType)
						if !ok || len(m.Names) == 0 {
							continue // an embedded interface: a contract one, held by contract's own signatures
						}
						check(cluster+"."+ts.Name.Name+"."+m.Names[0].Name, ft, true)
					}
				case *ast.StructType:
					for _, field := range typ.Fields.List {
						ft, ok := field.Type.(*ast.FuncType)
						if !ok || len(field.Names) == 0 {
							continue
						}
						key := cluster + "." + ts.Name.Name + "." + field.Names[0].Name
						if !takesContext(ft) && !exempt(key) {
							bad = append(bad, key+": func field takes no context.Context first")
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Recv == nil || len(d.Recv.List) != 1 || !d.Name.IsExported() || recvName(d.Recv.List[0].Type) != "Server" {
				continue
			}
			key := cluster + ".Server." + d.Name.Name
			// A registration — every parameter a func — takes no context
			// itself: the func it registers does.
			check(key, d.Type, !registration(d.Type))
		}
	}
	return bad
}

// takesContext reports whether ft's first parameter is context.Context.
func takesContext(ft *ast.FuncType) bool {
	if ft.Params == nil || len(ft.Params.List) == 0 {
		return false
	}
	sel, ok := ft.Params.List[0].Type.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "context" && sel.Sel.Name == "Context"
}

// funcParams calls fn for every func-typed parameter of ft (not its
// results: an unsubscribe func() is the caller's to call).
func funcParams(ft *ast.FuncType, fn func(param string, pt *ast.FuncType)) {
	if ft.Params == nil {
		return
	}
	for i, p := range ft.Params.List {
		pt, ok := p.Type.(*ast.FuncType)
		if !ok {
			continue
		}
		name := fmt.Sprintf("#%d", i)
		if len(p.Names) > 0 {
			name = p.Names[0].Name
		}
		fn(name, pt)
	}
}

// registration reports whether every parameter of ft is a func.
func registration(ft *ast.FuncType) bool {
	if ft.Params == nil || len(ft.Params.List) == 0 {
		return false
	}
	for _, p := range ft.Params.List {
		if _, ok := p.Type.(*ast.FuncType); !ok {
			return false
		}
	}
	return true
}

func recvName(e ast.Expr) string {
	if star, ok := e.(*ast.StarExpr); ok {
		e = star.X
	}
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// TestCtxRuleReadsTheSignatures: the guard flags a port method, a func
// parameter, a func field and a typed-server method without a context,
// and lets a registration and a context-first signature pass.
func TestCtxRuleReadsTheSignatures(t *testing.T) {
	t.Parallel()
	src := []byte(`package p
type Port interface {
	Read() int
	Write(ctx context.Context, v int) error
	Watch(ctx context.Context, fn func(v int))
}
type Declare struct {
	OnWrite func(v int) error
	OnRead  func(ctx context.Context) int
}
func (s *Server) Set(p Patch) error { return nil }
func (s *Server) Get(ctx context.Context) State { return State{} }
func (s *Server) OnChanged(fn func(ctx context.Context, st State)) (unsubscribe func()) { return nil }
`)
	got := ctxViolations(t, "X", src, map[string]bool{})
	want := []string{
		"X.Port.Read: no context.Context first",
		"X.Port.Watch: func parameter fn takes no context.Context first",
		"X.Declare.OnWrite: func field takes no context.Context first",
		"X.Server.Set: no context.Context first",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("violations %q, want %q", got, want)
	}
}
