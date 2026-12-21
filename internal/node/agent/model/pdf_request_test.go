package model

import (
	"strings"
	"testing"

	"charm.land/fantasy"
)

func TestPDFRequestWireEncoding(t *testing.T) {
	t.Parallel()
	minimalPDF := []byte("%PDF-1.4\n1 0 obj\n<< /Length 31 >>\nstream\nBT /F1 12 Tf (Hello Wire PDF) Tj ET\nendstream\nendobj\n%%EOF\n")

	t.Run("chat completions sends extracted text instead of image_url", func(t *testing.T) {
		call := fantasy.Call{
			Prompt: fantasy.Prompt{
				{
					Role: fantasy.MessageRoleUser,
					Content: []fantasy.MessagePart{
						fantasy.TextPart{Text: "Read this"},
						fantasy.FilePart{Filename: "doc.pdf", MediaType: "application/pdf", Data: minimalPDF},
					},
				},
			},
		}
		body, err := requestJSON(transportConfig{Kind: "chat", Model: "gpt-chat"}, call)
		if err != nil {
			t.Fatalf("requestJSON(chat) failed: %v", err)
		}
		parts := wireArray(valueAt(body, "messages.0.content"))
		if len(parts) != 2 {
			t.Fatalf("content parts = %#v, want 2", parts)
		}
		second := wireObject(parts[1])
		if second["type"] != "text" {
			t.Fatalf("PDF part type = %v, want text (got %#v)", second["type"], second)
		}
		if text := wireString(second["text"]); !strings.Contains(text, "Hello Wire PDF") || !strings.Contains(text, "Attachment: doc.pdf") {
			t.Fatalf("unexpected extracted PDF text: %q", text)
		}
	})

	t.Run("chat completions still sends images as image_url", func(t *testing.T) {
		call := fantasy.Call{
			Prompt: fantasy.Prompt{
				{
					Role: fantasy.MessageRoleUser,
					Content: []fantasy.MessagePart{
						fantasy.FilePart{MediaType: "image/png", Data: []byte("\x89PNG\r\n\x1a\n")},
					},
				},
			},
		}
		body, err := requestJSON(transportConfig{Kind: "chat", Model: "vision"}, call)
		if err != nil {
			t.Fatalf("requestJSON(chat image) failed: %v", err)
		}
		parts := wireArray(valueAt(body, "messages.0.content"))
		if len(parts) != 1 || wireObject(parts[0])["type"] != "image_url" {
			t.Fatalf("image part = %#v, want image_url", parts)
		}
	})

	t.Run("responses fills default filename for PDF input_file when empty", func(t *testing.T) {
		call := fantasy.Call{
			Prompt: fantasy.Prompt{
				{
					Role: fantasy.MessageRoleUser,
					Content: []fantasy.MessagePart{
						fantasy.FilePart{MediaType: "application/pdf", Data: minimalPDF},
					},
				},
			},
		}
		body, err := requestJSON(transportConfig{Kind: "responses", Model: "gpt-5"}, call)
		if err != nil {
			t.Fatalf("requestJSON(responses) failed: %v", err)
		}
		item := wireObject(valueAt(body, "input.0.content.0"))
		if item["type"] != "input_file" || item["filename"] != "document.pdf" {
			t.Fatalf("responses input_file = %#v, want type=input_file filename=document.pdf", item)
		}
	})
}
