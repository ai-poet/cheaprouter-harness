package operations

import (
	"embed"
	"io/fs"
	"path"
	"sync"

	"github.com/ai-poet/cheaprouter-harness/internal/node/plugins"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

//go:embed skills
var builtinSkillsFS embed.FS

// BuiltinSkillOwner is the package prefix for application-embedded skills
// injected into CaptureResources without modifying the plugins/ submodule.
const BuiltinSkillOwner = "builtin"

var builtinPackages = sync.OnceValues(func() ([]Package, error) {
	skills := discoverSkills(builtinSkillsFS)
	if len(skills) == 0 {
		return nil, nil
	}
	digest, err := packageDigest(builtinSkillsFS)
	if err != nil {
		return nil, err
	}
	return []Package{{
		Reference: protocol.PluginReference{Name: BuiltinSkillOwner, Digest: digest},
		Skills:    skills,
		tree:      builtinSkillsFS,
		builtin:   true,
	}}, nil
})

// BuiltinSkillKeys returns the package:skill keys of all embedded built-in skills.
func BuiltinSkillKeys() ([]string, error) {
	pkgs, err := builtinPackages()
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, p := range pkgs {
		for _, s := range p.Skills {
			keys = append(keys, p.Reference.Name+":"+s.Name)
		}
	}
	return keys, nil
}

// ReadBuiltinSkill reads an embedded built-in skill document by skill name.
func ReadBuiltinSkill(skillName string) (protocol.PluginSkillsDocument, bool, error) {
	pkgs, err := builtinPackages()
	if err != nil {
		return protocol.PluginSkillsDocument{}, false, err
	}
	for _, p := range pkgs {
		for _, s := range p.Skills {
			if s.Name != skillName {
				continue
			}
			data, err := fs.ReadFile(builtinSkillsFS, path.Join("skills", s.Name, "SKILL.md"))
			if err != nil {
				return protocol.PluginSkillsDocument{}, false, err
			}
			parsed, err := plugins.ParseSkill(data, "")
			if err != nil {
				return protocol.PluginSkillsDocument{}, false, err
			}
			return protocol.PluginSkillsDocument{Skill: parsed, Content: string(data)}, true, nil
		}
	}
	return protocol.PluginSkillsDocument{}, false, nil
}
