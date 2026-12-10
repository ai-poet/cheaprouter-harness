package node

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/Masterminds/semver/v3"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/netproxy"
)

const (
	botMarketURL          = "SAILRY_BOTS_CATALOG_URL"
	botMarketTTL          = 15 * time.Minute
	botMarketFailureTTL   = 30 * time.Second
	maxBotMarketBytes     = 1 << 20
	maxBotMarketTemplates = 128
)

type botMarketTemplate struct {
	ID               string               `json:"id"`
	Version          string               `json:"version"`
	Name             string               `json:"name"`
	Description      string               `json:"description"`
	Avatar           string               `json:"avatar"`
	Instructions     string               `json:"instructions"`
	ReadOnly         bool                 `json:"read_only,omitempty"`
	MaxTurns         *uint32              `json:"max_turns,omitempty"`
	RecommendedModel string               `json:"recommended_model,omitempty"`
	Skills           []protocol.RoleSkill `json:"skills,omitempty"`
}

type botMarketItem struct {
	Digest   string         `json:"digest"`
	Template jsontext.Value `json:"template"`
}

type botMarketDocument struct {
	SchemaVersion int             `json:"schema_version"`
	Bots          []botMarketItem `json:"bots"`
}

type marketBot struct {
	entry  protocol.BotCatalogEntry
	draft  protocol.RoleProfile
	skills []protocol.RoleSkill
}

var builtinMarketBots = makeBuiltinMarketBots()

func makeBuiltinMarketBots() []marketBot {
	var bots []marketBot
	for _, draft := range protocol.BotTemplates() {
		template := botMarketTemplate{
			ID: draft.Key, Version: "1.0.0", Name: draft.Name, Description: draft.Description,
			Instructions: draft.Instructions, Avatar: draft.Appearance.Icon, ReadOnly: draft.ReadOnly, MaxTurns: draft.MaxTurns,
			RecommendedModel: "claude-haiku-4-5",
		}
		if draft.Key == "research" {
			template.Skills = []protocol.RoleSkill{{
				ID: "source-check", Name: "Source check", Description: "Check dates, provenance, and conflicts in public evidence",
				Content: "For each significant finding, identify its primary source and publication date. Distinguish independent confirmation from repeated reporting, and record unresolved contradictions.",
			}}
		}
		body, err := json.Marshal(template)
		if err != nil {
			panic(err)
		}
		skills, err := store.ValidateMarketBot(draft, template.Skills)
		if err != nil {
			panic(err)
		}
		bots = append(bots, marketBot{draft: draft, skills: skills, entry: template.summary(botMarketDigest(body), true, skills)})
	}
	return bots
}

func (v botMarketTemplate) summary(digest string, builtin bool, skills []protocol.RoleSkill) protocol.BotCatalogEntry {
	entry := protocol.BotCatalogEntry{
		ID: v.ID, Version: v.Version, Name: v.Name, Description: v.Description, Avatar: v.Avatar,
		Digest: digest, RecommendedModel: v.RecommendedModel, Builtin: builtin,
	}
	for _, skill := range skills {
		entry.Skills = append(entry.Skills, protocol.RoleSkillSummary{ID: skill.ID, Name: skill.Name, Description: skill.Description})
	}
	return entry
}

func botMarketDigest(body []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

func validMarketDigest(s string) bool {
	if len(s) != len("sha256:")+sha256.Size*2 || !strings.HasPrefix(s, "sha256:") || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s[len("sha256:"):])
	return err == nil
}

func marketLabel(s string, limit int) bool {
	return s != "" && len(s) <= limit && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
}

func decodeMarketBots(body []byte) ([]marketBot, error) {
	var doc botMarketDocument
	if err := jsonv2.Unmarshal(body, &doc, jsonv2.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if doc.SchemaVersion != 1 || doc.Bots == nil || len(doc.Bots) > maxBotMarketTemplates {
		return nil, errors.New("unsupported market bot catalog schema or size")
	}
	seen := make(map[string]bool, len(doc.Bots)+len(builtinMarketBots))
	for _, item := range builtinMarketBots {
		seen[item.entry.ID] = true
	}
	bots := make([]marketBot, 0, len(doc.Bots))
	for _, item := range doc.Bots {
		if item.Digest != botMarketDigest(item.Template) {
			return nil, errors.New("market bot template digest does not match")
		}
		var v botMarketTemplate
		if err := jsonv2.Unmarshal(item.Template, &v, jsonv2.RejectUnknownMembers(true)); err != nil {
			return nil, err
		}
		// ValidateRole additionally checks the ID's syntax as a personal role key.
		if seen[v.ID] || len(v.ID) > 63 || len(v.Version) > 64 ||
			!marketLabel(v.Name, 128) || !marketLabel(v.Description, 512) || !protocol.ValidBotAvatar(v.Avatar) ||
			strings.TrimSpace(v.Instructions) == "" || len(v.Instructions) > 64<<10 ||
			v.RecommendedModel != "" && !marketLabel(v.RecommendedModel, 256) {
			return nil, errors.New("invalid or duplicate market bot template")
		}
		if _, err := semver.StrictNewVersion(v.Version); err != nil {
			return nil, errors.New("invalid market bot template version")
		}
		draft := protocol.RoleProfile{
			Key: v.ID, Name: v.Name, Description: v.Description, Instructions: v.Instructions,
			Appearance: &protocol.ProjectsAppearance{Icon: v.Avatar, Color: "none"},
			ReadOnly:   v.ReadOnly, MaxTurns: v.MaxTurns,
		}
		skills, err := store.ValidateMarketBot(draft, v.Skills)
		if err != nil {
			return nil, err
		}
		seen[v.ID] = true
		bots = append(bots, marketBot{entry: v.summary(item.Digest, false, skills), draft: draft, skills: skills})
	}
	return bots, nil
}

type remoteMarketBots struct {
	etag string
	bots []marketBot
}

type botMarket struct {
	url, source, cachePath string
	includeBuiltins        bool
	client                 *http.Client
	now                    func() time.Time
	refresh                chan struct{}
	// Only the refresh owner accesses last and until. The install lane reads
	// an immutable published snapshot and never holds up other writes on HTTP.
	last      *remoteMarketBots
	until     time.Time
	available atomic.Pointer[remoteMarketBots]
}

func newBotMarket(profile, input string) *botMarket {
	target, err := url.Parse(strings.TrimSpace(input))
	if err != nil || target.Scheme != "https" || target.Hostname() == "" || target.User != nil || target.Fragment != "" {
		return nil
	}
	return &botMarket{
		url: target.String(), source: botMarketDigest([]byte(target.String())),
		includeBuiltins: true,
		cachePath:       filepath.Join(profile, "cache", "bots-catalog.json"),
		client: &http.Client{
			Transport: netproxy.Transport(), Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		now: time.Now, refresh: make(chan struct{}, 1),
	}
}

func (m *botMarket) listing(ctx context.Context, revalidate bool) protocol.BotCatalogListing {
	var out protocol.BotCatalogListing
	if m == nil || m.includeBuiltins {
		for _, bot := range builtinMarketBots {
			out.Bots = append(out.Bots, bot.entry)
		}
	}
	if m == nil {
		return out
	}
	select {
	case m.refresh <- struct{}{}:
		defer func() { <-m.refresh }()
	case <-ctx.Done():
		return out
	}
	// Opening a browser surface should check reachability even during a
	// success TTL. Once the source has failed, respect its quiet cooldown.
	if !m.now().Before(m.until) || revalidate && m.available.Load() != nil {
		m.refreshRemote(ctx)
	}
	if remote := m.available.Load(); remote != nil {
		for _, bot := range remote.bots {
			out.Bots = append(out.Bots, bot.entry)
		}
	}
	return out
}

func (m *botMarket) refreshRemote(ctx context.Context) {
	if m.last == nil {
		m.last = m.readCache()
	}
	next, body, err := m.fetch(ctx)
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		// Keep the last verified content, but do not offer remote Bots after
		// observing an unavailable or invalid source.
		m.available.Store(nil)
		m.until = m.now().Add(botMarketFailureTTL)
		return
	}
	m.last = next
	m.available.Store(next)
	m.until = m.now().Add(botMarketTTL)
	if body != nil {
		m.writeCache(body, next.etag)
	}
}

func (m *botMarket) fetch(ctx context.Context) (*remoteMarketBots, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.url, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if m.last != nil && m.last.etag != "" {
		req.Header.Set("If-None-Match", m.last.etag)
	}
	res, err := m.client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotModified && req.Header.Get("If-None-Match") != "" {
		return m.last, nil, nil
	}
	if res.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("bot market HTTP status %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBotMarketBytes+1))
	if err != nil || len(body) > maxBotMarketBytes {
		return nil, nil, errors.New("unreadable or oversized market bot catalog")
	}
	bots, err := decodeMarketBots(body)
	if err != nil {
		return nil, nil, err
	}
	return &remoteMarketBots{etag: res.Header.Get("ETag"), bots: bots}, body, nil
}

type botMarketCache struct {
	Source string `json:"source"`
	ETag   string `json:"etag"`
	Body   []byte `json:"body"` // Retain the original, digest-bound template bytes.
}

func (m *botMarket) readCache() *remoteMarketBots {
	file, err := os.Open(m.cachePath)
	if err != nil {
		return nil
	}
	defer file.Close()
	var cache botMarketCache
	body, err := io.ReadAll(io.LimitReader(file, 2*maxBotMarketBytes+1))
	if err != nil || len(body) > 2*maxBotMarketBytes || json.Unmarshal(body, &cache) != nil ||
		cache.Source != m.source || len(cache.Body) > maxBotMarketBytes {
		return nil
	}
	bots, err := decodeMarketBots(cache.Body)
	if err != nil {
		return nil
	}
	return &remoteMarketBots{etag: cache.ETag, bots: bots}
}

func (m *botMarket) writeCache(body []byte, etag string) {
	dir := filepath.Dir(m.cachePath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, ".bots-catalog-*")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(botMarketCache{Source: m.source, ETag: etag, Body: body})
	closeErr := f.Close()
	if writeErr == nil && closeErr == nil {
		_ = os.Rename(f.Name(), m.cachePath)
	}
}

func (m *botMarket) prepareInstall(input *protocol.InstallMarketBot) (*marketBot, error) {
	if input.BotID == "" || !validMarketDigest(input.Digest) || input.Team != nil && input.Team.ID == (protocol.TeamID{}) {
		return nil, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "market bot identity, digest or team is invalid"}
	}
	var lists [][]marketBot
	if m == nil || m.includeBuiltins {
		lists = append(lists, builtinMarketBots)
	}
	if m != nil {
		if current := m.available.Load(); current != nil {
			lists = append(lists, current.bots)
		}
	}
	for _, list := range lists {
		for _, bot := range list {
			if bot.entry.ID == input.BotID {
				if bot.entry.Digest != input.Digest {
					return nil, &protocol.Fault{Code: protocol.ErrorCodeConflict, Message: "market bot catalog changed; read the catalog again"}
				}
				return &bot, nil
			}
		}
	}
	return nil, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "market bot is not available"}
}

func (node *Node) installMarketBot(ctx context.Context, db *sql.Conn, input *protocol.InstallMarketBot) (protocol.Output, []protocol.Event, error) {
	market := node.botMarket
	if sourceID := strings.TrimSpace(input.SourceID); sourceID != "" {
		spec, ok := node.resolveMarketSourceDB(ctx, db, protocol.MarketKindBots, sourceID)
		if !ok {
			return protocol.Output{}, nil, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "bot market source is not registered"}
		}
		if !node.isDefaultOfficialBotMarket(spec) {
			market = node.customBotMarket(spec)
			if market == nil {
				return protocol.Output{}, nil, &protocol.Fault{Code: protocol.ErrorCodeNotConfigured, Message: "bot market source has no provider configured"}
			}
		}
	}
	bot, err := market.prepareInstall(input)
	if err != nil {
		return protocol.Output{}, nil, err
	}
	entry := bot.entry
	origin := protocol.RoleCatalogOrigin{ID: entry.ID, Version: entry.Version, Digest: entry.Digest}
	var templateKey string
	if entry.Builtin {
		templateKey = entry.ID
	}
	return store.InstallMarketBot(ctx, db, bot.draft, origin, templateKey, bot.skills, input.Team)
}
