// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package archcheck holds the module's layering as a test.
//
// ADR 0026 principle 1 orders the module's packages into layers, bottom up
// (foundation, transport, security and storage, model and protocol, servers,
// endpoints, roles, facade, support), and allows a package to import only its
// own layer or a lower one. Principle 11 makes that a guard rather than a
// review habit: [TestLayering] loads every package of the module, reduces each
// non-test import to a module-relative path, assigns both ends to a layer from
// layers.json and fails on every edge that points up and is not a listed
// exception. It also fails on a package no layer names, on an exception that
// no longer occurs, and on a rule file that is malformed. It runs under
// "go test ./..." and as "make archcheck".
//
// # Reading a failure
//
// A violation is one line, "from -> to (layer A -> layer B)": package from
// imports package to, and to sits in a higher layer. Either the import is
// wrong (move the code it needs down, or inject it, ADR 0026 principle 12) or
// the package sits in the wrong layer (see below). A "stale exception" line
// means the edge it excuses is gone; delete the exception. An "unassigned
// package" line means a new package needs a place in layers.json.
//
// # The rule file
//
// layers.json lists the layers lowest first. A pattern "x" names the package x;
// "x/..." names x and everything below it. A package belongs to the layer of
// the most specific pattern that matches it (the longest base path, an exact
// name before a "/..." pattern of the same base; the module root is "."), whatever the order of the
// file, so "cluster/spec/..." in model-and-protocol beats "cluster/..." in
// servers, and the exact "cluster" (shared machinery, model-and-protocol)
// beats the "cluster/..." pattern of the servers layer. Patterns that match nothing are not an error: a layer may name a
// package that is yet to come. The nested modules (ble/bluez, ble/esphome,
// wifi/wpasupplicant, examples/ble-wifi-light) are loaded from their own
// directories and held to the same layers: they are released on their own,
// and the root's ./... does not reach them.
//
// # Forbidden imports
//
// The layer order cannot state that two packages of the same layer, or a
// higher layer and a lower one, must not meet. The "forbidden" list of
// layers.json can: each rule names from-patterns, to-patterns and a reason,
// and TestLayering fails on every package a to-pattern matches that a package
// a from-pattern matches depends on through non-test imports, whatever their
// layers — directly, "forbidden import: from -> to (reason)", or through a
// chain of other packages, "forbidden import: from -> to via a -> b (reason)"
// with the shortest chain (a seam between the two does not hide the
// dependency). A rule's "except" list names the packages a from-pattern
// matches that it still does not hold, each exact and with its own reason; an
// exception whose package no longer depends on what the rule forbids is
// reported as "stale forbidden exception". The first rule holds ADR 0020
// decision 1: bridge, node, device and endpoint and every package below them
// do not depend on controller/..., with one exception, the test support
// bridge/bridgetest; TestADR0020SiblingRuleIsInTheRules fails when the rule is
// taken out of the file, narrowed, or given another exception. A forbidden
// import is fixed by moving the code both sides need to a role-neutral
// package, as the ledger client moved from controller/dcl to dcl.
//
// # Only rules
//
// A layer bounds a package from above; it cannot say that a package imports
// next to nothing. The "only" list of layers.json can: each rule names an
// exact package, the repository packages it may import ("may", empty for a
// leaf) and a reason, and TestLayering fails on every other repository
// import of it, "only: from -> to, but from may import only [...]". The
// standard library is not judged. Two rules stand: datatype, the Matter
// identifier types, is a leaf, and contract imports datatype and nothing
// else from the repository, so a host that implements the port contracts
// gains no other dependency.
//
// # Aliases and facade signatures
//
// ADR 0025 principle 3 — every type in a facade signature belongs to the
// facade — is two tests over the "aliases" and "facade_signatures" entries
// of layers.json. [TestAliasesOnlyInFacadePackages] reads every non-test
// file of the repository, nested modules and every build tag included, and
// fails on an exported type alias whose right-hand side names another
// package's type outside the packages "allowed" lists (node, controller,
// device, controller/client), "alias outside the facade: pkg.Name = target
// (file:line)". Such an alias is a second name for a type; outside a role's
// facade a type has one, the declaring package's.
// [TestFacadeSignaturesNameNoLowerType] type-checks the "packages" (node,
// controller) and fails on every exported function, method, field, variable
// or constant whose type names a type that is not the package's own, the
// standard library's or of a "vocabulary" package, "facade signature names a
// lower type: pkg.Where names lower.Type". The fix is an alias in the facade
// package, documented with the type it names, and the signature spelled with
// it; the alias is how the facade owns the type. Fields and methods another
// package declares (an embedded interface's methods, the fields of a lower
// struct a facade type is defined over) are that package's signatures and
// are not judged, as an alias's target is not. Both entries take an "except"
// list, each item exact and with a reason, and report an exception that no
// longer matches as stale.
//
// # Value re-exports
//
// The same one-name rule for values is the "value_reexports" entry (#722).
// [TestValueReexportsOnlyInFacadePackages] reads every non-test file under
// every load configuration, nested modules included, and fails on an
// exported constant or variable whose value is only another repository
// package's exported name ("Name = pkg.Name") outside the packages
// "allowed" lists (node, controller, controller/client, where ADR 0025
// principle 7 lets a host compare a sentinel with errors.Is without
// importing a lower package), "value re-export outside the facade:
// pkg.Name = target (file:line)". The fix is the declaring package's name
// at every caller. A value of the standard library (time.Second) is a
// value, not a second name, and is not judged; the "except" list names
// the re-exports that stay, each with its reason, and reports a stale one.
//
// # Vendors' ids
//
// The "vendor_ids" entry is ADR 0026 principle 13: knowledge about a vendor's
// products is the host's. [TestNoVendorsProducts] reads the non-test files of
// every package, nested modules included, under every load configuration, and
// fails on a constant of a datatype identifier type whose vendor prefix is a
// vendor's (a cluster, attribute, command or event id), and on a constant
// datatype.VendorID, or one a vendor id is compared with, outside the packages
// "except" lists. The prefix of an element's id counts as a vendor's id where
// it is compared: after a shift by 16, under a mask or from spec.VendorPrefix.
// The standard's ids and the vendor ids for tests (0xFFF1 to 0xFFF4) name no
// vendor. It reads types, so an id that was put into a variable or a table of
// a plain type, or a product known by its name, is not found; the review is
// for those.
//
// # Changing the rules
//
// An exception needs a reason and is added only in the commit that explains
// it; otherwise the list may only shrink. Moving a package between layers is
// an edit of layers.json with the reason in the commit message; the move is a
// claim about the architecture, so it is reviewed as one.
package archcheck
