// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package diagreport

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"thingfabric.dev/go-fabric/datatype"
)

// SchemaID names the report's format and its version. A reader that finds
// another value does not read the report as this one.
const SchemaID = "go-fabric.diagreport/v1"

// Kind is the operation a report records. Each kind brings its own body
// on [Report] and its own [Classifier]; the frame — head, environment,
// steps, messages, log capture, diagnosis, variants, retention — is the
// same for every kind. Further kinds are planned (reachability,
// composition, command, ota, camera, startup); a kind is added as a
// constant, a body field and a classifier, which breaks no reader.
type Kind string

// The kinds this release records.
const (
	// KindPairing is one pairing attempt ([Report].Pairing).
	KindPairing Kind = "pairing"
	// KindReachability is one peer's reachability record
	// ([Report].Reachability): on the device side a fabric, on the
	// controller a commissioned node.
	KindReachability Kind = "reachability"
	// KindComposition is the device side's record of its composition
	// changes and their delivery ([Report].Composition).
	KindComposition Kind = "composition"
	// KindCommand is the device side's record of the Invokes and Writes
	// one endpoint received ([Report].Command).
	KindCommand Kind = "command"
	// KindOTA is one software update attempt ([Report].OTA), on the side
	// this module played: provider or requestor.
	KindOTA Kind = "ota"
	// KindCamera is one camera stream session the controller opened
	// ([Report].Camera).
	KindCamera Kind = "camera"
	// KindStartup is one start of a node or a controller, or a self-test
	// of a running one ([Report].Startup).
	KindStartup Kind = "startup"
)

// Role is the side a report was recorded on.
type Role string

// The roles.
const (
	// RoleController is a controller; in a pairing, the commissioner.
	RoleController Role = "controller"
	// RoleDevice is a node a controller talks to; in a pairing, the
	// commissionee.
	RoleDevice Role = "device"
)

// Outcome is how an attempt ended.
type Outcome string

// The outcomes.
const (
	OutcomeSucceeded Outcome = "succeeded"
	OutcomeFailed    Outcome = "failed"
	OutcomeCancelled Outcome = "cancelled"
)

// Variant is a rendering of a report.
type Variant string

// The variants.
const (
	// Full is the report as recorded: no secret, but every identifier.
	// It stays with the host or goes to an assistant the user trusts.
	Full Variant = "full"
	// Public is the report with every identifier replaced: fit for a public
	// issue.
	Public Variant = "public"
)

// Report is one recorded operation of a [Kind]. A report a recorder
// returns is a copy: the caller may keep and change it.
type Report struct {
	// Schema is [SchemaID].
	Schema string `json:"schema" public:"keep"`
	// Kind is the operation; the body of that kind is set, the others
	// are nil.
	Kind Kind `json:"kind" public:"keep"`
	// Variant is the rendering this value is: [Full] as recorded,
	// [Public] after [Report.Public].
	Variant Variant `json:"variant" public:"keep"`
	// ID identifies the report; [Error].ReportID names it.
	ID      string    `json:"id" public:"keep"`
	Role    Role      `json:"role" public:"keep"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Outcome Outcome   `json:"outcome" public:"keep"`
	// Error is the text of the error the operation returned, "" on success.
	Error string `json:"error,omitempty" public:"text"`
	// Failure is the typed data of that error, nil on success.
	Failure *StepError `json:"failure,omitempty"`
	// Module is the software that recorded the report.
	Module Module `json:"module"`
	// Environment is the host the operation ran on.
	Environment Environment `json:"environment"`
	// Pairing is the body of a [KindPairing] report the controller
	// recorded.
	Pairing *Pairing `json:"pairing,omitempty"`
	// Commissionee is the body of a [KindPairing] report the device side
	// recorded ([RoleDevice]).
	Commissionee *Commissionee `json:"commissionee,omitempty"`
	// Reachability is the body of a [KindReachability] report.
	Reachability *Reachability `json:"reachability,omitempty"`
	// Composition is the body of a [KindComposition] report.
	Composition *Composition `json:"composition,omitempty"`
	// Command is the body of a [KindCommand] report.
	Command *CommandRecord `json:"command,omitempty"`
	// OTA is the body of a [KindOTA] report.
	OTA *OTARecord `json:"ota,omitempty"`
	// Camera is the body of a [KindCamera] report.
	Camera *CameraSession `json:"camera,omitempty"`
	// Startup is the body of a [KindStartup] report.
	Startup *Startup `json:"startup,omitempty"`
	// Steps are the operation's timeline: its steps in the order they
	// started.
	Steps []Step `json:"steps"`
	// Messages are the attempt's messages at header level, in the order
	// they were sent or received. A compact report has none.
	Messages []Message `json:"messages,omitempty"`
	// Log is the attempt's log capture. A compact report has none.
	Log []LogRecord `json:"log,omitempty"`
	// Diagnosis is [Classify] of the report.
	Diagnosis Diagnosis `json:"diagnosis"`
	// Findings are the results of active probes the operation ran
	// (multicast loopback, the own DNS-SD record, port binding, clock,
	// DCL), each with its own code and steps beside the Diagnosis. A
	// [KindReachability] report carries its probes here.
	Findings []Finding `json:"findings,omitempty"`
	// Fabrics are the fabrics the report concerns, each mapped to its
	// ecosystem by vendor id, so a step can name the ecosystem. What an
	// ecosystem decides internally is not visible to the module; a report
	// says so rather than guess (see [Fabric]).
	Fabrics []Fabric `json:"fabrics,omitempty"`
	// Sections are what the host added ([SectionSource]): its own view of
	// the operation, structured and redacted by the host; the public
	// rendering redacts them again.
	Sections []Section `json:"sections,omitempty"`
	// Compact reports that Messages and Log were dropped: a successful
	// attempt is kept that way.
	Compact bool `json:"compact,omitempty"`
	// Truncated names each section the size cap shortened.
	Truncated []Truncation `json:"truncated,omitempty"`
	// Salt keys the hashes of [Report.Public]: one random value per
	// report, so a hash is stable within the report and unrelated across
	// reports, and a public variant rendered later from the stored full
	// report carries the same hashes. The public rendering omits it. The
	// full variant carries it: whoever holds a full report can link the
	// public variant's hashes back to its values — which the full report
	// shows anyway. The full variant is for the host, its operator and an
	// assistant they trust; what is shared further is the public one.
	Salt []byte `json:"salt,omitempty" public:"drop"`
}

// Module is the software that recorded a report.
type Module struct {
	// Version is the go-fabric module version, "(devel)" in a build that
	// does not know it.
	Version   string `json:"version" public:"keep"`
	GoVersion string `json:"go_version" public:"keep"`
	OS        string `json:"os" public:"keep"`
	Arch      string `json:"arch" public:"keep"`
}

// Pairing is the body of a pairing report: what the attempt was asked to
// do and how it searched for the device.
type Pairing struct {
	Input     Input     `json:"input"`
	Discovery Discovery `json:"discovery"`
}

// Input is what a pairing attempt was asked to do. The passcode and the raw
// onboarding payload (QR string, manual code) are never recorded: they
// are the passcode.
type Input struct {
	// Entry is what the attempt was given on the commissioner: "pair" for
	// an onboarding code (controller.ByCode), "pair-passcode" for an
	// identifier and a passcode (controller.ByPasscode), "pair-discovered"
	// for a device a discovery had found (controller.Discovered).
	Entry string `json:"entry" public:"keep"`
	// CodeKind is "qr" or "manual" for an onboarding code, "" without.
	CodeKind string `json:"code_kind,omitempty" public:"keep"`
	// Identifier is what an attempt by identifier and passcode selected the
	// device by: "instance", "long-discriminator", "short-discriminator",
	// "vendor" (with a ProductID, vendor and product), "product",
	// "device-type" or "any"; "" for another entry. Its values are in the
	// fields below.
	Identifier string `json:"identifier,omitempty" public:"keep"`
	// Instance is the DNS-SD instance name an identifier selected by; the
	// public variant hashes it, as a candidate's.
	Instance string `json:"instance,omitempty" public:"instance"`
	// DeviceType is the device type an identifier selected by.
	DeviceType *uint32 `json:"device_type,omitempty" public:"keep"`
	// Discriminator is the discriminator of the code or the identifier (4
	// bits for a manual code or a short discriminator, ShortDiscriminator
	// then true) or the discovered device's; nil in the public variant (a
	// 12-bit value a hash would not hide).
	Discriminator      *uint16 `json:"discriminator,omitempty" public:"drop"`
	ShortDiscriminator bool    `json:"short_discriminator,omitempty"`
	// VendorID and ProductID are the code's or the identifier's, nil when it
	// names none.
	VendorID  *uint16 `json:"vendor_id,omitempty" public:"keep"`
	ProductID *uint16 `json:"product_id,omitempty" public:"keep"`
	// Capabilities is a QR code's discovery capabilities bit map.
	Capabilities *uint8 `json:"capabilities,omitempty" public:"keep"`
	// Transport is how the device was to be reached: "search" (DNS-SD,
	// and BLE when BLE is true), "address" or "discovered".
	Transport string `json:"transport" public:"keep"`
	// BLE reports that the search included BLE.
	BLE bool `json:"ble,omitempty"`
	// Network is the network the commissioning provisions: "wifi",
	// "thread" or "none".
	Network string `json:"network" public:"keep"`
	// WiFiSSID is the Wi-Fi network's name (never its credentials).
	WiFiSSID string `json:"wifi_ssid,omitempty" public:"ssid"`
	// ThreadChannel, ThreadActiveTimestamp, ThreadNetworkName and
	// ThreadExtPANID (hex) are the only fields of the Thread dataset a
	// report keeps: an allow-list, so the network key and the PSKc stay
	// out. The public variant hashes the name and the Extended PAN ID,
	// as it does the Wi-Fi SSID, and with them every text that names them.
	ThreadChannel         *uint16 `json:"thread_channel,omitempty" public:"keep"`
	ThreadActiveTimestamp *uint64 `json:"thread_active_timestamp,omitempty" public:"keep"`
	ThreadNetworkName     string  `json:"thread_network_name,omitempty" public:"net"`
	ThreadExtPANID        string  `json:"thread_ext_pan_id,omitempty" public:"net"`
	// SearchTimeoutMS and CommissionTimeoutMS are the attempt's bounds in
	// milliseconds, 0 for none.
	SearchTimeoutMS     int64 `json:"search_timeout_ms,omitempty" public:"keep"`
	CommissionTimeoutMS int64 `json:"commission_timeout_ms,omitempty" public:"keep"`
}

// Environment is the host an attempt ran on.
type Environment struct {
	// Interfaces are the host's network interfaces.
	Interfaces []Interface `json:"interfaces,omitempty"`
	// IPv6 reports an interface that is up, not loopback, multicast
	// capable and holds an IPv6 address — what Matter over IP needs.
	IPv6 bool `json:"ipv6"`
	// Multicast reports an interface that is up, not loopback and
	// multicast capable.
	Multicast bool `json:"multicast"`
	// MDNS names the DNS-SD stack the attempt used, "" for none.
	MDNS string `json:"mdns,omitempty" public:"keep"`
	// BLE reports that a BLE central was configured for the attempt.
	BLE bool `json:"ble"`
	// Clock is the time source: "system" or "injected".
	Clock string `json:"clock,omitempty" public:"keep"`
	// Hostname is the host's name; the public rendering drops it.
	Hostname string `json:"hostname,omitempty" public:"hostname"`
	// Error is why the interfaces could not be listed, "" when they were.
	Error string `json:"error,omitempty" public:"text"`
}

// Interface is one network interface of the host.
type Interface struct {
	Name      string    `json:"name" public:"iface"`
	MAC       string    `json:"mac,omitempty" public:"mac"`
	Up        bool      `json:"up"`
	Loopback  bool      `json:"loopback,omitempty"`
	Multicast bool      `json:"multicast"`
	Addresses []Address `json:"addresses,omitempty"`
}

// AddressClass is the kind of an IP address, kept in the public rendering
// where the address itself is replaced.
type AddressClass string

// The address classes.
const (
	ClassLinkLocal     AddressClass = "link-local"
	ClassULA           AddressClass = "ula"
	ClassGlobal        AddressClass = "global"
	ClassLoopback      AddressClass = "loopback"
	ClassIPv4          AddressClass = "ipv4"
	ClassIPv4LinkLocal AddressClass = "ipv4-link-local"
	ClassIPv4Private   AddressClass = "ipv4-private"
	ClassMulticast     AddressClass = "multicast"
	ClassOther         AddressClass = "other"
)

// Address is an IP address with its class, and the port when it has one.
type Address struct {
	IP    string       `json:"ip" public:"ip"`
	Port  uint16       `json:"port,omitempty" public:"keep"`
	Class AddressClass `json:"class" public:"keep"`
}

// Discovery is the search for the device.
type Discovery struct {
	// Searched reports that the attempt searched; false when it was given
	// the device's addresses.
	Searched bool `json:"searched"`
	// DurationMS is the search's duration in milliseconds.
	DurationMS int64 `json:"duration_ms,omitempty" public:"keep"`
	// Winner is the transport of the candidate that won PASE, "" when none
	// did.
	Winner string `json:"winner,omitempty" public:"keep"`
	// Candidates are the devices the attempt tried, in the order found.
	Candidates []Candidate `json:"candidates,omitempty"`
}

// Candidate is one device an attempt tried.
type Candidate struct {
	At time.Time `json:"at"`
	// Transport is "ip" or "ble".
	Transport string `json:"transport" public:"keep"`
	// Instance is the DNS-SD instance name (or the BLE peripheral's id).
	Instance string `json:"instance,omitempty" public:"instance"`
	// Hostname is the SRV target.
	Hostname  string    `json:"hostname,omitempty" public:"host"`
	Addresses []Address `json:"addresses,omitempty"`
	// Discriminator is the advertised long discriminator; nil in the public
	// variant, as [Advertisement].Discriminator.
	Discriminator *uint16 `json:"discriminator,omitempty" public:"drop"`
	// CommissioningMode is the TXT record's CM: 0 not in commissioning
	// mode, 1 after a power cycle, 2 a window an administrator opened.
	CommissioningMode *uint8 `json:"commissioning_mode,omitempty" public:"keep"`
	// TXT are the TXT record's further keys; the public rendering removes
	// DN (a user-chosen name), RI (a rotating tracking identifier) and PI (a
	// pairing instruction).
	TXT map[string]string `json:"txt,omitempty" public:"txt"`
	// Result is "won", "failed" or "abandoned" (another candidate won),
	// "" while it ran.
	Result string `json:"result,omitempty" public:"keep"`
	// Error is the typed error of a failed candidate.
	Error *StepError `json:"error,omitempty"`
}

// StepResult is how a step ended.
type StepResult string

// The step results.
const (
	StepRunning   StepResult = "running"
	StepSucceeded StepResult = "succeeded"
	StepFailed    StepResult = "failed"
	StepSkipped   StepResult = "skipped"
)

// Step is one step of an operation's timeline. A pairing on the
// controller has matter.js's commissioning steps by name and number plus
// the module's Discovery 2.1, PASE 2.2 and Subscribe 21.1.
type Step struct {
	Number     uint8      `json:"number" public:"keep"`
	Sub        uint8      `json:"sub" public:"keep"`
	Name       string     `json:"name" public:"keep"`
	Start      time.Time  `json:"start"`
	DurationMS int64      `json:"duration_ms" public:"keep"`
	Result     StepResult `json:"result" public:"keep"`
	// Error is the typed error of a failed step.
	Error *StepError `json:"error,omitempty"`
	// Data is what the step's responses said beside an error.
	Data *StepData `json:"data,omitempty"`
}

// ErrorKind is a class an error matched: the commissioner's sentinel
// errors and the transport's classes, by a stable name.
type ErrorKind string

// The error kinds.
const (
	KindCancelled             ErrorKind = "cancelled"
	KindDeadlineExceeded      ErrorKind = "deadline-exceeded"
	KindNoDevice              ErrorKind = "no-device"
	KindPasscodeMismatch      ErrorKind = "passcode-mismatch" //nolint:gosec // G101: an error class's name, no credential
	KindPASEUnreachable       ErrorKind = "pase-unreachable"
	KindUnexpectedData        ErrorKind = "unexpected-data"
	KindPeerUnresponsive      ErrorKind = "peer-unresponsive"
	KindTransient             ErrorKind = "transient"
	KindNetwork               ErrorKind = "network"
	KindCommissioningTimeout  ErrorKind = "commissioning-timeout"
	KindFabricTableFull       ErrorKind = "fabric-table-full"
	KindAlreadyOnFabric       ErrorKind = "already-on-fabric"
	KindFabricLabelConflict   ErrorKind = "fabric-label-conflict"
	KindNodeIDConflict        ErrorKind = "node-id-conflict"
	KindOperativeConnection   ErrorKind = "operative-connection-failed"
	KindAttestationRejected   ErrorKind = "attestation-rejected"
	KindWiFiSetupFailed       ErrorKind = "wifi-setup-failed"
	KindThreadSetupFailed     ErrorKind = "thread-setup-failed"
	KindNetworkNotConfigured  ErrorKind = "network-not-configured"
	KindTermsRequired         ErrorKind = "terms-required"
	KindGeneralCommissioning  ErrorKind = "general-commissioning"
	KindCommissioning         ErrorKind = "commissioning"
	KindIMStatus              ErrorKind = "im-status"
	KindSecureChannelStatus   ErrorKind = "secure-channel-status"
	KindConfiguration         ErrorKind = "configuration"
	KindNotPersisted          ErrorKind = "not-persisted"
	KindStoreRefused          ErrorKind = "store-refused"
	KindHostTransportMissing  ErrorKind = "host-transport-missing"
	KindAttestationValidation ErrorKind = "attestation-validation"
)

// StepError is an error with the typed data it carried — the shape of
// chip's CompletionStatus (failed stage, attestation result, commissioning
// error, network status and error value, NOC status, debug texts).
type StepError struct {
	// Text is the error's text, secrets removed.
	Text string `json:"text" public:"text"`
	// Kinds are the classes the error matched.
	Kinds []ErrorKind `json:"kinds,omitempty" public:"keep"`
	// SecureChannel is a StatusReport the peer answered with.
	SecureChannel *StatusReport `json:"secure_channel,omitempty"`
	// IMStatus and ClusterStatus are an Interaction Model status.
	IMStatus      *uint8 `json:"im_status,omitempty" public:"keep"`
	ClusterStatus *uint8 `json:"cluster_status,omitempty" public:"keep"`
	// GeneralCommissioning is a GeneralCommissioning command's ErrorCode.
	GeneralCommissioning *GeneralCommissioningResult `json:"general_commissioning,omitempty"`
	// TermsVersion is the device's TCMinRequiredVersion when it requires
	// terms the attempt did not acknowledge.
	TermsVersion *uint16 `json:"terms_version,omitempty" public:"keep"`
	// Attestation is the attestation check that failed hard.
	Attestation *AttestationFinding `json:"attestation,omitempty"`
}

// Has reports whether e matched k; false for a nil e.
func (e *StepError) Has(k ErrorKind) bool {
	if e == nil {
		return false
	}
	for _, have := range e.Kinds {
		if have == k {
			return true
		}
	}
	return false
}

// StatusReport is a Secure Channel StatusReport: the general code, the
// protocol id (vendor in the upper half) and the protocol code. Its body
// beyond these is never recorded.
type StatusReport struct {
	General    uint16 `json:"general" public:"keep"`
	ProtocolID uint32 `json:"protocol_id" public:"keep"`
	Code       uint16 `json:"code" public:"keep"`
}

// GeneralCommissioningResult is a GeneralCommissioning command's answer.
type GeneralCommissioningResult struct {
	// Command is "armFailSafe", "setRegulatoryConfig",
	// "setTCAcknowledgements" or "commissioningComplete".
	Command   string `json:"command" public:"keep"`
	Code      uint8  `json:"code" public:"keep"`
	DebugText string `json:"debug_text,omitempty" public:"text"`
}

// StepData is what a step's responses said.
type StepData struct {
	// NetworkingStatus, NetworkErrorValue and NetworkDebugText are a
	// NetworkCommissioning response's (NetworkConfigResponse,
	// ConnectNetworkResponse).
	NetworkingStatus  *uint8 `json:"networking_status,omitempty" public:"keep"`
	NetworkErrorValue *int32 `json:"network_error_value,omitempty" public:"keep"`
	NetworkDebugText  string `json:"network_debug_text,omitempty" public:"text"`
	// NetworkCommand names the response: "addOrUpdateWiFiNetwork",
	// "addOrUpdateThreadNetwork", "connectNetwork".
	NetworkCommand string `json:"network_command,omitempty" public:"keep"`
	// ScanResults is the number of networks a ScanNetworks found and
	// ScanMatched whether the wanted one was among them; ScanStatus the
	// scan's NetworkingStatus. A missing network is a hint, not a verdict.
	ScanStatus  *uint8 `json:"scan_status,omitempty" public:"keep"`
	ScanResults *int   `json:"scan_results,omitempty" public:"keep"`
	ScanMatched *bool  `json:"scan_matched,omitempty"`
	// DatasetChannel, ScanExtPANIDMatched and ScanChannels compare a
	// Thread scan with the dataset to be provisioned: the dataset's
	// channel, whether a scan result carries the dataset's Extended PAN
	// ID, and the channels those results are on. ScanMatched compares the
	// network name only. The dataset's network found on another channel
	// is a stale dataset (a hint, not a verdict).
	DatasetChannel      *uint16  `json:"dataset_channel,omitempty" public:"keep"`
	ScanExtPANIDMatched *bool    `json:"scan_ext_pan_id_matched,omitempty"`
	ScanChannels        []uint16 `json:"scan_channels,omitempty" public:"keep"`
	// NOCCommand and NOCStatus are an OperationalCredentials response's
	// command and StatusCode.
	NOCCommand string `json:"noc_command,omitempty" public:"keep"`
	NOCStatus  *uint8 `json:"noc_status,omitempty" public:"keep"`
	// CommissionedFabrics and SupportedFabrics are the device's counts the
	// fabric check read.
	CommissionedFabrics *uint8 `json:"commissioned_fabrics,omitempty" public:"keep"`
	SupportedFabrics    *uint8 `json:"supported_fabrics,omitempty" public:"keep"`
	// Attestation is the attestation step's verdict.
	Attestation *Attestation `json:"attestation,omitempty"`
	// ReconnectProbe is the device's network state the operational
	// reconnect read over the commissioning session.
	ReconnectProbe string `json:"reconnect_probe,omitempty" public:"text"`
	// Reconnect is the same state as data.
	Reconnect *ReconnectState `json:"reconnect,omitempty"`
}

// ReconnectState is the device's network state the operational reconnect's
// probe read last; a field without a value was not in the device's report.
type ReconnectState struct {
	// ThreadRole is ThreadNetworkDiagnostics RoutingRole by its enum name
	// ("Leader", "Router", …).
	ThreadRole    string  `json:"thread_role,omitempty" public:"keep"`
	ThreadChannel *uint16 `json:"thread_channel,omitempty" public:"keep"`
	// Connected is whether a network of the root's NetworkCommissioning
	// is connected.
	Connected *bool `json:"connected,omitempty"`
	// RoutableAddresses counts the operational interfaces' addresses the
	// connection can use (on Thread: off-mesh-routable), nil when the
	// interfaces were not read; MeshLocalAddresses the Thread mesh-local
	// ones left out.
	RoutableAddresses  *int `json:"routable_addresses,omitempty" public:"keep"`
	MeshLocalAddresses int  `json:"mesh_local_addresses,omitempty" public:"keep"`
}

// Attestation is the attestation step's verdict.
type Attestation struct {
	// Findings are the validator's findings, the hard failure last.
	Findings []AttestationFinding `json:"findings,omitempty"`
	// TestPAA and TestCDSigner report a chain ending in a test root and a
	// declaration the test signer signed.
	TestPAA      bool `json:"test_paa,omitempty"`
	TestCDSigner bool `json:"test_cd_signer,omitempty"`
	// Accepted reports that the policy accepted the findings.
	Accepted bool `json:"accepted,omitempty"`
	// DAC and PAI are the device's certificates.
	DAC *Certificate `json:"dac,omitempty"`
	PAI *Certificate `json:"pai,omitempty"`
}

// AttestationFinding is one attestation finding: its level ("error", "warning",
// "info"), its check (matter.js DeviceAttestationCheck names) and message.
type AttestationFinding struct {
	Level   string `json:"level" public:"keep"`
	Check   string `json:"check" public:"keep"`
	Message string `json:"message,omitempty" public:"text"`
}

// Certificate identifies an attestation certificate. The public rendering
// replaces Subject, Serial and KeyID and keeps VendorID and ProductID.
type Certificate struct {
	Subject   string  `json:"subject,omitempty" public:"subject"`
	Serial    string  `json:"serial,omitempty" public:"serial"`
	KeyID     string  `json:"key_id,omitempty" public:"key-id"`
	VendorID  *uint16 `json:"vendor_id,omitempty" public:"keep"`
	ProductID *uint16 `json:"product_id,omitempty" public:"keep"`
}

// Direction is a message's direction.
type Direction string

// The directions.
const (
	Outbound Direction = "out"
	Inbound  Direction = "in"
)

// SessionKind is the kind of session a message travelled on.
type SessionKind string

// The session kinds.
const (
	SessionUnsecured SessionKind = "unsecured"
	SessionPASE      SessionKind = "pase"
	SessionCASE      SessionKind = "case"
)

// Message is one message of an attempt at header level. Its payload is
// never recorded; the one exception is the decoded status of a Secure
// Channel StatusReport or an Interaction Model StatusResponse.
type Message struct {
	At        time.Time   `json:"at"`
	Direction Direction   `json:"direction" public:"keep"`
	Session   SessionKind `json:"session" public:"keep"`
	SessionID uint16      `json:"session_id" public:"keep"`
	// Peer is the peer's address ("[ip]:port", or a BLE peripheral).
	Peer       string `json:"peer,omitempty" public:"peer"`
	Exchange   uint16 `json:"exchange" public:"keep"`
	Initiator  bool   `json:"initiator"`
	ProtocolID uint16 `json:"protocol_id" public:"keep"`
	Opcode     uint8  `json:"opcode" public:"keep"`
	// Name is the message's name ("PBKDFParamRequest", "InvokeRequest").
	Name      string `json:"name,omitempty" public:"keep"`
	Counter   uint32 `json:"counter" public:"keep"`
	NeedsAck  bool   `json:"needs_ack,omitempty"`
	HasAck    bool   `json:"has_ack,omitempty"`
	AckFor    uint32 `json:"ack_for,omitempty" public:"keep"`
	Duplicate bool   `json:"duplicate,omitempty"`
	// Retransmission is 0 for a first transmission, n for the n-th
	// retransmission.
	Retransmission int `json:"retransmission,omitempty" public:"keep"`
	Size           int `json:"size" public:"keep"`
	// Status is a Secure Channel StatusReport's status.
	Status *StatusReport `json:"status,omitempty"`
	// IMStatus is an Interaction Model StatusResponse's status.
	IMStatus *uint8 `json:"im_status,omitempty" public:"keep"`
}

// LogRecord is one log record of an attempt's capture.
type LogRecord struct {
	At      time.Time `json:"at"`
	Level   string    `json:"level" public:"keep"`
	Message string    `json:"message" public:"event"`
	Attrs   []Attr    `json:"attrs,omitempty"`
}

// Attr is one log attribute, its value as text.
type Attr struct {
	Key   string `json:"key" public:"keep"`
	Value string `json:"value" public:"attr"`
}

// Truncation names a section the size cap shortened and how many entries
// it dropped from its middle: the first and the last entries stay.
type Truncation struct {
	Section string `json:"section" public:"keep"`
	Dropped int    `json:"dropped" public:"keep"`
}

// Summary is a report's head: what a list of reports shows. VendorID and
// ProductID name the device when the kind knows it; Subject names the node,
// fabric or endpoint the report is about and Trigger why it was cut, both
// taken from the kind's body. A summary of a [Report.Public] variant
// carries that variant's hashes.
type Summary struct {
	ID             string         `json:"id"`
	Kind           Kind           `json:"kind"`
	Role           Role           `json:"role"`
	Start          time.Time      `json:"start"`
	End            time.Time      `json:"end"`
	Outcome        Outcome        `json:"outcome"`
	Code           Code           `json:"code,omitempty"`
	Responsibility Responsibility `json:"responsibility,omitempty"`
	// Summary is the diagnosis's sentence, "" on success.
	Summary   string  `json:"summary,omitempty"`
	VendorID  *uint16 `json:"vendor_id,omitempty"`
	ProductID *uint16 `json:"product_id,omitempty"`
	// Subject is what the report is about, nil for a body that names no
	// node, fabric or endpoint (pairing, composition, startup).
	Subject *Subject `json:"subject,omitempty"`
	// Trigger is the body's Trigger — why the report was cut (the
	// Trigger… constants) — and "" for a kind whose body records none
	// (pairing: every pairing report is cut by its attempt).
	Trigger string `json:"trigger,omitempty"`
}

// Subject is what a report is about, as its body names it. Each field is
// the body's value, so the public variant carries the body's hash: NodeID
// is hashed there, Node, FabricIndex and Endpoint stay as the body keeps
// them.
//
//   - reachability: NodeID — on the controller the peer's operational
//     node id, on the device side this node's on the fabric — Node (the
//     controller's local id of the peer) and FabricIndex.
//   - command: Endpoint, on this node.
//   - ota: NodeID (the other side: the requestor on the provider side, the
//     provider on the requestor side) and FabricIndex.
//   - camera: NodeID (the camera) and Endpoint.
type Subject struct {
	// NodeID is an operational node id (16 hex digits).
	NodeID      string  `json:"node_id,omitempty"`
	Node        string  `json:"node,omitempty"`
	FabricIndex uint8   `json:"fabric_index,omitempty"`
	Endpoint    *uint16 `json:"endpoint,omitempty"`
}

// Summary is r's head.
func (r *Report) Summary() Summary {
	s := Summary{
		ID: r.ID, Kind: r.Kind, Role: r.Role, Start: r.Start, End: r.End, Outcome: r.Outcome,
		Code: r.Diagnosis.Code, Responsibility: r.Diagnosis.Responsibility, Summary: r.Diagnosis.Summary,
	}
	if r.Pairing != nil {
		s.VendorID, s.ProductID = r.Pairing.Input.VendorID, r.Pairing.Input.ProductID
	}
	if b := r.Reachability; b != nil {
		s.Trigger = b.Trigger
		s.Subject = subjectOf(Subject{NodeID: b.NodeID, Node: b.Node, FabricIndex: b.FabricIndex})
	}
	if b := r.Composition; b != nil {
		s.Trigger = b.Trigger
	}
	if b := r.Command; b != nil {
		s.Trigger = b.Trigger
		ep := b.Endpoint
		s.Subject = &Subject{Endpoint: &ep}
	}
	if b := r.OTA; b != nil {
		s.VendorID, s.ProductID = b.VendorID, b.ProductID
		s.Trigger = b.Trigger
		s.Subject = subjectOf(Subject{NodeID: b.Peer, FabricIndex: b.FabricIndex})
	}
	if b := r.Camera; b != nil {
		s.Trigger = b.Trigger
		ep := b.Endpoint
		s.Subject = &Subject{NodeID: b.Node, Endpoint: &ep}
	}
	if b := r.Startup; b != nil {
		s.Trigger = b.Trigger
	}
	return s
}

// subjectOf is &v, nil when v names nothing.
func subjectOf(v Subject) *Subject {
	if v == (Subject{}) {
		return nil
	}
	return &v
}

// Clone is a deep copy of r.
func (r *Report) Clone() *Report {
	if r == nil {
		return nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		panic("diagreport: a report does not marshal: " + err.Error())
	}
	var out Report
	if err := json.Unmarshal(b, &out); err != nil {
		panic("diagreport: a report does not unmarshal: " + err.Error())
	}
	return &out
}

// Compacted is r without its messages and log: how a successful attempt
// is kept.
func (r *Report) Compacted() *Report {
	out := r.Clone()
	out.Messages, out.Log, out.Compact = nil, nil, true
	return out
}

// FailedStep is the last failed step of r, nil when none failed.
func (r *Report) FailedStep() *Step {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Result == StepFailed {
			return &r.Steps[i]
		}
	}
	return nil
}

// Parse reads a report r.JSON wrote. A report of another schema is an
// error.
func Parse(b []byte) (*Report, error) {
	var r Report
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if r.Schema != SchemaID {
		return nil, &SchemaError{Schema: r.Schema}
	}
	return &r, nil
}

// SchemaError is a report of a schema this package does not read.
type SchemaError struct{ Schema string }

func (e *SchemaError) Error() string {
	return "diagreport: schema " + e.Schema + " is not " + SchemaID
}

// Finding is the result of one active probe: what was checked, whether it
// passed, and — when it did not — a diagnosis of its own, in the shape of
// [Diagnosis] (code, responsibility, steps, evidence).
type Finding struct {
	// Probe names the check ("multicast-loopback", "own-dns-sd-record").
	Probe string `json:"probe" public:"keep"`
	OK    bool   `json:"ok"`
	// Diagnosis is the failed probe's diagnosis; zero when OK.
	Diagnosis Diagnosis `json:"diagnosis,omitempty"`
	// Identifiers are the identifiers the diagnosis's evidence names. The
	// public variant hashes them, and with them every text that names them.
	Identifiers []Identifier `json:"identifiers,omitempty"`
}

// Identifier is an identifier a text names, with its kind.
type Identifier struct {
	Kind  IdentifierKind `json:"kind" public:"keep"`
	Value string         `json:"value" public:"identifier"`
}

// IdentifierKind is what an [Identifier] identifies.
type IdentifierKind string

// The kinds of identifiers.
const (
	// IdentifierInstance is a DNS-SD instance name.
	IdentifierInstance IdentifierKind = "instance"
	// IdentifierHost is a host name.
	IdentifierHost IdentifierKind = "host"
	// IdentifierInterface is a network interface's name.
	IdentifierInterface IdentifierKind = "interface"
	// IdentifierAddress is an IP address, with or without a port.
	IdentifierAddress IdentifierKind = "address"
	// IdentifierNode is an operational node id (16 hex digits).
	IdentifierNode IdentifierKind = "node"
)

// Fabric is a fabric a report concerns, mapped to its ecosystem. The
// public rendering hashes FabricID and keeps the vendor ids and the
// ecosystem.
type Fabric struct {
	Index    uint8  `json:"index,omitempty" public:"keep"`
	FabricID string `json:"fabric_id,omitempty" public:"fabric"`
	// AdminVendorID is the vendor that administers the fabric (its
	// AdminVendorId), RootVendorID its root certificate's vendor; 0 when
	// unknown.
	AdminVendorID uint16 `json:"admin_vendor_id,omitempty" public:"keep"`
	RootVendorID  uint16 `json:"root_vendor_id,omitempty" public:"keep"`
	// Ecosystem is [EcosystemOf] the vendor, "" when the module does not
	// know it.
	Ecosystem string `json:"ecosystem,omitempty" public:"keep"`
	// Own marks the fabric of the module that recorded the report.
	Own bool `json:"own,omitempty"`
}

// Ecosystems are the vendor ids the module names an ecosystem for. The
// list is deliberately short: a vendor id it does not hold leaves
// [Fabric].Ecosystem empty rather than guessed.
//
// Sources: the test vendor ids, Apple and Google are connectedhomeip's
// src/lib/core/CHIPVendorIdentifiers.hpp:46-51 at 043d5633; Apple
// Keychain, Samsung and the Open Home Foundation are matter.js
// packages/node/src/behavior/system/icd/IcdMultiAdminError.ts:38-40 at
// 2fc8945be, and Apple Keychain was observed as a fabric's
// FabricDescriptor VendorID on a live bridge, 2026-12-13. 0x1217 is
// connectedhomeip's manufacturers.xml:464 (Amazon Lab126), observed as an
// Alexa fabric's FabricDescriptor VendorID on a live bridge, 2026-12-13.
var ecosystems = map[datatype.VendorID]string{
	0xFFF1: "test", 0xFFF2: "test", 0xFFF3: "test", 0xFFF4: "test",
	0x1349: "apple-home", 0x1384: "apple-home", 0x6006: "google-home",
	0x1217: "amazon-alexa", 0x110A: "samsung-smartthings", 0x134B: "home-assistant",
}

// EcosystemOf is the ecosystem of vendor id v, "" for one the module
// does not know.
func EcosystemOf(v uint16) string { return ecosystems[datatype.VendorID(v)] }

// Section is a part of a report a host supplied: a title, its source
// (the host's name for itself) and its content as key/value pairs and
// free text. The host redacts its secrets; the public rendering hashes
// the values by key as it does log attributes and scrubs the text.
type Section struct {
	Source string `json:"source" public:"text"`
	Title  string `json:"title" public:"text"`
	Attrs  []Attr `json:"attrs,omitempty"`
	Text   string `json:"text,omitempty" public:"text"`
	// Ref names the host's own report about the same operation, nil
	// when the host keeps none.
	Ref *SectionRef `json:"ref,omitempty"`
}

// SectionRef is a host's own report a [Section] refers to: its id and
// the path the host serves it at, relative to the host's base (no
// scheme, no leading slash, no dot segment, no query), so a UI resolves
// it against the host it shows the report for. A path that is not
// relative is dropped when the section is added.
//
// The public variant keeps an ID shaped like a random report id (an
// optional lower-case prefix and a hyphen, then 16 to 64 lower-case hex
// digits, as [Report].ID) and hashes any other; it keeps a path's
// segments that are the ID, carry no digit or name an API version ("v"
// and one to three digits) and hashes the others, so a link of words,
// its API version and the report id survive and an identifier in the
// path does not.
type SectionRef struct {
	ID   string `json:"id" public:"ref"`
	Path string `json:"path,omitempty" public:"ref"`
}

// maxRefPath bounds [SectionRef].Path.
const maxRefPath = 256

// RelativePath reports whether p is a path [SectionRef] keeps: non-empty,
// at most 256 bytes, segments of letters, digits and ._~- separated by
// single slashes, no leading slash and no "." or ".." segment.
func RelativePath(p string) bool {
	if p == "" || len(p) > maxRefPath {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for _, c := range seg {
			if !pathRune(c) {
				return false
			}
		}
	}
	return true
}

// pathRune reports whether c may stand in a [SectionRef] path segment.
func pathRune(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._~-", c)
}

// Sanitized is s with a [SectionRef] whose path is not a [RelativePath]
// stripped of it, and a reference left with neither id nor path removed.
// The section's attributes and text are not changed.
func (s Section) Sanitized() Section {
	if s.Ref == nil {
		return s
	}
	ref := *s.Ref
	if !RelativePath(ref.Path) {
		ref.Path = ""
	}
	if ref.ID == "" && ref.Path == "" {
		s.Ref = nil
		return s
	}
	s.Ref = &ref
	return s
}

// SectionSource supplies a host's sections for a report of its kind. It
// gets a copy of the finished report (the full variant) and returns the
// sections to add; it runs on the goroutine that finished the operation,
// bounded by ctx, and must not block beyond it.
type SectionSource func(ctx context.Context, r *Report) []Section
