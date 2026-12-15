package live

import (
	"context"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/settings"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/shell"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/theme"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

func TestNewConnectionPickerSavedCustomRelayDoesNotPrefillAddress(t *testing.T) {
	saved := &protocol.NetworkSelection{
		Kind: "custom",
		Data: protocol.NetworkSelectionCustomPayload{Relays: []string{"https://private.relay.example:8443"}},
	}
	r := &Runtime{
		ctx: context.Background(),
		App: &shell.App{Settings: settings.NewLive()},
	}
	picker := r.newConnectionPicker(nil, nil, saved)
	defer picker.close()

	draft := r.App.Settings.Model.ConnectionDraft()
	if draft.Address != "" {
		t.Fatalf("saved custom relay leaked into editable address field: %q", draft.Address)
	}
	if draft.Relay != 0 || len(picker.choices) != 2 || picker.choices[0].id != "saved" {
		t.Fatalf("unexpected initial picker state: relay=%d choices=%+v", draft.Relay, picker.choices)
	}
	gotSel, err := picker.selection(draft.Relay, draft.Address)
	if err != nil || !sameConnectionNetwork(&gotSel, saved) {
		t.Fatalf("selection(0) = %+v, %v, want saved selection", gotSel, err)
	}

	tt := ui.NewTester(func(c *ui.Context) {
		theme.Apply(c, "", theme.Light)
		r.connectionPickerFrame(c, picker)
	}, 400, 200)
	tt.SetLocale("en")
	tt.Frame()

	if len(r.App.Settings.Model.ConnectionRelays) != 2 {
		t.Fatalf("ConnectionRelays = %+v, want 2 choices", r.App.Settings.Model.ConnectionRelays)
	}
	if first := r.App.Settings.Model.ConnectionRelays[0]; first.LabelKey != "pairing_relay_selected" || first.Label != "" || first.Custom {
		t.Fatalf("saved choice presentation = %+v, want pairing_relay_selected non-custom", first)
	}

	// Catalog without the saved route keeps it as a saved choice and never fills Address.
	iroh := protocol.NetworkPreset{
		ID:        "iroh",
		Selection: protocol.NetworkSelection{Kind: "iroh"},
		Label:     protocol.PluginDesktopNavigation{Label: i18n.In("en", "pairing_relay_iroh")},
	}
	r.acceptConnectionCatalog(picker, []protocol.NetworkPreset{iroh})
	draft = r.App.Settings.Model.ConnectionDraft()
	if draft.Address != "" {
		t.Fatalf("unlisted catalog update populated address: %q", draft.Address)
	}
	if draft.Relay != 0 || picker.choices[0].id != "saved" {
		t.Fatalf("unlisted saved route was not preserved: relay=%d choices=%+v", draft.Relay, picker.choices)
	}

	// Catalog containing a preset that matches the saved route selects that preset without filling Address.
	named := protocol.NetworkPreset{
		ID:        "tokyo",
		Selection: *saved,
		Label:     protocol.PluginDesktopNavigation{Label: "Tokyo"},
	}
	r.acceptConnectionCatalog(picker, []protocol.NetworkPreset{iroh, named})
	draft = r.App.Settings.Model.ConnectionDraft()
	if draft.Address != "" {
		t.Fatalf("matching catalog update populated address: %q", draft.Address)
	}
	if draft.Relay != 1 || picker.choices[1].id != "preset/tokyo" {
		t.Fatalf("matching preset was not selected: relay=%d choices=%+v", draft.Relay, picker.choices)
	}
}
