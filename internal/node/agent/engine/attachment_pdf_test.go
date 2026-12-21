package engine

import (
	"bytes"
	"compress/zlib"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/canonical"
	"github.com/ai-poet/cheaprouter-harness/internal/node/store"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func fixturePDFBytes(t *testing.T, stream string, encrypted bool) []byte {
	t.Helper()
	var compressed bytes.Buffer
	zw := zlib.NewWriter(&compressed)
	if _, err := zw.Write([]byte(stream)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := compressed.Bytes()
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		fmt.Sprintf("<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream", len(raw), string(raw)),
	}
	if encrypted {
		objs = append(objs, "<< /Filter /Standard /V 2 >>")
	}
	offsets := make([]int, len(objs)+1)
	for i, body := range objs {
		offsets[i+1] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", i+1, body)
	}
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for i := 1; i <= len(objs); i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[i])
	}
	extra := ""
	if encrypted {
		extra = " /Encrypt 5 0 R"
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R%s >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, extra, xref)
	return buf.Bytes()
}

func TestHydratePDFAttachmentByProviderAPI(t *testing.T) {
	t.Parallel()
	pdfBytes := fixturePDFBytes(t, "BT /F1 12 Tf 72 720 Td (Hello PDF Attachment) Tj ET", false)
	mime := "application/pdf"

	t.Run("chat completions extracts PDF text and caches across steps", func(t *testing.T) {
		id := protocol.NewAttachmentID()
		reads := 0
		r := &Runtime{
			attachment: func(context.Context, protocol.TurnID, protocol.AttachmentID) (protocol.Attachment, bool, error) {
				return protocol.Attachment{ID: id, Spec: protocol.AttachmentSpec{Name: "spec.pdf", MediaType: mime, Size: uint64(len(pdfBytes))}}, true, nil
			},
			attachmentBytes: func(context.Context, protocol.Attachment) ([]byte, error) {
				reads++
				return pdfBytes, nil
			},
		}
		provider := protocol.DefaultConversationProvider()
		provider.Api, provider.Authentication = protocol.ConversationModelApiChatCompletions, protocol.AuthenticationApiKey
		provider.Models = []protocol.ConversationModel{{ID: "chat-model", Tools: true}}
		x := &execution{ctx: t.Context(), inv: &store.AgentInvocation{Provider: &provider}}
		x.inv.Turn.Config.Model = "chat-model"
		records := []canonical.Record{{ID: "pdf-turn", Kind: "message", Data: canonical.NewMessage(canonical.User,
			canonical.Text(0, "Summarize this PDF"),
			canonical.Block{Index: 1, Kind: "file", Data: &canonical.FileContent{File: canonical.FileRef{URI: attachmentPrefix + id.String(), Mime: &mime}}},
		)}}

		for step := range 2 {
			projected, _, err := r.hydrateAttachments(x, records)
			if err != nil {
				t.Fatalf("step %d: %v", step, err)
			}
			var texts []string
			for _, block := range projected[0].Message().Content {
				if block.Kind == "file" {
					t.Fatalf("step %d: ChatCompletions should not receive raw PDF file block", step)
				}
				if txt, ok := block.Data.(*canonical.TextContent); ok {
					texts = append(texts, txt.Text)
				}
			}
			joined := strings.Join(texts, "\n")
			if !strings.Contains(joined, "Attachment: spec.pdf") || !strings.Contains(joined, "Hello PDF Attachment") {
				t.Fatalf("step %d: extracted PDF text missing: %q", step, joined)
			}
		}
		if reads != 1 {
			t.Fatalf("expected PDF bytes to be read once across steps, got %d", reads)
		}
	})

	t.Run("native PDF APIs keep binary file block", func(t *testing.T) {
		for _, api := range []protocol.ConversationModelApi{
			protocol.ConversationModelApiAnthropic,
			protocol.ConversationModelApiGemini,
			protocol.ConversationModelApiResponses,
		} {
			t.Run(string(api), func(t *testing.T) {
				id := protocol.NewAttachmentID()
				r := &Runtime{
					attachment: func(context.Context, protocol.TurnID, protocol.AttachmentID) (protocol.Attachment, bool, error) {
						return protocol.Attachment{ID: id, Spec: protocol.AttachmentSpec{Name: "spec.pdf", MediaType: mime, Size: uint64(len(pdfBytes))}}, true, nil
					},
					attachmentBytes: func(context.Context, protocol.Attachment) ([]byte, error) { return pdfBytes, nil },
				}
				provider := protocol.DefaultConversationProvider()
				provider.Api, provider.Authentication = api, protocol.AuthenticationApiKey
				provider.Models = []protocol.ConversationModel{{ID: "native-model"}}
				x := &execution{ctx: t.Context(), inv: &store.AgentInvocation{Provider: &provider}}
				x.inv.Turn.Config.Model = "native-model"
				records := []canonical.Record{{ID: "pdf-turn", Kind: "message", Data: canonical.NewMessage(canonical.User,
					canonical.Block{Index: 0, Kind: "file", Data: &canonical.FileContent{File: canonical.FileRef{URI: attachmentPrefix + id.String(), Mime: &mime}}},
				)}}

				projected, _, err := r.hydrateAttachments(x, records)
				if err != nil {
					t.Fatal(err)
				}
				hasFile := false
				for _, block := range projected[0].Message().Content {
					if fc, ok := block.Data.(*canonical.FileContent); ok && fc.File.Mime != nil && *fc.File.Mime == "application/pdf" {
						hasFile = true
					}
				}
				if !hasFile {
					t.Fatalf("%s did not preserve native PDF file block", api)
				}
			})
		}
	})

	t.Run("encrypted PDF reports clear reason on text-fallback API", func(t *testing.T) {
		id := protocol.NewAttachmentID()
		encPDF := fixturePDFBytes(t, "BT (Hidden) Tj ET", true)
		r := &Runtime{
			attachment: func(context.Context, protocol.TurnID, protocol.AttachmentID) (protocol.Attachment, bool, error) {
				return protocol.Attachment{ID: id, Spec: protocol.AttachmentSpec{Name: "locked.pdf", MediaType: mime, Size: uint64(len(encPDF))}}, true, nil
			},
			attachmentBytes: func(context.Context, protocol.Attachment) ([]byte, error) { return encPDF, nil },
		}
		provider := protocol.DefaultConversationProvider()
		provider.Api, provider.Authentication = protocol.ConversationModelApiChatCompletions, protocol.AuthenticationApiKey
		provider.Models = []protocol.ConversationModel{{ID: "chat-model"}}
		x := &execution{ctx: t.Context(), inv: &store.AgentInvocation{Provider: &provider}}
		x.inv.Turn.Config.Model = "chat-model"
		records := []canonical.Record{{ID: "pdf-turn", Kind: "message", Data: canonical.NewMessage(canonical.User,
			canonical.Block{Index: 0, Kind: "file", Data: &canonical.FileContent{File: canonical.FileRef{URI: attachmentPrefix + id.String(), Mime: &mime}}},
		)}}

		projected, _, err := r.hydrateAttachments(x, records)
		if err != nil {
			t.Fatal(err)
		}
		note := projected[0].Message().Content[0].Data.(*canonical.TextContent).Text
		if !strings.Contains(note, "encrypted") || strings.Contains(note, attachmentReadNote) {
			t.Fatalf("unexpected note for encrypted PDF: %q", note)
		}
	})
}
