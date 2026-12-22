// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package tlv

import "errors"

// ErrMarkAhead is [Encoder.Rewind]'s refusal of a mark the stream is
// shorter than: the encoder was [Encoder.Reset] after the mark was taken,
// so the bytes up to it are gone.
var ErrMarkAhead = errors.New("tlv: the mark is past the end of the stream")

// markInline is how many open containers a [Mark] holds without
// allocating. An Interaction Model message nests four deep around a value
// (ReportData, AttributeReports, AttributeReportIB, AttributeDataIB).
const markInline = 8

// Mark is a point in an [Encoder]'s stream: the bytes written so far and
// the containers open at that point. [Encoder.Rewind] returns the encoder
// to it. A Mark is a value; taking one allocates only when more than
// eight containers are open.
type Mark struct {
	n, open, depth int
	inline         [markInline]ElementType
	spill          []ElementType
}

// Mark returns the encoder's current point, for [Encoder.Rewind]: a
// caller that hands the encoder to a writer which may fail midway takes a
// mark first, and on the failure rewinds and writes something else in the
// value's place.
func (e *Encoder) Mark() Mark {
	m := Mark{n: len(e.buf), open: e.openCont, depth: len(e.containerStack)}
	if m.depth <= markInline {
		copy(m.inline[:], e.containerStack)
	} else {
		m.spill = append([]ElementType(nil), e.containerStack...)
	}
	return m
}

// Rewind returns the encoder to m: everything written after m is
// dropped, and the containers open at m are open again — those the
// writer opened since are gone, and those it closed are reopened, so a
// writer that closed a container of its caller is undone as well. It
// fails with [ErrMarkAhead], and leaves the encoder as it is, when the
// stream is shorter than at m.
//
// The bound is [Encoder.Reset]: a mark does not survive one. A Reset
// after m that leaves the stream shorter than m is refused; one followed
// by enough writes to reach m again is not detected — the bytes up to m
// are then not the ones m was taken on. A writer handed an encoder must
// not Reset it (see [Encoder.Reset]).
func (e *Encoder) Rewind(m Mark) error {
	if m.n > len(e.buf) {
		return ErrMarkAhead
	}
	e.buf = e.buf[:m.n]
	e.openCont = m.open
	stack := m.spill
	if stack == nil {
		stack = m.inline[:m.depth]
	}
	e.containerStack = append(e.containerStack[:0], stack...)
	return nil
}
