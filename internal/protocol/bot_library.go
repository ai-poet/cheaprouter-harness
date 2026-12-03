package protocol

// RoleCatalogOrigin identifies the catalog identity and version of a Bot.
type RoleCatalogOrigin struct {
	ID           string            `json:"id,omitempty"`
	Version      string            `json:"version,omitempty"`
	Digest       string            `json:"digest,omitempty"`
	SkillDigests map[string]string `json:"skill_digests,omitempty"`
}

// RoleSkillSummary does not carry the private skill's prompt.
type RoleSkillSummary struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
}

type RoleSkill struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	Content     string `json:"content,omitempty"`
	Digest      string `json:"digest,omitempty"`
}

type BotMemory struct {
	Role     RoleID `json:"role,omitempty,omitzero"`
	Revision uint64 `json:"revision,omitempty"`
	Text     string `json:"text,omitempty"`
	CanUndo  bool   `json:"can_undo,omitempty"`
}

// BotMemoryRevision is safe to retain in a mutation receipt without the note text.
type BotMemoryRevision struct {
	Role     RoleID `json:"role,omitempty,omitzero"`
	Revision uint64 `json:"revision,omitempty"`
	CanUndo  bool   `json:"can_undo,omitempty"`
}

func (note BotMemory) Receipt() BotMemoryRevision {
	return BotMemoryRevision{Role: note.Role, Revision: note.Revision, CanUndo: note.CanUndo}
}

type ReadBotMemory struct {
	Role RoleID `json:"role,omitempty,omitzero"`
}

type SaveBotMemory struct {
	Role             RoleID  `json:"role,omitempty,omitzero"`
	ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
	Text             *string `json:"text,omitempty"`
}

type UndoBotMemory struct {
	Role             RoleID  `json:"role,omitempty,omitzero"`
	ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
}

type ReadRoleSkills struct {
	Role RoleID `json:"role,omitempty,omitzero"`
}

type PutRoleSkill struct {
	Role             RoleID     `json:"role,omitempty,omitzero"`
	Skill            *RoleSkill `json:"skill,omitempty"`
	ExpectedRevision *uint64    `json:"expected_revision,omitempty"`
}

type RemoveRoleSkill struct {
	Role             RoleID  `json:"role,omitempty,omitzero"`
	SkillID          string  `json:"skill_id,omitempty"`
	ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
}

func (v *RoleSkill) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *RoleSkill) DecodeJSON(d *Decoder) error {
	type plain RoleSkill
	return d.Object((*plain)(v), []string{"id", "name", "description", "content"}, true)
}

func (v *ReadBotMemory) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *ReadBotMemory) DecodeJSON(d *Decoder) error {
	type plain ReadBotMemory
	return d.Object((*plain)(v), []string{"role"}, true)
}

func (v *SaveBotMemory) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *SaveBotMemory) DecodeJSON(d *Decoder) error {
	type plain SaveBotMemory
	return d.Object((*plain)(v), []string{"role", "expected_revision", "text"}, true)
}

func (v *UndoBotMemory) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *UndoBotMemory) DecodeJSON(d *Decoder) error {
	type plain UndoBotMemory
	return d.Object((*plain)(v), []string{"role", "expected_revision"}, true)
}

func (v *ReadRoleSkills) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *ReadRoleSkills) DecodeJSON(d *Decoder) error {
	type plain ReadRoleSkills
	return d.Object((*plain)(v), []string{"role"}, true)
}

func (v *PutRoleSkill) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *PutRoleSkill) DecodeJSON(d *Decoder) error {
	type plain PutRoleSkill
	return d.Object((*plain)(v), []string{"role", "skill", "expected_revision"}, true)
}

func (v *RemoveRoleSkill) UnmarshalJSON(data []byte) error { return Decode(data, v) }
func (v *RemoveRoleSkill) DecodeJSON(d *Decoder) error {
	type plain RemoveRoleSkill
	return d.Object((*plain)(v), []string{"role", "skill_id", "expected_revision"}, true)
}

func init() {
	commandVariants["read_bot_memory"] = func() any { return new(ReadBotMemory) }
	commandVariants["save_bot_memory"] = func() any { return new(SaveBotMemory) }
	commandVariants["undo_bot_memory"] = func() any { return new(UndoBotMemory) }
	commandVariants["read_role_skills"] = func() any { return new(ReadRoleSkills) }
	commandVariants["put_role_skill"] = func() any { return new(PutRoleSkill) }
	commandVariants["remove_role_skill"] = func() any { return new(RemoveRoleSkill) }
	outputVariants["bot_memory"] = func() any { return new(BotMemory) }
	outputVariants["bot_memory_revision"] = func() any { return new(BotMemoryRevision) }
	outputVariants["role_skills"] = func() any { return new([]RoleSkill) }
}
