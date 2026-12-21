package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/output"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/tokens"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func pressureExchange(step int, input uint64, path string) []canonical.Record {
	call := canonical.ToolRequest{ID: fmt.Sprintf("call-%d", step), Name: "read_file", Arguments: json.RawMessage(fmt.Sprintf(`{"path":%q}`, path))}
	page := protocol.FileLines{Path: path, Revision: strings.Repeat("f", 64)}
	for row := 1; row <= 160; row++ {
		line := fmt.Sprintf("func item%03d() string { return %q }\n", row, path)
		page.Lines = append(page.Lines, protocol.FileLine{Number: uint64(row), Text: line})
		page.Size += uint64(len(line))
	}
	reply := canonical.NewMessage(canonical.Assistant, canonical.Block{Kind: "tool_request", Data: &call})
	finish, purpose, window := canonical.Completed, canonical.PurposeMain, uint32(64000)
	reply.Finish, reply.Usage = &finish, &canonical.Usage{Input: &input}
	observation := protocol.DefaultConversationObservationRequest()
	turn := protocol.TurnID{1}
	observation.ID, observation.Turn, observation.Model, observation.ContextLimit = fmt.Sprintf("request-%d", step), turn, "fixture", &window
	result := canonical.NewMessage(canonical.User, responseBlock(0, call, ToolResult{Value: map[string]any{"kind": "file_lines", "data": page}}))
	return []canonical.Record{
		{ID: fmt.Sprintf("assistant-%d", step), Turn: turn, Kind: "message", Data: &reply, Metadata: canonical.Metadata{Execution: &canonical.Execution{Purpose: &purpose, Observation: &observation}}},
		{ID: fmt.Sprintf("result-%d", step), Turn: turn, Kind: "message", Data: &result},
	}
}

func pressureProjection(history []canonical.Record, cache *output.Cache, canRead bool) []canonical.Record {
	projected := model.Answered(model.VisibleRecords(history))
	var tools []fantasy.FunctionTool
	if canRead {
		tools = []fantasy.FunctionTool{{Name: "read_tool_output"}}
	}
	projectContextPressure(projected, history, tools)
	return cache.Project(projected)
}

func TestContextPressureAdmission(t *testing.T) {
	for _, repeat := range []bool{false, true} {
		t.Run(fmt.Sprintf("repeated=%t", repeat), func(t *testing.T) {
			var history, previous []canonical.Record
			var cache output.Cache
			rewrites, admittedBytes, originalBytes := 0, 0, 0
			for i := range 24 {
				if repeat {
					history = append(history, pressureExchange(i, 1200, "same.go")...)
				} else {
					exchange := pressureExchange(i, 1200, "single.go")
					call := exchange[0].Message().Content[0].Data.(*canonical.ToolRequest)
					call.Name = "git_diff"
					exchange[1].Message().Content[0] = responseBlock(0, *call, ToolResult{Value: map[string]any{"diff": fmt.Sprintf("start-%d\n%send-%d", i, strings.Repeat("+sample with content\n", 2600), i)}})
					history = append(history, exchange...)
				}
				projected := pressureProjection(history, &cache, true)
				if i > 0 && !reflect.DeepEqual(previous, projected[:len(previous)]) {
					rewrites++
				}
				// Without pressure the newest batch uses only the standard renderer.
				normal := pressureProjection(history[len(history)-2:], new(output.Cache), false)
				originalBytes += len(normal[1].Message().Content[0].Data.(*canonical.ToolResponse).Result.Value)
				latest := projected[len(projected)-1].Message().Content[0].Data.(*canonical.ToolResponse)
				admittedBytes += len(latest.Result.Value)
				if repeat {
					if i > 0 && !bytes.Contains(latest.Result.Value, []byte("are unchanged")) {
						t.Fatal("a repeated read reintroduced the full file")
					}
				} else {
					source := history[len(history)-1].Message().Content[0].Data.(*canonical.ToolResponse)
					var page struct {
						Output     protocol.ToolOutputOutputReference `json:"output"`
						Head, Tail string
					}
					if len(latest.Result.Value) > admissionBytes(64000, 1) || json.Unmarshal(latest.Result.Value, &page) != nil || page.Output.Call != source.ID || page.Output.Revision != source.Revision || !strings.Contains(page.Head, fmt.Sprintf("start-%d", i)) || !strings.Contains(page.Tail, fmt.Sprintf("end-%d", i)) {
						t.Fatal("newest result lost its excerpt, tail, reference, or admission budget")
					}
				}
				previous = projected
			}
			if rewrites > 5 || repeat && rewrites != 0 || !reflect.DeepEqual(previous, pressureProjection(history, new(output.Cache), true)) {
				t.Fatalf("unstable prefix: %d changes", rewrites)
			}
			var size int
			for i := 1; i < len(previous); i += 2 {
				value := previous[i].Message().Content[0].Data.(*canonical.ToolResponse).Result.Value
				if !json.Valid(value) {
					t.Fatal("invalid projected result")
				}
				size += len(value)
			}
			if !repeat && admittedBytes*2 >= originalBytes {
				t.Fatal("large tool admission saved less than half of incoming bytes")
			}
			t.Logf("24 batches: %d prefix changes, %d independent tool bytes, %d cumulative new tool bytes, %d final projected tool bytes, %d local chat tokens", rewrites, originalBytes, admittedBytes, size, tokens.Chat("", previous))
		})
	}
}

func TestContextPressureHotPrefix(t *testing.T) {
	t.Parallel()
	batch := func(step int, input, cached uint64) []canonical.Record {
		exchange := pressureExchange(step, input, fmt.Sprintf("pkg/cache%d.go", step))
		exchange[0].Metadata.Execution.Observation.ContextLimit = new(uint32(400_000))
		exchange[0].MutableMessage().Usage.CacheRead = &cached
		return exchange
	}
	var history []canonical.Record
	for i := range 12 {
		history = append(history, batch(i, 240_000, 0)...)
	}
	var cache output.Cache
	before := pressureProjection(history, &cache, true)
	for _, tc := range []struct {
		name          string
		input, cached uint64
		stable        bool
	}{
		{"hot", 263092, 245017, true},
		{"threshold", 260000, 234000, true},
		{"below threshold", 260000, 233999, false},
		{"invalid count", 263092, 263093, false},
		{"cold", 263092, 0, false},
		{"partial", 263092, 6400, false},
		{"past old delay", 320000, 310000, true},
		{"near limit", 380000, 361000, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			extended := append(history, batch(12, tc.input, tc.cached)...)
			got := pressureProjection(extended, &cache, true)
			unchanged := 0
			for i := 1; i < len(before); i += 2 {
				if reflect.DeepEqual(before[i], got[i]) {
					unchanged++
				}
			}
			t.Logf("unchanged historical tool results: %d/%d", unchanged, len(before)/2)
			if tc.stable && !reflect.DeepEqual(before, got[:len(before)]) {
				t.Fatal("stable prefix changed")
			}
			if (unchanged == len(before)/2) != tc.stable {
				t.Fatal("unexpected cache boundary")
			}
			if !reflect.DeepEqual(got, pressureProjection(extended, new(output.Cache), true)) {
				t.Fatal("cold replay disagrees")
			}
		})
	}
	t.Run("transient miss", func(t *testing.T) {
		hot := append(history, batch(12, 263092, 245017)...)
		dip := append(hot, batch(13, 270000, 0)...)
		recovered := append(dip, batch(14, 276000, 260000)...)
		got := pressureProjection(recovered, new(output.Cache), true)
		if !reflect.DeepEqual(before, got[:len(before)]) {
			t.Fatal("one miss rewrote a hot prefix")
		}
		cold := append(dip, batch(14, 276000, 0)...)
		if reflect.DeepEqual(before, pressureProjection(cold, new(output.Cache), true)[:len(before)]) {
			t.Fatal("sustained misses bypassed pressure")
		}
	})
	t.Run("hot admission and hard budget", func(t *testing.T) {
		var records []canonical.Record
		for i := range 34 {
			pair := batch(i, 300000, 290000)
			call := pair[0].Message().Content[0].Data.(*canonical.ToolRequest)
			call.Name = "git_diff"
			pair[1].Message().Content[0] = responseBlock(0, *call, ToolResult{Value: map[string]any{"diff": "start-diff" + strings.Repeat("+line of context\n", 3000) + "end-diff"}})
			records = append(records, pair...)
		}
		short := pressureProjection(records[:48], new(output.Cache), true)
		first := short[1].Message().Content[0].Data.(*canonical.ToolResponse).Result.Value
		if len(first) > 16<<10 || !bytes.Contains(first, []byte("start-diff")) || !bytes.Contains(first, []byte("end-diff")) || !bytes.Contains(first, []byte("read_tool_output")) {
			t.Fatal("missing recoverable preview")
		}
		full := pressureProjection(records, new(output.Cache), true)
		if reflect.DeepEqual(short[1], full[1]) {
			t.Fatal("hot results bypassed the byte cap")
		}
		t.Logf("first preview: %d bytes, unchanged for 24 tool batches, folded by 34", len(first))
	})
}

func missBatch(i int, turn byte, input, cached uint64, size int) []canonical.Record {
	pair := pressureExchange(i, input, "sample.go")
	pair[0].Turn, pair[1].Turn = protocol.TurnID{turn}, protocol.TurnID{turn}
	x := pair[0].Metadata.Execution
	x.Observation.Turn = pair[0].Turn
	x.Observation.ContextLimit = new(uint32(400000))
	x.CostAwareAdmission = true
	m := pair[0].MutableMessage()
	m.Usage.CacheRead = &cached
	call := m.Content[0].Data.(*canonical.ToolRequest)
	call.Name = "git_diff"
	pair[1].Message().Content[0] = responseBlock(0, *call, ToolResult{Value: map[string]any{"diff": fmt.Sprintf("start-%d:%s:end", i, strings.Repeat("x", size))}})
	return pair
}

func measuredBatch(step int, input, cached uint64, size int) []canonical.Record {
	batch := missBatch(step, 2, input, cached, size)
	x := batch[0].Metadata.Execution
	x.Observation.Attempts = []protocol.ConversationObservationAttempt{{
		Index: 1, Outcome: protocol.ConversationObservationOutcomeSucceeded, CacheReported: true,
		Usage: &protocol.ConversationUsage{Input: input, CachedInput: cached},
	}}
	x.HotPrefixReserve = hotPrefixReserve(batch[0], batch[0].Message())
	return batch
}

func TestContextPressureCheckpointBackstop(t *testing.T) {
	t.Parallel()
	// Deliberately hold the token counter flat while tool data grows. A
	// missing threshold crossing must not grow the segment without bound.
	var history []canonical.Record
	for i := range 250 {
		pair := measuredBatch(i, 140000, 130000, 17000)
		pair[0].Metadata.Execution.FoldAtCompaction = true
		history = append(history, pair...)
	}
	// The first 16 results charge just over 17 KB each; subsequent batches
	// use the ordinary 16 KiB charge, not the smaller preview length.
	before := pressureProjection(history, new(output.Cache), true)
	for i := 250; i < 260; i++ {
		pair := measuredBatch(i, 140000, 130000, 17000)
		pair[0].Metadata.Execution.FoldAtCompaction = true
		history = append(history, pair...)
	}
	after := pressureProjection(history, new(output.Cache), true)
	if reflect.DeepEqual(before[1], after[1]) || !bytes.Contains(after[1].Message().Content[0].Data.(*canonical.ToolResponse).Result.Value, []byte("read_tool_output")) {
		t.Fatal("admission backstop did not fold older results")
	}
	if !bytes.Contains(after[len(after)-1].Message().Content[0].Data.(*canonical.ToolResponse).Result.Value, []byte("start-259")) {
		t.Fatal("admission backstop lost the latest result")
	}
}

func TestContextPressureCheckpointGuards(t *testing.T) {
	binding := model.Binding{Config: protocol.SessionConfig{Model: "fixture"}, Provider: protocol.ConversationProvider{Models: []protocol.ConversationModel{{ID: "fixture", Context: 400000}}}}
	for _, scenario := range []string{"disabled", "paused", "missing total", "inconsistent total", "retry", "missing cache counter"} {
		t.Run(scenario, func(t *testing.T) {
			r := measuredBatch(3, 140000, 130000, 5000)[0]
			m := r.MutableMessage()
			m.Usage.Total = new(uint64(141000))
			policy := uint8(80)
			var history []canonical.Record
			switch scenario {
			case "disabled":
				policy = 0
			case "paused":
				for range pauseAfter {
					history = append(history, canonical.Record{Metadata: canonical.Metadata{Compaction: &canonical.Maintenance{Failure: &protocol.ConversationCompactionFailure{Source: protocol.ConversationCompactionSourceAutomatic}}}})
				}
			case "missing total":
				m.Usage.Total = nil
			case "inconsistent total":
				m.Usage.Total = new(uint64(139999))
			case "retry":
				r.Metadata.Execution.Observation.Attempts[0].Index = 2
			case "missing cache counter":
				r.Metadata.Execution.Observation.Attempts[0].CacheReported = false
			}
			if deferToolFold(binding, policy, history, r) {
				t.Fatal("relaxed the fallback pressure policy")
			}
		})
	}
}

func TestMeasuredCheckpointFoldsOnlyRetainedOlderResults(t *testing.T) {
	binding := model.Binding{Config: protocol.SessionConfig{Model: "fixture"}, Provider: protocol.ConversationProvider{Models: []protocol.ConversationModel{{ID: "fixture", Context: 400000}}}}
	var history []canonical.Record
	for i := range 6 {
		pair := measuredBatch(i, 140000, 130000, 6000)
		pair[0].Message().Usage.Total = new(uint64(141000))
		exec := pair[0].Metadata.Execution
		exec.FoldAtCompaction = deferToolFold(binding, 80, history, pair[0])
		if !exec.FoldAtCompaction {
			t.Fatal("measured batch was not eligible")
		}
		history = append(history, pair...)
	}
	var cache output.Cache
	before := pressureProjection(history, &cache, true)
	checkpoint := canonical.NewRecord(history[0].Turn, "compaction", &canonical.Compaction{Boundary: history[5].ID, Summary: canonical.NewMessage(canonical.User, canonical.Text(0, "Summary"))}, manualNow())
	history = append(history, checkpoint)
	ordinary := pressureProjection(history, new(output.Cache), false)
	got := pressureProjection(history, &cache, true)
	if len(got) != 7 || !reflect.DeepEqual(got[6], before[11]) || !reflect.DeepEqual(ordinary[2], before[7]) {
		t.Fatal("checkpoint lost the latest batch or folded without a recovery tool")
	}
	for _, index := range []int{2, 4} {
		source := history[index+5].Message().Content[0].Data.(*canonical.ToolResponse)
		result := got[index].Message().Content[0].Data.(*canonical.ToolResponse)
		var receipt struct {
			Output protocol.ToolOutputOutputReference `json:"output"`
		}
		if len(result.Result.Value) > 1024 || json.Unmarshal(result.Result.Value, &receipt) != nil || receipt.Output.Call != source.ID || receipt.Output.Revision != source.Revision || len(source.Result.Value) < 6000 {
			t.Fatal("missing reference or changed canonical bytes")
		}
	}
	raw, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	var restored []canonical.Record
	if err = json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := json.Marshal(pressureProjection(restored, new(output.Cache), true))
	if err != nil || !bytes.Equal(replay, want) {
		t.Fatal("cold replay changed checkpoint projections")
	}
}

func TestOCRListingReadbackFromTruncatedPreview(t *testing.T) {
	t.Parallel()
	// This build has no local OCR installer. Supply its listing shape through
	// a fixture tool, then use the real batch projection and read_tool_output.
	models := make([]string, 240)
	for i := range models {
		models[i] = fmt.Sprintf("ocr-model-%03d-recognition", i)
	}
	listing, err := json.Marshal(map[string]any{"models": models})
	if err != nil {
		t.Fatal(err)
	}
	list := objectTool("fixture_ocr", true, true, func(_ context.Context, req canonical.ToolRequest) ToolResult {
		if req.ID == "ocr-models" {
			return ToolResult{Value: json.RawMessage(listing)}
		}
		return ToolResult{Value: map[string]bool{"available": true}}
	})
	// Ten calls share 32 KiB, with a 4 KiB minimum per call.
	batch := []fantasy.StreamPart{call("ocr-models", "fixture_ocr", `{}`)}
	for i := range 9 {
		batch = append(batch, call(fmt.Sprintf("other-%d", i), "fixture_ocr", fmt.Sprintf(`{"id":%d}`, i)))
	}
	result := func(request fantasy.Call, id string) string {
		for _, message := range request.Prompt {
			for _, part := range message.Content {
				if reply, ok := fantasy.AsMessagePart[fantasy.ToolResultPart](part); ok && reply.ToolCallID == id {
					if output, ok := reply.Output.(fantasy.ToolResultOutputContentText); ok {
						return output.Text
					}
				}
			}
		}
		return ""
	}
	m := &scriptedModel{scripts: []script{
		response(append(batch, finish())...),
		func(ctx context.Context, request fantasy.Call, yield func(fantasy.StreamPart) bool) {
			var receipt struct {
				Output protocol.ToolOutputOutputReference `json:"output"`
			}
			if err := json.Unmarshal([]byte(result(request, "ocr-models")), &receipt); err != nil {
				t.Errorf("decode OCR preview: %v", err)
			}
			ref, _ := json.Marshal(receipt.Output)
			response(call("ocr-readback", "read_tool_output", `{"output":`+string(ref)+`,"offset":0}`), finish())(ctx, request, yield)
		},
		response(text("Done"), finish()),
	}}
	f := newFixture(t, m, list)
	f.start()
	f.waitRun(f.submit("Read the complete listing."), protocol.ConversationStatusCompleted)
	if m.count() != 3 {
		t.Fatalf("got %d calls, want 3", m.count())
	}
	previewText := result(m.calls[1], "ocr-models")
	readback := result(m.calls[2], "ocr-readback")
	var preview struct {
		Output     protocol.ToolOutputOutputReference `json:"output"`
		Truncated  bool                               `json:"preview_truncated"`
		Bytes      int                                `json:"bytes"`
		Head       string                             `json:"head"`
		HeadBytes  int                                `json:"head_bytes"`
		Tail       string                             `json:"tail"`
		TailOffset int                                `json:"tail_offset"`
	}
	if err := json.Unmarshal([]byte(previewText), &preview); err != nil {
		t.Fatal(err)
	}
	if !preview.Truncated || preview.Bytes <= 4<<10 || len(previewText) > 4<<10 ||
		preview.Output.Call != "ocr-models" || preview.Output.Revision == "" ||
		preview.Head == "" || preview.Tail == "" || preview.HeadBytes != len(preview.Head) ||
		preview.HeadBytes >= preview.TailOffset || preview.TailOffset != preview.Bytes-len(preview.Tail) {
		t.Fatalf("invalid OCR preview: %.300q", previewText)
	}
	// read_tool_output renders the original bytes between a range header and a JSON cursor.
	_, rest, _ := strings.Cut(readback, "\n")
	if len(rest) <= preview.Bytes || rest[preview.Bytes] != '\n' {
		t.Fatalf("expected %d OCR bytes before the readback cursor: %.300q", preview.Bytes, readback)
	}
	original, cursor := rest[:preview.Bytes], rest[preview.Bytes+1:]
	var footer struct {
		Output     protocol.ToolOutputOutputReference `json:"output"`
		NextOffset json.RawMessage                    `json:"next_offset"`
	}
	if err := json.Unmarshal([]byte(cursor), &footer); err != nil || footer.Output != preview.Output || string(footer.NextOffset) != "null" {
		t.Fatalf("invalid OCR readback cursor %.300q: %v", cursor, err)
	}
	if !strings.HasPrefix(original, preview.Head) || !strings.HasSuffix(original, preview.Tail) {
		t.Fatalf("OCR readback did not match the complete %d-byte result: %.300q", preview.Bytes, original)
	}
	if original != string(listing) {
		t.Fatal("the recovered OCR listing differs from the complete tool result")
	}
}
