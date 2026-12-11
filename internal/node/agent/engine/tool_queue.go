package engine

import (
	"context"
	"encoding/json"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

const maxConcurrentTools = 8

type toolAccess struct {
	parallel      bool
	read          bool
	workspaceRead bool
	command       bool
	paths         []string
}

func parallelToolAccess(tool *Tool, call canonical.ToolRequest) toolAccess {
	if tool.ReadOnly && (!tool.Concurrent || tool.Confirm != nil || tool.Approval) || tool.Delegation {
		return toolAccess{}
	}
	var op protocol.ToolOperation
	if tool.Binding != nil && tool.Binding.Operation != nil && tool.NativeQueue {
		op = *tool.Binding.Operation
	}
	if tool.FilePaths != nil {
		paths := tool.FilePaths(call)
		return toolAccess{parallel: len(paths) > 0, paths: paths, read: tool.ReadOnly}
	}
	switch op {
	case protocol.ToolOperationFindFiles, protocol.ToolOperationListDirectory, protocol.ToolOperationSearchFiles:
		return toolAccess{parallel: tool.ReadOnly, workspaceRead: true}
	case protocol.ToolOperationRunCommand:
		var args struct {
			Background bool `json:"background"`
		}
		return toolAccess{parallel: json.Unmarshal(call.Arguments, &args) == nil && !args.Background, command: true}
	default:
		return toolAccess{}
	}
}

// Reads can overlap. Writes on the same file run in request order with both
// reads and writes. Admission stays on the caller goroutine.
func runQueuedTools(ctx context.Context, start int, access []toolAccess, admit func(int) error, execute, complete func(int)) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(access) == 1 {
		if err := admit(start); err != nil {
			return err
		}
		execute(start)
		complete(start)
		return nil
	}

	last := make(map[string]int)
	pending := make([]int, len(access))
	next := make([][]int, len(access))
	var ready []int
	readers := make(map[string][]int)
	var workspaceReaders []int
	var commands []int
	var files []int
	afterCommand := false
	after := func(i, prev int) {
		next[prev] = append(next[prev], i)
		pending[i]++
	}
	for i, call := range access {
		// A shell command may mutate arbitrary workspace files, so following
		// file reads/writes and workspace searches in the same batch wait for
		// preceding commands to finish before preparing, while independent commands still overlap.
		if !call.command {
			if afterCommand {
				// These operations already depend on all earlier commands.
				// Future commands only need to wait for this new file cohort.
				files = files[:0]
				afterCommand = false
			}
			for _, cmd := range commands {
				after(i, cmd)
			}
			files = append(files, i)
		}
		if call.workspaceRead {
			seen := make(map[int]struct{}, len(last))
			for _, prev := range last {
				if prev != i {
					if _, dup := seen[prev]; !dup {
						seen[prev] = struct{}{}
						after(i, prev)
					}
				}
			}
			workspaceReaders = append(workspaceReaders, i)
		}
		for _, file := range call.paths {
			if prev, ok := last[file]; ok && prev != i {
				after(i, prev)
			}
			if call.read {
				readers[file] = append(readers[file], i)
				continue
			}
			for _, read := range readers[file] {
				after(i, read)
			}
			delete(readers, file)
			last[file] = i
		}
		if len(call.paths) > 0 && !call.read {
			for _, wr := range workspaceReaders {
				if wr != i {
					after(i, wr)
				}
			}
		}
		if call.command {
			for _, file := range files {
				after(i, file)
			}
			workspaceReaders = nil
			commands = append(commands, i)
			afterCommand = true
		}
		if pending[i] == 0 {
			ready = append(ready, i)
		}
	}
	done := make(chan int, min(len(access), maxConcurrentTools))
	running := 0
	var err error
	for len(ready) > 0 || running > 0 {
		if len(ready) > 0 && running < cap(done) && err == nil && ctx.Err() == nil {
			i := ready[0]
			ready = ready[1:]
			if err = admit(start + i); err != nil {
				continue
			}
			running++
			go func() {
				execute(start + i)
				done <- i
			}()
			continue
		}
		if running == 0 {
			break
		}
		i := <-done
		running--
		complete(start + i)
		for _, successor := range next[i] {
			pending[successor]--
			if pending[successor] == 0 {
				ready = append(ready, successor)
			}
		}
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}
