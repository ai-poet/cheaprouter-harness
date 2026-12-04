package live

import (
	"fmt"
	"testing"
	"testing/synctest"

	"github.com/ai-poet/cheaprouter-harness/internal/desktop/conversation"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/panel"
	"github.com/ai-poet/cheaprouter-harness/internal/desktop/viewmodel"
	"github.com/ai-poet/cheaprouter-harness/internal/link"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
	"github.com/egoist/mygo/ui"
	"lukechampine.com/blake3"
)

func TestConversationPanelKeepsCapturedFilePreview(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, transport, settle := readRecoveryFixture(t)
		parent, child, second := protocol.SessionID{1}, protocol.SessionID{2}, protocol.SessionID{3}
		parentTree, childTree := protocol.WorktreeID{1}, protocol.WorktreeID{2}
		snapshot := r.snapshot()
		snapshot.Sessions = []protocol.Session{{ID: parent, Worktree: parentTree}, {ID: child, Worktree: childTree}, {ID: second, Worktree: parentTree}}
		r.snapshotCopy = snapshot
		node := transport.Target().String()
		first := &viewmodel.Conversation{ID: parent.String(), Node: node}
		other := &viewmodel.Conversation{ID: second.String(), Node: node}
		r.App.Data.Unassigned = []*viewmodel.Conversation{first, other}
		r.initTeams()
		r.teams.childParents[child.String()] = parent
		r.App.OpenConversationOn(node, first.ID)
		r.App.MountPanel()
		r.App.Panel.ShowChild(child.String(), "Child")
		cv := &viewmodel.Conversation{ID: child.String(), Node: node}
		source := r.captureConversationResources(cv, nil)
		if !source.current() || source.worktree != childTree {
			t.Fatal("the child did not capture its own worktree and parent's panel")
		}
		transport.image = []byte("captured child content")
		reads := 0
		transport.handle = func(req protocol.Request) (link.Response, bool) {
			if req.Command.Kind != "download_file" {
				return link.Response{}, false
			}
			reads++
			input, _ := detail[protocol.CommandDownloadFilePayload](req.Command.Data)
			if input.Worktree != childTree || input.Path != "note.md" {
				t.Errorf("preview requested another workspace or path: %+v", input)
			}
			return link.Response{Output: protocol.Output{Kind: "file_download", Data: protocol.FileDownload{
				Stream: protocol.StreamID{1}, Worktree: input.Worktree, Path: input.Path, Size: uint64(len(transport.image)),
				Revision: fmt.Sprintf("%x", blake3.Sum256(transport.image)),
			}}}, true
		}
		file := conversation.File{ID: "note", Path: "note.md"}
		descriptor := attachmentDescriptor{session: child, worktree: childTree, name: file.Path, path: file.Path}
		r.openCapturedFilePreview(cv.ID, file, descriptor, source)
		tab := r.App.Panel.Active
		r.App.OpenConversationOn(node, other.ID)
		r.App.MountPanel()
		unrelated := panel.Tab{Kind: panel.Browser, ID: "unrelated"}
		r.App.Panel.Show(unrelated)
		settle()
		if tab.Kind != panel.Artifact || !r.App.PanelOwnsTab(source.host, tab) || r.App.Panel.Active != unrelated {
			t.Fatal("a preview completion modified the newly selected panel")
		}
		wantVersion := fmt.Sprintf("%x", blake3.Sum256(transport.image))
		if document := r.attachments.previewDocuments[tab.ID]; document == nil || document.origin.worktree != childTree || document.version != wantVersion || reads != 1 {
			t.Fatalf("preview did not retain the child source: document=%v reads=%d", document, reads)
		}

		r.enqueue(func(c *ui.Context) {
			if !r.openChatLinkFrom(c, cv.ID, "https://example.com/", source) {
				t.Error("a stale source fell through to external link handling")
			}
			r.openCapturedFilePreview(cv.ID, conversation.File{ID: "picture", Path: "picture.png"}, descriptor, source)
		})
		settle()
		if r.filePreview != nil || r.App.Panel.Active != unrelated || reads != 1 {
			t.Fatal("a stale child source opened another resource")
		}
	})
}
