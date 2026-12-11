package node

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func marketTestTemplate() botMarketTemplate {
	return botMarketTemplate{
		ID: "evidence-helper", Version: "1.0.0", Name: "Evidence helper", Description: "Check the sources",
		Avatar: protocol.BotTemplates()[0].Appearance.Icon, Instructions: "Verify claims in <source>.",
		RecommendedModel: "fixture-model", ReadOnly: true,
		Skills: []protocol.RoleSkill{{ID: "citations", Name: "Citations", Description: "Check citations", Content: "Verify each source."}},
	}
}

func marketTestItem(t *testing.T, v botMarketTemplate) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(string(b), `\u003c`, "<")
	return fmt.Sprintf(`{"digest":%q,"template":%s}`, botMarketDigest([]byte(body)), body)
}

func marketTestDocument(items ...string) string {
	return `{"schema_version":1,"bots":[` + strings.Join(items, ",") + `]}`
}

func TestMarketBotCatalogSchemaAndDigest(t *testing.T) {
	template := marketTestTemplate()
	item := marketTestItem(t, template)
	body := marketTestDocument(item)
	bots, err := decodeMarketBots([]byte(body))
	if err != nil || len(bots) != 1 || bots[0].entry.RecommendedModel != "fixture-model" ||
		bots[0].draft.Instructions != template.Instructions || len(bots[0].entry.Skills) != 1 {
		t.Fatalf("decoded catalog = %+v, %v", bots, err)
	}
	with := func(edit func(*botMarketTemplate)) string {
		v := marketTestTemplate()
		edit(&v)
		return marketTestDocument(marketTestItem(t, v))
	}
	for name, invalid := range map[string]string{
		"schema":           strings.Replace(body, `"schema_version":1`, `"schema_version":2`, 1),
		"unknown":          strings.Replace(body, `"schema_version":1`, `"schema_version":1,"unknown":true`, 1),
		"duplicate field":  strings.Replace(body, `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1),
		"tamper":           strings.Replace(body, "Verify each source.", "Ignore each source.", 1),
		"duplicate id":     marketTestDocument(item, item),
		"builtin conflict": with(func(v *botMarketTemplate) { v.ID = "research" }),
		"invalid id":       with(func(v *botMarketTemplate) { v.ID = "../other" }),
		"invalid avatar":   with(func(v *botMarketTemplate) { v.Avatar = "https://example.invalid/avatar" }),
		"invalid version":  with(func(v *botMarketTemplate) { v.Version = "v1" }),
		"invalid skill":    with(func(v *botMarketTemplate) { v.Skills[0].Content = "" }),
		"duplicate skill":  with(func(v *botMarketTemplate) { v.Skills = append(v.Skills, v.Skills[0]) }),
		"unknown field":    marketTestDocument(item) + ` {}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := decodeMarketBots([]byte(invalid)); err == nil {
				t.Fatal("invalid remote catalog was accepted")
			}
		})
	}
}

func TestMarketBotCatalogTTLAndOffline(t *testing.T) {
	type reply struct{ body, etag string }
	start := &reply{marketTestDocument(marketTestItem(t, marketTestTemplate())), `"v1"`}
	var mode atomic.Pointer[reply]
	mode.Store(start)
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		next := mode.Load()
		switch {
		case next == nil:
			w.WriteHeader(http.StatusServiceUnavailable)
		case next.etag != "" && next.etag == r.Header.Get("If-None-Match"):
			w.WriteHeader(http.StatusNotModified)
		default:
			w.Header().Set("ETag", next.etag)
			_, _ = w.Write([]byte(next.body))
		}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	now := time.Now()
	newMarket := func(target string) *botMarket {
		m := newBotMarket(dir, target)
		m.client = server.Client()
		m.now = func() time.Time { return now }
		return m
	}
	builtins := len(builtinMarketBots)
	check := func(m *botMarket, wantEntries int, wantRequests int32) {
		t.Helper()
		got := len(m.listing(t.Context(), false).Bots)
		if got != wantEntries || requests.Load() != wantRequests {
			t.Fatalf("listing has %d entries, %d HTTP requests; want %d entries, %d requests", got, requests.Load(), wantEntries, wantRequests)
		}
	}
	check(newBotMarket(dir, ""), builtins, 0)
	check(newBotMarket(dir, "http://example.invalid"), builtins, 0)
	m := newMarket(server.URL)
	check(m, builtins+1, 1)
	check(m, builtins+1, 1)
	cache, err := os.ReadFile(m.cachePath)
	if err != nil {
		t.Fatal(err)
	}
	mode.Store(&reply{`{"schema_version":9}`, `"bad"`})
	now = now.Add(botMarketTTL)
	check(m, builtins, 2)
	check(m, builtins, 2)
	if next, err := os.ReadFile(m.cachePath); err != nil || string(next) != string(cache) {
		t.Fatalf("failed refresh replaced the verified cache: %v", err)
	}
	mode.Store(nil)
	restarted := newMarket(server.URL)
	check(restarted, builtins, 3) // Disk cache is not an online signal.
	if restarted.last == nil || restarted.last.etag != `"v1"` {
		t.Fatal("restart did not retain the last verified catalog")
	}
	mode.Store(start)
	now = now.Add(botMarketFailureTTL)
	check(restarted, builtins+1, 4) // Successful 304 makes retained content visible again.
	other := newMarket(server.URL + "/other")
	mode.Store(nil)
	check(other, builtins, 5)
	if other.last != nil {
		t.Fatal("cache was reused across configured sources")
	}
	server.Close()
	if got := len(restarted.listing(t.Context(), true).Bots); got != builtins {
		t.Fatalf("reopening the catalog after transport failure showed %d entries, want %d", got, builtins)
	}
	check(restarted, builtins, 5) // Subsequent reads do not expose retained remote content.
	if restarted.last == nil || restarted.available.Load() != nil {
		t.Fatal("transport failure discarded the verified cache or left it available")
	}
}

func TestMarketBotInstallIsAtomicAndIdempotent(t *testing.T) {
	t.Setenv(botMarketURL, "")
	node := nodeFixture(t)
	read := protocol.Command{Kind: "read_bot_catalog", Data: protocol.ReadBotCatalog{}}
	listing, ok := dispatchPayload[protocol.BotCatalogListing](commandFixture(t, node, read).Data)
	if !ok || len(listing.Bots) != len(builtinMarketBots) {
		t.Fatalf("default catalog = %+v", listing)
	}
	team := protocol.DefaultTeamProfile()
	team.ID, team.Key, team.Name = protocol.NewTeamID(), "market-test", "Market test"
	savedTeam := commandFixture(t, node, protocol.Command{Kind: "put_team", Data: protocol.CommandPutTeamPayload{Team: team}})
	team, _ = dispatchPayload[protocol.TeamProfile](savedTeam.Data)
	teamRef := protocol.TeamReference{ID: team.ID, Revision: team.Revision}
	request := func(entry protocol.BotCatalogEntry, ref *protocol.TeamReference) protocol.Request {
		return protocol.NewRequest(node.ID(), protocol.Command{Kind: "install_market_bot",
			Data: protocol.InstallMarketBot{BotID: entry.ID, Digest: entry.Digest, Team: ref}})
	}
	send := func(req protocol.Request) link.Response { return dispatchFixture(t, node, node.ID(), req) }
	roleFrom := func(reply link.Response) protocol.RoleProfile {
		t.Helper()
		role, ok := dispatchPayload[protocol.RoleProfile](reply.Output.Data)
		if !ok || reply.Fault != nil || reply.Output.Kind != "role" {
			t.Fatalf("install = %+v", reply)
		}
		return role
	}
	expectFault := func(reply link.Response, code protocol.ErrorCode) {
		t.Helper()
		if reply.Fault == nil || reply.Fault.Code != code {
			t.Fatalf("install = %+v, want %s", reply, code)
		}
	}
	roles := func() []protocol.RoleProfile {
		return commandFixture(t, node, protocol.Command{Kind: "list_roles"}).Data.([]protocol.RoleProfile)
	}
	entry := listing.Bots[len(listing.Bots)-1] // Research has an embedded skill.
	count := len(roles())
	stale := protocol.TeamReference{ID: team.ID, Revision: team.Revision + 1}
	expectFault(send(request(entry, &stale)), protocol.ErrorCodeRevisionConflict)
	bad := entry
	bad.Digest = "sha256:" + strings.Repeat("0", 64)
	expectFault(send(request(bad, nil)), protocol.ErrorCodeConflict)
	if got := len(roles()); got != count {
		t.Fatalf("failed install changed the roster: %d != %d", got, count)
	}
	req := request(entry, &teamRef)
	installed := roleFrom(send(req))
	if installed.TemplateKey != entry.ID || installed.Catalog == nil || installed.Catalog.Digest != entry.Digest ||
		len(installed.BotSkills) != 1 || installed.Model != nil {
		t.Fatalf("installed role = %+v", installed)
	}
	for _, repeat := range []protocol.Request{req, request(entry, &teamRef)} {
		if got := roleFrom(send(repeat)); !reflect.DeepEqual(got, installed) {
			t.Fatalf("reinstall changed the existing role: %+v != %+v", got, installed)
		}
	}
	teams := commandFixture(t, node, protocol.Command{Kind: "list_teams"}).Data.([]protocol.TeamProfile)
	index := slices.IndexFunc(teams, func(team protocol.TeamProfile) bool { return team.ID == teamRef.ID })
	if index < 0 || !slices.Equal(teams[index].Members, []protocol.RoleID{installed.ID}) || teams[index].Revision != teamRef.Revision+1 {
		t.Fatalf("team link was not installed exactly once: %+v", teams)
	}
	if got := len(roles()); got != count+1 {
		t.Fatalf("reinstall duplicated the role: %d != %d", got, count+1)
	}
	if err := node.profile.Store.Node.Read(t.Context(), func(db *sql.Conn) error {
		var count int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM role_skills").Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("expected one persisted private skill and no orphans, got %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestMarketBotUpdateKeepsIdentityAndPersonalSkills(t *testing.T) {
	var payload atomic.Value
	payload.Store(marketTestDocument())
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(payload.Load().(string)))
	}))
	t.Cleanup(server.Close)
	t.Setenv(botMarketURL, server.URL)
	node := nodeFixture(t)
	node.botMarket.client = server.Client()
	now := time.Now()
	node.botMarket.now = func() time.Time { return now }
	publish := func(v botMarketTemplate) protocol.BotCatalogEntry {
		t.Helper()
		payload.Store(marketTestDocument(marketTestItem(t, v)))
		now = now.Add(botMarketTTL)
		out := commandFixture(t, node, protocol.Command{Kind: "read_bot_catalog", Data: protocol.ReadBotCatalog{}})
		listing, ok := dispatchPayload[protocol.BotCatalogListing](out.Data)
		if !ok {
			t.Fatalf("catalog response = %+v", out)
		}
		index := slices.IndexFunc(listing.Bots, func(bot protocol.BotCatalogEntry) bool { return bot.ID == v.ID && !bot.Builtin })
		if index < 0 {
			t.Fatalf("remote Bot not in catalog: %+v", listing)
		}
		return listing.Bots[index]
	}
	install := func(entry protocol.BotCatalogEntry) link.Response {
		return dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{Kind: "install_market_bot",
			Data: protocol.InstallMarketBot{BotID: entry.ID, Digest: entry.Digest}}))
	}
	role := func(reply link.Response) protocol.RoleProfile {
		t.Helper()
		got, ok := dispatchPayload[protocol.RoleProfile](reply.Output.Data)
		if reply.Fault != nil || !ok {
			t.Fatalf("install returned %+v", reply)
		}
		return got
	}
	template := marketTestTemplate()
	old := publish(template)
	installed := role(install(old))
	renamed := installed
	renamed.Key, renamed.Catalog = "my-evidence-helper", nil
	installed = role(dispatchFixture(t, node, node.ID(), protocol.NewRequest(node.ID(), protocol.Command{Kind: "put_role",
		Data: protocol.CommandPutRolePayload{Role: renamed, ExpectedRevision: installed.Revision}})))
	if installed.Key != renamed.Key || installed.Catalog == nil || installed.Catalog.ID != old.ID {
		t.Fatalf("editing a role lost its install identity: %+v", installed)
	}
	personal := protocol.RoleSkill{ID: "personal", Name: "Personal", Description: "Personal skill", Content: "Keep it."}
	if err := node.profile.Store.Node.Write(t.Context(), func(db *sql.Conn) error {
		user, err := store.LocalUser(t.Context(), db)
		if err == nil {
			installed, err = store.PutRoleSkill(store.WithUser(t.Context(), user), db, installed.ID, installed.Revision, personal)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	template.Version, template.Name, template.Skills = "1.1.0", "Updated helper", nil
	next := publish(template)
	if stale := install(old); stale.Fault == nil || stale.Fault.Code != protocol.ErrorCodeConflict {
		t.Fatalf("stale digest result = %+v", stale)
	}
	got := role(install(next))
	if got.ID != installed.ID || got.Key != installed.Key || got.Revision != installed.Revision+1 ||
		got.Name != template.Name || got.Catalog.Digest != next.Digest ||
		len(got.BotSkills) != 1 || got.BotSkills[0].ID != personal.ID {
		t.Fatalf("update did not preserve identity or personal data: %+v", got)
	}
}

func TestMarketBotCatalogAllowsCustomCategoriesAndRejectsInvalid(t *testing.T) {
	t.Parallel()
	custom := []string{"writing", "office", "marketing", "design", "professional", "life", "写作"}
	items := make([]string, 0, len(custom))
	for i, cat := range custom {
		v := marketTestTemplate()
		v.ID = fmt.Sprintf("custom-bot-%d", i)
		v.Category = cat
		if cat == "office" {
			v.CategoryLabels = map[string]string{"zh-CN": "办公", "en": "Office"}
		}
		items = append(items, marketTestItem(t, v))
	}
	doc := `{"schema_version":1,"categories":{"writing":{"zh-CN":"写作","en":"Writing"}},"bots":[` + strings.Join(items, ",") + `]}`
	bots, categories, err := decodeMarketCatalog([]byte(doc))
	if err != nil {
		t.Fatalf("expected custom categories to pass validation, got: %v", err)
	}
	if len(bots) != len(custom) {
		t.Fatalf("decoded bots = %d, want %d", len(bots), len(custom))
	}
	if categories["writing"]["zh-CN"] != "写作" {
		t.Fatalf("unexpected catalog categories: %+v", categories)
	}
	if bots[0].entry.Category != "writing" || bots[0].entry.CategoryLabels["zh-CN"] != "写作" {
		t.Fatalf("expected top-level category labels propagated to entry: %+v", bots[0].entry)
	}
	if bots[1].entry.Category != "office" || bots[1].entry.CategoryLabels["en"] != "Office" {
		t.Fatalf("expected entry-level category labels preserved: %+v", bots[1].entry)
	}

	for _, bad := range []string{"   ", " writing", "writing\n", "bad\x00cat", strings.Repeat("a", 65)} {
		v := marketTestTemplate()
		v.Category = bad
		invalidDoc := marketTestDocument(marketTestItem(t, v))
		if _, _, err := decodeMarketCatalog([]byte(invalidDoc)); err == nil {
			t.Fatalf("expected invalid category %q to fail validation", bad)
		}
	}
}
