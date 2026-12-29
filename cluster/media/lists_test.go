// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0; from connectedhomeip, Copyright 2021 Project CHIP Authors, Apache-2.0.

package media_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"thingfabric.dev/go-fabric/cluster/media"
	"thingfabric.dev/go-fabric/cluster/spec"
	outputdef "thingfabric.dev/go-fabric/cluster/spec/audiooutput"
	channeldef "thingfabric.dev/go-fabric/cluster/spec/channel"
	inputdef "thingfabric.dev/go-fabric/cluster/spec/mediainput"
	"thingfabric.dev/go-fabric/cluster/spec/spectest"
	targetdef "thingfabric.dev/go-fabric/cluster/spec/targetnavigator"
	"thingfabric.dev/go-fabric/contract"
	"thingfabric.dev/go-fabric/datatype"
	"thingfabric.dev/go-fabric/internal/versiontest"
)

// --- AudioOutput -------------------------------------------------------

type outputs struct {
	renames []outputdef.RenameOutputRequest
}

func (o *outputs) SelectOutput(_ context.Context, st *outputdef.State, req outputdef.SelectOutputRequest) error {
	for _, out := range st.OutputList {
		if out.Index == req.Index {
			st.CurrentOutput = req.Index
			return nil
		}
	}
	return errPort
}

func (o *outputs) RenameOutput(_ context.Context, st *outputdef.State, req outputdef.RenameOutputRequest) error {
	o.renames = append(o.renames, req)
	for i := range st.OutputList {
		if st.OutputList[i].Index == req.Index {
			st.OutputList[i].Name = req.Name
		}
	}
	return nil
}

type selectOnlyOutputs struct{ inner outputs }

func (s *selectOnlyOutputs) SelectOutput(ctx context.Context, st *outputdef.State, req outputdef.SelectOutputRequest) error {
	return s.inner.SelectOutput(ctx, st, req)
}

func hdmiOutputs() []outputdef.OutputInfoStruct {
	return []outputdef.OutputInfoStruct{
		{Index: 1, OutputType: outputdef.OutputTypeHdmi, Name: "HDMI"},
		{Index: 2, OutputType: outputdef.OutputTypeHdmi, Name: "HDMI"},
	}
}

// TestAudioOutput: SelectOutput and RenameOutput reach the port, whose
// change to the list and the current output the attributes then read; a
// renamed entry does not alias the state the host handed in.
func TestAudioOutput(t *testing.T) {
	t.Parallel()
	port := &outputs{}
	initial := hdmiOutputs()
	srv, err := media.NewOutputs(media.OutputsConfig{
		Version: versiontest.Profile(),
		Port:    port, Features: outputdef.FeatureNameUpdates,
		Initial: outputdef.State{OutputList: initial, CurrentOutput: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, outputdef.Definition(versiontest.Profile()), uint32(outputdef.FeatureNameUpdates))
	if _, err := invoke(t, srv, outputdef.Definition(versiontest.Profile()), outputdef.CmdSelectOutput, outputdef.SelectOutputRequest{Index: 2}); err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, outputdef.AttrCurrentOutput); v != uint8(2) {
		t.Errorf("CurrentOutput %v", v)
	}
	_, err = invoke(t, srv, outputdef.Definition(versiontest.Profile()), outputdef.CmdSelectOutput, outputdef.SelectOutputRequest{Index: 9})
	wantStatus(t, err, contract.StatusFailure)
	if _, err := invoke(t, srv, outputdef.Definition(versiontest.Profile()), outputdef.CmdRenameOutput, outputdef.RenameOutputRequest{Index: 1, Name: "CertTest"}); err != nil {
		t.Fatal(err)
	}
	list := read(t, srv, outputdef.AttrOutputList).(spec.List[outputdef.OutputInfoStruct])
	if list[0].Name != "CertTest" || initial[0].Name != "HDMI" {
		t.Errorf("OutputList %+v, initial %+v", list, initial)
	}
	spectest.RoundTripAttribute(t, outputdef.Definition(versiontest.Profile()), outputdef.AttrOutputList, list)
	if len(port.renames) != 1 || port.renames[0].Name != "CertTest" {
		t.Errorf("renames %+v", port.renames)
	}
	if st := srv.State(context.Background()); st.CurrentOutput != 2 || st.OutputList[0].Name != "CertTest" {
		t.Errorf("State %+v", st)
	}
}

// TestAudioOutputConstruction: no OutputList is ErrMissingState; NameUpdates
// without RenameOutput is ErrNotImplemented; without NU RenameOutput is not
// accepted.
func TestAudioOutputConstruction(t *testing.T) {
	t.Parallel()
	if _, err := media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile(), Port: &outputs{}}); !errors.Is(err, media.ErrMissingState) {
		t.Errorf("no OutputList: %v", err)
	}
	if _, err := media.NewOutputs(media.OutputsConfig{
		Version: versiontest.Profile(),
		Port:    &selectOnlyOutputs{}, Features: outputdef.FeatureNameUpdates,
		Initial: outputdef.State{OutputList: hdmiOutputs()},
	}); !errors.Is(err, media.ErrNotImplemented) {
		t.Errorf("NU without RenameOutput: %v", err)
	}
	srv, err := media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile(), Port: &outputs{}, Initial: outputdef.State{OutputList: hdmiOutputs()}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = invoke(t, srv, outputdef.Definition(versiontest.Profile()), outputdef.CmdRenameOutput, outputdef.RenameOutputRequest{Index: 1, Name: "x"})
	wantStatus(t, err, contract.StatusUnsupportedCommand)
	if _, err := media.NewOutputs(media.OutputsConfig{Version: versiontest.Profile()}); !errors.Is(err, media.ErrNilPort) {
		t.Errorf("no port: %v", err)
	}
}

// --- MediaInput --------------------------------------------------------

type inputs struct{ shown, hidden int }

func (p *inputs) SelectInput(_ context.Context, st *inputdef.State, req inputdef.SelectInputRequest) error {
	st.CurrentInput = req.Index
	return nil
}

func (p *inputs) ShowInputStatus(context.Context, *inputdef.State) error {
	p.shown++
	return nil
}

func (p *inputs) HideInputStatus(context.Context, *inputdef.State) error {
	p.hidden++
	return nil
}

func (p *inputs) RenameInput(_ context.Context, st *inputdef.State, req inputdef.RenameInputRequest) error {
	for i := range st.InputList {
		if st.InputList[i].Index == req.Index {
			st.InputList[i].Name = req.Name
			return nil
		}
	}
	return contract.StatusError{Status: contract.StatusInvalidCommand}
}

type fixedInputs struct{ inner inputs }

func (p *fixedInputs) SelectInput(ctx context.Context, st *inputdef.State, req inputdef.SelectInputRequest) error {
	return p.inner.SelectInput(ctx, st, req)
}

func (p *fixedInputs) ShowInputStatus(ctx context.Context, st *inputdef.State) error {
	return p.inner.ShowInputStatus(ctx, st)
}

func (p *fixedInputs) HideInputStatus(ctx context.Context, st *inputdef.State) error {
	return p.inner.HideInputStatus(ctx, st)
}

// TestMediaInput: the four commands reach the port; the state it changes
// is what InputList and CurrentInput read.
func TestMediaInput(t *testing.T) {
	t.Parallel()
	port := &inputs{}
	list := []inputdef.InputInfoStruct{
		{Index: 1, InputType: inputdef.InputTypeHdmi, Name: "HDMI", Description: "HDMI 1"},
		{Index: 2, InputType: inputdef.InputTypeHdmi, Name: "HDMI", Description: "HDMI 2"},
	}
	srv, err := media.NewInputs(media.InputsConfig{
		Version: versiontest.Profile(),
		Port:    port, Features: inputdef.FeatureNameUpdates,
		Initial: inputdef.State{InputList: list, CurrentInput: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, inputdef.Definition(versiontest.Profile()), uint32(inputdef.FeatureNameUpdates))
	if _, err := invoke(t, srv, inputdef.Definition(versiontest.Profile()), inputdef.CmdSelectInput, inputdef.SelectInputRequest{Index: 2}); err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, inputdef.AttrCurrentInput); v != uint8(2) {
		t.Errorf("CurrentInput %v", v)
	}
	for _, cmd := range []datatype.CommandID{inputdef.CmdShowInputStatus, inputdef.CmdHideInputStatus} {
		var req spec.Encodable = inputdef.ShowInputStatusRequest{}
		if cmd == inputdef.CmdHideInputStatus {
			req = inputdef.HideInputStatusRequest{}
		}
		if _, err := invoke(t, srv, inputdef.Definition(versiontest.Profile()), cmd, req); err != nil {
			t.Fatal(err)
		}
	}
	if port.shown != 1 || port.hidden != 1 {
		t.Errorf("shown %d, hidden %d", port.shown, port.hidden)
	}
	if _, err := invoke(t, srv, inputdef.Definition(versiontest.Profile()), inputdef.CmdRenameInput, inputdef.RenameInputRequest{Index: 1, Name: "A1"}); err != nil {
		t.Fatal(err)
	}
	if got := read(t, srv, inputdef.AttrInputList).(spec.List[inputdef.InputInfoStruct]); got[0].Name != "A1" || list[0].Name != "HDMI" {
		t.Errorf("InputList %+v", got)
	}
	_, err = invoke(t, srv, inputdef.Definition(versiontest.Profile()), inputdef.CmdRenameInput, inputdef.RenameInputRequest{Index: 7, Name: "A1"})
	wantStatus(t, err, contract.StatusInvalidCommand)

	if _, err := media.NewInputs(media.InputsConfig{
		Version: versiontest.Profile(),
		Port:    &fixedInputs{}, Features: inputdef.FeatureNameUpdates,
		Initial: inputdef.State{InputList: list},
	}); !errors.Is(err, media.ErrNotImplemented) {
		t.Errorf("NU without RenameInput: %v", err)
	}
	if _, err := media.NewInputs(media.InputsConfig{Version: versiontest.Profile(), Port: &fixedInputs{}}); !errors.Is(err, media.ErrMissingState) {
		t.Errorf("no InputList: %v", err)
	}
	if _, err := media.NewInputs(media.InputsConfig{Version: versiontest.Profile()}); !errors.Is(err, media.ErrNilPort) {
		t.Errorf("no port: %v", err)
	}
}

// --- TargetNavigator ---------------------------------------------------

type targets struct{}

func (targets) NavigateTarget(_ context.Context, st *targetdef.State, req targetdef.NavigateTargetRequest) (targetdef.NavigateTargetResponse, error) {
	for _, tg := range st.TargetList {
		if tg.Identifier == req.Target {
			st.CurrentTarget = req.Target
			return targetdef.NavigateTargetResponse{Status: targetdef.StatusSuccess, Data: spectest.Ptr("data response")}, nil
		}
	}
	return targetdef.NavigateTargetResponse{Status: targetdef.StatusTargetNotFound, Data: spectest.Ptr("error")}, nil
}

// TestTargetNavigator: NavigateTarget reaches the port and its response
// goes out; CurrentTarget follows the port.
func TestTargetNavigator(t *testing.T) {
	t.Parallel()
	srv, err := media.NewTargets(media.TargetsConfig{
		Version:    versiontest.Profile(),
		Port:       targets{},
		Attributes: []datatype.AttributeID{targetdef.AttrCurrentTarget},
		Events:     []datatype.EventID{targetdef.EventTargetUpdated},
		Initial: targetdef.State{
			TargetList:    []targetdef.TargetInfoStruct{{Identifier: 1, Name: "home"}, {Identifier: 2, Name: "settings"}},
			CurrentTarget: 0xFF,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, targetdef.Definition(versiontest.Profile()), 0)
	if v := read(t, srv, targetdef.AttrCurrentTarget); v != uint8(0xFF) {
		t.Errorf("CurrentTarget %v", v)
	}
	resp, err := invoke(t, srv, targetdef.Definition(versiontest.Profile()), targetdef.CmdNavigateTarget, targetdef.NavigateTargetRequest{Target: 2})
	if err != nil {
		t.Fatal(err)
	}
	wantResponse(t, targetdef.Definition(versiontest.Profile()), uint32(targetdef.CmdNavigateTargetResponse), resp.(targetdef.NavigateTargetResponse),
		targetdef.NavigateTargetResponse{Status: targetdef.StatusSuccess, Data: spectest.Ptr("data response")})
	if v := read(t, srv, targetdef.AttrCurrentTarget); v != uint8(2) {
		t.Errorf("CurrentTarget %v", v)
	}
	resp, _ = invoke(t, srv, targetdef.Definition(versiontest.Profile()), targetdef.CmdNavigateTarget, targetdef.NavigateTargetRequest{Target: 9})
	if resp.(targetdef.NavigateTargetResponse).Status != targetdef.StatusTargetNotFound {
		t.Errorf("unknown target: %+v", resp)
	}
	ev := &emitted{}
	srv.SetMatterEventEmitter(ev)
	srv.SetEndpoint(0) // mounted, as the bridge mounts it (EmitEvent needs the endpoint)
	if err := srv.EmitTargetUpdated(context.Background(), targetdef.TargetUpdatedEvent{CurrentTarget: spectest.Ptr(uint8(2))}); err != nil || len(ev.events) != 1 {
		t.Errorf("TargetUpdated: %v %+v", err, ev.events)
	}
	if _, err := media.NewTargets(media.TargetsConfig{Version: versiontest.Profile(), Port: targets{}}); !errors.Is(err, media.ErrMissingState) {
		t.Errorf("no TargetList: %v", err)
	}
	if _, err := media.NewTargets(media.TargetsConfig{Version: versiontest.Profile()}); !errors.Is(err, media.ErrNilPort) {
		t.Errorf("no port: %v", err)
	}
}

// --- Channel -----------------------------------------------------------

type tuner struct {
	recorded []string
}

func (tn *tuner) ChangeChannel(_ context.Context, st *channeldef.State, req channeldef.ChangeChannelRequest) (channeldef.ChangeChannelResponse, error) {
	var hits []channeldef.ChannelInfoStruct
	for _, c := range st.ChannelList {
		if c.Name != nil && *c.Name == req.Match {
			hits = append(hits, c)
		}
	}
	switch len(hits) {
	case 0:
		return channeldef.ChangeChannelResponse{Status: channeldef.StatusNoMatches}, nil
	case 1:
		st.CurrentChannel = &hits[0]
		return channeldef.ChangeChannelResponse{Status: channeldef.StatusSuccess}, nil
	}
	return channeldef.ChangeChannelResponse{Status: channeldef.StatusMultipleMatches}, nil
}

func (tn *tuner) ChangeChannelByNumber(_ context.Context, st *channeldef.State, req channeldef.ChangeChannelByNumberRequest) error {
	for i, c := range st.ChannelList {
		if c.MajorNumber == req.MajorNumber && c.MinorNumber == req.MinorNumber {
			st.CurrentChannel = &st.ChannelList[i]
			return nil
		}
	}
	return errPort
}

func (tn *tuner) SkipChannel(_ context.Context, st *channeldef.State, req channeldef.SkipChannelRequest) error {
	i := slices.IndexFunc(st.ChannelList, func(c channeldef.ChannelInfoStruct) bool {
		return st.CurrentChannel != nil && c.MajorNumber == st.CurrentChannel.MajorNumber && c.MinorNumber == st.CurrentChannel.MinorNumber
	})
	n := len(st.ChannelList)
	st.CurrentChannel = &st.ChannelList[((i+int(req.Count))%n+n)%n]
	return nil
}

func (tn *tuner) GetProgramGuide(_ context.Context, _ *channeldef.State, _ channeldef.GetProgramGuideRequest) (channeldef.ProgramGuideResponse, error) {
	return channeldef.ProgramGuideResponse{ProgramList: []channeldef.ProgramStruct{}}, nil
}

func (tn *tuner) RecordProgram(_ context.Context, _ *channeldef.State, req channeldef.RecordProgramRequest) error {
	tn.recorded = append(tn.recorded, req.ProgramIdentifier)
	return nil
}

func (tn *tuner) CancelRecordProgram(_ context.Context, _ *channeldef.State, req channeldef.CancelRecordProgramRequest) error {
	tn.recorded = slices.DeleteFunc(tn.recorded, func(id string) bool { return id == req.ProgramIdentifier })
	return nil
}

type basicTuner struct{ inner tuner }

func (b *basicTuner) ChangeChannel(ctx context.Context, st *channeldef.State, req channeldef.ChangeChannelRequest) (channeldef.ChangeChannelResponse, error) {
	return b.inner.ChangeChannel(ctx, st, req)
}

func (b *basicTuner) ChangeChannelByNumber(ctx context.Context, st *channeldef.State, req channeldef.ChangeChannelByNumberRequest) error {
	return b.inner.ChangeChannelByNumber(ctx, st, req)
}

func (b *basicTuner) SkipChannel(ctx context.Context, st *channeldef.State, req channeldef.SkipChannelRequest) error {
	return b.inner.SkipChannel(ctx, st, req)
}

// channels are three of the channels connectedhomeip's example app has
// (examples/chef/common/clusters/channel/ChannelManager.cpp:38-60).
func channels() []channeldef.ChannelInfoStruct {
	return []channeldef.ChannelInfoStruct{
		{MajorNumber: 6, MinorNumber: 0, Name: spectest.Ptr("ABC")},
		{MajorNumber: 9, MinorNumber: 1, Name: spectest.Ptr("PBS")},
		{MajorNumber: 9, MinorNumber: 2, Name: spectest.Ptr("PBS Kids")},
	}
}

// TestChannel: the channel commands reach the port; CurrentChannel and the
// responses follow it (the CHANNEL-5.2 / 5.3 sequence).
func TestChannel(t *testing.T) {
	t.Parallel()
	port := &tuner{}
	list := channels()
	srv, err := media.NewChannels(media.ChannelsConfig{
		Version:    versiontest.Profile(),
		Port:       port,
		Features:   channeldef.FeatureChannelList | channeldef.FeatureLineupInfo | channeldef.FeatureElectronicGuide | channeldef.FeatureRecordProgram,
		Attributes: []datatype.AttributeID{channeldef.AttrCurrentChannel},
		Initial: channeldef.State{
			ChannelList:    list,
			Lineup:         &channeldef.LineupInfoStruct{OperatorName: "Comcast", LineupInfoType: channeldef.LineupInfoTypeMso},
			CurrentChannel: &list[0],
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	spectest.CheckServer(t, srv, channeldef.Definition(versiontest.Profile()), 0xF)
	if _, err := invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdChangeChannelByNumber, channeldef.ChangeChannelByNumberRequest{MajorNumber: 9, MinorNumber: 1}); err != nil {
		t.Fatal(err)
	}
	if c := read(t, srv, channeldef.AttrCurrentChannel).(channeldef.ChannelInfoStruct); c.MajorNumber != 9 || c.MinorNumber != 1 {
		t.Errorf("CurrentChannel %+v", c)
	}
	_, err = invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdChangeChannelByNumber, channeldef.ChangeChannelByNumberRequest{MajorNumber: 1, MinorNumber: 1})
	wantStatus(t, err, contract.StatusFailure)
	if _, err := invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdSkipChannel, channeldef.SkipChannelRequest{Count: -2}); err != nil {
		t.Fatal(err)
	}
	if c := read(t, srv, channeldef.AttrCurrentChannel).(channeldef.ChannelInfoStruct); c.MajorNumber != 9 || c.MinorNumber != 2 {
		t.Errorf("CurrentChannel after SkipChannel(-2) %+v", c)
	}
	resp, err := invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdChangeChannel, channeldef.ChangeChannelRequest{Match: "ABC"})
	if err != nil {
		t.Fatal(err)
	}
	wantResponse(t, channeldef.Definition(versiontest.Profile()), uint32(channeldef.CmdChangeChannelResponse), resp.(channeldef.ChangeChannelResponse),
		channeldef.ChangeChannelResponse{Status: channeldef.StatusSuccess})
	resp, _ = invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdChangeChannel, channeldef.ChangeChannelRequest{Match: "none"})
	if resp.(channeldef.ChangeChannelResponse).Status != channeldef.StatusNoMatches {
		t.Errorf("no match: %+v", resp)
	}
	if v := read(t, srv, channeldef.AttrLineup).(channeldef.LineupInfoStruct); v.OperatorName != "Comcast" {
		t.Errorf("Lineup %+v", v)
	}
	resp, err = invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdGetProgramGuide, channeldef.GetProgramGuideRequest{StartTime: 0, EndTime: 3600})
	if err != nil {
		t.Fatal(err)
	}
	spectest.RoundTripCommand(t, channeldef.Definition(versiontest.Profile()), channeldef.CmdProgramGuideResponse, spec.Response, resp.(channeldef.ProgramGuideResponse))
	if _, err := invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdRecordProgram, channeldef.RecordProgramRequest{ProgramIdentifier: "p1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdCancelRecordProgram, channeldef.CancelRecordProgramRequest{ProgramIdentifier: "p1"}); err != nil {
		t.Fatal(err)
	}
	if len(port.recorded) != 0 {
		t.Errorf("recorded %v", port.recorded)
	}
}

// TestChannelDefaults: ChannelList defaults to the empty list
// (channel.element.ts:31), Lineup and CurrentChannel to null; EG without
// the guide is ErrNotImplemented, and without EG GetProgramGuide is not
// accepted.
func TestChannelDefaults(t *testing.T) {
	t.Parallel()
	srv, err := media.NewChannels(media.ChannelsConfig{
		Version: versiontest.Profile(),
		Port:    &basicTuner{}, Features: channeldef.FeatureChannelList | channeldef.FeatureLineupInfo,
		Attributes: []datatype.AttributeID{channeldef.AttrCurrentChannel},
	})
	if err != nil {
		t.Fatal(err)
	}
	if v := read(t, srv, channeldef.AttrChannelList).(spec.List[channeldef.ChannelInfoStruct]); v == nil || len(v) != 0 {
		t.Errorf("ChannelList %#v, want the empty list", v)
	}
	if v := read(t, srv, channeldef.AttrLineup); v != nil {
		t.Errorf("Lineup %v, want null", v)
	}
	if v := read(t, srv, channeldef.AttrCurrentChannel); v != nil {
		t.Errorf("CurrentChannel %v, want null", v)
	}
	_, err = invoke(t, srv, channeldef.Definition(versiontest.Profile()), channeldef.CmdGetProgramGuide, channeldef.GetProgramGuideRequest{})
	wantStatus(t, err, contract.StatusUnsupportedCommand)
	if _, err := media.NewChannels(media.ChannelsConfig{Version: versiontest.Profile(), Port: &basicTuner{}, Features: channeldef.FeatureElectronicGuide}); !errors.Is(err, media.ErrNotImplemented) {
		t.Errorf("EG without the guide: %v", err)
	}
	if _, err := media.NewChannels(media.ChannelsConfig{Version: versiontest.Profile()}); !errors.Is(err, media.ErrNilPort) {
		t.Errorf("no port: %v", err)
	}
}
