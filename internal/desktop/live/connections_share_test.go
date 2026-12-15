package live

import (
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
)

func TestConnectionShareState(t *testing.T) {
	for _, row := range []struct {
		name  string
		input link.ShareState
		want  settings.ShareState
	}{
		{
			name:  "valid six-digit ready code",
			input: link.ShareState{Kind: "ready", Code: "123456"},
			want:  settings.ShareState{Kind: "ready", Code: "123456"},
		},
		{
			name:  "short ready code fails",
			input: link.ShareState{Kind: "ready", Code: "12345"},
			want:  settings.ShareState{Kind: "failed"},
		},
		{
			name:  "non-numeric ready code fails",
			input: link.ShareState{Kind: "ready", Code: "12345a"},
			want:  settings.ShareState{Kind: "failed"},
		},
		{
			name:  "empty ready code fails",
			input: link.ShareState{Kind: "ready", Code: ""},
			want:  settings.ShareState{Kind: "failed"},
		},
		{
			name:  "preparing keeps kind with empty code",
			input: link.ShareState{Kind: "preparing", Code: "123456"},
			want:  settings.ShareState{Kind: "preparing"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := connectionShareState(row.input)
			if got != row.want {
				t.Fatalf("connectionShareState(%+v) = %+v, want %+v", row.input, got, row.want)
			}
		})
	}
}
