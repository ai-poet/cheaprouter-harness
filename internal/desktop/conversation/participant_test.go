package conversation

import "testing"

func TestParticipantInputEditability(t *testing.T) {
	for _, scenario := range []struct {
		kind string
		want bool
	}{{"", true}, {"user", true}, {"bot", false}, {"system", false}, {"unknown", false}} {
		turn := Turn{InputSpeaker: Speaker{Kind: scenario.kind}}
		if got := turn.editableInput(); got != scenario.want {
			t.Errorf("%q participant editability = %v, want %v", scenario.kind, got, scenario.want)
		}
		turn.Reply.Notice = true
		if turn.editableInput() {
			t.Errorf("%q participant made a notice editable", scenario.kind)
		}
	}
}
