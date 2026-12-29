// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.

package interaction_test

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/client/exchange"
	"thingfabric.dev/go-fabric/client/interaction"
	"thingfabric.dev/go-fabric/cluster/spec"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/im"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/tlv"
)

// The write-chunking cases of matter.js's InteractionClientMessengerTest
// "writes" group (packages/protocol/test/interaction/InteractionClientMessengerTest.ts:541-958
// at 2fc8945be) through Interaction.Write against the scripted peer:
// sendWriteCommand and #chunkWriteRequest (InteractionMessenger.ts:1325-1551).

// chunkedWrite is one WriteRequest message the peer received.
type chunkedWrite struct {
	size    int
	req     im.WriteRequest
	payload []byte
}

// respondChunks answers every WriteRequest chunk of a write with a
// WriteResponse — status decides each status, Success when nil — until
// the last; errorAt, when positive, answers that chunk (1-based) with a
// StatusResponse Failure instead and stops.
func respondChunks(t *testing.T, s *scripted, status func(im.AttributeWrite) contract.Status, errorAt int) []chunkedWrite {
	t.Helper()
	var received []chunkedWrite
	for {
		m := s.next(t)
		if m.proto.Opcode != im.OpcodeWriteRequest {
			t.Fatalf("opcode 0x%02X, want WriteRequest", m.proto.Opcode)
		}
		wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(m.payload), nodeReader)
		if err != nil {
			t.Fatal(err)
		}
		received = append(received, chunkedWrite{len(m.payload), wr, m.payload})
		if errorAt > 0 && len(received) == errorAt {
			s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusFailure))
			return received
		}
		statuses := make([]im.AttributeStatus, 0, len(wr.Writes))
		for _, w := range wr.Writes {
			st := contract.StatusSuccess
			if status != nil {
				st = status(w)
			}
			statuses = append(statuses, im.AttributeStatus{Path: w.Path, Status: im.StatusIB{Status: st}})
		}
		s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t, statuses...))
		if !wr.MoreChunkedMessages {
			return received
		}
	}
}

func writesOf(received []chunkedWrite) []im.AttributeWrite {
	var out []im.AttributeWrite
	for _, r := range received {
		out = append(out, r.req.Writes...)
	}
	return out
}

func versioned(w interaction.WriteRequest, v datatype.DataVersion) interaction.WriteRequest {
	w.DataVersion = &v
	return w
}

func TestInteractionClientMessengerWriteChunking(t *testing.T) {
	t.Parallel()

	t.Run("chunks a write that does not fit one message and merges the statuses of all chunks", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		writes := make([]interaction.WriteRequest, 0, 10)
		for i := range 10 {
			writes = append(writes, icmWrite(datatype.AttributeID(i), icmOctets(icmEntry)))
		}
		done := writeAsync(c, writes, interaction.WriteOptions{})
		received := respondChunks(t, s, nil, 0)
		res := await(t, done)
		if res.err != nil || len(received) < 2 {
			t.Fatalf("%d chunks, %v", len(received), res.err)
		}
		for i, r := range received {
			if r.size > exchange.MaxPayloadSize || r.req.MoreChunkedMessages != (i < len(received)-1) {
				t.Fatalf("chunk %d: %d bytes, more %v", i, r.size, r.req.MoreChunkedMessages)
			}
		}
		sent := writesOf(received)
		if len(sent) != 10 || len(res.res) != 10 {
			t.Fatalf("%d writes sent, %d statuses", len(sent), len(res.res))
		}
		for i := range 10 {
			if sent[i].Path.Attribute != datatype.AttributeID(i) || res.res[i].Path.Attribute != datatype.AttributeID(i) {
				t.Fatalf("order at %d: sent %d, status %d", i, sent[i].Path.Attribute, res.res[i].Path.Attribute)
			}
		}
	})

	t.Run("leaves false flags out of every chunk when forced", func(t *testing.T) {
		t.Parallel()
		// InteractionClientMessengerTest.ts:612-624 at 2fc8945be (matter.js #5069): the
		// flags are decided before the write is chunked, so no chunk carries
		// them, and every chunk still fits the payload it was sized for.
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		writes := make([]interaction.WriteRequest, 0, 10)
		for i := range 10 {
			writes = append(writes, icmWrite(datatype.AttributeID(i), icmOctets(icmEntry)))
		}
		done := writeAsync(c, writes, interaction.WriteOptions{OmitFalseFlags: true})
		received := respondChunks(t, s, nil, 0)
		if res := await(t, done); res.err != nil || len(received) < 2 {
			t.Fatalf("%d chunks, %v", len(received), res.err)
		}
		for i, r := range received {
			tags := icmTopTags(t, r.payload)
			if slices.Contains(tags, 0) || slices.Contains(tags, 1) || !slices.Contains(tags, 3) || r.size > exchange.MaxPayloadSize {
				t.Fatalf("chunk %d: fields %v, %d bytes", i, tags, r.size)
			}
		}
	})

	t.Run("chunks a write whose statuses would not fit one WriteResponse although the request does", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		boolean := spec.Node{El: tlv.Element{Type: tlv.TypeBoolTrue, Bool: true}}
		var writes []interaction.WriteRequest
		for i := 0; ; i++ {
			next := append(append([]interaction.WriteRequest(nil), writes...), icmWrite(datatype.AttributeID(i), boolean))
			if requestSize(t, next) > exchange.MaxPayloadSize {
				break
			}
			writes = next
		}
		if worstResponseSize(t, writes) <= exchange.MaxPayloadSize {
			t.Fatal("the statuses fit one WriteResponse")
		}
		done := writeAsync(c, writes, interaction.WriteOptions{})
		received := respondChunks(t, s, nil, 0)
		if res := await(t, done); res.err != nil || len(received) < 2 {
			t.Fatalf("%d chunks, %v", len(received), res.err)
		}
		for i, r := range received {
			if worstResponseOf(t, r.req.Writes) > exchange.MaxPayloadSize {
				t.Fatalf("chunk %d's statuses do not fit one WriteResponse", i)
			}
		}
		if len(writesOf(received)) != len(writes) {
			t.Fatal("writes lost")
		}
	})

	t.Run("sends a whole list that does not fit one message as an empty REPLACE followed by ADDs", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{icmWrite(1, icmOctets(icmEntry)), icmWrite(2, icmOctetList(8))}, interaction.WriteOptions{DisableListChunking: true})
		received := respondChunks(t, s, nil, 0)
		if res := await(t, done); res.err != nil {
			t.Fatal(res.err)
		}
		first, replaced, adds := sentList(t, writesOf(received))
		if first.Path.Attribute != 1 || len(replaced) != 0 || len(adds) != 8 {
			t.Fatalf("first %d, replace %d entries, %d ADDs", first.Path.Attribute, len(replaced), len(adds))
		}
	})

	t.Run("sends a whole ACL that does not fit one message as a filled REPLACE followed by ADDs", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		acl := interaction.WriteRequest{Path: attrPath(0, 0x001F, 0x0000), Value: interaction.Raw(icmOctetList(8))}
		done := writeAsync(c, []interaction.WriteRequest{icmWrite(1, icmOctets(icmEntry)), acl}, interaction.WriteOptions{})
		received := respondChunks(t, s, nil, 0)
		if res := await(t, done); res.err != nil {
			t.Fatal(res.err)
		}
		if len(received[0].req.Writes) != 1 {
			t.Fatalf("first chunk %d writes, want the small one alone", len(received[0].req.Writes))
		}
		_, replaced, adds := sentList(t, writesOf(received))
		if len(replaced) == 0 || len(replaced)+len(adds) != 8 {
			t.Fatalf("replace %d entries, %d ADDs", len(replaced), len(adds))
		}
	})

	t.Run("sends the ADDs of a versioned list write without DataVersion once its REPLACE succeeded", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{icmWrite(2, icmOctets(icmEntry)), versioned(icmWrite(1, icmOctetList(2)), 7)}, interaction.WriteOptions{})
		received := respondChunks(t, s, nil, 0)
		if res := await(t, done); res.err != nil {
			t.Fatal(res.err)
		}
		if len(received) != 2 || len(received[0].req.Writes) != 2 || len(received[1].req.Writes) != 2 ||
			!received[0].req.MoreChunkedMessages || received[1].req.MoreChunkedMessages {
			t.Fatalf("chunks %+v", received)
		}
		if !received[0].req.Writes[1].HasDataVersion {
			t.Fatal("the REPLACE lost its DataVersion")
		}
		for _, a := range received[1].req.Writes {
			if !a.Path.ListAppend || a.HasDataVersion {
				t.Fatalf("ADD %+v", a)
			}
		}
	})

	// The cases matter.js 7d45b4db6 added in place of the two "keeps the
	// DataVersion on the ADDs …" cases (InteractionClientMessengerTest.ts
	// at 2fc8945be): the ADDs of a versioned list write whose REPLACE
	// failed are not sent (sendWriteCommand, InteractionMessenger.ts:1344-1428).
	replaceFails := func(st contract.Status) func(im.AttributeWrite) contract.Status {
		return func(w im.AttributeWrite) contract.Status {
			if !w.Path.HasListIndex {
				return st
			}
			return contract.StatusSuccess
		}
	}
	chunkWrites := func(received []chunkedWrite) [][]im.AttributeWrite {
		out := make([][]im.AttributeWrite, 0, len(received))
		for _, r := range received {
			out = append(out, r.req.Writes)
		}
		return out
	}

	t.Run("sends no ADD of a list write whose REPLACE failed and ends the write with an empty last message", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{versioned(icmWrite(1, icmOctetList(2)), 7)}, interaction.WriteOptions{})
		received := respondChunks(t, s, replaceFails(contract.StatusDataVersionMismatch), 0)
		res := await(t, done)
		if len(received) != 2 || len(received[0].req.Writes) != 1 || len(received[1].req.Writes) != 0 ||
			!received[0].req.MoreChunkedMessages || received[1].req.MoreChunkedMessages {
			t.Fatalf("chunks %+v; want the REPLACE, then an empty last message", chunkWrites(received))
		}
		if len(res.res) != 3 {
			t.Fatalf("statuses %+v; want 3", res.res)
		}
		for i, st := range res.res {
			isAdd := i > 0
			if st.Status != contract.StatusDataVersionMismatch || st.Path.ListAppend != isAdd || st.Received == isAdd {
				t.Fatalf("status %d: %+v; want DataVersionMismatch, ADD %v, received %v", i, st, isAdd, !isAdd)
			}
		}
	})

	// "passes on the peer's error for a write without AttributeDataIBs"
	// has no port here: it drives sendWriteCommand directly, and Write
	// refuses a write without attributes before anything is sent
	// (formulateWrite, ErrMalformedRequest).

	t.Run("ignores a status response to the empty last message of a list write whose REPLACE failed", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{versioned(icmWrite(1, icmOctetList(2)), 7)}, interaction.WriteOptions{})
		received := respondChunks(t, s, replaceFails(contract.StatusConstraintError), 2)
		res := await(t, done)
		if res.err != nil {
			t.Fatalf("write: %v, want the answer to the empty last message ignored", res.err)
		}
		if len(received) != 2 || len(received[1].req.Writes) != 0 {
			t.Fatalf("chunks %+v", chunkWrites(received))
		}
		if len(res.res) != 3 {
			t.Fatalf("statuses %+v; want 3", res.res)
		}
		for _, st := range res.res {
			if st.Status != contract.StatusConstraintError {
				t.Fatalf("statuses %+v; want ConstraintError each", res.res)
			}
		}
	})

	t.Run("ignores an unexpected answer to the empty last message of a list write whose REPLACE failed", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{versioned(icmWrite(1, icmOctetList(2)), 7)}, interaction.WriteOptions{})
		for {
			m := s.next(t)
			wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(m.payload), nodeReader)
			if err != nil {
				t.Fatal(err)
			}
			if len(wr.Writes) == 0 {
				s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeInvokeResponse, nil)
				break
			}
			statuses := make([]im.AttributeStatus, 0, len(wr.Writes))
			for _, w := range wr.Writes {
				statuses = append(statuses, im.AttributeStatus{Path: w.Path, Status: im.StatusIB{Status: contract.StatusConstraintError}})
			}
			s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeWriteResponse, writeResponse(t, statuses...))
		}
		res := await(t, done)
		if res.err != nil || len(res.res) != 3 {
			t.Fatalf("write: %+v, %v; want 3 statuses and no error", res.res, res.err)
		}
		for _, st := range res.res {
			if st.Status != contract.StatusConstraintError {
				t.Fatalf("statuses %+v; want ConstraintError each", res.res)
			}
		}
	})

	t.Run("skips the chunks that only held ADDs of a list whose REPLACE failed", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		done := writeAsync(c, []interaction.WriteRequest{versioned(icmWrite(1, icmOctetList(200)), 7), icmWrite(2, icmOctets(icmEntry))}, interaction.WriteOptions{})
		received := respondChunks(t, s, func(w im.AttributeWrite) contract.Status {
			if !w.Path.HasListIndex && w.Path.Attribute == 1 {
				return contract.StatusConstraintError
			}
			return contract.StatusSuccess
		}, 0)
		res := await(t, done)
		if len(received) != 2 || len(received[0].req.Writes) != 1 || received[0].req.Writes[0].Path.Attribute != 1 ||
			len(received[1].req.Writes) != 1 || received[1].req.Writes[0].Path.Attribute != 2 ||
			!received[0].req.MoreChunkedMessages || received[1].req.MoreChunkedMessages {
			t.Fatalf("chunks %+v; want the REPLACE, then the write after the list", chunkWrites(received))
		}
		if len(res.res) != 202 {
			t.Fatalf("%d statuses, want 202", len(res.res))
		}
		for i, st := range res.res {
			want := contract.StatusConstraintError
			if i == 201 {
				want = contract.StatusSuccess
			}
			if st.Status != want {
				t.Fatalf("status %d: %v, want %v", i, st.Status, want)
			}
		}
	})

	t.Run("sends no ADD of a versioned ACL write whose filled REPLACE failed", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		acl := versioned(interaction.WriteRequest{Path: attrPath(0, 0x001F, 0x0000), Value: interaction.Raw(icmOctetList(8))}, 7)
		done := writeAsync(c, []interaction.WriteRequest{acl}, interaction.WriteOptions{})
		received := respondChunks(t, s, replaceFails(contract.StatusConstraintError), 0)
		res := await(t, done)
		if len(received) != 2 || len(received[0].req.Writes) != 1 || received[0].req.Writes[0].Path.HasListIndex || len(received[1].req.Writes) != 0 {
			t.Fatalf("chunks %+v; want the filled REPLACE, then an empty last message", chunkWrites(received))
		}
		replaced := received[0].req.Writes[0].Value.Value.(spec.Node).Children
		if len(replaced) == 0 {
			t.Fatal("the REPLACE carries no entry")
		}
		if len(res.res) != 1+8-len(replaced) {
			t.Fatalf("%d statuses, want %d", len(res.res), 1+8-len(replaced))
		}
		for _, st := range res.res {
			if st.Status != contract.StatusConstraintError {
				t.Fatalf("statuses %+v; want ConstraintError each", res.res)
			}
		}
	})

	t.Run("sends the ADDs of a repeated list write whose first REPLACE failed and second succeeded", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		replaces := 0
		done := writeAsync(c, []interaction.WriteRequest{
			versioned(icmWrite(1, icmOctetList(1)), 7), versioned(icmWrite(1, icmOctetList(1)), 7),
		}, interaction.WriteOptions{})
		received := respondChunks(t, s, func(w im.AttributeWrite) contract.Status {
			if !w.Path.HasListIndex {
				replaces++
				if replaces == 1 {
					return contract.StatusConstraintError
				}
			}
			return contract.StatusSuccess
		}, 0)
		await(t, done)
		if len(received) != 3 {
			t.Fatalf("chunks %+v, want 3", chunkWrites(received))
		}
		c1, c2, c3 := received[0].req.Writes, received[1].req.Writes, received[2].req.Writes
		if len(c1) != 1 || c1[0].Path.HasListIndex || len(c2) != 1 || c2[0].Path.HasListIndex ||
			len(c3) != 1 || !c3[0].Path.ListAppend || c3[0].HasDataVersion {
			t.Fatalf("chunks %+v / %+v / %+v; want REPLACE, REPLACE, the second's ADD without DataVersion", c1, c2, c3)
		}
	})

	t.Run("sends no ADD of a repeated list write whose second REPLACE failed", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		replaces := 0
		done := writeAsync(c, []interaction.WriteRequest{
			versioned(icmWrite(1, icmOctetList(1)), 7), versioned(icmWrite(1, icmOctetList(1)), 7), icmWrite(2, icmOctets(icmEntry)),
		}, interaction.WriteOptions{})
		received := respondChunks(t, s, func(w im.AttributeWrite) contract.Status {
			if !w.Path.HasListIndex {
				replaces++
				if replaces > 1 {
					return contract.StatusConstraintError
				}
			}
			return contract.StatusSuccess
		}, 0)
		await(t, done)
		if len(received) != 3 {
			t.Fatalf("chunks %+v, want 3", chunkWrites(received))
		}
		c1, c2, c3 := received[0].req.Writes, received[1].req.Writes, received[2].req.Writes
		if len(c1) != 1 || len(c2) != 2 || !c2[0].Path.ListAppend || c2[0].HasDataVersion || c2[1].Path.HasListIndex ||
			len(c3) != 1 || c3[0].Path.Attribute != 2 {
			t.Fatalf("chunks %+v / %+v / %+v; want REPLACE, the first's ADD without DataVersion and the second REPLACE, the write after the list", c1, c2, c3)
		}
	})

	for _, flags := range []struct {
		name string
		opts interaction.WriteOptions
	}{{"timedRequest", interaction.WriteOptions{Timed: true}}, {"suppressResponse", interaction.WriteOptions{SuppressResponse: true}}} {
		t.Run("sends a versioned list write with "+flags.name+" that fits one message unchanged", func(t *testing.T) {
			t.Parallel()
			s := newScripted(t)
			c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
			done := writeAsync(c, []interaction.WriteRequest{versioned(icmWrite(1, icmOctetList(2)), 7)}, flags.opts)
			if flags.opts.Timed {
				m := s.next(t)
				if m.proto.Opcode != im.OpcodeTimedRequest {
					t.Fatalf("opcode 0x%02X, want TimedRequest", m.proto.Opcode)
				}
				s.reply(t, m, im.InteractionModelProtocolID, im.OpcodeStatusResponse, statusResponse(t, contract.StatusSuccess))
			}
			var received []chunkedWrite
			if flags.opts.SuppressResponse {
				m := s.next(t)
				wr, err := im.UnmarshalWriteRequestTLV(tlv.NewDecoder(m.payload), nodeReader)
				if err != nil {
					t.Fatal(err)
				}
				received = append(received, chunkedWrite{len(m.payload), wr, m.payload})
				s.ack(t, m)
			} else {
				received = respondChunks(t, s, nil, 0)
			}
			if res := await(t, done); res.err != nil {
				t.Fatal(res.err)
			}
			if len(received) != 1 || len(received[0].req.Writes) != 3 || received[0].req.MoreChunkedMessages {
				t.Fatalf("chunks %+v; want the write as one message", chunkWrites(received))
			}
			for _, w := range received[0].req.Writes {
				if !w.HasDataVersion {
					t.Fatalf("write %+v lost its DataVersion", w)
				}
			}
		})
	}

	t.Run("stops sending chunks when the peer answers a chunk with an error status", func(t *testing.T) {
		t.Parallel()
		s := newScripted(t)
		c := interaction.Bind(interaction.SessionProvider(s.mgr, s.session), interaction.Config{})
		writes := make([]interaction.WriteRequest, 0, 10)
		for i := range 10 {
			writes = append(writes, icmWrite(datatype.AttributeID(i), icmOctets(icmEntry)))
		}
		done := writeAsync(c, writes, interaction.WriteOptions{})
		received := respondChunks(t, s, nil, 2)
		var se *interaction.StatusError
		if res := await(t, done); !errors.As(res.err, &se) || len(received) != 2 {
			t.Fatalf("%d chunks, %v", len(received), res.err)
		}
	})
}

// sentList is sentList of InteractionClientMessengerTest.ts:691-699: the
// first write, the REPLACE's entries and the ADDs, each ADD of ENTRY on
// the REPLACE's path.
func sentList(t *testing.T, writes []im.AttributeWrite) (first im.AttributeWrite, replaced []spec.Node, adds []im.AttributeWrite) {
	t.Helper()
	if len(writes) < 2 {
		t.Fatalf("%d writes", len(writes))
	}
	first, replace, adds := writes[0], writes[1], writes[2:]
	if replace.Path.HasListIndex {
		t.Fatalf("REPLACE with a list index: %+v", replace.Path)
	}
	for _, a := range adds {
		n := a.Value.Value.(spec.Node)
		if !a.Path.ListAppend || !sameAttr(a.Path, replace.Path) || !bytes.Equal(n.El.Octets, icmEntry) {
			t.Fatalf("ADD %+v", a.Path)
		}
	}
	return first, replace.Value.Value.(spec.Node).Children, adds
}

func sameAttr(a, b im.ConcreteAttributePath) bool {
	return a.Endpoint == b.Endpoint && a.Cluster == b.Cluster && a.Attribute == b.Attribute
}

// requestSize is the size of the one WriteRequest of writes.
func requestSize(t *testing.T, writes []interaction.WriteRequest) int {
	t.Helper()
	req := im.WriteRequest{}
	for _, w := range writes {
		req.Writes = append(req.Writes, im.AttributeWrite{Path: w.Path, Value: im.AttributeValue{Value: w.Value}})
	}
	return len(encode(t, func(e *tlv.Encoder) {
		req.MarshalTLV(e, versiontest.IM(), func(e *tlv.Encoder, tag tlv.Tag, v im.AttributeValue) error {
			v.Value.(spec.Encodable).EncodeTLV(e, tag)
			return nil
		})
	}))
}

// worstResponseSize and worstResponseOf are worstResponseSize of
// InteractionClientMessengerTest.ts:659-666: the WriteResponse with every
// status Failure with a cluster status.
func worstResponseSize(t *testing.T, writes []interaction.WriteRequest) int {
	t.Helper()
	paths := make([]im.AttributeWrite, 0, len(writes))
	for _, w := range writes {
		paths = append(paths, im.AttributeWrite{Path: w.Path})
	}
	return worstResponseOf(t, paths)
}

func worstResponseOf(t *testing.T, writes []im.AttributeWrite) int {
	t.Helper()
	resp := im.WriteResponse{}
	for _, w := range writes {
		resp.Responses = append(resp.Responses, im.AttributeStatus{Path: w.Path, Status: im.StatusIB{Status: contract.StatusFailure, ClusterStatus: uint8(contract.StatusFailure), HasClusterStatus: true}})
	}
	return len(encode(t, versiontest.At(resp.MarshalTLV)))
}
