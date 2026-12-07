package live

import (
	"encoding/json"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/composer"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestComposerDirectBotUsesDirectoryReuse(t *testing.T) {
	snapshot := selectionSnapshot("Ordinary chat")
	bot := protocol.RoleProfile{ID: protocol.NewRoleID(), Name: "Review Bot", Key: "review"}
	snapshot.Roles = []protocol.RoleProfile{bot}
	f := selectionWindow(t, snapshot)
	r := f.r
	comp := r.openDraft(nil, snapshot.Node.String())
	cv := r.App.Data.Find(r.App.FocusedConversation())
	references := directBotReferences(snapshot.Roles)
	ref := references[0].Children[0]
	m := composer.Message{Text: "Review the changes", Model: "unrelated-model", References: []composer.Reference{ref}}
	cmd, err := r.draftCreationCommand(cv, comp, m)
	payload, ok := cmd.Data.(protocol.CommandCreateSessionPayload)
	if err != nil || cmd.Kind != "create_session" || !ok || !payload.ReuseExisting ||
		payload.Association == nil || payload.Association.Bot == nil || *payload.Association.Bot != bot.ID ||
		payload.Config != nil || payload.Project != nil {
		t.Fatalf("direct dispatch did not use the Bot's standing discussion: %+v, %v", cmd, err)
	}
	if input := conversationInput(m); len(input.References) != 0 || input.Text != m.Text {
		t.Fatalf("direct dispatch forwarded its routing chip as a delegation: %+v", input)
	}
	if contact := creationDirectoryContact(cv, cmd); contact == nil || contact.ID != bot.ID.String() || contact.Node != cv.Node {
		t.Fatalf("receipt did not retain the addressed contact: %+v", contact)
	}
	comp.Project = protocol.NewProjectID().String()
	if _, err := r.draftCreationCommand(cv, comp, m); err == nil {
		t.Fatal("a standalone Bot dispatch silently changed the project scope")
	}
}

func TestComposerBotSpeedCommandPreservesRoleAndEffort(t *testing.T) {
	effort := protocol.Effort{Kind: "default"}
	features := map[string]string{"speed": "fast", "other": "unchanged"}
	role := protocol.RoleProfile{ID: protocol.NewRoleID(), Revision: 8, Instructions: "Keep these instructions",
		Model: &protocol.RoleModel{Provider: protocol.NewProviderID(), Model: "runner", Effort: &effort, Features: &features}}
	choice := &composer.MemberModel{Model: modelKey(role.Model.Provider, role.Model.Model), Features: features}
	cmd := botSpeedCommand(role, choice, nil, "ultrafast")
	input, ok := cmd.Data.(protocol.CommandPutRolePayload)
	if !ok || cmd.Kind != "put_role" || input.ExpectedRevision != 8 || input.Role.ID != role.ID ||
		input.Role.Instructions != role.Instructions || *input.Role.Model.Effort != effort ||
		(*input.Role.Model.Features)["speed"] != "ultrafast" || (*input.Role.Model.Features)["other"] != "unchanged" || features["speed"] != "fast" {
		t.Fatalf("Bot speed did not isolate the catalog patch: %+v", cmd)
	}
}

func TestComposerGroupReferenceSurvivesRenameButNotRosterChange(t *testing.T) {
	team := protocol.TeamProfile{ID: protocol.NewTeamID(), Key: "review", Name: "Old name", Revision: 1, Members: []protocol.RoleID{protocol.NewRoleID()}}
	comp := composer.New("")
	comp.References = squadReferences([]protocol.TeamProfile{team})[0].Children
	team.Name, team.Revision = "New name", 2
	refreshRenamedTeamReferences(comp, []protocol.TeamProfile{team})
	assertRef := func(revision uint64) {
		t.Helper()
		chip := comp.References[0]
		var r protocol.TeamReference
		err := json.Unmarshal([]byte(chip.Insert), &r)
		if err != nil || chip.Label != "Old name" || chip.Alias != "review" || r.ID != team.ID || r.Revision != revision {
			t.Fatalf("unexpected stable group reference: %+v, %+v, %v", chip, r, err)
		}
	}
	assertRef(2)
	team.Members[0], team.Revision = protocol.NewRoleID(), 3
	refreshRenamedTeamReferences(comp, []protocol.TeamProfile{team})
	assertRef(2)
}
