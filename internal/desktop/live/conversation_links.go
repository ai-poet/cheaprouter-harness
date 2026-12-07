package live

import (
	"mime"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/ai-poet/cheaprouter-harness/internal/client"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/i18n"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/kit"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/panel"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
)

// Links and file paths of a conversation's content: one normalization and
// routing decision. A session link opens that session, a web link opens in a
// browser tab of the right panel (in the system browser with the platform
// modifier), mail and telephone links go to the system, and the rest are
// knowledge sources or files resolved against the session's worktree: in the
// right panel, or with the modifier in the file's own app on this device.

// normalizeLink recovers the forms Markdown leaves without a usable scheme:
// a bare www host, and file:relative, which as a URL would read as absolute.
func normalizeLink(link string) string {
	link = strings.TrimSpace(link)
	if len(link) >= 4 && strings.EqualFold(link[:4], "www.") {
		return "https://" + link
	}
	if len(link) > 5 && strings.EqualFold(link[:5], "file:") && link[5] != '/' && link[5] != '\\' {
		return link[5:]
	}
	return link
}

// fileTarget is where a file link points: a path inside the worktree with an
// optional line (0 for none), or an absolute path outside it.
type fileTarget struct {
	workspace bool
	path      string
	line      int
}

func decimal(value string) bool {
	if value == "" {
		return false
	}
	for _, b := range []byte(value) {
		if b < '0' || b > '9' {
			return false
		}
	}
	return true
}

// linkParts splits a file link into its path and line: #L12, #L12-L20 and
// #L12C4 name a line, as path:line and path:line:column do; #Heading does
// not, and a query is dropped.
func linkParts(link string) (string, int, bool) {
	target, fragment, _ := strings.Cut(link, "#")
	line := 0
	if value, ok := strings.CutPrefix(fragment, "L"); ok && value != "" && (value[0] == '-' || value[0] >= '0' && value[0] <= '9') {
		end := 0
		for end < len(value) && value[end] >= '0' && value[end] <= '9' {
			end++
		}
		if rest := value[end:]; rest != "" && rest[0] != '-' && rest[0] != 'C' {
			return "", 0, false
		}
		n, err := strconv.Atoi(value[:end])
		if err != nil || n < 1 {
			return "", 0, false
		}
		line = n
	}
	if index := strings.IndexByte(target, '?'); index >= 0 {
		target = target[:index]
	}
	if index := strings.LastIndexByte(target, ':'); index >= 0 && decimal(target[index+1:]) {
		if line != 0 {
			return "", 0, false
		}
		file, suffix := target[:index], target[index+1:]
		if inner := strings.LastIndexByte(file, ':'); inner >= 0 && decimal(file[inner+1:]) {
			file, suffix = file[:inner], file[inner+1:]
		}
		n, err := strconv.Atoi(suffix)
		if err != nil || n < 1 {
			return "", 0, false
		}
		target, line = file, n
	}
	if target == "" || strings.ContainsRune(target, 0) {
		return "", 0, false
	}
	return target, line, true
}

// resolveFileLink resolves a Markdown path or file URL against root, the
// worktree's directory on its Node.
func resolveFileLink(link, root string) (fileTarget, bool) {
	target, line, ok := linkParts(link)
	if !ok {
		return fileTarget{}, false
	}
	root = path.Clean("/" + strings.Trim(strings.ReplaceAll(root, "\\", "/"), "/"))
	target = strings.ReplaceAll(target, "\\", "/")
	drive := func(value string) bool {
		return len(value) >= 2 && value[1] == ':' && (value[0]|0x20 >= 'a' && value[0]|0x20 <= 'z')
	}
	if !drive(target) {
		if parsed, err := url.Parse(target); err == nil && parsed.Scheme != "" {
			if !strings.EqualFold(parsed.Scheme, "file") || parsed.Host != "" {
				return fileTarget{}, false
			}
			target = parsed.Path
		} else if decoded, err := url.PathUnescape(target); err == nil {
			target = decoded
		}
	}
	if strings.ContainsRune(target, 0) {
		return fileTarget{}, false
	}
	absolute := target
	switch {
	case drive(target):
		absolute = "/" + target
	case !strings.HasPrefix(target, "/"):
		absolute = root + "/" + target
	}
	absolute = path.Clean(absolute)
	if absolute == root {
		return fileTarget{workspace: true, line: line}, true
	}
	if relative, inside := strings.CutPrefix(absolute, strings.TrimSuffix(root, "/")+"/"); inside {
		return fileTarget{workspace: true, path: relative, line: line}, true
	}
	return fileTarget{path: absolute, line: line}, true
}

// openChatLink opens a link of a reply: every link the application routes
// itself; false leaves a heading anchor to the transcript.
func (r *Runtime) openChatLink(c *ui.Context, session, link string) bool {
	return r.openChatLinkFrom(c, session, link, nil)
}

func (r *Runtime) openChatLinkFrom(c *ui.Context, session, link string, source *conversationResources) bool {
	if strings.HasPrefix(strings.TrimSpace(link), "#") {
		return false
	}
	link = normalizeLink(link)
	external := conversation.External(c)
	root := r.localRuntime()
	owner := r
	var cv *viewmodel.Conversation
	var listed bool
	if source != nil {
		if source.session != session || !source.current() {
			kit.Toast(c, kit.Failed, i18n.T(c, "unavailable"))
			return true
		}
		owner, cv = source.owner, source.view
		listed = source.visible == nil && source.child == (panel.Tab{})
	} else {
		cv = root.App.Data.Find(session)
		listed = cv != nil
		if cv == nil {
			cv = r.childConversations[session]
		}
		if cv != nil {
			owner = root.runtimeFor(cv.Node)
		}
	}
	if target := client.SessionLink(link); target != nil {
		id := target.String()
		node := r.controller.Target().String()
		if cv != nil {
			node = cv.Node
			if target := root.App.Data.Find(id); target == nil || target.Node != node {
				if parent, err := protocol.ParseSessionID(cv.ID); owner != nil && err == nil {
					if _, _, ok := owner.childSession(parent, id); ok {
						owner.openLiveChild(cv, id, source)
						return true
					}
				}
				if _, known := root.directorySessions[directorySessionKey{node, id}]; !known && cv.Directory != nil {
					root.openDirectoryDraft(*cv.Directory, false)
					return true
				}
			}
		}
		root.App.OpenConversationOn(node, id)
		return true
	}
	if parsed, err := url.Parse(link); err == nil {
		switch strings.ToLower(parsed.Scheme) {
		case "http", "https":
			// An address without a host or with credentials opens nowhere.
			if !browserAddress(link) {
				return true
			}
			if external || root.browser == nil || !root.browser.available {
				c.OpenURL(link)
				return true
			}
			if source == nil && owner != nil && cv != nil {
				source = owner.captureConversationResources(cv, nil)
			}
			if source == nil || !source.current() || !root.App.OpenScopedPanel(source.host, func(p *panel.State) {
				open := p.AddBrowser(true)
				if tab := root.browserTabFor(open.ID); tab != nil {
					tab.node, tab.conversation = source.owner.controller.Target(), source.session
					root.browserNavigate(open.ID, link)
				}
			}) {
				kit.Toast(c, kit.Failed, i18n.T(c, "unavailable"))
			}
			return true
		case "mailto", "tel":
			c.OpenURL(link)
			return true
		case "sailry-knowledge":
			if owner != nil {
				owner.App.OpenKnowledgeOn(c, owner.controller.Target().String(), link)
			}
			return true
		}
	}
	if source == nil && owner != nil && cv != nil {
		source = owner.captureConversationResources(cv, nil)
	}
	if source != nil && source.current() {
		source.owner.openFileLink(c, source, link, external, listed)
	} else {
		kit.Toast(c, kit.Failed, i18n.T(c, "files_open_failed"))
	}
	return true
}

// openFileLink opens a path of a reply resolved against its session's
// worktree: a folder in the file manager, a file in the right panel at its
// line, or, with the platform modifier on this device, in its own app.
func (r *Runtime) openFileLink(c *ui.Context, source *conversationResources, link string, external, listed bool) {
	failed := func(key string) { kit.Toast(c, kit.Failed, i18n.T(c, key)) }
	root := r.replyWorktreeRoot(source.worktree)
	target, ok := resolveFileLink(link, root)
	if !ok || root == "" {
		failed("files_open_failed")
		return
	}
	local := r.attachments != nil && r.attachments.native.LocalNode == r.controller.Target()
	switch {
	case target.workspace && (target.path == "" || strings.HasSuffix(link, "/")):
		if !local || r.attachments.native.RevealLocal == nil {
			failed("files_remote_path")
			return
		}
		r.attachments.native.RevealLocal(filepath.Join(root, filepath.FromSlash(target.path)))
	case target.workspace && local && external:
		r.OpenWorkspaceExternal(source.worktree, target.path, nil)
	case target.workspace:
		if !validWorkspaceRelative(target.path) {
			failed("files_open_failed")
			return
		}
		if listed {
			if !r.openConversationWorkspaceFile(source, target.path, target.line) {
				failed("files_open_failed")
			}
			return
		}
		session, err := protocol.ParseSessionID(source.session)
		if err != nil {
			failed("files_open_failed")
			return
		}
		descriptor := attachmentDescriptor{
			session: session, worktree: source.worktree, path: target.path,
			name: path.Base(target.path), mime: mime.TypeByExtension(strings.ToLower(path.Ext(target.path))),
		}
		if external {
			r.openExternalAttachment(descriptor, false)
		} else {
			r.openCapturedFilePreview(source.session, conversation.File{ID: replyFileID(source.worktree, target.path), Path: target.path}, descriptor, source)
		}
	case local && r.attachments.native.OpenLocal != nil:
		// resolveFileLink keeps a Windows drive path as "/C:/…".
		localPath := target.path
		if filepath.VolumeName(localPath[1:]) != "" {
			localPath = localPath[1:]
		}
		r.attachments.native.OpenLocal(filepath.FromSlash(localPath))
	default:
		failed("files_remote_path")
	}
}

// openConversationWorkspaceFile uses the existing editor only after mounting
// the transcript's own panel and verifying its workspace binding.
func (r *Runtime) openConversationWorkspaceFile(source *conversationResources, relative string, line int) bool {
	if !source.current() || !validWorkspaceRelative(relative) || !r.App.MountPanelHost(source.host) {
		return false
	}
	r.workspaceFrame(nil)
	project := r.workspace.projects[source.worktree]
	if r.workspace.selected != source.worktree || project == nil || project.panel.Actions != r.App.Panel.Actions {
		return false
	}
	if !project.openFileKindFrom(relative, source) {
		project.openFileAt(relative, line)
	}
	return true
}
