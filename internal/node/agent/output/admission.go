package output

import (
	"encoding/json"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

// Admit limits a new result before its first model request. Unlike a historical
// receipt it must carry readable evidence. The same validation as Processed
// excludes failures, protected tools, restricted audiences and binary payloads.
func Admit(record, original canonical.Record, budget int) canonical.Record {
	projected, _ := projectStored(record, original, func(source *canonical.ToolResponse) json.RawMessage {
		raw := source.Result.Value
		if len(raw) <= budget || source.Format != canonical.JSON {
			return nil
		}
		receipt := processedPage(source)
		if receipt == nil {
			return nil
		}
		preview := object(decode(receipt))
		switch preview["processed"] {
		case "file_lines":
			return admitFile(raw, budget)
		case "search_results":
			return nil // Keep the search renderer's complete rows and cursor.
		}
		// Keep original byte ranges rather than reserializing untrusted JSON.
		// Offsets therefore also work for escaped and multibyte content.
		preview["preview_truncated"] = true
		preview["read"] = "Incomplete JSON excerpts. Read missing bytes with read_tool_output using output and offset=head_bytes; continue with next_offset."
		preview["head_bytes"], preview["tail_offset"] = len(raw), len(raw)
		preview["head"], preview["tail"] = "", ""
		remaining := budget - len(previewJSON(preview))
		if remaining < 1024 {
			return nil
		}
		head := fitEncodedText(string(raw), remaining*2/3, MaxLines/2, false)
		tail := fitEncodedText(string(raw), remaining-(len(previewJSON(head))-2), MaxLines/2, true)
		if len(head)+len(tail) >= len(raw) {
			return nil
		}
		preview["head"], preview["tail"] = head, tail
		preview["head_bytes"], preview["tail_offset"] = len(head), len(raw)-len(tail)
		return previewJSON(preview)
	})
	return projected
}

// Keep numbered file rows in the normal renderer so visible coverage and
// unchanged-read suppression include only lines actually shown to the model.
func admitFile(raw json.RawMessage, budget int) json.RawMessage {
	var value struct {
		Kind string             `json:"kind"`
		Data protocol.FileLines `json:"data"`
	}
	if json.Unmarshal(raw, &value) != nil || value.Data.Truncated {
		return nil
	}
	page := &value.Data
	if !contiguousRows(page.Lines) {
		return nil
	}
	remaining := budget - 640 - len(encoded(page.Path)) - len(encoded(page.Revision))
	for i, line := range page.Lines {
		row, _ := fileRow(line, false)
		remaining -= len(encoded(row)) - 2
		if remaining < 0 && i > 0 {
			page.Lines = page.Lines[:i]
			page.NextOffset = new(line.Number - 1)
			return previewJSON(value)
		}
	}
	return nil
}

func previewJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

func fitEncodedText(value string, bytes, lines int, recent bool) string {
	if bytes <= 0 || lines <= 0 {
		return ""
	}
	if recent {
		value = value[tailStart(value, len(value), lines):]
	} else {
		value = value[:head(value, len(value), lines)]
	}
	if len(value) <= bytes && len(previewJSON(value))-2 <= bytes {
		return value
	}
	clip := func(n int) string {
		if !recent {
			end := headBytes(value, n)
			if end > 0 && end < len(value) && value[end-1] == '\r' && value[end] == '\n' {
				end--
			}
			return value[:end]
		}
		start := len(value) - n
		for start < len(value) && !utf8.RuneStart(value[start]) {
			start++
		}
		if start > 0 && start < len(value) && value[start-1] == '\r' && value[start] == '\n' {
			start++
		}
		return value[start:]
	}
	lo, hi := 0, min(len(value), bytes)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		if len(previewJSON(clip(mid)))-2 <= bytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return clip(lo)
}
