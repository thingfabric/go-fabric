// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package reportchunk_test

import (
	"bytes"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/reportchunk"
	"thingfabric.dev/go-fabric/tlv"
)

// TestSplitInvoke: the responses of each message for batches around a budget
// of 1000 and a hard cap of 1800 bytes. A message ends before the response
// that would pass the budget, a response between the two goes out alone, and
// one above the hard cap is RESOURCE_EXHAUSTED for its path and ref.
func TestSplitInvoke(t *testing.T) {
	t.Parallel()
	write := func(enc *tlv.Encoder, tag tlv.Tag, fields any) {
		b, _ := fields.([]byte)
		enc.PutOctets(tag, b)
	}
	for name, c := range map[string]struct {
		sizes     []int
		messages  []int // responses per message
		exhausted []int // indexes of the replaced responses
	}{
		"no response":            {nil, []int{0}, nil},
		"one that fits":          {[]int{10}, []int{1}, nil},
		"a batch that fits":      {[]int{10, 20, 30}, []int{3}, nil},
		"a batch that does not":  {[]int{400, 400, 400}, []int{2, 1}, nil},
		"alone above the budget": {[]int{1500}, []int{1}, nil},
		"above it in a batch":    {[]int{1500, 10, 1500}, []int{1, 1, 1}, nil},
		"alone above the cap":    {[]int{2000}, []int{1}, []int{0}},
		"above it, batched":      {[]int{400, 2000, 400}, []int{1, 2}, []int{1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp := im.InvokeResponse{SuppressResponse: true}
			for i, n := range c.sizes {
				resp.Responses = append(resp.Responses, im.InvokeResponseEntry{
					Path:       im.ConcreteCommandPath{Endpoint: 1, Cluster: 6, Command: datatype.CommandID(i)},
					CommandRef: uint16(i), HasCommandRef: true, //nolint:gosec // a handful of responses
					Response: bytes.Repeat([]byte{1}, n), HasResponse: true,
				})
			}
			got, err := reportchunk.SplitInvoke(resp, 1000, 1800, write)
			if err != nil {
				t.Fatal(err)
			}
			messages := make([]int, 0, len(got))
			var exhausted []int
			next := 0
			for i, m := range got {
				messages = append(messages, len(m.Responses))
				if m.MoreChunkedMessages != (i < len(got)-1) || !m.SuppressResponse {
					t.Errorf("message %d: MoreChunkedMessages %v, SuppressResponse %v", i, m.MoreChunkedMessages, m.SuppressResponse)
				}
				for _, e := range m.Responses {
					if int(e.CommandRef) != next || int(e.Path.Command) != next {
						t.Errorf("response %d carries ref %d and command %d", next, e.CommandRef, e.Path.Command)
					}
					if e.IsStatus && e.Status.Status == contract.StatusResourceExhausted {
						exhausted = append(exhausted, next)
					}
					next++
				}
			}
			if !slices.Equal(messages, c.messages) || !slices.Equal(exhausted, c.exhausted) {
				t.Errorf("messages %v with %v replaced, want %v with %v", messages, exhausted, c.messages, c.exhausted)
			}
		})
	}
}
