package node

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/moduleapi"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

type moduleBoardProbe struct{}

var (
	_ moduleapi.ProjectTaskBoard             = moduleBoardProbe{}
	_ moduleapi.ProjectTaskBoardStarter      = moduleBoardProbe{}
	_ moduleapi.ProjectTaskBoardStartGuard   = moduleBoardProbe{}
	_ moduleapi.ProjectTaskBoardRecorder     = moduleBoardProbe{}
	_ moduleapi.ProjectTaskBoardItemRecorder = moduleBoardProbe{}
)

func (moduleBoardProbe) CreateTodo(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _ protocol.CreateProjectTodoInput) (any, error) {
	return nil, nil
}

func (moduleBoardProbe) AssignOwner(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _ protocol.AssignProjectTaskOwnerInput) (any, error) {
	return nil, nil
}

func (moduleBoardProbe) ReadProject(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _ protocol.ReadProjectTaskInput) (any, error) {
	return nil, nil
}

func (moduleBoardProbe) CheckStart(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _ protocol.RequestID) (bool, error) {
	return false, nil
}

func (moduleBoardProbe) CheckCardStart(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _, _ uint64, _ *protocol.RequestID) (protocol.RequestID, error) {
	return protocol.RequestID{}, nil
}

func (moduleBoardProbe) BindCardStart(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _, _ uint64, _ protocol.ProjectTaskWork) (bool, error) {
	return false, nil
}

func (moduleBoardProbe) GuardCardStart(ctx context.Context, _ moduleapi.ProjectTaskBoardScope, _ uint64) (context.Context, func(), error) {
	return ctx, func() {}, nil
}

func (moduleBoardProbe) RecordStartedWork(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _ protocol.ProjectTaskWork) (bool, error) {
	return false, nil
}

func (moduleBoardProbe) RecordStartedWorkItem(_ context.Context, _ moduleapi.ProjectTaskBoardScope, _ protocol.ProjectTaskWork) (uint64, bool, error) {
	return 0, false, nil
}

func TestModuleProjectTaskJSON(t *testing.T) {
	for _, value := range []any{
		protocol.StartProjectTaskInput{},
		protocol.ProjectTaskOwnerSelection{},
		protocol.CreateProjectTodoInput{},
		protocol.AssignProjectTaskOwnerInput{},
		protocol.ReadProjectTaskInput{},
		protocol.ProjectTaskWork{},
		protocol.ProjectTaskProposal{},
		moduleapi.ProjectTaskOwnerChoice{},
	} {
		data, err := json.Marshal(value)
		if err != nil || string(data) != "{}" {
			t.Errorf("marshal zero %T = %s, %v; want {}", value, data, err)
		}
	}

	work := protocol.ProjectTaskWork{
		ID:            protocol.RequestID{0: 1},
		BoardItem:     42,
		BoardRevision: 2,
		State:         protocol.ProjectTaskWorkQueued,
	}
	data, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"id":"01000000-0000-0000-0000-000000000000","board_item":42,"board_revision":2,"state":"queued"}`
	if string(data) != want {
		t.Fatalf("marshal work = %s; want %s", data, want)
	}
	var decoded protocol.ProjectTaskWork
	if err := json.Unmarshal(data, &decoded); err != nil || !reflect.DeepEqual(decoded, work) {
		t.Fatalf("unmarshal work = %+v, %v; want %+v", decoded, err, work)
	}

	choice := protocol.ProjectTaskOwnerChoice{ID: "role-1", Name: "Reviewer", Revision: 3}
	choiceData, err := json.Marshal(choice)
	if err != nil {
		t.Fatal(err)
	}
	const wantChoice = `{"id":"role-1","name":"Reviewer","revision":3}`
	if string(choiceData) != wantChoice {
		t.Fatalf("marshal choice = %s; want %s", choiceData, wantChoice)
	}
	var decodedChoice protocol.ProjectTaskOwnerChoice
	if err := json.Unmarshal(choiceData, &decodedChoice); err != nil || decodedChoice != choice {
		t.Fatalf("unmarshal choice = %+v, %v; want %+v", decodedChoice, err, choice)
	}
	var emptyChoice protocol.ProjectTaskOwnerChoice
	if err := json.Unmarshal([]byte("{}"), &emptyChoice); err != nil || emptyChoice != (protocol.ProjectTaskOwnerChoice{}) {
		t.Fatalf("unmarshal empty choice = %+v, %v; want zero value", emptyChoice, err)
	}
	var board protocol.ProjectTaskBoardView
	if err := json.Unmarshal([]byte(`{"items":[],"teams":[{}],"roles":[{"id":"r1","name":"Bot"}]}`), &board); err != nil {
		t.Fatalf("unmarshal board with sparse choices: %v", err)
	}
	if len(board.Teams) != 1 || board.Teams[0] != (protocol.ProjectTaskOwnerChoice{}) ||
		len(board.Roles) != 1 || board.Roles[0] != (protocol.ProjectTaskOwnerChoice{ID: "r1", Name: "Bot", Revision: 0}) {
		t.Fatalf("decoded board choices = %+v", board)
	}
}
