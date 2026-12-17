package live

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// Conversation projects canonical and live data without changing Client state.
// Thinking is retained for provider replay but intentionally has no UI row.
func Conversation(state client.ConversationState, locales ...string) ([]conversation.Turn, conversation.Session, composer.Interactions, []composer.Queued) {
	return conversationAt(state, time.Now(), locales...)
}

func conversationAt(state client.ConversationState, now time.Time, locales ...string) ([]conversation.Turn, conversation.Session, composer.Interactions, []composer.Queued) {
	language := ""
	if len(locales) > 0 {
		language = locales[0]
	}
	turns, session, interactions, queue, clocks := projectTranscript(state, language)
	clocks.advance(turns, now)
	return turns, session, interactions, queue
}

// Only rows with a running clock need to change between observed revisions.
type transcriptClock struct{ started, compacting time.Time }
type transcriptClocks map[int]transcriptClock

func (clocks *transcriptClocks) record(position int, started, compacting time.Time) {
	if started.IsZero() && compacting.IsZero() {
		return
	}
	if *clocks == nil {
		*clocks = make(transcriptClocks)
	}
	clock := (*clocks)[position]
	if !started.IsZero() {
		clock.started = started
	}
	if !compacting.IsZero() {
		clock.compacting = compacting
	}
	(*clocks)[position] = clock
}

func (clocks transcriptClocks) advance(turns []conversation.Turn, now time.Time) {
	for position, clock := range clocks {
		turn := &turns[position]
		if !clock.started.IsZero() {
			turn.Reply.Elapsed = max(0, now.Sub(clock.started))
			if turn.Compaction != nil {
				turn.Compaction.Elapsed = turn.Reply.Elapsed
			}
		}
		if !clock.compacting.IsZero() {
			turn.Reply.PhaseElapsed = max(0, now.Sub(clock.compacting))
		}
	}
}

func projectTranscript(state client.ConversationState, language string) ([]conversation.Turn, conversation.Session, composer.Interactions, []composer.Queued, transcriptClocks) {
	snapshot := state.Snapshot
	page := snapshot.Page
	session := conversation.Session{Loading: state.Loading, LoadingOlder: state.LoadingOlder, OlderFailed: state.OlderErr != nil}
	if page.NextBefore != nil || len(snapshot.Missing) > 0 {
		session.Older = 20
	}
	// The Client reconnects quietly and reports only an interruption that
	// lasts: an observation without an error is being opened, not recovered.
	// While the Client keeps trying, its fault text is not user copy; a busy
	// host and a fault that ended the observation are told in detail.
	switch faultCode(state.Err) {
	case protocol.ErrorCodeUnavailable:
		if !state.Connected {
			session.Connection = conversation.Reconnecting
		}
	case protocol.ErrorCodeBusy:
		session.Diagnostic = &conversation.Diagnostic{Title: "live_read_busy", Detail: state.Err.Error()}
	default:
		if state.Err != nil {
			// A rejected conversation update does not imply the Host disconnected.
			// The runtime projects the actual Host connection separately.
			session.Diagnostic = &conversation.Diagnostic{Title: "chat_sync_failed", Detail: state.Err.Error()}
		}
	}
	if statistics := snapshot.Statistics; statistics != nil {
		u := &conversation.Usage{Turns: int(statistics.Turns)}
		if statistics.Usage != nil {
			u.Tokens = int(statistics.Usage.Input + statistics.Usage.Output)
			u.Cached = int(statistics.Usage.CachedInput)
		}
		if statistics.Cost != nil {
			u.Cost = float64(statistics.Cost.UsdMicros) / 1_000_000
		}
		if statistics.Generation != nil && statistics.Generation.ElapsedUs > 0 {
			u.Speed = float64(statistics.Generation.OutputTokens) * 1_000_000 / float64(statistics.Generation.ElapsedUs)
		}
		context, limit, _ := contextReading(statistics, "", 0)
		if context != nil && limit > 0 {
			u.Context = float64(*context) / float64(limit)
		}
		session.Usage = u
	}
	runs := slices.Clone(page.Runs)
	slices.SortStableFunc(runs, func(a, b protocol.ConversationRun) int {
		x, y := a.StartedMs, b.StartedMs
		if x == nil {
			x = a.FinishedMs
		}
		if y == nil {
			y = b.FinishedMs
		}
		if x == nil && y != nil {
			return 1
		}
		if x != nil && y == nil {
			return -1
		}
		if x != nil && y != nil {
			if n := cmp.Compare(*x, *y); n != 0 {
				return n
			}
		}
		return cmp.Compare(a.Sequence, b.Sequence)
	})
	owners := turnOwners(runs)
	var participantInputs map[protocol.TurnID]conversation.Speaker
	for _, run := range runs {
		if run.InputSpeaker != nil {
			if participantInputs == nil {
				participantInputs = make(map[protocol.TurnID]conversation.Speaker)
			}
			participantInputs[run.Turn] = projectSpeaker(run.InputSpeaker)
		}
	}
	pending := map[protocol.TurnID]bool{}
	for _, p := range page.Queue.Items {
		pending[p.Turn] = true
	}
	var turns []conversation.Turn
	var clocks transcriptClocks
	positions := map[protocol.TurnID]int{}
	for _, r := range runs {
		if owners[r.Turn] != r.Turn || r.Status == "queued" && pending[r.Turn] {
			continue
		}
		if r.Status == "continued" && r.Continuation != nil && !slices.ContainsFunc(page.Entries, func(e protocol.ConversationEntry) bool { return e.Turn == r.Turn && e.Author != "user" }) {
			continue
		}
		t := conversation.Turn{
			ID: r.Turn.String(), InputSpeaker: participantInputs[r.Turn],
			Reply: conversation.Reply{Status: runStatus(r.Status), Notice: r.Notice, Speaker: projectSpeaker(r.Speaker)},
		}
		if r.StartedMs != nil {
			t.Sent = time.UnixMilli(*r.StartedMs)
		}
		if r.FinishedMs != nil {
			t.Reply.Finished = time.UnixMilli(*r.FinishedMs)
			if r.StartedMs != nil {
				t.Reply.Elapsed = time.Duration(*r.FinishedMs-*r.StartedMs) * time.Millisecond
			}
		}
		if t.Reply.Status.Active() {
			if state.Connected && r.StartedMs != nil {
				clocks.record(len(turns), t.Sent, time.Time{})
			}
			t.Reply.Phase = conversation.AwaitingResponse
			if !state.Connected {
				t.Reply.Status = conversation.Unsynced
			}
		}
		// A turn a package continued shows the package's marker, never its
		// prompt, which is input for the model.
		if r.Continuation != nil {
			t.Marker = continuationMarker(r.Continuation)
		} else if !r.Notice && r.Input != nil {
			t.User = r.Input.Message.Text
		}
		if r.Kind == "compaction" {
			t.Compaction = &conversation.Compaction{State: conversation.Compacted}
			switch r.Status {
			case "queued":
				t.Compaction.State = conversation.CompactionQueued
			case "running", "stopping":
				t.Compaction.State = conversation.CompactionRunning
			case "failed":
				t.Compaction.State = conversation.CompactionFailed
			case "interrupted":
				t.Compaction.State = conversation.CompactionInterrupted
			case "cancelled":
				t.Compaction.State = conversation.CompactionCancelled
			}
			if !state.Connected && t.Reply.Status == conversation.Unsynced {
				t.Compaction.State = conversation.CompactionUnsynced
			}
			if r.Error != nil {
				t.Compaction.Cause = r.Error.Message
			}
			t.Compaction.Elapsed = t.Reply.Elapsed
		}
		positions[r.Turn] = len(turns)
		turns = append(turns, t)
	}
	reserveToolReplies(turns, page.Entries, owners, positions)
	associations := toolAssociations{}
	// Unlike composer activity, the transcript keeps every execution of a
	// reused session at its own delegation call.
	launches := map[string][]conversation.Child{}
	parents := map[protocol.TurnID]bool{}
	for _, child := range page.Children {
		if child.Run.Joined != nil {
			continue
		}
		view := transcriptChild(&page, child, language)
		view.Unsynced = !state.Connected
		key := toolCallKey(child.Origin.Entry, child.Origin.Index)
		launches[key] = append(launches[key], view)
		parents[owners[child.Origin.Turn]] = true
	}
	// started is the background task each call started, by the call's row.
	started := map[string]string{}
	inputs := participantTranscriptInputs(page, owners)
	type inputPosition struct {
		turn     protocol.TurnID
		sequence uint64
	}
	canonicalInputs := map[protocol.TurnID]map[inputPosition][]conversation.Input{}
	claimedInputs := map[protocol.TurnID][]conversation.Input{}
	for owner, values := range inputs {
		position, ok := positions[owner]
		if !ok {
			continue
		}
		t := &turns[position]
		t.User = ""
		segmented := len(values) > 1 || len(values) == 1 && values[0].Turn != owner
		if segmented {
			t.Segments = []conversation.Segment{{}}
		}
		for _, value := range values {
			input := conversation.Input{ID: value.Turn.String(), User: value.Message.Text, Speaker: participantInputs[value.Turn]}
			if value.TimestampMs != 0 {
				input.Sent = time.UnixMilli(value.TimestampMs)
			} else {
				input.Sent = t.Sent
			}
			if input.User != "" {
				if t.User != "" {
					t.User += "\n\n"
				}
				t.User += input.User
			}
			for _, attachment := range value.Attachments {
				kind := attachmentFileKind(attachment.Spec.Name, attachment.Spec.MediaType)
				if kind == conversation.ImageFile || slices.Contains(value.ImageIDs, attachment.ID) {
					input.Images = append(input.Images, len(t.Images))
					t.Images = append(t.Images, conversation.Image{ID: attachment.ID.String(), Name: attachment.Spec.Name})
				} else {
					input.Files = append(input.Files, len(t.Files))
					t.Files = append(t.Files, conversation.File{ID: attachment.ID.String(), Path: attachment.Spec.Name, Mime: attachment.Spec.MediaType, Size: int64(attachment.Spec.Size), Kind: kind})
				}
			}
			if t.Sent.IsZero() {
				t.Sent = input.Sent
			}
			if !segmented {
				continue
			}
			if value.Turn == owner {
				t.Segments[0].Inputs = append(t.Segments[0].Inputs, input)
			} else if value.Canonical {
				if canonicalInputs[owner] == nil {
					canonicalInputs[owner] = map[inputPosition][]conversation.Input{}
				}
				key := inputPosition{value.Turn, value.Sequence}
				canonicalInputs[owner][key] = append(canonicalInputs[owner][key], input)
			} else {
				claimedInputs[owner] = append(claimedInputs[owner], input)
			}
		}
	}
	summarized := map[int]bool{}
	for _, entry := range page.Entries {
		owner := owners[entry.Turn]
		position, ok := positions[owner]
		if !ok {
			continue
		}
		t := &turns[position]
		if entry.Author == "user" {
			if values := canonicalInputs[owner][inputPosition{entry.Turn, entry.Sequence}]; len(values) > 0 {
				last := len(t.Segments) - 1
				if len(t.Reply.Blocks) > t.Segments[last].From {
					t.Segments = append(t.Segments, conversation.Segment{From: len(t.Reply.Blocks)})
					last++
				}
				t.Segments[last].Inputs = append(t.Segments[last].Inputs, values...)
			}
			continue
		}
		textOffset := 0
		for _, block := range t.Reply.Blocks {
			if block.Kind == conversation.TextBlock {
				textOffset += utf8.RuneCountInString(block.Text)
			}
		}
		var entryText strings.Builder
		for _, part := range entry.Parts {
			if part.Kind == "text" {
				if value, ok := detail[string](part.Data); ok {
					entryText.WriteString(value)
				}
			}
		}
		if entry.SearchSuggestions != nil {
			sources := make([]conversation.Citation, 0, len(entry.Citations))
			for _, citation := range entry.Citations {
				value := conversation.Citation{URI: citation.Uri}
				if citation.Title != nil {
					value.Title = *citation.Title
				}
				sources = append(sources, value)
			}
			// Search is work in the accepted layout, so it precedes the answer.
			t.Reply.Blocks = append(t.Reply.Blocks, conversation.Block{Kind: conversation.SearchBlock, Text: entryText.String(), Sources: sources, Suggestions: searchSuggestions(*entry.SearchSuggestions)})
		}
		firstBlock := len(t.Reply.Blocks)
		phase := projectParts(&t.Reply, entry.Parts, entry.ID, entry.Turn, entry.Branch, associations, started, launches, language, segmentFrom(t))
		clocks.record(position, time.Time{}, phase)
		if t.Compaction != nil {
			if t.Compaction.State == conversation.CompactionFailed && t.Compaction.Cause == "" {
				// A recorded failure can arrive before the run's terminal fault.
				for _, block := range t.Reply.Blocks[firstBlock:] {
					if block.Kind == conversation.ErrorBlock && block.Label == "chat_compact_failed" {
						t.Compaction.Cause = block.Text
						break
					}
				}
			}
			for _, part := range entry.Parts {
				if part.Kind == "compaction" {
					summarized[position] = true
					if text, ok := detail[string](part.Data); ok {
						t.Compaction.Summary += text
					}
				}
			}
		}
		for _, citation := range entry.Citations {
			v := conversation.Citation{URI: citation.Uri, End: textOffset + utf8.RuneCountInString(entryText.String())}
			if citation.Title != nil {
				v.Title = *citation.Title
			}
			if citation.End != nil {
				v.End = textOffset + int(*citation.End)
				if *citation.End == 0 {
					v.End = -(textOffset + 1)
				}
			}
			t.Reply.Citations = append(t.Reply.Citations, v)
		}
	}
	// A completed compaction whose loaded turn holds no summary compacted nothing.
	for _, r := range runs {
		if position, ok := positions[r.Turn]; ok && r.Kind == "compaction" && r.Status == "completed" && !summarized[position] && !slices.Contains(snapshot.Missing, r.Turn) {
			if k := turns[position].Compaction; k != nil {
				k.State = conversation.CompactionUnneeded
			}
		}
	}
	for _, draft := range snapshot.Drafts {
		if position, ok := positions[owners[draft.Turn]]; ok {
			t := &turns[position]
			phase := projectParts(&t.Reply, draft.Parts, draft.ID, draft.Turn, draft.Branch, associations, started, launches, language, segmentFrom(t))
			clocks.record(position, time.Time{}, phase)
			if phase := draftPhase(draft.Parts); phase != conversation.PhaseNone {
				t.Reply.Phase = phase
			}
		}
	}
	for _, match := range associations {
		if match.Executing != nil {
			match.Executing.Phase = conversation.ExecutingTool
		}
	}
	for owner, values := range claimedInputs {
		t := &turns[positions[owner]]
		last := len(t.Segments) - 1
		t.Segments[last].Inputs = append(t.Segments[last].Inputs, values...)
	}
	for _, r := range runs {
		if position, ok := positions[owners[r.Turn]]; ok && r.Error != nil {
			t := &turns[position]
			// The recovery that stopped says why on its last retry row.
			if reason, stopped := recoveryStop(r.Error); stopped {
				for index := len(t.Reply.Blocks) - 1; index >= 0; index-- {
					if retry := t.Reply.Blocks[index].Retry; retry != nil {
						retry.Stopped, retry.Reason = true, stopKey(reason)
						retry.Exhausted = reason == protocol.ConversationRecoveryStopAttemptsExhausted
						break
					}
					// A wait can expire before this request emits a retry row.
					// Don't mark an older request across completed work.
					if reason == protocol.ConversationRecoveryStopWaitExhausted {
						break
					}
				}
			}
			title := failureKey(*r.Error)
			// A compaction that failed has said so, with this cause, on its own block.
			index := slices.IndexFunc(t.Reply.Blocks, func(block conversation.Block) bool {
				return block.Kind == conversation.ErrorBlock && (block.Label == "chat_compact_failed" || block.Label == "chat_compact_failed_paused") && block.Text == r.Error.Message
			})
			if index < 0 {
				index = len(t.Reply.Blocks)
				t.Reply.Blocks = append(t.Reply.Blocks, conversation.Block{Kind: conversation.ErrorBlock, Label: title, Text: r.Error.Message})
			}
			t.Reply.Blocks[index].Fields = [][2]string{{"code", string(r.Error.Code)}}
			if r.Status == protocol.ConversationStatusInterrupted && r.Error.Code == protocol.ErrorCodeOutcomeUnknown && r.Error.Message == protocol.InterruptedExecutionMessage {
				t.Reply.Blocks[index].RecoveryHint = i18n.In(language, "chat_execution_recovery_hint")
			}
		}
	}
	// Only calls with a later interaction or background task need a lookup.
	calls := map[string]*conversation.Call{}
	entryIndex := map[string]*protocol.ConversationEntry{}
	if len(page.Background) > 0 {
		for id := range started {
			calls[id] = nil
		}
	}
	for _, a := range page.Approvals {
		calls[toolCallKey(a.Entry, a.Index)] = nil
		if a.State == "pending" {
			entryIndex[a.Entry] = nil
		}
	}
	for _, q := range page.Questions {
		calls[toolCallKey(q.Entry, q.Index)] = nil
		entryIndex[q.Entry] = nil
	}
	if len(parents) > 0 {
		for _, child := range page.Children {
			entryIndex[child.Origin.Entry] = nil
		}
	}
	for ti := range turns {
		firstProgress := -1
		retries := map[string]int{}
		boundaries := make([]int, len(turns[ti].Reply.Blocks)+1)
		blocks := turns[ti].Reply.Blocks[:0]
		for index, block := range turns[ti].Reply.Blocks {
			boundaries[index] = len(blocks)
			if retry := block.Retry; retry != nil && retry.Request != "" {
				if position, exists := retries[retry.Request]; exists {
					blocks[position] = block
					continue
				}
				retries[retry.Request] = len(blocks)
			}
			if block.Kind == conversation.ProgressBlock {
				if firstProgress >= 0 {
					blocks[firstProgress].Steps = block.Steps
					continue
				}
				firstProgress = len(blocks)
			}
			blocks = append(blocks, block)
		}
		boundaries[len(boundaries)-1] = len(blocks)
		for index := range turns[ti].Segments {
			segment := &turns[ti].Segments[index]
			segment.From = boundaries[segment.From]
		}
		clear(turns[ti].Reply.Blocks[len(blocks):])
		turns[ti].Reply.Blocks = blocks
		if len(calls) == 0 {
			continue
		}
		for bi := range turns[ti].Reply.Blocks {
			for ci := range turns[ti].Reply.Blocks[bi].Calls {
				call := &turns[ti].Reply.Blocks[bi].Calls[ci]
				if _, needed := calls[call.ID]; needed {
					calls[call.ID] = call
				}
			}
		}
	}
	// A command sent to the background says where it is on the row of the
	// call that started it, so a result no turn has taken is still in the
	// transcript. A task the Node no longer lists leaves the row as it was.
	for id, task := range started {
		index := slices.IndexFunc(page.Background, func(t protocol.ConversationBackgroundTask) bool { return t.ID == task })
		if call := calls[id]; call != nil && index >= 0 {
			call.Background = projectBackground(page.Background[index])
		}
	}
	if len(entryIndex) > 0 {
		for i := range page.Entries {
			if _, needed := entryIndex[page.Entries[i].ID]; needed {
				entryIndex[page.Entries[i].ID] = &page.Entries[i]
			}
		}
	}
	var interactions composer.Interactions
	for _, a := range page.Approvals {
		if projected := calls[toolCallKey(a.Entry, a.Index)]; projected != nil {
			switch a.State {
			case "pending":
				projected.Pending = true
				projected.State = conversation.Pending
				projected.Running = false
			case "denied":
				projected.Failed = false
				projected.Warning = true
				projected.Pending = false
				projected.Running = false
				projected.State = conversation.Denied
			case "interrupted":
				projected.Warning = true
				projected.Running = false
				projected.State = conversation.StateInterrupted
			case "cancelled":
				// Stop closed the request: the call reads as a plain row of a
				// stopped turn, not as one that failed or lost its approval.
				projected.Warning = false
				projected.Pending = false
				projected.Running = false
				projected.State = conversation.StateNone
			}
		}
		if a.State != "pending" {
			continue
		}
		if position, ok := positions[owners[a.Turn]]; ok {
			turns[position].Reply.Phase = conversation.WaitingUser
		}
		call := callAtIndex(entryIndex, a.Entry, a.Index)
		v := projectApproval(a, call, language)
		if call != nil {
			if projected := calls[toolCallKey(a.Entry, a.Index)]; projected != nil {
				projected.Pending = true
				projected.State = conversation.Pending
			}
		}
		interactions.Approvals = append(interactions.Approvals, v)
	}
	for _, q := range page.Questions {
		if position, ok := positions[owners[q.Turn]]; ok && q.State.Kind == "pending" {
			turns[position].Reply.Phase = conversation.WaitingUser
		}
		call := callAtIndex(entryIndex, q.Entry, q.Index)
		if call == nil || call.Summary == nil || call.Summary.Question == nil || *call.Summary.Question == nil {
			continue
		}
		spec := **call.Summary.Question
		if position, ok := positions[owners[q.Turn]]; ok {
			reply := &turns[position].Reply
			history := projectQuestion(q, spec, calls[toolCallKey(q.Entry, q.Index)], reply.Status, language)
			replaced := false
			for i, block := range reply.Blocks {
				if len(block.Calls) == 1 && block.Calls[0].ID == history.CallID {
					reply.Blocks[i] = conversation.Block{Kind: conversation.QuestionBlock, Question: &history}
					replaced = true
					break
				}
			}
			if !replaced {
				reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.QuestionBlock, Question: &history})
			}
		}
		if q.State.Kind != "pending" || interactions.Question != nil {
			continue
		}
		interactions.Question = projectAsk(q, spec)
	}
	for owner := range parents {
		if position, ok := positions[owner]; ok {
			reply := &turns[position].Reply
			if reply.Phase != conversation.AwaitingResponse {
				continue
			}
			reply.Waiting = waitingConversationChildrenIndexed(snapshot, owner, entryIndex)
			if reply.Waiting > 0 {
				reply.Phase = conversation.WaitingChildren
			}
		}
	}
	for _, run := range runs {
		if run.Waiting != nil && run.Waiting.Kind == "controller_login" {
			if position, ok := positions[run.Turn]; ok && turns[position].Reply.Status.Active() {
				turns[position].Reply.Phase = conversation.WaitingController
				turns[position].Reply.LoginRecovery = run.Waiting.Attempt != (protocol.RequestID{}) && run.Waiting.Provider != (protocol.ProviderID{})
			}
		}
	}
	var queue []composer.Queued
	for _, item := range page.Queue.Items {
		// A turn that started is in the transcript, not waiting any more.
		// Guidance a run consumed has its user entry before the queue update
		// that removes it arrives; it shows once, in the transcript.
		if slices.ContainsFunc(page.Runs, func(r protocol.ConversationRun) bool {
			return r.Turn == item.Turn && (r.Status == "running" || r.Status == "stopping")
		}) || slices.ContainsFunc(page.Entries, func(e protocol.ConversationEntry) bool { return e.Turn == item.Turn && e.Author == "user" }) {
			continue
		}
		q := composer.Queued{ID: item.Turn.String(), Text: item.Preview, Revision: item.Revision, Notice: item.Notice, Compaction: item.Kind == "compaction", Guided: item.Guidance != nil, NoEdit: externalInput(item.InputSpeaker)}
		// A queued continuation is an automatic row named by its marker: its
		// prompt is not a message to read, edit or send ahead.
		if index := slices.IndexFunc(page.Runs, func(r protocol.ConversationRun) bool { return r.Turn == item.Turn && r.Continuation != nil }); index >= 0 {
			marker := continuationMarker(page.Runs[index].Continuation)
			q.Text, q.Notice, q.Marker = "", true, &composer.Text{Label: marker.Label, Locales: marker.Locales}
		}
		for _, file := range item.Attachments {
			q.Attachments = append(q.Attachments, &composer.Attachment{ID: file.ID.String(), Name: file.Spec.Name, Mime: file.Spec.MediaType, Size: int64(file.Spec.Size), Status: composer.Ready})
		}
		queue = append(queue, q)
	}
	return turns, session, interactions, queue, clocks
}

func projectSpeaker(source *protocol.ConversationSpeaker) conversation.Speaker {
	if source == nil {
		return conversation.Speaker{}
	}
	return conversation.Speaker{Kind: source.Kind, ID: source.ID, Name: source.Name, Portrait: source.Portrait}
}

func externalInput(speaker *protocol.ConversationSpeaker) bool {
	return speaker != nil && speaker.Kind != "user"
}

// The Client groups consumed inputs by the canonical execution. Desktop
// draws a distinct reply speaker on its own row, so move only the inputs
// of those runs to their displayed owner, without changing Client state.
func participantTranscriptInputs(page protocol.ConversationPage, owners map[protocol.TurnID]protocol.TurnID) map[protocol.TurnID][]client.TranscriptInput {
	inputs := client.TranscriptInputs(page)
	var moved map[protocol.TurnID][]client.TranscriptInput
	for owner, values := range inputs {
		kept := values[:0]
		for _, input := range values {
			if row := owners[input.Turn]; row != owner {
				if moved == nil {
					moved = make(map[protocol.TurnID][]client.TranscriptInput)
				}
				moved[row] = append(moved[row], input)
			} else {
				kept = append(kept, input)
			}
		}
		if len(kept) == 0 {
			delete(inputs, owner)
		} else {
			inputs[owner] = kept
		}
	}
	for row, values := range moved {
		// The moved inputs belong to this row's own run and precede its guidance.
		inputs[row] = append(values, inputs[row]...)
	}
	return inputs
}

// continuationMarker is the label a package declared for its continuation;
// without one the transcript names the turn generically.
func continuationMarker(continuation *protocol.ConversationContinuation) *conversation.Marker {
	if continuation.Marker == nil {
		return &conversation.Marker{}
	}
	return &conversation.Marker{Label: continuation.Marker.Label, Locales: continuation.Marker.Locales}
}

func waitingConversationChildren(snapshot protocol.ConversationSnapshot, turn protocol.TurnID) int {
	entryIndex := make(map[string]*protocol.ConversationEntry, len(snapshot.Page.Entries))
	for i := range snapshot.Page.Entries {
		entryIndex[snapshot.Page.Entries[i].ID] = &snapshot.Page.Entries[i]
	}
	return waitingConversationChildrenIndexed(snapshot, turn, entryIndex)
}

func waitingConversationChildrenIndexed(snapshot protocol.ConversationSnapshot, turn protocol.TurnID, entryIndex map[string]*protocol.ConversationEntry) int {
	page := snapshot.Page
	runIndex := slices.IndexFunc(page.Runs, func(run protocol.ConversationRun) bool { return run.Turn == turn })
	if runIndex < 0 || page.Runs[runIndex].Status != "running" || page.Runs[runIndex].Kind != "task" {
		return 0
	}
	for _, draft := range snapshot.Drafts {
		if draft.Turn == turn && draft.Author != "user" {
			return 0
		}
	}
	for _, approval := range page.Approvals {
		if approval.Turn == turn && approval.State == "pending" {
			return 0
		}
	}
	for _, question := range page.Questions {
		if question.Turn == turn && question.State.Kind == "pending" {
			return 0
		}
	}
	for _, item := range page.Queue.Items {
		if item.Guidance != nil && *item.Guidance == turn {
			return 0
		}
	}
	// Guidance is pending for the turn that takes it: the turn it joined,
	// which for a batch that outlived its recipient is the successor, not the
	// recipient it was sent to; or, not joined yet, the turn it waits for.
	for _, run := range page.Runs {
		if run.Joined != nil {
			if *run.Joined == turn && !slices.ContainsFunc(page.Entries, func(entry protocol.ConversationEntry) bool {
				return entry.Turn == run.Turn && entry.Author == "user"
			}) {
				return 0
			}
			continue
		}
		if run.Status == "queued" && run.Guidance != nil && *run.Guidance == turn {
			return 0
		}
	}
	pending := toolAssociations{}
	settled := map[string]bool{}
	for _, entry := range page.Entries {
		if entry.Turn != turn || entry.Author == "user" {
			continue
		}
		for index, part := range entry.Parts {
			switch part.Kind {
			case "tool_call":
				if call, ok := detail[protocol.ConversationPartToolCallPayload](part.Data); ok && call.ID != nil {
					key := toolPendingKey(turn, entry.Branch, *call.ID)
					pending.add(key, toolAssociation{ID: toolCallKey(entry.ID, uint64(index)), Name: call.Name})
				}
			case "tool_result":
				if result, ok := detail[protocol.ConversationPartToolResultPayload](part.Data); ok && result.ID != nil {
					key := toolPendingKey(turn, entry.Branch, *result.ID)
					if match, ok := pending.take(key, result.Name); ok {
						settled[match.ID] = true
					}
				}
			}
		}
	}
	modelOutput := false
scan:
	for entryIndex := len(page.Entries) - 1; entryIndex >= 0; entryIndex-- {
		entry := page.Entries[entryIndex]
		if entry.Turn != turn || entry.Author == "user" {
			continue
		}
		for partIndex := len(entry.Parts) - 1; partIndex >= 0; partIndex-- {
			switch entry.Parts[partIndex].Kind {
			case "tool_result":
				continue
			case "tool_call":
				if !settled[toolCallKey(entry.ID, uint64(partIndex))] {
					return 0
				}
				modelOutput = true
			case "text", "thinking", "image":
				modelOutput = true
				break scan
			default:
				return 0
			}
		}
	}
	if !modelOutput {
		return 0
	}
	owned := slices.DeleteFunc(slices.Clone(page.Children), func(child protocol.ConversationChild) bool {
		return child.Origin.Session != page.Session || child.Origin.Turn != turn
	})
	count := 0
	for _, child := range client.LatestConversationChildren(owned) {
		if child.Run.Status != "queued" && child.Run.Status != "running" && child.Run.Status != "stopping" {
			continue
		}
		call := callAtIndex(entryIndex, child.Origin.Entry, child.Origin.Index)
		if call != nil && (call.Summary == nil || !call.Summary.Delegation.Background) {
			count++
		}
	}
	return count
}

// projectBackground keeps the command's outcome and retained output with its launch.
func projectBackground(task protocol.ConversationBackgroundTask) *conversation.Background {
	background := &conversation.Background{
		Running: task.State == protocol.ConversationBackgroundStateRunning,
		Waiting: task.State == protocol.ConversationBackgroundStatePending,
	}
	if task.Summary != nil {
		background.Preview = *task.Summary
	}
	if background.Running {
		return background
	}
	background.Outcome = conversation.OutcomeUnknown
	if task.Outcome != nil {
		background.Outcome = backgroundOutcome(*task.Outcome)
	}
	if task.ExitCode != nil && *task.ExitCode != 0 {
		code := int(*task.ExitCode)
		background.Exit = &code
	}
	return background
}

func backgroundOutcome(outcome protocol.ConversationBackgroundOutcome) conversation.BackgroundOutcome {
	switch outcome {
	case "completed":
		return conversation.OutcomeCompleted
	case "failed":
		return conversation.OutcomeFailed
	case "cancelled":
		return conversation.OutcomeCancelled
	case "stopped":
		return conversation.OutcomeStopped
	case "timed_out":
		return conversation.OutcomeTimedOut
	case "interrupted":
		return conversation.OutcomeInterrupted
	case "stalled":
		return conversation.OutcomeStalled
	default:
		return conversation.OutcomeUnknown
	}
}

func runStatus(status protocol.ConversationStatus) conversation.RunStatus {
	switch status {
	case "queued":
		return conversation.Queued
	case "running":
		return conversation.Running
	case "stopping":
		return conversation.Stopping
	case "continued":
		return conversation.Continued
	case "cancelled":
		return conversation.Cancelled
	case "interrupted":
		return conversation.Interrupted
	case "failed":
		return conversation.Failed
	}
	return conversation.Completed
}

func callAtIndex(index map[string]*protocol.ConversationEntry, entry string, part uint64) *protocol.ConversationPartToolCallPayload {
	if e := index[entry]; e != nil && part < uint64(len(e.Parts)) && e.Parts[part].Kind == "tool_call" {
		if v, ok := detail[protocol.ConversationPartToolCallPayload](e.Parts[part].Data); ok {
			return &v
		}
	}
	return nil
}

func callAt(page protocol.ConversationPage, entry string, index uint64) *protocol.ConversationPartToolCallPayload {
	for _, e := range page.Entries {
		if e.ID == entry && index < uint64(len(e.Parts)) && e.Parts[index].Kind == "tool_call" {
			if v, ok := detail[protocol.ConversationPartToolCallPayload](e.Parts[index].Data); ok {
				return &v
			}
		}
	}
	return nil
}

// Large tool histories are reprojected as the last draft streams. Reserve
// space for visible calls and intervening text runs, not individual text
// fragments, tool results or hidden calls. Other blocks can grow as usual.
func reserveToolReplies(turns []conversation.Turn, entries []protocol.ConversationEntry, owners map[protocol.TurnID]protocol.TurnID, positions map[protocol.TurnID]int) {
	if len(entries) < 8 || len(entries) <= 2*len(turns) {
		return
	}
	// Skip text-only streams before looking up any owners.
	for i := range entries {
		if entries[i].Author == "tool" {
			break
		}
		if i == len(entries)-1 {
			return
		}
	}
	type estimate struct {
		blocks int
		text   bool
	}
	sizes := make([]estimate, len(turns))
	for i := range entries {
		e := &entries[i]
		if e.Author == "user" || e.Author == "tool" {
			continue
		}
		pos, ok := positions[owners[e.Turn]]
		if !ok {
			continue
		}
		size := &sizes[pos]
		for _, part := range e.Parts {
			switch part.Kind {
			case "tool_call":
				if source, ok := detail[protocol.ConversationPartToolCallPayload](part.Data); ok && source.Presentation != protocol.ToolPresentationHidden {
					size.blocks++
					size.text = false
				}
			case "text":
				if !size.text {
					size.blocks++
					size.text = true
				}
			}
		}
	}
	for i, size := range sizes {
		if size.blocks >= 8 {
			if turns[i].Reply.Status.Active() {
				size.blocks++ // Leave room for the current draft.
			}
			turns[i].Reply.Blocks = make([]conversation.Block, 0, size.blocks)
		}
	}
}

// A duplicate ID cannot pair with a result. Keep the first call's execution
// state until the result consumes the key, without allocating a list per call.
type toolAssociations map[string]toolAssociation

func (pending toolAssociations) add(key string, call toolAssociation) {
	if previous, exists := pending[key]; exists {
		call = previous
		call.Ambiguous = true
	}
	pending[key] = call
}

func (pending toolAssociations) take(key, name string) (toolAssociation, bool) {
	match, found := pending[key]
	delete(pending, key)
	return match, found && !match.Ambiguous && match.Name == name
}

type toolAssociation struct {
	ID, Name   string
	Hidden     bool
	Progress   bool
	Standalone bool
	Ambiguous  bool
	Block      int
	Executing  *conversation.Reply // set by tool_started until the matching result consumes this association
}

func toolCallKey(entry string, index uint64) string {
	return entry + "/" + strconv.FormatUint(index, 10)
}
func toolPendingKey(turn protocol.TurnID, branch, id string) string {
	return turn.String() + "\x00" + branch + "\x00" + id
}

func (association toolAssociation) projectedCall(reply *conversation.Reply) *conversation.Call {
	if association.Block < len(reply.Blocks) {
		calls := reply.Blocks[association.Block].Calls
		if len(calls) == 1 && calls[0].ID == association.ID {
			return &calls[0]
		}
	}
	for bi := range reply.Blocks {
		for ci := range reply.Blocks[bi].Calls {
			if reply.Blocks[bi].Calls[ci].ID == association.ID {
				return &reply.Blocks[bi].Calls[ci]
			}
		}
	}
	return nil
}

// segmentFrom prevents adjacent text from crossing a consumed input boundary.
func segmentFrom(turn *conversation.Turn) int {
	if len(turn.Segments) == 0 {
		return 0
	}
	return turn.Segments[len(turn.Segments)-1].From
}

func projectParts(reply *conversation.Reply, parts []protocol.ConversationPart, entry string, turn protocol.TurnID, branch string, pending toolAssociations, started map[string]string, launches map[string][]conversation.Child, language string, from int) time.Time {
	var compacting time.Time
	sourceTurn := turn.String()
	for index, part := range parts {
		switch part.Kind {
		case "thinking":
			continue
		case "text":
			if text, ok := detail[string](part.Data); ok && text != "" {
				if n := len(reply.Blocks); n > from && reply.Blocks[n-1].Kind == conversation.TextBlock && reply.Blocks[n-1].SourceTurn == sourceTurn {
					reply.Blocks[n-1].Text += text
				} else {
					reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.TextBlock, Text: text, SourceTurn: sourceTurn})
				}
			}
		case "compaction":
			if text, ok := detail[string](part.Data); ok {
				reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.CompactionBlock, Label: toolCallKey(entry, uint64(index)), Text: text})
			}
		case "image":
			if image, ok := detail[protocol.ConversationImage](part.Data); ok {
				reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.ImagesBlock, Images: []conversation.Image{{ID: image.Attachment.ID.String(), Name: image.Attachment.Spec.Name}}})
			}
		case "attachment":
			if a, ok := detail[protocol.Attachment](part.Data); ok {
				reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.FilesBlock, Files: []conversation.File{{ID: a.ID.String(), Path: a.Spec.Name, Mime: a.Spec.MediaType, Size: int64(a.Spec.Size)}}})
			}
		case "tool_call":
			if source, ok := detail[protocol.ConversationPartToolCallPayload](part.Data); ok {
				id := toolCallKey(entry, uint64(index))
				children := launches[id]
				progress := len(children) == 0 && source.Summary != nil && source.Summary.Progress != nil
				hidden := source.Presentation == protocol.ToolPresentationHidden && !toolDiagnostics(source.Summary)
				if source.ID != nil {
					key := toolPendingKey(turn, branch, *source.ID)
					pending.add(key, toolAssociation{ID: id, Name: source.Name, Hidden: hidden, Progress: progress, Standalone: source.Grouping == protocol.ToolGroupingStandalone, Block: len(reply.Blocks)})
				}
				if hidden {
					if len(children) != 0 {
						reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.ChildrenBlock, Children: children})
					}
					continue
				}
				if progress {
					reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.ProgressBlock, Steps: projectSteps(*source.Summary.Progress)})
					continue
				}
				call := projectCall(source.Name, source.Summary, language)
				call.ID = id
				call.Standalone = source.Grouping == "standalone"
				call.Terminal = terminalInteraction(source.Name)
				if !reply.Status.Active() {
					call.State = conversation.NotExecuted
					call.Warning = true
				}
				block := conversation.Block{Kind: conversation.ToolsBlock, Calls: []conversation.Call{call}}
				if len(children) != 0 {
					block.Kind, block.Children = conversation.ChildrenBlock, children
				}
				reply.Blocks = append(reply.Blocks, block)
			}
		case "tool_result":
			if result, ok := detail[protocol.ConversationPartToolResultPayload](part.Data); ok {
				var call *conversation.Call
				var id string
				var standalone bool
				if result.ID != nil {
					key := toolPendingKey(turn, branch, *result.ID)
					if match, ok := pending.take(key, result.Name); ok {
						if match.Hidden && !toolDiagnostics(result.Summary) {
							continue
						}
						// A hidden activity's failure still has the original call's
						// identity, so revision-scoped detail loading can resolve it.
						id, standalone = match.ID, match.Standalone
						if !match.Hidden && len(launches[id]) == 0 && result.Summary != nil && result.Summary.Progress != nil {
							// A pending plan becomes progress only after its validated result arrives.
							reply.Blocks[match.Block] = conversation.Block{Kind: conversation.ProgressBlock, Steps: projectSteps(*result.Summary.Progress)}
							continue
						}
						if match.Progress {
							continue
						}
						if match.Hidden && len(launches[id]) != 0 {
							// A diagnostic reveals the call beside its original child row.
							block := &reply.Blocks[match.Block]
							block.Calls = []conversation.Call{{ID: id, Standalone: standalone}}
							call = &block.Calls[0]
						} else {
							call = match.projectedCall(reply)
						}
					}
				}
				if call == nil {
					if result.Summary != nil && result.Summary.Progress != nil {
						reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.ProgressBlock, Steps: projectSteps(*result.Summary.Progress)})
						continue
					}
					if id == "" {
						id = toolCallKey(entry, uint64(index))
					}
					value := conversation.Call{ID: id, Standalone: standalone}
					reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.ToolsBlock, Calls: []conversation.Call{value}})
					call = &reply.Blocks[len(reply.Blocks)-1].Calls[0]
				}
				projected := projectCall(result.Name, result.Summary, language)
				projected.ID = call.ID
				projected.Standalone, projected.Terminal = call.Standalone, terminalInteraction(result.Name)
				*call = projected
				call.Running = false
				if result.Summary != nil && result.Summary.Task != nil {
					started[call.ID] = *result.Summary.Task
				}
				// The pictures a tool returned show under its output.
				for _, image := range result.Images {
					if call.Output == nil {
						call.Output = &conversation.Output{}
					}
					picture := conversation.Image{ID: image.Attachment.ID.String(), Name: image.Attachment.Spec.Name}
					if result.ID != nil {
						picture.Reference = *result.ID + "/" + strconv.FormatUint(image.Index, 10)
					}
					call.Output.Images = append(call.Output.Images, picture)
				}
			}
		case "resource":
			if raw, ok := detail[json.RawMessage](part.Data); ok {
				var started struct{ Type, ID, Name string }
				if json.Unmarshal(raw, &started) == nil && started.Type == "tool_started" {
					key := toolPendingKey(turn, branch, started.ID)
					if match, found := pending[key]; found && !match.Ambiguous && match.Name == started.Name {
						if reply.Status == conversation.Running {
							match.Executing = reply
							pending[key] = match
						}
						if call := match.projectedCall(reply); call != nil {
							call.Running = reply.Status.Active() && reply.Status != conversation.Unsynced
							call.State = conversation.StateNone
							call.Warning = false
						}
					}
					continue
				}
			}
			projectResource(reply, part.Data, &compacting, language)
		}
	}
	return compacting
}

func toolDiagnostics(summary *protocol.ToolDetailSummary) bool {
	return summary != nil && (summary.Failure != nil || summary.Diagnostics)
}

func draftPhase(parts []protocol.ConversationPart) conversation.Phase {
	phase := conversation.PhaseNone
	for _, part := range parts {
		switch part.Kind {
		case "text":
			if text, ok := detail[string](part.Data); ok && text != "" && phase != conversation.Compacting {
				phase = conversation.Generating
			}
		case "thinking":
			if text, ok := detail[string](part.Data); ok && text != "" && phase != conversation.Compacting {
				phase = conversation.Thinking
			}
		case "resource":
			if raw, ok := detail[json.RawMessage](part.Data); ok {
				var value struct{ Type string }
				if json.Unmarshal(raw, &value) == nil && value.Type == "compacting" {
					phase = conversation.Compacting
				}
			}
		}
	}
	return phase
}

func terminalInteraction(name string) bool {
	return name == "ask_user" || name == "mcp_elicitation" || name == "plan_review"
}

// projectAsk is the pending question as the composer asks it.
func projectAsk(q protocol.ConversationQuestion, spec protocol.ConversationQuestionSpec) *composer.Ask {
	ask := &composer.Ask{AutoAtMs: q.AutoAtMs, ID: q.ID.String(), Prompt: spec.Prompt, Other: spec.Input.Kind == "text", Declinable: spec.Input.Kind == "form" || spec.Input.Kind == "url"}
	switch spec.Input.Kind {
	case "choice":
		if choice, ok := detail[protocol.ConversationQuestionInputChoicePayload](spec.Input.Data); ok {
			ask.Options = choice.Options
			ask.Multi = choice.Multiple
			ask.Other = choice.AllowOther
		}
	case "plan":
		ask.Kind = composer.AskPlan
	case "url":
		ask.Kind = composer.AskLink
		if link, ok := detail[protocol.ConversationQuestionInputUrlPayload](spec.Input.Data); ok {
			ask.URL = link.Url
		}
	case "form":
		ask.Kind = composer.AskForm
		form, _ := detail[protocol.ConversationQuestionInputFormPayload](spec.Input.Data)
		for _, field := range form.Fields {
			view := composer.Field{Name: field.Name, Title: field.Title, Required: field.Required}
			if field.Description != nil {
				view.Description = *field.Description
			}
			switch field.Input.Kind {
			case "text":
				if text, ok := detail[protocol.ConversationQuestionFormInputTextPayload](field.Input.Data); ok {
					view.Multiline, view.MinLength, view.MaxLength = text.Format == nil, text.MinLength, text.MaxLength
				}
			case "number":
				view.Kind = composer.FieldNumber
				if number, ok := detail[protocol.ConversationQuestionFormInputNumberPayload](field.Input.Data); ok {
					view.Integer = number.Integer
					for bound, target := range map[*json.Number]**float64{number.Minimum: &view.Minimum, number.Maximum: &view.Maximum} {
						if bound != nil {
							if value, err := bound.Float64(); err == nil {
								*target = &value
							}
						}
					}
				}
			case "boolean":
				view.Kind = composer.FieldBoolean
			case "choice":
				view.Kind = composer.FieldChoice
				if choice, ok := detail[protocol.ConversationQuestionFormInputChoicePayload](field.Input.Data); ok {
					view.Multi, view.MinItems, view.MaxItems = choice.Multiple, choice.MinItems, choice.MaxItems
					for _, option := range choice.Options {
						view.Options = append(view.Options, option.Title)
					}
				}
			}
			ask.Fields = append(ask.Fields, view)
		}
	}
	return ask
}

// formDisplay is a form value as its history line shows it.
func formDisplay(field protocol.ConversationQuestionFormField, raw json.RawMessage, locale string) string {
	title := func(value string) string {
		if choice, ok := detail[protocol.ConversationQuestionFormInputChoicePayload](field.Input.Data); ok {
			for _, option := range choice.Options {
				if option.Value == value {
					return option.Title
				}
			}
		}
		return value
	}
	var flag bool
	var text string
	var list []string
	switch {
	case field.Input.Kind == "boolean" && json.Unmarshal(raw, &flag) == nil:
		if flag {
			return i18n.In(locale, "question_yes")
		}
		return i18n.In(locale, "question_no")
	case json.Unmarshal(raw, &text) == nil:
		return title(text)
	case field.Input.Kind == "choice" && json.Unmarshal(raw, &list) == nil:
		for i := range list {
			list[i] = title(list[i])
		}
		return strings.Join(list, ", ")
	}
	return string(raw)
}

// projectQuestion is the question's history row. A plan review is titled as
// the plan and holds the plan; a form answer lists its fields.
func projectQuestion(q protocol.ConversationQuestion, spec protocol.ConversationQuestionSpec, call *conversation.Call, status conversation.RunStatus, locale string) conversation.Question {
	v := conversation.Question{CallID: toolCallKey(q.Entry, q.Index), Prompt: spec.Prompt, State: conversation.QuestionPending}
	if choice, ok := detail[protocol.ConversationQuestionInputChoicePayload](spec.Input.Data); spec.Input.Kind == "choice" && ok {
		v.Options = choice.Options
		v.Multi = choice.Multiple
	}
	switch q.State.Kind {
	case "answered":
		v.State = conversation.QuestionAnswered
		if call != nil && call.State == conversation.NotExecuted {
			v.State = conversation.QuestionUnconsumed
		} else if status.Active() {
			v.State = conversation.QuestionAccepted
		}
		if a, ok := detail[protocol.ConversationQuestionAnswer](q.State.Data); ok {
			switch a.Kind {
			case "text":
				if text, ok := detail[string](a.Data); ok {
					v.Answers = []string{text}
				}
			case "form":
				values, _ := detail[map[string]json.RawMessage](a.Data)
				form, _ := detail[protocol.ConversationQuestionInputFormPayload](spec.Input.Data)
				for _, field := range form.Fields {
					if raw, ok := values[field.Name]; ok {
						v.Answers = append(v.Answers, field.Title+": "+formDisplay(field, raw, locale))
					}
				}
			case "choices":
				if choices, ok := detail[protocol.ConversationQuestionAnswerChoicesPayload](a.Data); ok {
					for _, i := range choices.Selected {
						if i < uint64(len(v.Options)) {
							v.Answers = append(v.Answers, v.Options[i])
						}
					}
					if choices.Other != nil {
						v.Answers = append(v.Answers, *choices.Other)
					}
				}
			}
		}
	case "cancelled":
		v.State = conversation.QuestionCancelled
	case "declined":
		v.State = conversation.QuestionDeclined
	case "interrupted":
		v.State = conversation.QuestionInterrupted
	case "timed_out":
		v.State = conversation.QuestionTimedOut
	}
	if spec.Input.Kind == "plan" {
		v.Prompt, v.Answers = i18n.In(locale, "composer_mode_plan"), nil
		if spec.Prompt != "" {
			v.Answers = []string{spec.Prompt}
		}
	}
	return v
}

func projectCall(name string, summary *protocol.ToolDetailSummary, language string) conversation.Call {
	call := conversation.Call{Name: name, Label: name}
	// A built-in tool has no declaration: its label and icon are the
	// application's until a captured title or resolved label replaces them.
	if key, icon := coreTool(name); key != "" {
		call.Label, call.LabelKey, call.Icon = "", key, icon
	}
	if summary == nil {
		return call
	}
	if summary.Title != nil {
		call.Label = *summary.Title
	}
	if summary.Path != nil {
		call.Detail = *summary.Path
	}
	// Failure status belongs to the row; expanded output keeps the tool's
	// original content without adding another failure notice.
	call.Error = toolFailure(language, summary)
	if summary.Failure != nil {
		call.Failed = summary.Failure.Origin == "runtime"
		call.Warning = summary.Failure.Origin == "tool"
		if code := summary.Failure.Code; code != nil {
			switch *code {
			case protocol.ErrorCodeCancelled:
				call.Failed = false
				call.Warning = false
			case protocol.ErrorCodeOutcomeUnknown:
				call.Failed = false
				call.Warning = true
				call.State = conversation.StateInterrupted
			case protocol.ErrorCodeNotFound:
				if summary.Expected != nil {
					call.Failed = false
					call.Warning = false
				}
			}
		}
		if call.Failed {
			call.State = conversation.StateFailed
		}
	}
	if summary.Icon != nil && summary.Icon.Kind == "Name" {
		if name, ok := detail[string](summary.Icon.Data); ok {
			call.Icon = name
		}
	}
	if resolved := summary.Resolved; resolved != nil {
		if resolved.Label != nil {
			call.Label = toolLocalText(*resolved.Label, language)
		}
		if resolved.Input.Summary != nil {
			call.Detail = resolved.Input.Summary.Text
			call.Code = resolved.Input.Summary.Code
		}
		if output := resolved.Output; summary.HasDetails && output != nil {
			call.Output = &conversation.Output{Text: output.Preview, Paths: slices.Clone(output.Paths), Command: resolved.Command != nil}
			if output.Body != nil {
				call.Output.Text = output.Body.Text
			}
		}
	}
	return call
}

func projectResource(reply *conversation.Reply, data any, compacting *time.Time, language string) {
	var raw json.RawMessage
	if v, ok := detail[json.RawMessage](data); ok {
		raw = v
	} else {
		return
	}
	var resource struct {
		Kind         string          `json:"kind"`
		Type         string          `json:"type"`
		ID           string          `json:"id"`
		TraceAttempt int             `json:"trace_attempt"`
		Data         json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &resource) != nil {
		return
	}
	kind := resource.Kind
	if kind == "" {
		kind = resource.Type
	}
	switch kind {
	case "model_retry":
		var r protocol.ConversationRecoveryRetry
		// The Node numbers its quiet first resend 0, which shows no row.
		if json.Unmarshal(raw, &r) == nil && (r.Fallback || r.Attempt > 0) {
			v := &conversation.Retry{Attempt: int(r.Attempt)}
			if !r.Fallback {
				v.Request = resource.ID
				v.TraceAttempt = resource.TraceAttempt
			}
			if r.Limit != nil {
				v.Limit = int(*r.Limit)
			}
			// A fallback's retry shows no provider message.
			if r.Error != nil && !r.Fallback && strings.TrimSpace(*r.Error) != "" {
				v.Detail = *r.Error
			}
			reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.RetryBlock, Retry: v})
		}
	case "compacting":
		reply.Phase = conversation.Compacting
		var started struct {
			Started int64 `json:"started_ms"`
		}
		if json.Unmarshal(raw, &started) == nil && started.Started > 0 {
			*compacting = time.UnixMilli(started.Started)
		}
	case "output_limit":
		reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.LimitBlock})
	case "compaction_failure":
		var v struct {
			Failure protocol.ConversationCompactionFailure `json:"failure"`
		}
		// A Node's value: a member a later build adds does not hide the failure.
		if protocol.DecodeAs(protocol.PeerData, raw, &v) == nil {
			message := compactionFailureText(language, v.Failure)
			label := "chat_compact_failed"
			// The failure that paused automatic compaction says so, once.
			if v.Failure.Paused {
				label = "chat_compact_failed_paused"
			}
			reply.Blocks = append(reply.Blocks, conversation.Block{Kind: conversation.ErrorBlock, Label: label, Text: message})
		}
	}
}

func projectSteps(p protocol.ConversationProgress) []conversation.Step {
	var out []conversation.Step
	for _, s := range p.Steps {
		state := conversation.StepPending
		switch s.State {
		case "in_progress":
			state = conversation.StepInProgress
		case "completed":
			state = conversation.StepCompleted
		case "skipped":
			state = conversation.StepSkipped
		}
		out = append(out, conversation.Step{Text: s.Description, State: state})
	}
	return out
}

// turnOwners maps each run's turn to the row it is drawn under. Joined
// guidance shares the recipient's row, but a distinct reply speaker cannot.
func turnOwners(runs []protocol.ConversationRun) map[protocol.TurnID]protocol.TurnID {
	owners := make(map[protocol.TurnID]protocol.TurnID, len(runs))
	var speakers map[protocol.TurnID]*protocol.ConversationSpeaker
	for _, run := range runs {
		owners[run.Turn] = run.Turn
		if run.Speaker != nil {
			if speakers == nil {
				speakers = make(map[protocol.TurnID]*protocol.ConversationSpeaker)
			}
			speakers[run.Turn] = run.Speaker
		}
	}
	for _, run := range runs {
		if run.Joined == nil {
			continue
		}
		if speaker := run.Speaker; speaker != nil {
			recipient := speakers[*run.Joined]
			if recipient == nil || recipient.Kind != speaker.Kind || recipient.ID != speaker.ID {
				continue
			}
		}
		if _, listed := owners[*run.Joined]; listed {
			owners[run.Turn] = *run.Joined
		}
	}
	return owners
}
