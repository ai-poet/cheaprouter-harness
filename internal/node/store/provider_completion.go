package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/node/providers"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func metadataCatalogProvider(endpoint string, authentication protocol.Authentication) string {
	return providers.ChannelCatalogNamespace(endpoint, authentication)
}

func fillProviderMetadata(ctx context.Context, db *sql.Conn, provider *protocol.ConversationProvider) error {
	channel := &protocol.ConversationCatalogChannel{Endpoint: provider.Endpoint, Authentication: provider.Authentication}
	namespace := metadataCatalogProvider(channel.Endpoint, channel.Authentication)
	for i := range provider.Models {
		entry := provider.Models[i]
		var reference *protocol.ConversationCatalogModel
		query := protocol.ConversationCatalogQuery{Channel: channel, IDs: []string{entry.ID}, Limit: 1}
		page, err := readProviderCatalog(ctx, db, query)
		if err != nil {
			return err
		}
		exactChannel := namespace != "" && len(page.Models) > 0 && page.Models[0].Inputs != nil
		if len(page.Models) > 0 {
			reference = &page.Models[0]
		}
		if needsCatalogVision(entry) && !exactChannel {
			vision, err := catalogVision(ctx, db, page.Revision == 0, namespace, entry.ID)
			if err != nil {
				return err
			}
			if reference == nil {
				reference = &protocol.ConversationCatalogModel{ID: entry.ID}
			}
			reference.Inputs = []string{"text"}
			if vision == nil || *vision {
				reference.Inputs = append(reference.Inputs, "image")
			}
		}
		completed := providers.CompleteChannelModel(*provider, entry, reference)
		if !exactChannel && !entry.CustomCapabilities && (entry.Capabilities == nil || entry.Capabilities.Inputs == nil) {
			completed.Inputs = nil
		}
		provider.Models[i] = completed
	}
	return nil
}

var catalogReleaseSuffix = regexp.MustCompile(`-(?:20[0-9]{2}-[0-9]{2}-[0-9]{2}|[0-9]{8}|[0-9]{6}|[0-9]{4})$`)

func catalogFamily(id string) string {
	return catalogReleaseSuffix.ReplaceAllString(strings.ToLower(id), "")
}

func catalogIdentity(entry providers.CatalogEntry) string {
	var identity struct {
		Canonical string `json:"canonical_model_id"`
	}
	_ = json.Unmarshal(entry.Body, &identity)
	return strings.ToLower(identity.Canonical)
}

func agreedCatalogVision(entries []providers.CatalogEntry) (*bool, error) {
	var resolved *bool
	for _, entry := range entries {
		reference, err := providers.CatalogModel(entry.Body)
		if err != nil {
			return nil, err
		}
		if len(reference.Inputs) == 0 {
			continue
		}
		image := slices.Contains(reference.Inputs, "image")
		if resolved != nil && *resolved != image {
			return nil, nil
		}
		resolved = &image
	}
	return resolved, nil
}

// catalogVision keeps a channel's own declaration ahead of identity
// fallbacks. Unknown or conflicting metadata is not a denial.
func catalogVision(ctx context.Context, db *sql.Conn, bundled bool, namespace, id string) (*bool, error) {
	if namespace != "" {
		entries, err := providerCatalogEntries(ctx, db, protocol.ConversationCatalogQuery{Provider: &namespace, IDs: []string{id}}, bundled)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			return agreedCatalogVision(entries)
		}
		return catalogChannelAliasVision(ctx, db, bundled, namespace, id)
	}

	var entries []providers.CatalogEntry
	for _, candidate := range slices.Compact([]string{id, strings.ToLower(id), catalogFamily(id)}) {
		var err error
		entries, err = providerCatalogEntries(ctx, db, protocol.ConversationCatalogQuery{IDs: []string{candidate}}, bundled)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			break
		}
	}
	origin := ""
	for _, entry := range entries {
		identity := catalogIdentity(entry)
		if identity == "" {
			continue
		}
		switch {
		case origin == "":
			origin = identity
		case catalogFamily(origin) != catalogFamily(identity):
			return nil, nil
		case origin != identity:
			origin = catalogFamily(origin)
		}
	}
	if origin == "" {
		return agreedCatalogVision(entries)
	}
	namespace, id, ok := strings.Cut(origin, "/")
	if !ok || !boundedCatalogID(namespace, 128) || !boundedCatalogID(id, 256) {
		return nil, nil
	}
	return catalogVision(ctx, db, bundled, namespace, id)
}

func catalogChannelAliasVision(ctx context.Context, db *sql.Conn, bundled bool, namespace, id string) (*bool, error) {
	entries, err := providerCatalogEntries(ctx, db, protocol.ConversationCatalogQuery{Provider: &namespace}, bundled)
	if err != nil {
		return nil, err
	}
	id = strings.TrimPrefix(strings.ToLower(id), namespace+"/")
	origin := namespace + "/" + id
	family, originFamily := catalogFamily(id), catalogFamily(origin)
	var matches [3][]providers.CatalogEntry
	for _, entry := range entries {
		switch identity := catalogIdentity(entry); {
		case strings.EqualFold(entry.ID, id):
			matches[0] = append(matches[0], entry)
		case identity == origin:
			matches[1] = append(matches[1], entry)
		case catalogFamily(identity) == originFamily, catalogFamily(entry.ID) == family:
			matches[2] = append(matches[2], entry)
		}
	}
	for _, group := range matches {
		if len(group) > 0 {
			return agreedCatalogVision(group)
		}
	}
	return nil, nil
}

func needsCatalogVision(entry protocol.ConversationModel) bool {
	return !entry.CustomCapabilities && (entry.Capabilities == nil || (entry.Capabilities.Vision == nil && entry.Capabilities.Inputs == nil))
}

// fillProviderVision resolves legacy automatic flags on the caller's copy,
// without changing saved revisions. A model ID limits work to one binding.
func fillProviderVision(ctx context.Context, db *sql.Conn, provider *protocol.ConversationProvider, modelID string) error {
	var namespace string
	var bundled, loaded bool
	loadCatalog := func() error {
		if loaded {
			return nil
		}
		status, err := ReadProviderCatalogStatus(ctx, db)
		if err != nil {
			return err
		}
		namespace, bundled, loaded = metadataCatalogProvider(provider.Endpoint, provider.Authentication), status.Bundled, true
		return nil
	}
	for i := range provider.Models {
		entry := &provider.Models[i]
		if modelID != "" && entry.ID != modelID {
			continue
		}
		fillOutputs := modelID == "" && len(entry.Outputs) == 0 && (entry.Capabilities == nil || entry.Capabilities.Outputs == nil)
		if fillOutputs {
			if err := loadCatalog(); err != nil {
				return err
			}
			if namespace != "" {
				entries, err := providerCatalogEntries(ctx, db, protocol.ConversationCatalogQuery{Provider: &namespace, IDs: []string{entry.ID}}, bundled)
				if err != nil {
					return err
				}
				if len(entries) > 0 {
					reference, err := providers.CatalogModel(entries[0].Body)
					if err != nil {
						return err
					}
					if reference.ID == entry.ID {
						entry.Outputs = providers.CatalogOutputs(reference.Outputs)
					}
				}
			}
		}
		if entry.CustomCapabilities {
			continue
		}
		if entry.Inputs != nil {
			entry.Vision = entry.AcceptsInput("image")
			continue
		}
		if entry.Capabilities != nil && entry.Capabilities.Vision != nil {
			entry.Vision = *entry.Capabilities.Vision
			continue
		}
		if entry.Capabilities != nil && entry.Capabilities.Inputs != nil {
			entry.Vision = slices.Contains(entry.Capabilities.Inputs, "image")
			continue
		}
		if err := loadCatalog(); err != nil {
			return err
		}
		vision, err := catalogVision(ctx, db, bundled, namespace, entry.ID)
		if err != nil {
			return err
		}
		entry.Vision = vision == nil || *vision
	}
	return nil
}

func captureTurnProvider(ctx context.Context, db *sql.Conn, provider protocol.ConversationProvider, modelID string) (protocol.ConversationProvider, error) {
	captured, err := CaptureProvider(ctx, db, provider)
	if err == nil {
		err = fillProviderVision(ctx, db, &captured, modelID)
	}
	return captured, err
}

func refreshProviderMetadata(ctx context.Context, db *sql.Conn) ([]protocol.Event, error) {
	saved, err := providerConfigurations(ctx, db)
	if err != nil {
		return nil, err
	}
	events := []protocol.Event{}
	for _, stored := range saved {
		if !stored.Listed || stored.Provider == nil {
			continue
		}
		provider := *stored.Provider
		// Preserve an empty model list so a no-op refresh cannot invalidate a pending login.
		provider.Models = slices.Clone(provider.Models)
		if err := fillProviderMetadata(ctx, db, &provider); err != nil {
			return nil, err
		}
		if reflect.DeepEqual(provider, *stored.Provider) {
			continue
		}
		if err := providers.ValidateConfiguration(provider); err != nil {
			return nil, err
		}
		provider.Revision, err = nextRevision(provider.Revision)
		if err != nil {
			return nil, err
		}
		stored.Provider = &provider
		if err := saveProviderConfiguration(ctx, db, stored); err != nil {
			return nil, err
		}
		events = append(events, protocol.Event{Kind: "provider_changed", Data: provider})
	}
	return events, nil
}
