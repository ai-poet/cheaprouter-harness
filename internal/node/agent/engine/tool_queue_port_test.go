package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRunQueuedToolsCommandWaitsForPrecedingFileOps(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	batch := []toolAccess{
		{paths: []string{"a", "b"}}, {read: true}, // Pathless workspace search.
		{command: true}, {command: true},
		{read: true, paths: []string{"a"}}, {command: true},
	}
	predecessors := [][]int{nil, nil, {0, 1}, {0, 1}, {2, 3}, {4}}
	done := make([]bool, len(batch))
	secondAdmitted := make(chan struct{})
	err := runQueuedTools(ctx, 0, batch, func(i int) error {
		for _, prior := range predecessors[i] {
			if !done[prior] {
				t.Errorf("prepared %d before %d completed", i, prior)
			}
		}
		if i == 3 {
			close(secondAdmitted)
		}
		return nil
	}, func(i int) {
		if i == 2 {
			select {
			case <-secondAdmitted:
			case <-ctx.Done():
				t.Error("independent command did not overlap")
			}
		}
	}, func(i int) { done[i] = true })
	if err != nil {
		t.Fatal(err)
	}
}

func TestRunQueuedToolsCancelStopsAdmissionAndDrains(t *testing.T) {
	for _, alreadyCancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		batch := []toolAccess{{paths: []string{"a"}}, {command: true}}
		if alreadyCancelled {
			cancel()
			batch = batch[:1]
		}
		var admitted, completed int
		err := runQueuedTools(ctx, 0, batch, func(i int) error {
			admitted++
			return nil
		}, func(i int) { cancel() }, func(i int) { completed++ })
		cancel()
		want := 1
		if alreadyCancelled {
			want = 0
		}
		if !errors.Is(err, context.Canceled) || admitted != want || completed != want {
			t.Fatalf("already cancelled: %v, error: %v, admitted: %d, completed: %d", alreadyCancelled, err, admitted, completed)
		}
	}
}

func TestRunQueuedToolsWorkspaceReadOrdersWithFileWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	batch := []toolAccess{
		{paths: []string{"a"}},
		{parallel: true, workspaceRead: true},
		{paths: []string{"b"}},
	}
	predecessors := [][]int{nil, {0}, {1}}
	done := make([]bool, len(batch))
	err := runQueuedTools(ctx, 0, batch, func(i int) error {
		for _, prior := range predecessors[i] {
			if !done[prior] {
				t.Errorf("prepared %d before %d completed", i, prior)
			}
		}
		return nil
	}, func(int) {}, func(i int) { done[i] = true })
	if err != nil {
		t.Fatal(err)
	}
}
