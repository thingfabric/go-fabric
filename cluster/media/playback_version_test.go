// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package media_test

import (
	"reflect"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/spec"
	mpdef "thingfabric.dev/go-fabric/cluster/spec/mediaplayback"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
	"thingfabric.dev/go-fabric/internal/wrapseam"
)

// TestPlaybackContentByVersion: AvailableCommands and ContentInfo are there at
// the next Matter version, whatever the features, the empty list and null until
// the host states a value; at the current one the same state leaves them out.
func TestPlaybackContentByVersion(t *testing.T) {
	t.Parallel()
	content := []datatype.AttributeID{mpdef.AttrAvailableCommands, mpdef.AttrContentInfo}
	stated := mpdef.State{
		AvailableCommands: &[]uint32{uint32(mpdef.CmdPlay), uint32(mpdef.CmdPause)},
		ContentInfo:       &mpdef.ContentInfoStruct{ContentType: mpdef.MediaTypeMusic},
	}

	now, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.Profile(), Port: &basicTransport{}, Initial: stated})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range content {
		if v, ok := now.MatterRead(t.Context(), id); ok || slices.Contains(now.MatterDescribe().Attributes, id) {
			t.Errorf("Matter %s serves attribute 0x%04X: %v", versiontest.Current, id, v)
		}
	}

	next, err := media.NewPlayback(media.PlaybackConfig{Version: versiontest.NextProfile(), Port: &basicTransport{}})
	if err != nil {
		t.Fatal(err)
	}
	read := func(id datatype.AttributeID) any {
		t.Helper()
		v, ok := next.MatterRead(t.Context(), id)
		if !ok || !slices.Contains(next.MatterDescribe().Attributes, id) {
			t.Fatalf("attribute 0x%04X is not served", id)
		}
		return v
	}
	if v := reflect.ValueOf(read(mpdef.AttrAvailableCommands)); v.Kind() != reflect.Slice || v.Len() != 0 || v.IsNil() {
		t.Errorf("AvailableCommands %v, want the empty list", v)
	}
	if v := read(mpdef.AttrContentInfo); v != nil {
		t.Errorf("ContentInfo %v, want null", v)
	}

	ctx := contract.WithSubject(t.Context(), contract.InternalSubject())
	typed := wrapseam.Wrap[mpdef.Server](next)
	if err := typed.Set(ctx, mpdef.Patch{
		AvailableCommands: new(spec.ValueOf(*stated.AvailableCommands)), ContentInfo: new(spec.ValueOf(*stated.ContentInfo)),
	}); err != nil {
		t.Fatal(err)
	}
	if st := next.State(ctx); !reflect.DeepEqual(st.AvailableCommands, stated.AvailableCommands) || !reflect.DeepEqual(st.ContentInfo, stated.ContentInfo) {
		t.Errorf("state %+v", st)
	}
	// A null the host states outlives a command that does not touch it.
	if err := typed.Set(ctx, mpdef.Patch{AvailableCommands: &spec.Nullable[[]uint32]{Null: true}}); err != nil {
		t.Fatal(err)
	}
	if _, err := next.MatterInvoke(ctx, mpdef.CmdPlay, nil); err != nil {
		t.Fatal(err)
	}
	if v := read(mpdef.AttrAvailableCommands); v != nil {
		t.Errorf("AvailableCommands %v after a command, want the host's null", v)
	}
}
