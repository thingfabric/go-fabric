// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import "time"

// CommandRecord is the body of a [KindCommand] report, recorded on the device
// side: the Invokes and Writes one endpoint received, each with its
// status and the layer that created it, the handler's run, the payload's
// summary and whether the target attribute took the implied value
// (notes/reads/2026-12-14-fact-composition-command-report.md §B, §E.4).
type CommandRecord struct {
	// Trigger is why the report was cut: [TriggerOnDemand] or
	// [TriggerHostFailure].
	Trigger  string `json:"trigger"`
	Endpoint uint16 `json:"endpoint"`
	// Since is the start of the window the host asked about (the time a
	// user acted); zero for the whole record.
	Since time.Time `json:"since,omitzero"`
	// Reachable is the endpoint's BridgedDeviceBasicInformation Reachable
	// at the cut, nil for an endpoint without one.
	Reachable *bool `json:"reachable,omitempty"`
	// BudgetMS is the controller's likely wait for an answer, in
	// milliseconds: the MRP round trip — the ack leg at the idle interval
	// this node advertises, the receipt leg at the active interval the
	// controller stated — plus the 2 s processing allowance (chip's
	// formula, src/transport/Session.cpp:68-79 at 043d5633). It is the
	// longest wait chip's formula gives that controller; a caller's own
	// timeout is not visible here, so a slower handler was likely a
	// timeout at the controller. With entries of several sessions, the
	// largest.
	BudgetMS int64 `json:"budget_ms"`
	// Entries are the endpoint's requests, oldest first: a bounded ring
	// ([Report].Truncated names what it dropped).
	Entries []CommandEntry `json:"entries,omitempty"`
}

// The triggers of a command report besides [TriggerOnDemand].
const (
	// TriggerHostFailure: the host refused or failed a request, or its
	// answer came after the controller's budget.
	TriggerHostFailure = "host-failure"
)

// The status origins of [CommandEntry] (fact note §B.1): the layer that
// created the status. Matter refused = acl, path, timed, validation,
// message; the device's own logic = server; the host = host.
const (
	OriginACL        = "acl"
	OriginPath       = "path"
	OriginTimed      = "timed"
	OriginMessage    = "message"
	OriginValidation = "validation"
	OriginServer     = "server"
	OriginHost       = "host"
)

// The verdicts of [CommandEntry].Applied (fact note §E.4).
const (
	// AppliedYes: the target attribute took the implied value within the
	// window.
	AppliedYes = "applied"
	// AppliedNo: the target attribute kept its value before.
	AppliedNo = "not-applied"
	// AppliedReverted: the target attribute changed after the answer and
	// came back to its value before within the window.
	AppliedReverted = "reverted"
	// AppliedPending: the window has not ended.
	AppliedPending = "pending"
	// AppliedSuperseded: a newer request targeted the attribute before it
	// changed; that request's entry carries the verdict.
	AppliedSuperseded = "superseded"
)

// CommandEntry is one Invoke command or written attribute of the ring.
// Op is "invoke" or "write"; a request the interaction refused as a whole
// (a timed mismatch, a malformed batch) is "invoke" or "write" with
// Whole set and no element.
type CommandEntry struct {
	At          time.Time `json:"at"`
	Op          string    `json:"op"`
	Whole       bool      `json:"whole,omitempty"`
	Cluster     uint32    `json:"cluster,omitempty"`
	Element     uint32    `json:"element,omitempty"`
	Name        string    `json:"name,omitempty"`
	FabricIndex uint8     `json:"fabric_index,omitempty"`
	// Subject is the requester's node id (16 hex digits); the public
	// variant hashes it.
	Subject string `json:"subject,omitempty"`
	Timed   bool   `json:"timed,omitempty"`
	// Status and ClusterStatus are the answer; Origin the layer that
	// created a status other than Success.
	Status        uint8  `json:"status"`
	ClusterStatus *uint8 `json:"cluster_status,omitempty"`
	Origin        string `json:"origin,omitempty"`
	// HostError marks a host's error of no status type, answered FAILURE.
	HostError bool `json:"host_error,omitempty"`
	// HandlerMS is how long the cluster server and the host port behind it
	// ran; LateByMS how late a timed action came after its window.
	HandlerMS int64 `json:"handler_ms,omitempty"`
	LateByMS  int64 `json:"late_by_ms,omitempty"`
	// Reachable is the endpoint's Reachable when the request came, nil
	// when unknown.
	Reachable *bool `json:"reachable,omitempty"`
	// Request and Response are the payloads' summaries.
	Request  *PayloadSummary `json:"request,omitempty"`
	Response *PayloadSummary `json:"response,omitempty"`
	// Target is the attribute the element implies and what became of it.
	Target *CommandTarget `json:"target,omitempty"`
	// Text is the host's or the server's error text; the public variant
	// drops it.
	Text string `json:"text,omitempty"`
}

// PayloadSummary is a payload as a report keeps it: field names, the
// encoded size, a hash of the value — keyed per recorder and hashed
// again per report in the public variant — and, in the full variant
// only, the value. A field the model marks secret (matter.js isSecret)
// is in neither variant: Value holds the placeholder "(redacted)" where
// it was, and the hash is of the redacted form.
type PayloadSummary struct {
	Fields []string `json:"fields,omitempty"`
	Size   int      `json:"size"`
	Hash   string   `json:"hash,omitempty"`
	Value  string   `json:"value,omitempty"`
}

// CommandTarget is the attribute an element implies: its value before,
// the value the element implies and the value at the window's end, with
// the verdict. The public variant hashes the values.
type CommandTarget struct {
	Cluster   uint32 `json:"cluster"`
	Attribute uint32 `json:"attribute"`
	Before    string `json:"before,omitempty"`
	Expect    string `json:"expect,omitempty"`
	After     string `json:"after,omitempty"`
	// Changed reports that the attribute left its value before at some
	// point of the window.
	Changed  bool   `json:"changed,omitempty"`
	Applied  string `json:"applied,omitempty"`
	WindowMS int64  `json:"window_ms,omitempty"`
}
