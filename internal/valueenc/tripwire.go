// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package valueenc

import (
	"fmt"
	"reflect"
	"runtime/debug"
	"sync"
	"sync/atomic"
)

// The test tripwire. [Encode] contains every panic, also one of this
// module's own encoders — a coding mistake that used to panic a test
// binary now answers FAILURE for one path, which a test that does not
// read that path's bytes would pass. So every contained panic whose value
// no test declared with [ExpectPanic] is counted, and the TestMain of each
// package whose tests encode through Encode fails the run when the count
// is not zero ([UnexpectedPanics]). An element refused as [ErrMalformed]
// is the same mistake without a panic and counts the same, unless a test
// declared its bytes with [ExpectMalformed] (P10S-test-7202). Production
// code never calls either; nothing here changes what Encode returns.
//
// Declaring by value rather than by count: the bridge also encodes a
// value for change detection and for logging, so how often a test's
// failing value is encoded is not a number the test controls.

var (
	expectedPanics    sync.Map // panic value -> struct{}
	expectedMalformed sync.Map // refused element, as a string -> struct{}
	unexpectedPanics  atomic.Int64
	lastUnexpected    atomic.Pointer[string]
)

// ExpectMalformed declares element, the bytes of one anonymous element a
// test's encoder writes malformed on purpose: its refusal as
// [ErrMalformed] is not counted by [UnexpectedPanics]. A test seam;
// production code does not call it.
func ExpectMalformed(element []byte) {
	expectedMalformed.Store(string(element), struct{}{})
}

// ExpectPanic declares v, a comparable panic value a test's encoder
// panics with on purpose: a contained panic with that value is not
// counted by [UnexpectedPanics]. A test seam; production code does not
// call it.
func ExpectPanic(v any) {
	expectedPanics.Store(v, struct{}{})
}

// UnexpectedPanics is the number of contained panics whose value no test
// declared, together with the refused malformed elements whose bytes no
// test declared, and a description of the last one (its error and
// stack). A test seam for TestMain.
func UnexpectedPanics() (n int64, last string) {
	if l := lastUnexpected.Load(); l != nil {
		last = *l
	}
	return unexpectedPanics.Load(), last
}

// ForgetUnexpectedPanics takes n back from the tripwire's count, for a
// test that provokes undeclared panics on purpose — a runtime error or an
// unhashable value, which [ExpectPanic] cannot declare — or an undeclared
// malformed element. A test seam;
// production code does not call it.
func ForgetUnexpectedPanics(n int64) { unexpectedPanics.Add(-n) }

// notePanic counts r, recovered as pe, unless a test declared it.
func notePanic(r any, pe *PanicError) {
	if t := reflect.TypeOf(r); t != nil && t.Comparable() && declared(r) {
		return
	}
	last := fmt.Sprintf("%s\n%s", pe.Error(), pe.Stack)
	unexpectedPanics.Add(1)
	lastUnexpected.Store(&last)
}

// noteMalformed counts element, refused with err, unless a test declared
// its bytes. The stack is the encoding caller's: the encoder has returned.
func noteMalformed(element []byte, err error) {
	if _, ok := expectedMalformed.Load(string(element)); ok {
		return
	}
	last := fmt.Sprintf("%s\n%s", err, debug.Stack())
	unexpectedPanics.Add(1)
	lastUnexpected.Store(&last)
}

// declared reports whether a test declared r. A value of a comparable type
// can still be unhashable — a struct whose interface field holds a slice —
// and the lookup panics hashing it (P10-err-6401); such a value cannot
// have been declared, so the panic is recovered here and answers false.
func declared(r any) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	_, ok = expectedPanics.Load(r)
	return ok
}
