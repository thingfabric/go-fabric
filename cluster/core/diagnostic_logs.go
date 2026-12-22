// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"thingfabric.dev/go-fabric/bdx"
	"thingfabric.dev/go-fabric/clock"
	"thingfabric.dev/go-fabric/cluster/spec"
	diaglogsdef "thingfabric.dev/go-fabric/cluster/spec/diagnosticlogs"
	"thingfabric.dev/go-fabric/cluster/specserver"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/tlv"
)

// DiagnosticLogs implements the Matter DiagnosticLogs cluster (0x0032),
// mandatory on the root endpoint: RetrieveLogsRequest hands the logs of an
// intent over in the response or, for the BDX transfer protocol, over a
// BDX transfer this node initiates on the requesting session.
//
// matter.js answers nothing here — its DiagnosticLogsServer is an empty
// class — so chip is the behaviour reference, as AGENTS.md provides for
// what matter.js does not model (ADR 0021). The server is a port of
// connectedhomeip src/app/clusters/diagnostic-logs-server/
// DiagnosticLogsCluster.cpp and BDXDiagnosticLogsProvider.cpp at the
// harness pin 043d5633 (DLC and BDLP below), its statuses and limits line
// by line. The log content comes from a [LogCollector] — chip's
// DiagnosticLogsProviderDelegate — or from a [LogProvider], which hands
// the whole log over as one byte slice.
type DiagnosticLogs struct {
	// collector, exchanges, bootEpoch, clock, utcClock and logger are
	// [DiagnosticLogsConfig]'s, fixed at construction; utcClock nil
	// stamps clock's time.
	collector LogCollector
	exchanges BDXExchangeOpener
	bootEpoch time.Time
	clock     clock.Clock
	utcClock  func() (time.Time, bool)
	logger    *slog.Logger
	// mu guards the fields below.
	mu sync.RWMutex
	// busy is set while a BDX transfer runs: chip has one
	// BDXDiagnosticLogsProvider (DLC:62-64, :146-150).
	busy bool
	// stopTransfer cancels the running transfer's context, set in the
	// hold that sets busy; idle, on mu, signals busy fell, which
	// MatterClose waits for. quiescing answers a request Busy while
	// MatterClose waits, so no new transfer starts behind its cancel
	// (review II, R4-conc-4155).
	stopTransfer context.CancelFunc
	idle         sync.Cond
	quiescing    bool
}

// LogProvider supplies the log of an intent as one byte slice — the
// simplest host port. Return nil or empty for "no logs" (NoLogs); an error
// is answered Denied, as chip answers a delegate's failure (DLC:93).
//
// Implementations MUST be safe for concurrent calls. The returned slice
// may be retained by the server; do not mutate it after surrender.
type LogProvider interface {
	Logs(ctx context.Context, intent uint8) ([]byte, error)
}

// LogTimestamps are the timestamps of the oldest log entry a response
// carries (chip's outTimeStamp / outTimeSinceBoot, DiagnosticLogsProviderDelegate.h:
// 49-50, :117-118): UTC in Matter epoch-us and the time since boot in
// systime-us; nil leaves the field out.
type LogTimestamps struct {
	UTC       *uint64
	SinceBoot *uint64
}

// LogCollector is chip's DiagnosticLogsProviderDelegate
// (src/app/clusters/diagnostic-logs-server/DiagnosticLogsProviderDelegate.h:
// 37-123) in Go form: the size of an intent's logs, the newest of them
// for a response, and a collection session that streams them for BDX.
// Implementations MUST be safe for concurrent calls.
type LogCollector interface {
	// GetSizeForIntent returns the size of the intent's logs in bytes, 0
	// for none (:102-110). An error is answered Denied.
	GetSizeForIntent(ctx context.Context, intent uint8) (uint64, error)
	// GetLogForIntent returns the newest log entries of the intent, at
	// most max bytes, and the oldest returned entry's timestamps
	// (:112-122). [ErrNoLogs] is answered NoLogs, any other error Denied
	// (DLC:92-93).
	GetLogForIntent(ctx context.Context, intent uint8, maxBytes int) ([]byte, LogTimestamps, error)
	// StartLogCollection starts collecting the intent's logs for a BDX
	// transfer and returns the session and the oldest entry's timestamps
	// (:44-54). An error is answered Denied (DLC:152-157).
	StartLogCollection(ctx context.Context, intent uint8) (LogSession, LogTimestamps, error)
}

// LogSession is one log collection (chip's LogSessionHandle with
// CollectLog and EndLogCollection, DiagnosticLogsProviderDelegate.h:56-100).
type LogSession interface {
	// CollectLog fills buf with the next chunk and reports whether it is
	// the end of the log (:90-100).
	CollectLog(ctx context.Context, buf []byte) (n int, endOfLog bool, err error)
	// EndLogCollection ends the session; err is why — nil for a completed
	// transfer (:69-88). ctx is the transfer's without its cancellation:
	// the session ends also when the transfer was cancelled.
	EndLogCollection(ctx context.Context, err error)
}

// BDXExchangeOpener opens a new exchange on the secure session a command
// arrived on, for a BDX transfer this node initiates — chip's
// exchangeMgr->NewContext(sessionHandle) (BDLP:67-70). *bridge.Bridge
// implements it.
type BDXExchangeOpener interface {
	OpenSessionExchange(ctx context.Context, sessionID datatype.SessionID) (bdx.Exchange, error)
}

// ErrNoLogs is a [LogCollector]'s "no logs of this intent" (chip's
// CHIP_ERROR_NOT_FOUND, DLC:92).
var ErrNoLogs = errors.New("core: no logs")

// Cluster ID, revision and command ids: the generated definition's
// (cluster/spec/diagnosticlogs, ADR 0013, from matter.js
// diagnostic-logs.element.ts). The command lists, the statuses of a
// refused write, the request the bridge decodes and the response codec
// come from it as well.
const (
	diaglogsClusterID       = diaglogsdef.ClusterID
	diaglogsClusterRevision = diaglogsdef.Revision

	diaglogsCmdRetrieveLogsRequest  = diaglogsdef.CmdRetrieveLogsRequest
	diaglogsCmdRetrieveLogsResponse = diaglogsdef.CmdRetrieveLogsResponse

	// MatterDiagnosticLogsInlineCap is the largest LogContent a response
	// carries: chip's kMaxLogContentSize
	// (src/protocols/bdx/DiagnosticLogs.h:29-30, 1024), the field's `octstr<= 1024` (Matter
	// §11.11.5.2).
	MatterDiagnosticLogsInlineCap = 1024

	// MaxLogFileDesignatorLength is chip's kMaxFileDesignatorLen
	// (DiagnosticLogs.h:26-27, 32); the generated request decode answers
	// a longer TransferFileDesignator with ConstraintError, as DLC:125
	// does.
	MaxLogFileDesignatorLength = 32

	// logTransferBlockSize is CHIP_CONFIG_BDX_LOG_TRANSFER_MAX_BLOCK_SIZE
	// (src/lib/core/CHIPConfig.h:1970-1972, 1024), the block size the
	// SendInit offers (BDLP:39, :74).
	logTransferBlockSize = 1024
	// logTransferTimeout is kBdxTimeout (BDLP:36-37, five minutes).
	logTransferTimeout = 5 * time.Minute
)

// IntentEnum values (Matter §11.11.4.1).
const (
	IntentEndUserSupport = uint8(diaglogsdef.IntentEndUserSupport)
	IntentNetworkDiag    = uint8(diaglogsdef.IntentNetworkDiag)
	IntentCrashLogs      = uint8(diaglogsdef.IntentCrashLogs)
)

// StatusEnum values (Matter §11.11.4.2).
const (
	LogStatusSuccess   = uint8(diaglogsdef.StatusSuccess)
	LogStatusExhausted = uint8(diaglogsdef.StatusExhausted)
	LogStatusNoLogs    = uint8(diaglogsdef.StatusNoLogs)
	LogStatusBusy      = uint8(diaglogsdef.StatusBusy)
	LogStatusDenied    = uint8(diaglogsdef.StatusDenied)
)

// RetrieveLogsResponse mirrors the response shape (Matter §11.11.5.2).
type RetrieveLogsResponse struct {
	Status     uint8
	LogContent []byte
	// UTCTimeStamp is epoch-us (diagnostic-logs.element.ts:36):
	// microseconds since the Matter epoch 2000-01-01T00:00:00Z, the same
	// unit TimeSynchronization.UTCTime reports.
	UTCTimeStamp uint64
	// TimeSinceBoot is systime-us (diagnostic-logs.element.ts:37):
	// microseconds since the boot epoch.
	TimeSinceBoot uint64

	// omitUTC and omitBoot leave the timestamps out: a failure carries
	// none (DLC:44-49), a success those the collector has (BDLP:252-263).
	omitUTC, omitBoot bool
}

// HasTimestamps reports which of the two timestamps the response carries.
func (r RetrieveLogsResponse) HasTimestamps() (utc, sinceBoot bool) { return !r.omitUTC, !r.omitBoot }

// EncodeTLV implements spec.Encodable with the generated response codec
// (diagnostic-logs.element.ts RetrieveLogsResponse): Status, LogContent,
// and the two optional timestamps when the response carries them.
func (r RetrieveLogsResponse) EncodeTLV(enc *tlv.Encoder, tag tlv.Tag) {
	out := diaglogsdef.RetrieveLogsResponse{Status: diaglogsdef.StatusEnum(r.Status), LogContent: r.LogContent}
	if !r.omitUTC {
		utc := r.UTCTimeStamp
		out.UtcTimeStamp = &utc
	}
	if !r.omitBoot {
		boot := r.TimeSinceBoot
		out.TimeSinceBoot = &boot
	}
	if out.LogContent == nil {
		out.LogContent = []byte{}
	}
	out.EncodeTLV(enc, tag)
}

// ResponseCommand implements spec.ResponsePayload: RetrieveLogsResponse
// (0x01).
func (RetrieveLogsResponse) ResponseCommand() (clusterID datatype.ClusterID, commandID datatype.CommandID) {
	return diaglogsClusterID, diaglogsCmdRetrieveLogsResponse
}

// matterEpochMicros converts a wall-clock instant to Matter epoch-us
// (§7.19.2.3: epoch 2000-01-01 00:00:00 UTC, 946684800 s after the Unix
// epoch). A pre-epoch host clock yields 0 rather than wrapping.
func matterEpochMicros(t time.Time) uint64 {
	const matterEpochOffsetSec int64 = 946684800
	micros := t.UnixMicro() - matterEpochOffsetSec*1_000_000
	if micros < 0 {
		return 0
	}
	return uint64(micros)
}

// DiagnosticLogsConfig is a DiagnosticLogs server's configuration.
type DiagnosticLogsConfig struct {
	// Logger receives the server's diagnostics; nil is slog.Default().
	Logger *slog.Logger
	// Clock is the clock the log timestamps are read from; nil is
	// [clock.System].
	Clock clock.Clock
	// BootEpoch is the instant a [LogProvider]'s TimeSinceBoot counts
	// from; the zero time is the construction's, on Clock.
	BootEpoch time.Time

	// Provider is a byte-slice log source; one that is also a
	// [LogCollector] is used as one. Collector is chip's delegate form of
	// the source. At most one of the two is set; with neither the server
	// answers NoLogs, as chip without a delegate (DLC:86, :127-131).
	Provider  LogProvider
	Collector LogCollector
	// Exchanges opens the exchanges a BDX transfer runs on. nil supports no
	// BDX: a BDX request is answered in the response, Exhausted, as chip
	// does without BDX log transfer (DLC:141-144, :158-160).
	Exchanges BDXExchangeOpener
	// UTCClock couples the logs' UTCTimeStamp to the node's
	// TimeSynchronization: it returns its UTC time, false while it is
	// null, and a collected log then carries no UTCTimeStamp —
	// TimeSinceBoot alone, which the specification allows. nil, a server
	// outside a node, stamps Clock's time. It takes the UTC as a time, not
	// the participants' clock.MatterTime: UTCTimeStamp is epoch-us, which
	// Matter epoch seconds cannot carry. Pass [TimeSynchronization.UTC]
	// when both are mounted, as the node does, so after SetUTCTime the
	// stamp follows the node's UTCTime as connectedhomeip's single system
	// clock does (TimeSynchronizationCluster.cpp:74-83, :858-875 at 043d5633;
	// issue 445).
	UTCClock func() (time.Time, bool)
}

// ErrDiagnosticLogsConfig reports a [DiagnosticLogsConfig] that sets both
// a Provider and a Collector.
var ErrDiagnosticLogsConfig = errors.New("core: DiagnosticLogs takes a Provider or a Collector, not both")

// NewDiagnosticLogs returns a DiagnosticLogs server with cfg.
func NewDiagnosticLogs(cfg DiagnosticLogsConfig) (*DiagnosticLogs, error) {
	if cfg.Provider != nil && cfg.Collector != nil {
		return nil, ErrDiagnosticLogsConfig
	}
	d := &DiagnosticLogs{
		clock: clock.Or(cfg.Clock), logger: cfg.Logger, bootEpoch: cfg.BootEpoch,
		collector: cfg.Collector, exchanges: cfg.Exchanges, utcClock: cfg.UTCClock,
	}
	if d.logger == nil {
		d.logger = slog.Default()
	}
	if d.bootEpoch.IsZero() {
		d.bootEpoch = d.clock.Now()
	}
	switch v := cfg.Provider.(type) {
	case nil:
	case LogCollector:
		d.collector = v
	default:
		d.collector = &sliceCollector{p: v, d: d}
	}
	return d, nil
}

// sliceCollector serves a [LogProvider] as a [LogCollector]: the slice is
// the whole log, its newest bytes the response's, and its timestamps the
// request's moment (the server's behaviour before the collector form).
type sliceCollector struct {
	p LogProvider
	d *DiagnosticLogs
}

func (s *sliceCollector) stamps() LogTimestamps {
	s.d.mu.RLock()
	boot, clk, utcClock := s.d.bootEpoch, s.d.clock, s.d.utcClock
	s.d.mu.RUnlock()
	since := uint64(max(clock.Since(clk, boot).Microseconds(), 0)) //nolint:gosec // non-negative, systime-us
	stamps := LogTimestamps{SinceBoot: &since}
	now, ok := clk.Now(), true
	if utcClock != nil {
		now, ok = utcClock()
	}
	if ok {
		utc := matterEpochMicros(now)
		stamps.UTC = &utc
	}
	return stamps
}

func (s *sliceCollector) GetSizeForIntent(ctx context.Context, intent uint8) (uint64, error) {
	b, err := s.p.Logs(ctx, intent)
	return uint64(len(b)), err
}

func (s *sliceCollector) GetLogForIntent(ctx context.Context, intent uint8, maxBytes int) ([]byte, LogTimestamps, error) {
	b, err := s.p.Logs(ctx, intent)
	if err != nil {
		return nil, LogTimestamps{}, err
	}
	if len(b) == 0 {
		return nil, LogTimestamps{}, ErrNoLogs
	}
	if len(b) > maxBytes {
		// "the newest diagnostic log entries" (DiagnosticLogsProviderDelegate.h:112-113).
		b = b[len(b)-maxBytes:]
	}
	return append([]byte(nil), b...), s.stamps(), nil
}

func (s *sliceCollector) StartLogCollection(ctx context.Context, intent uint8) (LogSession, LogTimestamps, error) {
	b, err := s.p.Logs(ctx, intent)
	if err != nil {
		return nil, LogTimestamps{}, err
	}
	return &sliceSession{rest: append([]byte(nil), b...)}, s.stamps(), nil
}

type sliceSession struct{ rest []byte }

func (s *sliceSession) CollectLog(_ context.Context, buf []byte) (n int, endOfLog bool, err error) {
	n = copy(buf, s.rest)
	s.rest = s.rest[n:]
	return n, len(s.rest) == 0, nil
}

func (s *sliceSession) EndLogCollection(context.Context, error) {}

// Compile-time assertions: DiagnosticLogs satisfies MatterClusterServer,
// the attribute-lister capability, and the command-lister capability.
var (
	_ contract.ClusterServer = (*DiagnosticLogs)(nil)
	_ contract.Lifecycle     = (*DiagnosticLogs)(nil)
)

// MatterRead implements [contract.ClusterServer]. The cluster
// has no readable attributes other than the global ones (DLC:166-179).
func (d *DiagnosticLogs) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return diaglogsInst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite always rejects — DiagnosticLogs has no writable attributes.
func (d *DiagnosticLogs) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := diaglogsInst.ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: DiagnosticLogs is read-only (got attr 0x%04X)", attrID), err)
}

// diaglogsInst is the definition bound to what the server serves: no
// attribute but the globals, RetrieveLogsRequest and its response.
var diaglogsInst = mustInstance(diaglogsdef.Definition, specserver.Selection{})

// MatterInvoke implements RetrieveLogsRequest (DLC:181-210): an intent or
// protocol outside its enum is InvalidCommand (:194-197), the response
// payload protocol answers in the response (:199-203), BDX starts a
// transfer (:205).
func (d *DiagnosticLogs) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if cmdID != diaglogsCmdRetrieveLogsRequest {
		return nil, im.UnsupportedCommandf("core: DiagnosticLogs command 0x%02X not supported", cmdID)
	}
	req := decodeRetrieveLogsRequest(fields)
	if req.Intent > diaglogsdef.IntentCrashLogs || req.RequestedProtocol > diaglogsdef.TransferProtocolBdx {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: DiagnosticLogs: intent or protocol outside its enum")
	}
	intent := uint8(req.Intent)
	if req.RequestedProtocol == diaglogsdef.TransferProtocolResponsePayload {
		return d.responsePayload(ctx, intent, LogStatusSuccess), nil
	}
	return d.logRequestForBdx(ctx, intent, req.TransferFileDesignator)
}

// responsePayload is HandleLogRequestForResponsePayload with
// LogRequestHandler::Process (DLC:84-115): NoLogs without a collector or
// logs, Denied when the collector fails, else the newest logs with the
// status of success and the collector's timestamps.
func (d *DiagnosticLogs) responsePayload(ctx context.Context, intent, statusOnSuccess uint8) RetrieveLogsResponse {
	d.mu.RLock()
	c := d.collector
	d.mu.RUnlock()
	if c == nil {
		return failure(LogStatusNoLogs) // :86
	}
	size, err := c.GetSizeForIntent(ctx, intent)
	switch {
	case err != nil:
		return failure(LogStatusDenied)
	case size == 0:
		return failure(LogStatusNoLogs) // :88
	}
	content, ts, err := c.GetLogForIntent(ctx, intent, MatterDiagnosticLogsInlineCap)
	switch {
	case errors.Is(err, ErrNoLogs):
		return failure(LogStatusNoLogs) // :92
	case err != nil:
		return failure(LogStatusDenied) // :93
	}
	if len(content) > MatterDiagnosticLogsInlineCap {
		content = content[len(content)-MatterDiagnosticLogsInlineCap:]
	}
	return success(statusOnSuccess, content, ts) // :113
}

// failure is DLC:44-49: the status alone.
func failure(status uint8) RetrieveLogsResponse {
	return RetrieveLogsResponse{Status: status, LogContent: []byte{}, omitUTC: true, omitBoot: true}
}

// success is DLC:51-60 and BDLP:250-263: the content and the timestamps
// the collector reported.
func success(status uint8, content []byte, ts LogTimestamps) RetrieveLogsResponse {
	r := RetrieveLogsResponse{Status: status, LogContent: content, omitUTC: ts.UTC == nil, omitBoot: ts.SinceBoot == nil}
	if r.LogContent == nil {
		r.LogContent = []byte{}
	}
	if ts.UTC != nil {
		r.UTCTimeStamp = *ts.UTC
	}
	if ts.SinceBoot != nil {
		r.TimeSinceBoot = *ts.SinceBoot
	}
	return r
}

// logRequestForBdx is HandleLogRequestForBdx (DLC:117-163).
func (d *DiagnosticLogs) logRequestForBdx(ctx context.Context, intent uint8, designator *string) (any, error) {
	// :121-125: no designator is InvalidCommand; one longer than 32 bytes
	// ConstraintError (the generated decode already refuses it).
	if designator == nil {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: DiagnosticLogs: BDX requested without a TransferFileDesignator")
	}
	if len(*designator) > MaxLogFileDesignatorLength {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: DiagnosticLogs: TransferFileDesignator longer than 32")
	}
	d.mu.RLock()
	c, opener := d.collector, d.exchanges
	d.mu.RUnlock()
	if c == nil {
		return failure(LogStatusNoLogs), nil // :126-131
	}
	size, err := c.GetSizeForIntent(ctx, intent)
	switch {
	case err != nil:
		return failure(LogStatusDenied), nil //nolint:nilerr // a collector failure is the Denied status, not an IM error
	case size == 0:
		// :133-135: NoLogs through the response path, no BDX session.
		return d.responsePayload(ctx, intent, LogStatusNoLogs), nil
	case size <= MatterDiagnosticLogsInlineCap:
		// :137-140: the whole log fits the response — Exhausted, no BDX.
		return d.responsePayload(ctx, intent, LogStatusExhausted), nil
	case opener == nil:
		// :158-160: without BDX the response carries what fits, Exhausted.
		return d.responsePayload(ctx, intent, LogStatusExhausted), nil
	}
	d.mu.Lock()
	if d.busy || d.quiescing {
		d.mu.Unlock()
		return failure(LogStatusBusy), nil // :146-150
	}
	d.busy = true
	// The transfer outlives the command; it is bounded by its own idle
	// timeout (kBdxTimeout, :36-37) and ended early by MatterClose
	// (done cancels it). Its cancel is in place from the claim on, so a
	// quiesce at any point after it reaches the collector's start
	// (review II, R4-conc-4155). It keeps the request's values rather than
	// entering (concept v15 A15): the transfer runs on the command's session
	// to the requesting peer, and OpenSessionExchange hands the session turn
	// on through sessionturn.Leave(ctx) (bridge/bdx_responder.go:391), a
	// module key Enter masks.
	tctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	d.stopTransfer = cancel
	logger := d.logger
	d.mu.Unlock()
	resp, ok := d.initializeTransfer(ctx, tctx, c, opener, intent, *designator, logger)
	if !ok {
		d.done()
		return failure(LogStatusDenied), nil // :152-157
	}
	return resp, nil
}

func (d *DiagnosticLogs) done() {
	d.mu.Lock()
	d.busy = false
	if d.stopTransfer != nil {
		d.stopTransfer()
		d.stopTransfer = nil
	}
	d.idle.Broadcast()
	d.mu.Unlock()
}

// MatterClose implements [contract.Lifecycle]: a BDX log transfer
// still running is cancelled — its blocks go to a peer the node no longer
// serves — and MatterClose returns once the cancelled transfer has
// returned, so no transfer goroutine or collector call outlives the
// bridge's Stop. The wait has no bound of its own — the interface carries
// no context — and is bounded by the transfer, whose context is cancelled
// and whose collector the host keeps responsive to it. A later
// RetrieveLogsRequest starts a new transfer.
func (d *DiagnosticLogs) MatterClose(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopTransfer != nil {
		d.stopTransfer()
	}
	if d.idle.L == nil {
		d.idle.L = &d.mu
	}
	d.quiescing = true
	for d.busy {
		d.idle.Wait() // releases mu: the transfer's end takes it in done
	}
	d.quiescing = false
	return nil
}

// MatterStart implements [contract.Lifecycle]: DiagnosticLogs arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*DiagnosticLogs) MatterStart(context.Context) error { return nil }

// initializeTransfer is BDXDiagnosticLogsProvider::InitializeTransfer
// (BDLP:41-100) through the SendAccept (:167-174): the log collection
// starts, a new exchange on the command's session carries a SendInit —
// sender drive, 1024-byte blocks, the request's designator — and the
// command is answered Success with the collection's timestamps once the
// receiver accepted; the blocks follow once that answer is out. Any
// failure before the SendAccept — the receiver's StatusReport, a timeout —
// is reported false, answered Denied (:219-241). The collector's start and
// the exchange run on tctx, the transfer's context, which MatterClose
// cancels.
func (d *DiagnosticLogs) initializeTransfer(ctx, tctx context.Context, c LogCollector, opener BDXExchangeOpener, intent uint8, designator string, logger *slog.Logger) (RetrieveLogsResponse, bool) {
	sessionID := InvokeSessionIDFromContext(ctx)
	if sessionID == 0 {
		return RetrieveLogsResponse{}, false // :51-59: a secure session with a peer
	}
	session, ts, err := c.StartLogCollection(tctx, intent) // :65
	if err != nil {
		logger.InfoContext(ctx, "diaglogs.bdx.start_failed", slog.Any("err", err))
		return RetrieveLogsResponse{}, false
	}
	ex, err := opener.OpenSessionExchange(tctx, sessionID) // :67-70
	if err != nil {
		session.EndLogCollection(context.WithoutCancel(tctx), err)
		logger.InfoContext(ctx, "diaglogs.bdx.exchange_failed", slog.Any("err", err))
		return RetrieveLogsResponse{}, false
	}
	m := bdx.NewMessenger(ex, logTransferTimeout)
	transfer, err := bdx.StartSend(tctx, m, bdx.SendOptions{ // :72-79
		TransferFileDesignator: bdx.FileDesignator(designator),
		Data:                   &logReader{ctx: tctx, session: session},
		PreferredDriverModes:   []bdx.DriverMode{bdx.SenderDrive},
		MaxBlockSize:           logTransferBlockSize,
	})
	if err != nil {
		_ = ex.Close()
		session.EndLogCollection(context.WithoutCancel(tctx), err)
		logger.InfoContext(ctx, "diaglogs.bdx.not_accepted", slog.Any("err", err))
		return RetrieveLogsResponse{}, false
	}
	// The transfer's goroutine ends in done, which MatterClose waits
	// for (busy).
	run := func() {
		go func() {
			_, err := transfer.Run(tctx)
			_ = ex.Close() // :271-278, Reset
			session.EndLogCollection(context.WithoutCancel(tctx), err)
			if err != nil {
				logger.InfoContext(ctx, "diaglogs.bdx.transfer_failed", slog.Any("err", err))
			}
			d.done()
		}()
	}
	// The response goes out first, the blocks after it (:171-173, the
	// response before OnAckReceived's first block).
	if !im.DeferAfterResponse(ctx, run) {
		run()
	}
	return success(LogStatusSuccess, nil, ts), true
}

// logReader reads a log collection as a stream: each Read is one
// CollectLog (BDLP:176-210), the end of the log is io.EOF after its last
// chunk.
type logReader struct {
	ctx     context.Context //nolint:containedctx // the transfer's context, which the reader's caller does not carry
	session LogSession
	ended   bool
}

func (r *logReader) Read(p []byte) (int, error) {
	if r.ended {
		return 0, io.EOF
	}
	n, end, err := r.session.CollectLog(r.ctx, p)
	if err != nil {
		return n, err
	}
	if end {
		r.ended = true
		return n, io.EOF
	}
	return n, nil
}

// decodeRetrieveLogsRequest takes the command fields. The bridge decodes
// the request into the generated RetrieveLogsRequestRequest (a missing
// RequestedProtocol or an over-long TransferFileDesignator are answered
// there, as matter.js's request schema answers them); nil and a
// `map[uint8]any`-shaped struct are tolerated so test fixtures can drive
// the cluster without the full TLV decoder: they carry the intent alone
// and ask for the response payload. Unknown shapes default to
// EndUserSupport.
func decodeRetrieveLogsRequest(fields any) diaglogsdef.RetrieveLogsRequestRequest {
	switch f := fields.(type) {
	case diaglogsdef.RetrieveLogsRequestRequest:
		return f
	case *diaglogsdef.RetrieveLogsRequestRequest:
		if f != nil {
			return *f
		}
	case map[uint8]any:
		if raw, ok := f[0]; ok {
			if v, ok := raw.(uint64); ok {
				return diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEnum(v & 0xFF)} // intent is a 1-byte enum
			}
			if v, ok := raw.(uint8); ok {
				return diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEnum(v)}
			}
		}
	}
	return diaglogsdef.RetrieveLogsRequestRequest{Intent: diaglogsdef.IntentEndUserSupport}
}

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes lists every DiagnosticLogs (0x0032) attribute the
// server implements via MatterRead. The cluster exposes no attributes
// beyond the globals (FeatureMap + ClusterRevision); Apple Home's HAP
// service rebuild is satisfied by an empty list here since globals are
// always injected by the dispatcher.
//
// The description's Reportable returns no attributes — nothing on this cluster
// changes outside command flow.
func (d *DiagnosticLogs) MatterDescribe() contract.ClusterDescription {
	desc := diaglogsInst.MatterDescribe()
	desc.ID = diaglogsClusterID
	desc.Attributes = nil
	desc.Reportable = nil
	return desc
}
