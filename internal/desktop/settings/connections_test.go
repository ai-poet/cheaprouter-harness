package settings

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/egoist/mygo/ui"
)

func TestConnectionsDeviceMonitor(t *testing.T) {
	for _, device := range []viewmodel.Device{
		{ID: "local", Name: "Local computer", Execution: true, Local: true, Online: true},
		{ID: "remote", Name: "Remote computer", Execution: true},
		{ID: "phone", Name: "Mobile controller"},
	} {
		t.Run(device.ID, func(t *testing.T) {
			m := &Model{Devices: []viewmodel.Device{device}}
			inspected := ""
			m.ConnectionActions = &ConnectionActions{Inspect: func(value viewmodel.Device) { inspected = value.ID }}
			tt := ui.NewTester(func(c *ui.Context) {
				ui.Column(c).Fill().Padding(24).Children(func() { connections(c, m) })
			}, 900, 1000)
			tt.SetLocale("en")
			tt.Frame()
			info, ok := tt.AccessByRole(ui.RoleMenuButton, i18n.In("en", "more"))
			if !ok {
				t.Fatal("device has no More menu")
			}
			tt.ClickAt(info.Bounds.X+info.Bounds.W/2, info.Bounds.Y+info.Bounds.H/2)
			tt.Advance(250 * time.Millisecond)
			monitor, offered := tt.AccessByRole(ui.RoleMenuItem, i18n.In("en", "workspace_host"))
			if offered != device.Execution {
				t.Fatalf("monitor offered for execution=%v: %q", device.Execution, tt.Texts())
			}
			if !device.Execution {
				return
			}
			tt.ClickAt(monitor.Bounds.X+monitor.Bounds.W/2, monitor.Bounds.Y+monitor.Bounds.H/2)
			tt.Advance(250 * time.Millisecond)
			if inspected != device.ID {
				t.Fatalf("monitor targeted %q, want %q", inspected, device.ID)
			}
		})
	}
}

func TestShareCodeCopy(t *testing.T) {
	m := &Model{
		Live:    true,
		pairing: pairing{sharing: true},
		Share:   ShareState{Kind: "preparing"},
	}
	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		kit.SetPreferences(c, kit.Preferences{ToastSeconds: 3})
		ui.Column(c).Fill().Padding(24).Children(func() { shareCode(c, m) })
		kit.ToastHost(c)
	}, 600, 600)
	tt.SetLocale("en")
	tt.Frame()

	// Before the code is ready, six placeholder dashes render and copy is disabled.
	dashes := 0
	for _, txt := range tt.Texts() {
		if txt == "–" {
			dashes++
		}
	}
	if dashes != 6 {
		t.Fatalf("pending shareCode dashes = %d, want 6 (texts=%q)", dashes, tt.Texts())
	}
	copyBtn, ok := tt.AccessByRole(ui.RoleButton, i18n.In("en", "menu_copy"))
	if !ok {
		t.Fatalf("shareCode missing copy button: %+v", tt.AccessAll())
	}
	tt.ClickAt(copyBtn.Bounds.X+copyBtn.Bounds.W/2, copyBtn.Bounds.Y+copyBtn.Bounds.H/2)
	tt.Frame()
	if got := tt.Clipboard(); got != "" {
		t.Fatalf("disabled copy button wrote %q to clipboard", got)
	}

	// Once ready, clicking the 6-digit display copies the code and shows a toast.
	m.Share = ShareState{Kind: "ready", Code: "482910"}
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), ""), "482910") {
		t.Fatalf("ready shareCode missing digits: %q", tt.Texts())
	}
	copyBtn, ok = tt.AccessByRole(ui.RoleButton, i18n.In("en", "menu_copy"))
	if !ok {
		t.Fatalf("ready shareCode missing copy button: %+v", tt.AccessAll())
	}
	tt.ClickAt(copyBtn.Bounds.X+copyBtn.Bounds.W/2, copyBtn.Bounds.Y+copyBtn.Bounds.H/2)
	tt.Advance(200 * time.Millisecond)
	if got := tt.Clipboard(); got != "482910" {
		t.Fatalf("clipboard = %q, want 482910", got)
	}
	if !tt.HasText(i18n.In("en", "content_copied")) {
		t.Fatalf("expected copied toast, texts=%q", tt.Texts())
	}
}

func TestRelayNameRedaction(t *testing.T) {
	selected := i18n.In("en", "pairing_relay_selected")
	var gotOptions []string
	var rendered []string

	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		cases := []struct {
			in, want string
		}{
			{"", selected},
			{"   ", selected},
			{"Tokyo", "Tokyo"},
			{"US West", "US West"},
			{"https://relay.example.com", selected},
			{"Tokyo (relay.example.com)", selected},
			{"relay.example.com:8443", selected},
			{"10.0.0.1:443", selected},
			{"/var/run/relay.sock", selected},
			{"relay/private", selected},
			{"relay.example.org.", selected},
			{"2001:db8::", selected},
			{"localhost: 8443", selected},
			{"localhost", selected},
			{"Tokyo relay.example.com", selected},
			{"Edge:", selected},
			{"v1.", selected},
		}
		for _, tc := range cases {
			if got := relayName(c, tc.in); got != tc.want {
				t.Errorf("relayName(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
		gotOptions = relayOptions(c, []string{"Tokyo", "https://secret.relay.example"})

		pr := &pairing{}
		ms := uint64(42)
		choices := []RelayChoice{
			{Label: "Tokyo (relay.secret.example)", Millis: &ms},
			{Label: "Singapore", Millis: &ms},
			{LabelKey: "pairing_relay_custom", Custom: true},
		}
		ui.Column(c).Fill().Padding(24).Children(func() {
			connectionRelayFields(c, pr, nil, choices, false, true)
		})
	}, 600, 400)
	tt.SetLocale("en")
	tt.Frame()
	rendered = tt.Texts()

	wantOptions := []string{
		i18n.In("en", "pairing_relay_iroh"),
		"Tokyo",
		selected,
		i18n.In("en", "pairing_relay_custom"),
	}
	if !slices.Equal(gotOptions, wantOptions) {
		t.Fatalf("relayOptions = %q, want %q", gotOptions, wantOptions)
	}
	wantFirst := selected + " · " + i18n.In("en", "usage_duration_ms", "value", uint64(42))
	if !slices.Contains(rendered, wantFirst) {
		t.Fatalf("connectionRelayFields did not render redacted label with timing %q: texts=%q", wantFirst, rendered)
	}
	for _, txt := range rendered {
		if strings.Contains(txt, "relay.secret.example") {
			t.Fatalf("connectionRelayFields leaked hostname in rendered text: %q", txt)
		}
	}
}
