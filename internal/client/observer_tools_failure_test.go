package client

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestToolRowFailureSemantics(t *testing.T) {
	internal := protocol.ErrorCodeInternal
	unavailable := protocol.ErrorCodeUnavailable
	errText := "runtime exploded"

	t.Run("runtime internal fault sets failed state", func(t *testing.T) {
		row := toolRow(ToolCall{
			State: "returned",
			Summary: &protocol.ToolDetailSummary{
				HasDetails: true,
				Error:      &errText,
				Failure: &protocol.ToolFailure{
					Origin: protocol.ToolFailureOriginRuntime,
					Code:   &internal,
				},
			},
		})
		if row["state"] != "failed" {
			t.Fatalf("state = %v, want failed", row["state"])
		}
		if row["failed"] != true {
			t.Fatalf("failed = %v, want true", row["failed"])
		}
		if row["warning"] != false {
			t.Fatalf("warning = %v, want false", row["warning"])
		}
		if row["has_details"] != true {
			t.Fatalf("has_details = %v, want true", row["has_details"])
		}
		detail, ok := row["detail"].(*protocol.ToolDetailText)
		if !ok || detail == nil || detail.Text != errText {
			t.Fatalf("detail = %#v, want %q", row["detail"], errText)
		}
	})

	t.Run("runtime non-internal code is not failed", func(t *testing.T) {
		row := toolRow(ToolCall{
			State: "returned",
			Summary: &protocol.ToolDetailSummary{
				HasDetails: true,
				Error:      &errText,
				Failure: &protocol.ToolFailure{
					Origin: protocol.ToolFailureOriginRuntime,
					Code:   &unavailable,
				},
			},
		})
		if row["state"] != nil {
			t.Fatalf("state = %v, want nil", row["state"])
		}
		if row["failed"] != false {
			t.Fatalf("failed = %v, want false", row["failed"])
		}
		if row["warning"] != false {
			t.Fatalf("warning = %v, want false", row["warning"])
		}
		if row["detail"].(*protocol.ToolDetailText) != nil {
			t.Fatalf("detail = %#v, want nil", row["detail"])
		}
	})

	t.Run("runtime unclassified nil code is not failed", func(t *testing.T) {
		row := toolRow(ToolCall{
			State: "returned",
			Summary: &protocol.ToolDetailSummary{
				HasDetails: true,
				Failure: &protocol.ToolFailure{
					Origin: protocol.ToolFailureOriginRuntime,
				},
			},
		})
		if row["state"] != nil || row["failed"] != false || row["warning"] != false {
			t.Fatalf("unexpected row: %#v", row)
		}
	})

	t.Run("tool origin failure is not failed and preserves has_details", func(t *testing.T) {
		row := toolRow(ToolCall{
			State: "returned",
			Summary: &protocol.ToolDetailSummary{
				HasDetails: true,
				Error:      &errText,
				Failure: &protocol.ToolFailure{
					Origin: protocol.ToolFailureOriginTool,
					Code:   &internal,
				},
			},
		})
		if row["state"] != nil {
			t.Fatalf("state = %v, want nil", row["state"])
		}
		if row["failed"] != false {
			t.Fatalf("failed = %v, want false", row["failed"])
		}
		if row["warning"] != false {
			t.Fatalf("warning = %v, want false", row["warning"])
		}
		if row["has_details"] != true {
			t.Fatalf("has_details = %v, want true", row["has_details"])
		}
	})
}
