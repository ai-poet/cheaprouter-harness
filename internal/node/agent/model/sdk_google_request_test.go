package model

import (
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/agent/model/google"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestGeminiContentsAndToolConfig(t *testing.T) {
	config := transportConfig{Kind: "google", Model: "gemini-4-neon"}
	call := fantasy.Call{
		Prompt: []fantasy.Message{
			{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "First prompt"}}},
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "I will read the fixture."}}},
			{Role: fantasy.MessageRoleAssistant, Content: []fantasy.MessagePart{fantasy.ToolCallPart{
				ToolName: "read_file", ToolCallID: "stable-call", Input: `{}`,
				ProviderOptions: fantasy.ProviderOptions{google.Name: &google.ReasoningMetadata{Signature: "signed", ToolID: "stable-call"}},
			}}},
			{Role: fantasy.MessageRoleTool, Content: []fantasy.MessagePart{fantasy.ToolResultPart{
				ToolCallID: "stable-call", Output: fantasy.ToolResultOutputContentText{Text: "Fixture content"},
			}}},
			{Role: fantasy.MessageRoleUser, Content: []fantasy.MessagePart{fantasy.TextPart{Text: "Follow-up prompt"}}},
		},
		Tools: []fantasy.Tool{fantasy.FunctionTool{Name: "read_file", InputSchema: map[string]any{"type": "object"}}},
	}
	body := geminiWireBody(t, config, call)
	contents := wireArray(body["contents"])
	if len(contents) != 3 {
		t.Errorf("contents has %d entries, want user/model/user", len(contents))
	} else {
		for i, role := range []string{"user", "model", "user"} {
			if got := wireObject(contents[i])["role"]; got != role {
				t.Errorf("contents[%d].role = %v, want %s", i, got, role)
			}
		}
		checkValue(t, body, "contents.1.parts.0.text", "I will read the fixture.")
		checkValue(t, body, "contents.1.parts.1.functionCall.id", "stable-call")
		checkValue(t, body, "contents.1.parts.1.thoughtSignature", "c2lnbmVk")
		checkValue(t, body, "contents.2.parts.0.functionResponse.id", "stable-call")
		checkValue(t, body, "contents.2.parts.0.functionResponse.name", "read_file")
		checkValue(t, body, "contents.2.parts.1.text", "Follow-up prompt")
	}
	checkValue(t, body, "tools.0.functionDeclarations.0.name", "read_file")
	checkValue(t, body, "toolConfig.functionCallingConfig.mode", "AUTO")

	config.JSON = map[string]any{"toolConfig": map[string]any{"functionCallingConfig": map[string]any{"mode": "NONE"}}}
	checkValue(t, geminiWireBody(t, config, call), "toolConfig.functionCallingConfig.mode", "NONE")
	config.JSON, call.Tools = nil, nil
	if body := geminiWireBody(t, config, call); body["toolConfig"] != nil {
		t.Fatal("tool-free request should not send a default toolConfig")
	}
}

func TestGeminiLimitsWireOutputBudget(t *testing.T) {
	for _, row := range []struct {
		name, model      string
		declared, want   uint32
		policyGeneration map[string]any
	}{
		{name: "trace budget", model: "gemini-4-neon", declared: 943718, want: 65536},
		{name: "smaller budget", model: "gemini-4-neon", declared: 512, want: 512},
		{name: "lower catalog limit", model: "gemini-2.0-flash", declared: 943718, want: 8192},
		{name: "unknown alias", model: "gateway-model-fixture", declared: 943718, want: 65536},
		{name: "policy budget", model: "gemini-4-neon", declared: 512, want: 65536,
			policyGeneration: map[string]any{"maxOutputTokens": json.Number("943718"), "candidateCount": 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			provider := protocol.DefaultConversationProvider()
			provider.Api = protocol.ConversationModelApiGemini
			model := protocol.DefaultConversationModel()
			model.ID, model.Context, model.Output = row.model, 1048576, row.declared
			provider.Models = []protocol.ConversationModel{model}
			binding := Binding{Provider: provider, Config: protocol.SessionConfig{Model: row.model}}
			call, err := BuildCall(binding, Request{System: "Fixture instructions"})
			if err != nil {
				t.Fatal(err)
			}
			if row.policyGeneration != nil {
				call.ProviderOptions[parametersKey].(*callParameters).Body["generationConfig"] = row.policyGeneration
			}
			body := geminiWireBody(t, transportConfig{Kind: "google", Model: row.model}, call)
			checkValue(t, body, "generationConfig.maxOutputTokens", float64(row.want))
			if row.policyGeneration != nil {
				checkValue(t, body, "generationConfig.candidateCount", float64(1))
			}
		})
	}
}

func geminiWireBody(t *testing.T, config transportConfig, call fantasy.Call) map[string]any {
	t.Helper()
	body, err := requestJSON(config, call)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sourceRequestBytes(config, call, body)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}
