// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from connectedhomeip, Copyright 2023-2025 Project CHIP Authors, Apache-2.0.

// Structure: parallel to src/app/clusters/diagnostic-logs-server/DiagnosticLogsCluster.cpp (connectedhomeip) — pin lifts are followed function by function.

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
	"thingfabric.dev/go-fabric/internal/observe"
	"thingfabric.dev/go-fabric/internal/versiondef"
	"thingfabric.dev/go-fabric/schema"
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
// harness pin 043d5633, its statuses and limits line by line. The log content
// comes from a [LogCollector] — chip's DiagnosticLogsProviderDelegate — or from
// a [LogProvider], which hands the whole log over as one byte slice.
type DiagnosticLogs struct {
	// inst is the definition of the version the server is built at, bound to
	// what it serves.
	inst *specserver.Elements

	// collector, bdx, bootEpoch, clock, utcClock and logger are
	// [DiagnosticLogsConfig]'s, fixed at construction; utcClock nil
	// stamps clock's time.
	collector LogCollector
	bdx       bool
	bootEpoch time.Time
	clock     clock.Clock
	utcClock  func() (time.Time, bool)
	logger    *slog.Logger
	// mu guards the fields below.
	mu sync.Mutex
	// transfer is the BDX transfer that runs, nil without one: chip has one
	// BDXDiagnosticLogsProvider (DiagnosticLogsCluster.cpp:62-64, DiagnosticLogsCluster.cpp:146-150).
	transfer *logTransfer
	// closing counts the MatterClose calls that wait for the transfer's
	// end: a request is answered Busy meanwhile, so no new transfer starts
	// behind the cancel.
	closing int
}

// logTransfer is a running BDX transfer from its claim to the end of its
// goroutine.
type logTransfer struct {
	cancel context.CancelFunc
	done   chan struct{} // closed when the transfer has ended
}

// LogProvider supplies the log of an intent as one byte slice — the
// simplest host port. Return nil or empty for "no logs" (NoLogs); an error
// is answered Denied, as chip answers a delegate's failure (DiagnosticLogsCluster.cpp:93).
//
// Implementations must be safe for concurrent calls. The returned slice
// may be retained by the server; do not mutate it after surrender.
type LogProvider interface {
	Logs(ctx context.Context, intent diaglogsdef.IntentEnum) ([]byte, error)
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
// Implementations must be safe for concurrent calls.
type LogCollector interface {
	// LogSize returns the size of the intent's logs in bytes, 0
	// for none (DiagnosticLogsProviderDelegate.h:102-110). An error is answered Denied.
	LogSize(ctx context.Context, intent diaglogsdef.IntentEnum) (uint64, error)
	// NewestLogs returns the newest log entries of the intent, at
	// most max bytes, and the oldest returned entry's timestamps
	// (DiagnosticLogsProviderDelegate.h:112-122). [ErrNoLogs] is answered NoLogs, any other error Denied
	// (DiagnosticLogsCluster.cpp:92-93).
	NewestLogs(ctx context.Context, intent diaglogsdef.IntentEnum, maxBytes int) ([]byte, LogTimestamps, error)
	// StartLogCollection starts collecting the intent's logs for a BDX
	// transfer and returns the session and the oldest entry's timestamps
	// (DiagnosticLogsProviderDelegate.h:44-54). An error is answered Denied (DiagnosticLogsCluster.cpp:152-157).
	StartLogCollection(ctx context.Context, intent diaglogsdef.IntentEnum) (LogSession, LogTimestamps, error)
}

// LogSession is one log collection (chip's LogSessionHandle with
// CollectLog and EndLogCollection, DiagnosticLogsProviderDelegate.h:56-100).
type LogSession interface {
	// CollectLog fills buf with the next chunk and reports whether it is
	// the end of the log (DiagnosticLogsProviderDelegate.h:90-100).
	CollectLog(ctx context.Context, buf []byte) (n int, endOfLog bool, err error)
	// EndLogCollection ends the session; err is why — nil for a completed
	// transfer (DiagnosticLogsProviderDelegate.h:69-88). ctx is the transfer's without its cancellation:
	// the session ends also when the transfer was cancelled.
	EndLogCollection(ctx context.Context, err error)
}

// ErrNoLogs is a [LogCollector]'s "no logs of this intent" (chip's
// CHIP_ERROR_NOT_FOUND, DiagnosticLogsCluster.cpp:92).
var ErrNoLogs = errors.New("core: no logs")

// Cluster ID, revision and command ids: the generated definition's
// (cluster/spec/diagnosticlogs, ADR 0013, from matter.js
// diagnostic-logs.element.ts). The command lists, the statuses of a
// refused write, the request the bridge decodes and the response codec
// come from it as well.
const (
	diaglogsClusterID = diaglogsdef.ClusterID

	// MatterDiagnosticLogsInlineCap is the largest LogContent a response
	// carries: chip's kMaxLogContentSize
	// (src/protocols/bdx/DiagnosticLogs.h:29-30, 1024), the field's `octstr<= 1024` (Matter
	// §11.11.5.2).
	MatterDiagnosticLogsInlineCap = 1024

	// MaxLogFileDesignatorLength is chip's kMaxFileDesignatorLen
	// (DiagnosticLogs.h:26-27, 32); the generated request decode answers
	// a longer TransferFileDesignator with ConstraintError, as DiagnosticLogsCluster.cpp:125
	// does.
	MaxLogFileDesignatorLength = 32

	// logTransferBlockSize is CHIP_CONFIG_BDX_LOG_TRANSFER_MAX_BLOCK_SIZE
	// (src/lib/core/CHIPConfig.h:1970-1972, 1024), the block size the
	// SendInit offers (kBdxMaxBlockSize, BDXDiagnosticLogsProvider.cpp:39, BDXDiagnosticLogsProvider.cpp:74).
	logTransferBlockSize = 1024
	// logTransferTimeout is kBdxTimeout (BDXDiagnosticLogsProvider.cpp:36-37, five minutes).
	logTransferTimeout = 5 * time.Minute
)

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
	// Version is the profile of the Matter version the server is built at;
	// required.
	Version *schema.VersionProfile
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
	// answers NoLogs, as chip without a delegate (DiagnosticLogsCluster.cpp:86, DiagnosticLogsCluster.cpp:127-131).
	Provider  LogProvider
	Collector LogCollector
	// BDX supports the transfer of logs over BDX, on an exchange of the
	// session the command came on ([WithInvokeBDX]; the bridge stamps it).
	// Off, a BDX request is answered in the response, Exhausted, as chip
	// does without BDX log transfer (DiagnosticLogsCluster.cpp:141-144, DiagnosticLogsCluster.cpp:158-160).
	BDX bool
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
	if err := versiondef.Check(cfg.Version, "core.DiagnosticLogsConfig"); err != nil {
		return nil, err
	}
	inst, err := diaglogsInst.At(cfg.Version)
	if err != nil {
		return nil, err
	}
	if cfg.Provider != nil && cfg.Collector != nil {
		return nil, ErrDiagnosticLogsConfig
	}
	d := &DiagnosticLogs{
		inst:  inst,
		clock: clock.Or(cfg.Clock), logger: cfg.Logger, bootEpoch: cfg.BootEpoch,
		collector: cfg.Collector, bdx: cfg.BDX, utcClock: cfg.UTCClock,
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
	since := uint64(max(clock.Since(s.d.clock, s.d.bootEpoch).Microseconds(), 0)) //nolint:gosec // non-negative, systime-us
	stamps := LogTimestamps{SinceBoot: &since}
	now, ok := s.d.clock.Now(), true
	if s.d.utcClock != nil {
		now, ok = s.d.utcClock()
	}
	if ok {
		utc := matterEpochMicros(now)
		stamps.UTC = &utc
	}
	return stamps
}

func (s *sliceCollector) LogSize(ctx context.Context, intent diaglogsdef.IntentEnum) (uint64, error) {
	b, err := s.p.Logs(ctx, intent)
	return uint64(len(b)), err
}

func (s *sliceCollector) NewestLogs(ctx context.Context, intent diaglogsdef.IntentEnum, maxBytes int) ([]byte, LogTimestamps, error) {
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

func (s *sliceCollector) StartLogCollection(ctx context.Context, intent diaglogsdef.IntentEnum) (LogSession, LogTimestamps, error) {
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
// has no readable attributes other than the global ones (DiagnosticLogsCluster.cpp:166-179).
func (d *DiagnosticLogs) MatterRead(ctx context.Context, attrID datatype.AttributeID) (any, bool) {
	switch attrID {
	case spec.AttrFeatureMap, spec.AttrClusterRevision:
		return d.inst.ReadGlobal(attrID)
	}
	return nil, false
}

// MatterWrite always rejects — DiagnosticLogs has no writable attributes.
func (d *DiagnosticLogs) MatterWrite(_ context.Context, attrID datatype.AttributeID, value any) ([]datatype.AttributeID, error) {
	_, err := d.inst.ValidateWrite(attrID, value, nil)
	return nil, refusedWrite(fmt.Errorf("core: DiagnosticLogs is read-only (got attr 0x%04X)", attrID), err)
}

// diaglogsInst is the definition bound to what the server serves: no
// attribute but the globals, RetrieveLogsRequest and its response.
var diaglogsInst = derived(diaglogsdef.Definition, specserver.Selection{})

// MatterInvoke implements RetrieveLogsRequest (DiagnosticLogsCluster.cpp:181-210): an intent or
// protocol outside its enum is InvalidCommand (DiagnosticLogsCluster.cpp:194-197), the response
// payload protocol answers in the response (DiagnosticLogsCluster.cpp:199-203), BDX starts a
// transfer (DiagnosticLogsCluster.cpp:205). The request is the generated one, which the bridge
// decodes; any other payload is InvalidCommand.
func (d *DiagnosticLogs) MatterInvoke(ctx context.Context, cmdID datatype.CommandID, fields any) (any, error) {
	if cmdID != diaglogsdef.CmdRetrieveLogsRequest {
		return nil, im.UnsupportedCommandf("core: DiagnosticLogs command 0x%02X not supported", cmdID)
	}
	req, ok := specserver.RequestOf[diaglogsdef.RetrieveLogsRequestRequest](fields)
	if !ok {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: DiagnosticLogs: RetrieveLogsRequest payload %T", fields)
	}
	if req.Intent > diaglogsdef.IntentCrashLogs || req.RequestedProtocol > diaglogsdef.TransferProtocolBdx {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: DiagnosticLogs: intent or protocol outside its enum")
	}
	if req.RequestedProtocol == diaglogsdef.TransferProtocolResponsePayload {
		return d.responsePayload(ctx, req.Intent, diaglogsdef.StatusSuccess), nil
	}
	return d.logRequestForBdx(ctx, req.Intent, req.TransferFileDesignator)
}

// responsePayload is HandleLogRequestForResponsePayload with
// LogRequestHandler::Process (DiagnosticLogsCluster.cpp:84-115): NoLogs without a collector or
// logs, Denied when the collector fails, else the newest logs with the
// status of success and the collector's timestamps.
func (d *DiagnosticLogs) responsePayload(ctx context.Context, intent diaglogsdef.IntentEnum, statusOnSuccess diaglogsdef.StatusEnum) diaglogsdef.RetrieveLogsResponse {
	c := d.collector
	if c == nil {
		return failure(diaglogsdef.StatusNoLogs) // DiagnosticLogsCluster.cpp:86
	}
	size, err := c.LogSize(ctx, intent)
	switch {
	case err != nil:
		return failure(diaglogsdef.StatusDenied)
	case size == 0:
		return failure(diaglogsdef.StatusNoLogs) // DiagnosticLogsCluster.cpp:88
	}
	content, ts, err := c.NewestLogs(ctx, intent, MatterDiagnosticLogsInlineCap)
	switch {
	case errors.Is(err, ErrNoLogs):
		return failure(diaglogsdef.StatusNoLogs) // DiagnosticLogsCluster.cpp:92
	case err != nil:
		return failure(diaglogsdef.StatusDenied) // DiagnosticLogsCluster.cpp:93
	}
	if len(content) > MatterDiagnosticLogsInlineCap {
		content = content[len(content)-MatterDiagnosticLogsInlineCap:]
	}
	return success(statusOnSuccess, content, ts) // DiagnosticLogsCluster.cpp:113
}

// failure is DiagnosticLogsCluster.cpp:44-49: the status alone, without timestamps.
func failure(status diaglogsdef.StatusEnum) diaglogsdef.RetrieveLogsResponse {
	return success(status, nil, LogTimestamps{})
}

// success is DiagnosticLogsCluster.cpp:51-60 and BDXDiagnosticLogsProvider.cpp:250-263: the content and the timestamps
// the collector reported.
func success(status diaglogsdef.StatusEnum, content []byte, ts LogTimestamps) diaglogsdef.RetrieveLogsResponse {
	if content == nil {
		content = []byte{}
	}
	return diaglogsdef.RetrieveLogsResponse{Status: status, LogContent: content, UtcTimeStamp: ts.UTC, TimeSinceBoot: ts.SinceBoot}
}

// logRequestForBdx is HandleLogRequestForBdx (DiagnosticLogsCluster.cpp:117-163).
func (d *DiagnosticLogs) logRequestForBdx(ctx context.Context, intent diaglogsdef.IntentEnum, designator *string) (any, error) {
	// DiagnosticLogsCluster.cpp:121-125: no designator is InvalidCommand; one longer than 32 bytes
	// ConstraintError (the generated decode already refuses it).
	if designator == nil {
		return nil, spec.Errorf(contract.StatusInvalidCommand, "core: DiagnosticLogs: BDX requested without a TransferFileDesignator")
	}
	if len(*designator) > MaxLogFileDesignatorLength {
		return nil, spec.Errorf(contract.StatusConstraintError, "core: DiagnosticLogs: TransferFileDesignator longer than 32")
	}
	c := d.collector
	if c == nil {
		return failure(diaglogsdef.StatusNoLogs), nil // DiagnosticLogsCluster.cpp:126-131
	}
	size, err := c.LogSize(ctx, intent)
	switch {
	case err != nil:
		return failure(diaglogsdef.StatusDenied), nil //nolint:nilerr // a collector failure is the Denied status, not an IM error
	case size == 0:
		// DiagnosticLogsCluster.cpp:133-135: NoLogs through the response path, no BDX session.
		return d.responsePayload(ctx, intent, diaglogsdef.StatusNoLogs), nil
	case size <= MatterDiagnosticLogsInlineCap:
		// DiagnosticLogsCluster.cpp:137-140: the whole log fits the response — Exhausted, no BDX.
		return d.responsePayload(ctx, intent, diaglogsdef.StatusExhausted), nil
	case !d.bdx:
		// DiagnosticLogsCluster.cpp:158-160: without BDX the response carries what fits, Exhausted.
		return d.responsePayload(ctx, intent, diaglogsdef.StatusExhausted), nil
	}
	// The transfer outlives the command; it is bounded by its own idle
	// timeout (kBdxTimeout, BDXDiagnosticLogsProvider.cpp:36-37) and ended early by MatterClose. Its
	// cancel is in place from the claim on, so a quiesce at any point after
	// it reaches the collector's start. It keeps the request's values rather than entering: the
	// transfer runs on the command's session to the requesting peer, and
	// the opener ([InvokeBDXFromContext]), a module key Enter masks, hands
	// the session turn on, another.
	tctx, end, free := d.claimTransfer(context.WithoutCancel(ctx))
	if !free {
		return failure(diaglogsdef.StatusBusy), nil // DiagnosticLogsCluster.cpp:146-150
	}
	begun := false
	defer func() { // a collector that panics begins none either
		if !begun {
			end()
		}
	}()
	resp, begun := d.initializeTransfer(ctx, tctx, end, intent, *designator)
	if !begun {
		return failure(diaglogsdef.StatusDenied), nil // DiagnosticLogsCluster.cpp:152-157
	}
	return resp, nil
}

// claimTransfer takes the server's one transfer: its context, derived from
// ctx, which MatterClose cancels, and the function that ends it. free is
// false while a transfer runs or MatterClose waits for one.
func (d *DiagnosticLogs) claimTransfer(ctx context.Context) (tctx context.Context, end func(), free bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.transfer != nil || d.closing > 0 {
		return nil, nil, false
	}
	tctx, cancel := context.WithCancel(ctx)
	t := &logTransfer{cancel: cancel, done: make(chan struct{})}
	d.transfer = t
	return tctx, func() {
		cancel()
		d.mu.Lock()
		d.transfer = nil
		d.mu.Unlock()
		close(t.done)
	}, true
}

// MatterClose implements [contract.Lifecycle]: a BDX log transfer
// still running is cancelled — its blocks go to a peer the node no longer
// serves — and MatterClose returns once the cancelled transfer has
// returned, so no transfer goroutine or collector call outlives the
// bridge's Stop, or when ctx ends, with its error: a collector that does
// not answer to its context does not hold the Stop. A later
// RetrieveLogsRequest starts a new transfer.
func (d *DiagnosticLogs) MatterClose(ctx context.Context) error {
	d.mu.Lock()
	t := d.transfer
	if t == nil {
		d.mu.Unlock()
		return nil
	}
	d.closing++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.closing--
		d.mu.Unlock()
	}()
	t.cancel()
	select {
	case <-t.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("core: DiagnosticLogs: a log transfer still runs: %w", ctx.Err())
	}
}

// MatterStart implements [contract.Lifecycle]: DiagnosticLogs arms nothing ahead;
// the work MatterClose ends starts with the command or report that needs it.
func (*DiagnosticLogs) MatterStart(context.Context) error { return nil }

// initializeTransfer is BDXDiagnosticLogsProvider::InitializeTransfer
// (BDXDiagnosticLogsProvider.cpp:41-100) through the SendAccept (BDXDiagnosticLogsProvider.cpp:167-174): the log collection
// starts, a new exchange on the command's session carries a SendInit —
// sender drive, 1024-byte blocks, the request's designator — and the
// command is answered Success with the collection's timestamps once the
// receiver accepted; the blocks follow once that answer is out. Any
// failure before the SendAccept — the receiver's StatusReport, a timeout —
// is reported false, answered Denied (BDXDiagnosticLogsProvider.cpp:219-241). The collector's start and
// the exchange run on tctx, the transfer's context; end is called when the
// started transfer has ended.
func (d *DiagnosticLogs) initializeTransfer(ctx, tctx context.Context, end func(), intent diaglogsdef.IntentEnum, designator string) (resp diaglogsdef.RetrieveLogsResponse, ok bool) {
	open := InvokeBDXFromContext(ctx)
	if open == nil {
		return resp, false // BDXDiagnosticLogsProvider.cpp:51-59: a secure session with a peer
	}
	session, ts, err := d.collector.StartLogCollection(tctx, intent) // BDXDiagnosticLogsProvider.cpp:65
	if err != nil {
		d.logger.InfoContext(ctx, "diaglogs.bdx.start_failed", slog.Any("err", err))
		return resp, false
	}
	ex, err := open(tctx) // BDXDiagnosticLogsProvider.cpp:67-70
	if err != nil {
		session.EndLogCollection(context.WithoutCancel(tctx), err)
		d.logger.InfoContext(ctx, "diaglogs.bdx.exchange_failed", slog.Any("err", err))
		return resp, false
	}
	m := bdx.NewMessenger(ex, d.clock, logTransferTimeout)
	transfer, err := bdx.StartSend(tctx, m, bdx.SendOptions{ // BDXDiagnosticLogsProvider.cpp:72-79
		TransferFileDesignator: bdx.FileDesignator(designator),
		Data:                   &logReader{ctx: tctx, session: session},
		PreferredDriverModes:   []bdx.DriverMode{bdx.SenderDrive},
		MaxBlockSize:           logTransferBlockSize,
	})
	if err != nil {
		_ = ex.Close()
		session.EndLogCollection(context.WithoutCancel(tctx), err)
		d.logger.InfoContext(ctx, "diaglogs.bdx.not_accepted", slog.Any("err", err))
		return resp, false
	}
	// The transfer's goroutine ends in end, which MatterClose waits for.
	run := func() {
		go func() {
			err := errors.New("core: DiagnosticLogs: the transfer panicked")
			observe.Contain(d.logger, "diaglogs.bdx.panic", "transfer", func() { _, err = transfer.Run(tctx) })
			_ = ex.Close() // BDXDiagnosticLogsProvider.cpp:271-278, Reset
			session.EndLogCollection(context.WithoutCancel(tctx), err)
			if err != nil {
				d.logger.InfoContext(ctx, "diaglogs.bdx.transfer_failed", slog.Any("err", err))
			}
			end()
		}()
	}
	// The response goes out first, the blocks after it (BDXDiagnosticLogsProvider.cpp:171-173, the
	// response before OnAckReceived's first block).
	if !im.DeferAfterResponse(ctx, run) {
		run()
	}
	return success(diaglogsdef.StatusSuccess, nil, ts), true
}

// logReader reads a log collection as a stream: each Read is one
// CollectLog (BDXDiagnosticLogsProvider.cpp:176-210), the end of the log is io.EOF after its last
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

// MatterDescribe implements [contract.ClusterServer].
//
// The description's Attributes lists every DiagnosticLogs (0x0032) attribute the
// server implements via MatterRead. The cluster exposes no attributes
// beyond the globals (FeatureMap + ClusterRevision); the list is empty here
// since globals are always injected by the dispatcher.
//
// The description's Reportable returns no attributes — nothing on this cluster
// changes outside command flow.
func (d *DiagnosticLogs) MatterDescribe() contract.ClusterDescription {
	desc := d.inst.MatterDescribe()
	desc.ID = diaglogsClusterID
	desc.Attributes = nil
	desc.Reportable = nil
	return desc
}
