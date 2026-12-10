package node

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/operations"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func sanitizeRoleSkillText(raw string, maxBytes int, fallback string) string {
	clean := func(s string) string {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, s)
		return strings.Join(strings.Fields(s), " ")
	}
	text := clean(raw)
	if text == "" {
		text = clean(fallback)
	}
	if text == "" {
		text = "skill"
	}
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	const ellipsis = "…"
	limit := maxBytes
	appendEllipsis := false
	if maxBytes >= len(ellipsis)+1 {
		limit = maxBytes - len(ellipsis)
		appendEllipsis = true
	}
	end := 0
	for i, r := range text {
		n := utf8.RuneLen(r)
		if i+n > limit {
			break
		}
		end = i + n
	}
	out := strings.TrimSpace(text[:end])
	if appendEllipsis && out != "" {
		return out + ellipsis
	}
	return out
}

func sanitizeRoleSkillID(candidates ...string) string {
	for _, raw := range candidates {
		lower := strings.ToLower(strings.TrimSpace(raw))
		if lower == "" {
			continue
		}
		var b strings.Builder
		prevDash := false
		for _, r := range lower {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
				prevDash = false
			} else if !prevDash && b.Len() > 0 {
				b.WriteByte('-')
				prevDash = true
			}
			if b.Len() >= 60 {
				break
			}
		}
		if id := strings.Trim(b.String(), "-"); id != "" {
			return id
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(candidates, "|")))
	return "bot-skill-" + hex.EncodeToString(sum[:4])
}

func (node *Node) prepareRoleSkillInstall(ctx context.Context, input *protocol.InstallRoleSkill) (protocol.RoleSkill, error) {
	if input == nil || input.Role == (protocol.RoleID{}) || input.ExpectedRevision == nil {
		return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "role id and expected revision are required"}
	}
	enabled := true
	// 1. Copy from an embedded built-in skill, an installed global skill, or a bundled plugin skill.
	if gid := strings.TrimSpace(input.GlobalSkillID); gid != "" {
		pkgName, skillName, hasColon := strings.Cut(gid, ":")
		if !hasColon || skillName == "" {
			skillName = pkgName
		}
		if !hasColon || pkgName == operations.BuiltinSkillOwner {
			doc, ok, err := operations.ReadBuiltinSkill(skillName)
			if err != nil {
				return protocol.RoleSkill{}, err
			}
			if ok {
				name := strings.TrimSpace(doc.Skill.Name)
				if name == "" {
					name = strings.TrimSpace(input.SkillName)
				}
				name = sanitizeRoleSkillText(name, 120, skillName)
				desc := sanitizeRoleSkillText(doc.Skill.Description, 480, name)
				return store.ValidateRoleSkill(protocol.RoleSkill{
					ID:          sanitizeRoleSkillID(skillName, name, gid),
					Name:        name,
					Description: desc,
					Content:     doc.Content,
					Origin:      protocol.RoleSkillOriginInstalled,
					Enabled:     &enabled,
					Source:      &protocol.RoleSkillSource{Kind: "bundled", Package: operations.BuiltinSkillOwner, SourceID: input.SourceID},
				})
			}
		}
		// Check installed plugin skills in Node DB.
		var info *protocol.PluginInfo
		err := node.profile.Store.Node.Read(ctx, func(db *sql.Conn) error {
			infos, readErr := store.ReadPluginInfos(ctx, db)
			if readErr != nil {
				return readErr
			}
			for i := range infos {
				if infos[i].Summary.Name == pkgName {
					cp := infos[i]
					info = &cp
					break
				}
			}
			return nil
		})
		if err != nil {
			return protocol.RoleSkill{}, err
		}
		if info != nil && (info.Skill != nil || slices.ContainsFunc(info.Skills, func(s protocol.PluginSkill) bool { return s.Name == skillName })) {
			doc, err := node.plugins.manager.ReadSkillDocument(ctx, protocol.PluginSkillsDocumentSource{
				Kind: "installed",
				Data: protocol.PluginSkillsDocumentSourceInstalledPayload{
					Package: protocol.PluginReference{Name: info.Summary.Name, Digest: info.Summary.Digest, SettingsRevision: info.Summary.SettingsRevision},
					Skill:   skillName,
				},
			})
			if err != nil {
				return protocol.RoleSkill{}, err
			}
			name := strings.TrimSpace(doc.Skill.Name)
			if name == "" {
				name = strings.TrimSpace(input.SkillName)
			}
			name = sanitizeRoleSkillText(name, 120, skillName)
			desc := sanitizeRoleSkillText(doc.Skill.Description, 480, name)
			return store.ValidateRoleSkill(protocol.RoleSkill{
				ID:          sanitizeRoleSkillID(skillName, name, gid),
				Name:        name,
				Description: desc,
				Content:     doc.Content,
				Origin:      protocol.RoleSkillOriginInstalled,
				Enabled:     &enabled,
				Source:      &protocol.RoleSkillSource{Kind: "global", Package: info.Summary.Name, SourceID: input.SourceID},
			})
		}
		// Fallback to bundled plugin skills when referenced by package:skill.
		if hasColon && pkgName != "" && skillName != "" {
			if doc, readErr := node.plugins.manager.ReadSkillDocument(ctx, protocol.PluginSkillsDocumentSource{
				Kind: "bundled",
				Data: protocol.PluginSkillsDocumentSourceBundledPayload{Package: pkgName, Skill: skillName},
			}); readErr == nil {
				name := strings.TrimSpace(doc.Skill.Name)
				if name == "" {
					name = strings.TrimSpace(input.SkillName)
				}
				name = sanitizeRoleSkillText(name, 120, skillName)
				desc := sanitizeRoleSkillText(doc.Skill.Description, 480, name)
				return store.ValidateRoleSkill(protocol.RoleSkill{
					ID:          sanitizeRoleSkillID(skillName, name, gid),
					Name:        name,
					Description: desc,
					Content:     doc.Content,
					Origin:      protocol.RoleSkillOriginInstalled,
					Enabled:     &enabled,
					Source:      &protocol.RoleSkillSource{Kind: "bundled", Package: pkgName, SourceID: input.SourceID},
				})
			}
		}
		return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "global skill not found"}
	}

	// 2. Install from a Skill Market source (git or registry).
	if input.Source == nil {
		return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "skill source or global skill id is required"}
	}
	skillName := strings.TrimSpace(input.SkillName)
	switch input.Source.Kind {
	case "git":
		src, ok := input.Source.Data.(*protocol.PluginSkillsSource)
		if !ok {
			if val, okVal := input.Source.Data.(protocol.PluginSkillsSource); okVal {
				src = &val
			}
		}
		if src == nil {
			return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "invalid git skill source"}
		}
		disc, err := node.plugins.manager.DiscoverRepositorySkills(ctx, *src)
		if err != nil {
			return protocol.RoleSkill{}, err
		}
		if len(disc.Skills) == 0 {
			return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "no skills found in repository"}
		}
		chosen := disc.Skills[0]
		if skillName != "" {
			found := false
			for _, candidate := range disc.Skills {
				if candidate.Skill.Name == skillName || candidate.Name == skillName {
					chosen = candidate
					found = true
					break
				}
			}
			if !found {
				return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeNotFound, Message: "requested skill not found in repository"}
			}
		}
		doc, err := node.plugins.manager.ReadSkillDocument(ctx, protocol.PluginSkillsDocumentSource{
			Kind: "git",
			Data: protocol.PluginSkillsDocumentSourceGitPayload{Source: disc.Source, Path: chosen.Path},
		})
		if err != nil {
			return protocol.RoleSkill{}, err
		}
		name := strings.TrimSpace(doc.Skill.Name)
		if name == "" {
			name = skillName
		}
		name = sanitizeRoleSkillText(name, 120, "skill")
		desc := sanitizeRoleSkillText(doc.Skill.Description, 480, name)
		gitRef := ""
		if src.GitRef != nil {
			gitRef = *src.GitRef
		}
		srcPath := chosen.Path
		if srcPath == "" && src.Path != nil {
			srcPath = *src.Path
		}
		return store.ValidateRoleSkill(protocol.RoleSkill{
			ID:          sanitizeRoleSkillID(chosen.Name, path.Base(chosen.Path), skillName, name),
			Name:        name,
			Description: desc,
			Content:     doc.Content,
			Origin:      protocol.RoleSkillOriginInstalled,
			Enabled:     &enabled,
			Source: &protocol.RoleSkillSource{
				Kind:       "git",
				SourceID:   input.SourceID,
				Repository: src.Repository,
				GitRef:     gitRef,
				Path:       srcPath,
			},
		})
	case "registry":
		src, ok := input.Source.Data.(*protocol.PluginSkillsRegistrySource)
		if !ok {
			if val, okVal := input.Source.Data.(protocol.PluginSkillsRegistrySource); okVal {
				src = &val
			}
		}
		if src == nil {
			return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "invalid registry skill source"}
		}
		disc, err := node.plugins.manager.DiscoverRegistry(ctx, *src)
		if err != nil {
			return protocol.RoleSkill{}, err
		}
		doc, err := node.plugins.manager.ReadSkillDocument(ctx, protocol.PluginSkillsDocumentSource{
			Kind: "registry",
			Data: disc.Source,
		})
		if err != nil {
			return protocol.RoleSkill{}, err
		}
		name := strings.TrimSpace(doc.Skill.Name)
		if name == "" {
			name = skillName
		}
		name = sanitizeRoleSkillText(name, 120, src.Slug)
		desc := sanitizeRoleSkillText(doc.Skill.Description, 480, name)
		ns := ""
		if src.Namespace != nil {
			ns = *src.Namespace
		}
		return store.ValidateRoleSkill(protocol.RoleSkill{
			ID:          sanitizeRoleSkillID(src.Slug, skillName, name),
			Name:        name,
			Description: desc,
			Content:     doc.Content,
			Origin:      protocol.RoleSkillOriginInstalled,
			Enabled:     &enabled,
			Source: &protocol.RoleSkillSource{
				Kind:      "registry",
				SourceID:  input.SourceID,
				Namespace: ns,
				Slug:      src.Slug,
			},
		})
	default:
		return protocol.RoleSkill{}, &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "unsupported skill source kind"}
	}
}

func roleSkillMutation(ctx context.Context, db *sql.Conn, command protocol.Command, prepared protocol.RoleSkill) (protocol.Output, []protocol.Event, error) {
	var role protocol.RoleProfile
	var err error
	switch data := command.Data.(type) {
	case *protocol.PutRoleSkill:
		if data.ExpectedRevision == nil || data.Skill == nil {
			return protocol.Output{}, nil, invalidRoleSkillMutation()
		}
		role, err = store.PutRoleSkill(ctx, db, data.Role, *data.ExpectedRevision, *data.Skill)
	case *protocol.RemoveRoleSkill:
		if data.ExpectedRevision == nil {
			return protocol.Output{}, nil, invalidRoleSkillMutation()
		}
		role, err = store.RemoveRoleSkill(ctx, db, data.Role, *data.ExpectedRevision, data.SkillID)
	case *protocol.SetRoleSkillEnabled:
		if data.ExpectedRevision == nil || data.Enabled == nil {
			return protocol.Output{}, nil, invalidRoleSkillMutation()
		}
		role, err = store.SetRoleSkillEnabled(ctx, db, data.Role, *data.ExpectedRevision, data.SkillID, *data.Enabled)
	case *protocol.InstallRoleSkill:
		if data.ExpectedRevision == nil {
			return protocol.Output{}, nil, invalidRoleSkillMutation()
		}
		role, err = store.PutRoleSkill(ctx, db, data.Role, *data.ExpectedRevision, prepared)
	default:
		return protocol.Output{}, nil, invalidRoleSkillMutation()
	}
	if err != nil {
		return protocol.Output{}, nil, err
	}
	return protocol.Output{Kind: "role", Data: role}, []protocol.Event{{Kind: "role_changed", Data: role}}, nil
}

func invalidRoleSkillMutation() error {
	return &protocol.Fault{Code: protocol.ErrorCodeInvalidRequest, Message: "invalid Bot skill mutation"}
}
