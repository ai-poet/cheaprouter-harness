package node

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ai-poet/cheaprouter-harness/internal/node/plugins"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/netproxy"
)

const (
	MarketSourceOfficial = "official"
	MarketSourceSkillhub = "skillhub"
	MarketSourceSkillsSh = "skills_sh"
)

// MarketSourceSpec defines one configurable market source for plugins, skills,
// or bots. Standard HTTP JSON catalogs only need CatalogURL (and optional
// Headers); heterogeneous external registries can provide a typed callback.
type MarketSourceSpec struct {
	Descriptor    protocol.MarketSourceDescriptor
	CatalogURL    string
	RawURL        string
	Headers       func(ctx context.Context) (http.Header, error)
	SearchPlugins func(ctx context.Context, query string, page uint32, force bool) (protocol.PluginCatalogPage, error)
	SearchSkills  func(ctx context.Context, query string, page uint32, force bool) (protocol.PluginSkillcatalogPage, error)
	ReadBots      func(ctx context.Context, force bool) (protocol.BotCatalogListing, error)
}

// MarketSourceRegistry holds configured market sources for a Node.
type MarketSourceRegistry struct {
	mu      sync.RWMutex
	sources map[protocol.MarketKind][]MarketSourceSpec
}

// NewMarketSourceRegistry creates an empty MarketSourceRegistry.
func NewMarketSourceRegistry() *MarketSourceRegistry {
	return &MarketSourceRegistry{
		sources: make(map[protocol.MarketKind][]MarketSourceSpec),
	}
}

// Register adds or updates a market source by (Kind, ID).
func (r *MarketSourceRegistry) Register(spec MarketSourceSpec) {
	id := strings.TrimSpace(spec.Descriptor.ID)
	kind := spec.Descriptor.Kind
	if id == "" || !kind.Valid() {
		return
	}
	spec.Descriptor.ID = id
	if strings.TrimSpace(spec.Descriptor.Label) == "" {
		spec.Descriptor.Label = id
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.sources[kind]
	for i := range list {
		if list[i].Descriptor.ID == id {
			list[i] = spec
			r.sources[kind] = sortMarketSources(list)
			return
		}
	}
	r.sources[kind] = sortMarketSources(append(list, spec))
}

// Replace replaces all sources for kind with specs.
func (r *MarketSourceRegistry) Replace(kind protocol.MarketKind, specs ...MarketSourceSpec) {
	if !kind.Valid() {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	next := make([]MarketSourceSpec, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for _, spec := range specs {
		id := strings.TrimSpace(spec.Descriptor.ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		spec.Descriptor.ID = id
		spec.Descriptor.Kind = kind
		if strings.TrimSpace(spec.Descriptor.Label) == "" {
			spec.Descriptor.Label = id
		}
		next = append(next, spec)
	}
	r.sources[kind] = sortMarketSources(next)
}

// Remove removes a source by (Kind, ID).
func (r *MarketSourceRegistry) Remove(kind protocol.MarketKind, id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sources[kind] = slices.DeleteFunc(r.sources[kind], func(s MarketSourceSpec) bool {
		return s.Descriptor.ID == id
	})
}

// Get returns a copy of the source registered for (Kind, ID).
func (r *MarketSourceRegistry) Get(kind protocol.MarketKind, id string) (MarketSourceSpec, bool) {
	id = strings.TrimSpace(id)
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, spec := range r.sources[kind] {
		if spec.Descriptor.ID == id {
			return spec, true
		}
	}
	return MarketSourceSpec{}, false
}

// List returns all registered sources for kind in priority order.
func (r *MarketSourceRegistry) List(kind protocol.MarketKind) []MarketSourceSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return slices.Clone(r.sources[kind])
}

// All returns all registered source descriptors across all kinds.
func (r *MarketSourceRegistry) All() []protocol.MarketSourceDescriptor {
	r.mu.RLock()
	defer r.mu.RUnlock()
	kinds := []protocol.MarketKind{
		protocol.MarketKindPlugins,
		protocol.MarketKindSkills,
		protocol.MarketKindThemes,
		protocol.MarketKindBots,
	}
	var out []protocol.MarketSourceDescriptor
	for _, kind := range kinds {
		for _, spec := range r.sources[kind] {
			out = append(out, spec.Descriptor)
		}
	}
	return out
}

func sortMarketSources(list []MarketSourceSpec) []MarketSourceSpec {
	slices.SortStableFunc(list, func(a, b MarketSourceSpec) int {
		if c := cmp.Compare(a.Descriptor.Priority, b.Descriptor.Priority); c != 0 {
			return c
		}
		return cmp.Compare(a.Descriptor.ID, b.Descriptor.ID)
	})
	return list
}

func (node *Node) marketSourceRegistry() *MarketSourceRegistry {
	node.marketSourcesOnce.Do(func() {
		reg := NewMarketSourceRegistry()
		// Default built-in plugin source: Official.
		reg.Register(MarketSourceSpec{
			Descriptor: protocol.MarketSourceDescriptor{
				ID:    MarketSourceOfficial,
				Kind:  protocol.MarketKindPlugins,
				Label: "Official",
				LabelLocales: map[string]string{
					"zh-CN": "官方",
					"zh-TW": "官方",
				},
				DefaultLocales: []string{"*"},
				Priority:       10,
				BuiltIn:        true,
				Origin:         "official",
			},
			CatalogURL: plugins.OfficialCatalogURL,
		})
		// Default built-in skill sources: Chinese defaults to SkillHub, other locales default to skills.sh.
		reg.Register(MarketSourceSpec{
			Descriptor: protocol.MarketSourceDescriptor{
				ID:             MarketSourceSkillhub,
				Kind:           protocol.MarketKindSkills,
				Label:          "SkillHub",
				DefaultLocales: []string{"zh"},
				Priority:       10,
				BuiltIn:        true,
				Origin:         "official",
			},
		})
		reg.Register(MarketSourceSpec{
			Descriptor: protocol.MarketSourceDescriptor{
				ID:             MarketSourceSkillsSh,
				Kind:           protocol.MarketKindSkills,
				Label:          "skills.sh",
				DefaultLocales: []string{"*"},
				Priority:       20,
				BuiltIn:        true,
				Origin:         "official",
			},
		})
		// Default built-in bots source: Official.
		botsCatalogURL := strings.TrimSpace(os.Getenv(botMarketURL))
		if node.botMarket != nil {
			botsCatalogURL = node.botMarket.url
		}
		reg.Register(MarketSourceSpec{
			Descriptor: protocol.MarketSourceDescriptor{
				ID:    MarketSourceOfficial,
				Kind:  protocol.MarketKindBots,
				Label: "Official",
				LabelLocales: map[string]string{
					"zh-CN": "官方",
					"zh-TW": "官方",
				},
				DefaultLocales: []string{"*"},
				Priority:       10,
				BuiltIn:        true,
				Origin:         "official",
			},
			CatalogURL: botsCatalogURL,
		})
		if node.configureMarketSources != nil {
			node.configureMarketSources(reg)
		}
		node.marketSources = reg
	})
	return node.marketSources
}

func (node *Node) pluginDeclaredMarketSources(ctx context.Context) []MarketSourceSpec {
	if node.profile == nil || node.profile.Store.Node == nil {
		return nil
	}
	var specs []MarketSourceSpec
	err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
		specs = pluginDeclaredMarketSourcesDB(ctx, db)
		return nil
	})
	if err != nil {
		return nil
	}
	return specs
}

func pluginDeclaredMarketSourcesDB(ctx context.Context, db *sql.Conn) []MarketSourceSpec {
	infos, err := store.ReadPluginInfos(ctx, db)
	if err != nil {
		return nil
	}
	var out []MarketSourceSpec
	for _, info := range infos {
		if !info.Summary.Enabled || info.Extension == nil || len(info.Extension.MarketSources) == 0 {
			continue
		}
		for _, decl := range info.Extension.MarketSources {
			id := strings.TrimSpace(decl.ID)
			catalogURL := strings.TrimSpace(decl.CatalogURL)
			u, err := url.Parse(catalogURL)
			if !decl.Kind.Valid() || id == "" || err != nil || u.Scheme != "https" || u.Hostname() == "" {
				continue
			}
			rawURL := strings.TrimSpace(decl.RawURL)
			if rawURL != "" {
				ru, rerr := url.Parse(rawURL)
				if rerr != nil || ru.Scheme != "https" || ru.Hostname() == "" {
					continue
				}
			}
			label := strings.TrimSpace(decl.Label)
			if label == "" {
				label = id
			}
			out = append(out, MarketSourceSpec{
				Descriptor: protocol.MarketSourceDescriptor{
					ID:             id,
					Kind:           decl.Kind,
					Label:          label,
					LabelLocales:   decl.LabelLocales,
					DefaultLocales: decl.DefaultLocales,
					Priority:       decl.Priority,
					BuiltIn:        false,
					Origin:         "plugin:" + info.Summary.Name,
				},
				CatalogURL: catalogURL,
				RawURL:     rawURL,
			})
		}
	}
	return out
}

func (node *Node) listMarketSources(ctx context.Context) protocol.MarketSources {
	reg := node.marketSourceRegistry()
	base := reg.All()
	seen := make(map[string]bool, len(base))
	for _, desc := range base {
		seen[string(desc.Kind)+":"+desc.ID] = true
	}
	for _, ps := range node.pluginDeclaredMarketSources(ctx) {
		key := string(ps.Descriptor.Kind) + ":" + ps.Descriptor.ID
		if !seen[key] {
			seen[key] = true
			base = append(base, ps.Descriptor)
		}
	}
	slices.SortStableFunc(base, func(a, b protocol.MarketSourceDescriptor) int {
		if c := cmp.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Priority, b.Priority); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return protocol.MarketSources{Sources: base}
}

func (node *Node) resolveMarketSource(ctx context.Context, kind protocol.MarketKind, id string) (MarketSourceSpec, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return MarketSourceSpec{}, false
	}
	if spec, ok := node.marketSourceRegistry().Get(kind, id); ok {
		return spec, true
	}
	for _, ps := range node.pluginDeclaredMarketSources(ctx) {
		if ps.Descriptor.Kind == kind && ps.Descriptor.ID == id {
			return ps, true
		}
	}
	return MarketSourceSpec{}, false
}

func (node *Node) resolveMarketSourceDB(ctx context.Context, db *sql.Conn, kind protocol.MarketKind, id string) (MarketSourceSpec, bool) {
	id = strings.TrimSpace(id)
	if id == "" {
		return MarketSourceSpec{}, false
	}
	if spec, ok := node.marketSourceRegistry().Get(kind, id); ok {
		return spec, true
	}
	for _, ps := range pluginDeclaredMarketSourcesDB(ctx, db) {
		if ps.Descriptor.Kind == kind && ps.Descriptor.ID == id {
			return ps, true
		}
	}
	return MarketSourceSpec{}, false
}

func (node *Node) isDefaultOfficialBotMarket(spec MarketSourceSpec) bool {
	if !spec.Descriptor.BuiltIn || spec.Descriptor.ID != MarketSourceOfficial || spec.ReadBots != nil {
		return false
	}
	if spec.CatalogURL == "" {
		return node.botMarket == nil
	}
	return node.botMarket != nil && spec.CatalogURL == node.botMarket.url
}

func (node *Node) customBotMarket(spec MarketSourceSpec) *botMarket {
	target := strings.TrimSpace(spec.CatalogURL)
	if target == "" {
		return nil
	}
	key := spec.Descriptor.ID + "\x00" + target + "\x00" + spec.Descriptor.Origin
	node.customBotMarketsMu.Lock()
	defer node.customBotMarketsMu.Unlock()
	if node.customBotMarkets == nil {
		node.customBotMarkets = make(map[string]*botMarket)
	}
	if existing, ok := node.customBotMarkets[key]; ok {
		return existing
	}
	created := &botMarket{
		url:             target,
		source:          botMarketDigest([]byte(target)),
		includeBuiltins: spec.Descriptor.BuiltIn,
		now:             time.Now,
		refresh:         make(chan struct{}, 1),
	}
	node.customBotMarkets[key] = created
	return created
}

func (node *Node) searchPluginCatalog(ctx context.Context, input *protocol.CommandSearchPluginCatalogPayload) (protocol.PluginCatalogPage, error) {
	sourceID := strings.TrimSpace(input.SourceID)
	if sourceID != "" {
		spec, ok := node.resolveMarketSource(ctx, protocol.MarketKindPlugins, sourceID)
		if !ok {
			return protocol.PluginCatalogPage{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "plugin market source is not registered"}
		}
		if spec.SearchPlugins != nil {
			return spec.SearchPlugins(ctx, input.Query, input.Page, input.Force)
		}
		if spec.Descriptor.BuiltIn && spec.Descriptor.ID == MarketSourceOfficial {
			return node.plugins.manager.Catalog(ctx, protocol.PluginCatalogSourceOfficial, input.Query, input.Page, input.Force)
		}
		if spec.CatalogURL != "" {
			return fetchCustomPluginCatalog(ctx, spec, input.Query, input.Page)
		}
		return protocol.PluginCatalogPage{}, &protocol.Fault{Code: protocol.ErrorCodeNotConfigured, Message: "plugin market source has no provider configured"}
	}
	return node.plugins.manager.Catalog(ctx, input.Source, input.Query, input.Page, input.Force)
}

func (node *Node) searchSkillCatalog(ctx context.Context, input *protocol.CommandSearchSkillCatalogPayload) (protocol.PluginSkillcatalogPage, error) {
	sourceID := strings.TrimSpace(input.SourceID)
	if sourceID != "" {
		spec, ok := node.resolveMarketSource(ctx, protocol.MarketKindSkills, sourceID)
		if !ok {
			return protocol.PluginSkillcatalogPage{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "skill market source is not registered"}
		}
		if spec.SearchSkills != nil {
			return spec.SearchSkills(ctx, input.Query, input.Page, input.Force)
		}
		if spec.Descriptor.BuiltIn {
			switch spec.Descriptor.ID {
			case MarketSourceSkillhub:
				return node.plugins.manager.SkillCatalog(ctx, protocol.PluginSkillcatalogSourceSkillhub, input.Query, input.Page, input.Force)
			case MarketSourceSkillsSh:
				return node.plugins.manager.SkillCatalog(ctx, protocol.PluginSkillcatalogSourceSkillsSh, input.Query, input.Page, input.Force)
			case MarketSourceOfficial:
				return node.plugins.manager.SkillCatalog(ctx, protocol.PluginSkillcatalogSourceOfficial, input.Query, input.Page, input.Force)
			}
		}
		if spec.CatalogURL != "" {
			return fetchCustomSkillCatalog(ctx, spec, input.Query, input.Page)
		}
		return protocol.PluginSkillcatalogPage{}, &protocol.Fault{Code: protocol.ErrorCodeNotConfigured, Message: "skill market source has no provider configured"}
	}
	return node.plugins.manager.SkillCatalog(ctx, input.Source, input.Query, input.Page, input.Force)
}

func (node *Node) readBotCatalog(ctx context.Context, input *protocol.ReadBotCatalog) (protocol.BotCatalogListing, error) {
	sourceID := strings.TrimSpace(input.SourceID)
	if sourceID != "" {
		spec, ok := node.resolveMarketSource(ctx, protocol.MarketKindBots, sourceID)
		if !ok {
			return protocol.BotCatalogListing{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "bot market source is not registered"}
		}
		if spec.ReadBots != nil {
			return spec.ReadBots(ctx, input.Revalidate)
		}
		if node.isDefaultOfficialBotMarket(spec) {
			return node.botMarket.listing(ctx, input.Revalidate), ctx.Err()
		}
		if spec.CatalogURL != "" {
			return node.fetchCustomBotCatalog(ctx, spec)
		}
		return protocol.BotCatalogListing{}, &protocol.Fault{Code: protocol.ErrorCodeNotConfigured, Message: "bot market source has no provider configured"}
	}
	return node.botMarket.listing(ctx, input.Revalidate), ctx.Err()
}

func (node *Node) fetchCustomBotCatalog(ctx context.Context, spec MarketSourceSpec) (protocol.BotCatalogListing, error) {
	body, err := fetchMarketBody(ctx, spec, maxBotMarketBytes)
	if err != nil {
		return protocol.BotCatalogListing{}, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: err.Error()}
	}
	bots, err := decodeMarketBots(body)
	if err != nil {
		return protocol.BotCatalogListing{}, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: err.Error()}
	}
	market := node.customBotMarket(spec)
	if market != nil {
		market.available.Store(&remoteMarketBots{bots: bots})
	}
	var listing protocol.BotCatalogListing
	if spec.Descriptor.BuiltIn {
		for _, bot := range builtinMarketBots {
			listing.Bots = append(listing.Bots, bot.entry)
		}
	}
	for _, bot := range bots {
		listing.Bots = append(listing.Bots, bot.entry)
	}
	return listing, nil
}

var (
	marketHTTPClientOnce       sync.Once
	marketHTTPTransport        *http.Transport
	marketHTTPClient           *http.Client
	pluginMarketHTTPClientOnce sync.Once
	pluginMarketHTTPTransport  *http.Transport
	pluginMarketHTTPClient     *http.Client
)

type marketReqPolicyKey struct{}

type marketReqPolicy struct {
	proxyAddr     string
	denyPrivate   bool
	customHeaders bool
	transport     *http.Transport
}

func isDeniedMarketAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	return ip.Is4() && ip.As4()[0] == 0
}

func isDeniedPluginMarketAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return isDeniedMarketAddr(ip) || ip.IsPrivate()
}

func validateMarketTargetHost(ctx context.Context, host string) ([]netip.Addr, error) {
	trimmed := strings.Trim(host, "[]")
	if ip, err := netip.ParseAddr(trimmed); err == nil {
		if isDeniedMarketAddr(ip) {
			return nil, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "market source destination address is not permitted"}
		}
		return []netip.Addr{ip.Unmap()}, nil
	}
	lower := strings.ToLower(trimmed)
	if lower == "localhost" || strings.HasSuffix(lower, ".localhost") {
		return nil, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "market source destination address is not permitted"}
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", trimmed)
	if err != nil || len(addrs) == 0 {
		return nil, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: "market source hostname could not be resolved"}
	}
	for _, addr := range addrs {
		if isDeniedMarketAddr(addr) {
			return nil, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "market source destination address is not permitted"}
		}
	}
	return addrs, nil
}

func validatePluginMarketHost(ctx context.Context, host string) ([]netip.Addr, error) {
	addrs, err := validateMarketTargetHost(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if isDeniedPluginMarketAddr(addr) {
			return nil, &protocol.Fault{Code: protocol.ErrorCodePermissionDenied, Message: "plugin market source destination address is not permitted"}
		}
	}
	return addrs, nil
}

func validateMarketHost(ctx context.Context, host string, denyPrivate bool) ([]netip.Addr, error) {
	if denyPrivate {
		return validatePluginMarketHost(ctx, host)
	}
	return validateMarketTargetHost(ctx, host)
}

func normalizedProxyAddr(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := u.Hostname()
	if host == "" {
		return ""
	}
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "https":
			port = "443"
		case "socks5", "socks5h":
			port = "1080"
		default:
			port = "80"
		}
	}
	return net.JoinHostPort(host, port)
}

func newMarketHTTPTransport(denyPrivate bool) *http.Transport {
	base := netproxy.Transport().Clone()
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	baseDial := base.DialContext
	if baseDial == nil {
		baseDial = dialer.DialContext
	}
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if policy, ok := ctx.Value(marketReqPolicyKey{}).(marketReqPolicy); ok &&
			policy.proxyAddr != "" && strings.EqualFold(addr, policy.proxyAddr) {
			return baseDial(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "invalid market source destination"}
		}
		addrs, err := validateMarketHost(ctx, host, denyPrivate)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, ip := range addrs {
			conn, dialErr := baseDial(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: "market source dial failed"}
	}
	return base
}

func marketCheckRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("too many redirects")
	}
	policy, _ := req.Context().Value(marketReqPolicyKey{}).(marketReqPolicy)
	if len(via) > 0 {
		if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return fmt.Errorf("refusing redirect downgrade from https to %s", req.URL.Scheme)
		}
		if policy.customHeaders && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
			return fmt.Errorf("refusing cross-origin redirect with custom market headers")
		}
	}
	if policy.transport != nil && policy.transport.Proxy != nil {
		nextProxy, err := policy.transport.Proxy(req)
		if err != nil {
			return err
		}
		if nextProxy != nil {
			if _, err := validateMarketHost(req.Context(), req.URL.Hostname(), policy.denyPrivate); err != nil {
				return err
			}
			if policy.proxyAddr == "" || !strings.EqualFold(normalizedProxyAddr(nextProxy), policy.proxyAddr) {
				return fmt.Errorf("refusing market source redirect across proxy boundaries")
			}
		} else if policy.proxyAddr != "" {
			return fmt.Errorf("refusing market source redirect across proxy boundaries")
		}
	}
	return nil
}

func sharedMarketHTTPClient() (*http.Client, *http.Transport) {
	marketHTTPClientOnce.Do(func() {
		marketHTTPTransport = newMarketHTTPTransport(false)
		marketHTTPClient = &http.Client{
			Transport:     marketHTTPTransport,
			Timeout:       15 * time.Second,
			CheckRedirect: marketCheckRedirect,
		}
	})
	return marketHTTPClient, marketHTTPTransport
}

func pluginSharedMarketHTTPClient() (*http.Client, *http.Transport) {
	pluginMarketHTTPClientOnce.Do(func() {
		pluginMarketHTTPTransport = newMarketHTTPTransport(true)
		pluginMarketHTTPClient = &http.Client{
			Transport:     pluginMarketHTTPTransport,
			Timeout:       15 * time.Second,
			CheckRedirect: marketCheckRedirect,
		}
	})
	return pluginMarketHTTPClient, pluginMarketHTTPTransport
}

func fetchMarketBody(ctx context.Context, spec MarketSourceSpec, maxBytes int64) ([]byte, error) {
	denyPrivate := strings.HasPrefix(spec.Descriptor.Origin, "plugin:")
	client, tr := sharedMarketHTTPClient()
	if denyPrivate {
		client, tr = pluginSharedMarketHTTPClient()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, spec.CatalogURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if spec.Headers != nil {
		hdrs, err := spec.Headers(ctx)
		if err != nil {
			return nil, err
		}
		for k, vals := range hdrs {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
	}
	policy := marketReqPolicy{
		denyPrivate:   denyPrivate,
		customHeaders: spec.Headers != nil,
		transport:     tr,
	}
	if tr != nil && tr.Proxy != nil {
		proxyURL, err := tr.Proxy(req)
		if err != nil {
			return nil, err
		}
		if proxyURL != nil {
			if _, err := validateMarketHost(ctx, req.URL.Hostname(), denyPrivate); err != nil {
				return nil, err
			}
			policy.proxyAddr = normalizedProxyAddr(proxyURL)
		}
	}
	req = req.WithContext(context.WithValue(ctx, marketReqPolicyKey{}, policy))
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("market source returned HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > maxBytes {
		return nil, fmt.Errorf("market source response exceeds %d bytes", maxBytes)
	}
	return body, nil
}

func fetchMarketJSON(ctx context.Context, spec MarketSourceSpec, target any) error {
	const maxCatalogBytes = 4 << 20
	body, err := fetchMarketBody(ctx, spec, maxCatalogBytes)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, target)
}

func fetchCustomPluginCatalog(ctx context.Context, spec MarketSourceSpec, query string, page uint32) (protocol.PluginCatalogPage, error) {
	if page > 1 {
		return protocol.PluginCatalogPage{Page: page, Pages: 1, Entries: []protocol.PluginCatalogEntry{}}, nil
	}
	var raw struct {
		Plugins []protocol.PluginCatalogEntry `json:"plugins"`
	}
	if err := fetchMarketJSON(ctx, spec, &raw); err != nil {
		return protocol.PluginCatalogPage{}, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: err.Error()}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	filtered := make([]protocol.PluginCatalogEntry, 0, len(raw.Plugins))
	for _, item := range raw.Plugins {
		if q != "" {
			desc := ""
			if item.Description != nil {
				desc = *item.Description
			}
			hay := strings.ToLower(item.ID + " " + item.Name + " " + desc)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	return protocol.PluginCatalogPage{
		Page:    max(page, 1),
		Pages:   1,
		Entries: filtered,
	}, nil
}

func fetchCustomSkillCatalog(ctx context.Context, spec MarketSourceSpec, query string, page uint32) (protocol.PluginSkillcatalogPage, error) {
	if page > 1 {
		zero := uint64(0)
		return protocol.PluginSkillcatalogPage{
			Page:       page,
			Total:      &zero,
			QueryScope: protocol.PluginSkillcatalogQueryScopeCatalog,
			Entries:    []protocol.PluginSkillcatalogEntry{},
		}, nil
	}
	var raw struct {
		Skills []protocol.PluginSkillcatalogEntry `json:"skills"`
	}
	if err := fetchMarketJSON(ctx, spec, &raw); err != nil {
		return protocol.PluginSkillcatalogPage{}, &protocol.Fault{Code: protocol.ErrorCodeUnavailable, Message: err.Error()}
	}
	q := strings.ToLower(strings.TrimSpace(query))
	filtered := make([]protocol.PluginSkillcatalogEntry, 0, len(raw.Skills))
	for _, item := range raw.Skills {
		if q != "" {
			desc := ""
			if item.Description != nil {
				desc = *item.Description
			}
			hay := strings.ToLower(item.ID + " " + item.Name + " " + desc)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		filtered = append(filtered, item)
	}
	total := uint64(len(filtered))
	return protocol.PluginSkillcatalogPage{
		Page:       max(page, 1),
		Total:      &total,
		QueryScope: protocol.PluginSkillcatalogQueryScopeCatalog,
		Entries:    filtered,
	}, nil
}
