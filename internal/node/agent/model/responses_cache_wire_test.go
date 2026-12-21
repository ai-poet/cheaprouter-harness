package model

import (
	"bytes"
	"encoding/json"
	"testing"

	"charm.land/fantasy"
	"github.com/ai-poet/cheaprouter-harness/internal/node/providers"
	"github.com/ai-poet/cheaprouter-harness/internal/protocol"
)

func TestResponsesWirePreservesContentBreakpoints(t *testing.T) {
	var input []any
	if err := json.Unmarshal([]byte(`[
		{"type":"message","role":"developer","content":[
			{"type":"input_text","text":"stable instructions","prompt_cache_breakpoint":{"mode":"explicit"}}]},
		{"type":"message","role":"user","content":[
			{"type":"input_image","detail":"auto","image_url":"https://example.com/image.png","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}},
			{"type":"input_file","filename":"reference.pdf","file_data":"data:application/pdf;base64,JVBERg==","prompt_cache_breakpoint":{"mode":"explicit","ttl":"12h"}},
			{"type":"input_text","text":"uncached suffix"}]}
	]`), &input); err != nil {
		t.Fatal(err)
	}
	server := serverFixture(t, string(fixture(t, "responses-text.sse")))
	options := map[string]any{"mode": "explicit", "ttl": "12h"}
	// Exercise an already-built input at the wire boundary. Presets cannot replace input.
	m, err := newSDK(t.Context(), transportConfig{Kind: "responses", Model: "fixture", Endpoint: server.URL, Key: "fixture",
		JSON: map[string]any{"input": input, "prompt_cache_options": options}})
	if err != nil {
		t.Fatal(err)
	}
	collect(t, m, requestCall(t, "responses"))
	requests := server.captured()
	if len(requests) != 1 {
		t.Fatalf("got %d HTTP requests, want 1", len(requests))
	}
	checkValue(t, requests[0].Body, "input", input)
	checkValue(t, requests[0].Body, "prompt_cache_options", options)
}

func TestResponsesPresetCacheBreakpoints(t *testing.T) {
	const modelID = "gpt-6.2-astra"
	reserved := protocol.DefaultConversationPresetsRequestPolicy()
	reserved.Models = []string{modelID}
	reserved.Body["input"] = json.RawMessage(`[]`)
	if err := providers.ValidatePolicy(reserved); err == nil {
		t.Fatal("channel preset accepted an override of the conversation input")
	}
	for _, tc := range []struct {
		name     string
		template bool
	}{{"default implicit", false}, {"explicit template", true}} {
		t.Run(tc.name, func(t *testing.T) {
			server := serverFixture(t, string(fixture(t, "responses-text.sse")))
			provider := protocol.DefaultConversationProvider()
			provider.ID, provider.Enabled = protocol.NewProviderID(), true
			provider.Api, provider.Authentication, provider.Endpoint = protocol.ConversationModelApiResponses, protocol.AuthenticationApiKey, server.URL
			listed := protocol.DefaultConversationModel()
			listed.ID, listed.Context = modelID, 64000
			provider.Models = []protocol.ConversationModel{listed}
			provider.Preset = &protocol.ConversationPresetsPresetRef{Source: protocol.ConversationPresetsSource{Kind: "partner"}, ID: "fixture"}
			preset := protocol.DefaultConversationPresetsBinding()
			if tc.template {
				policy := protocol.DefaultConversationPresetsRequestPolicy()
				policy.Models = []string{modelID}
				policy.Body["prompt_cache_options"] = json.RawMessage(`{"mode":"explicit","ttl":"12h"}`)
				policy.Body["prompt"] = json.RawMessage(`{"id":"pmpt_fixture","variables":{"prefix":{"type":"input_text","text":"stable","prompt_cache_breakpoint":{"mode":"explicit","ttl":"30m"}}}}`)
				preset.Policies = []protocol.ConversationPresetsRequestPolicy{policy}
			}
			provider.Binding = new(&preset)
			if err := providers.ValidateBinding(provider); err != nil {
				t.Fatal(err)
			}
			config := protocol.DefaultSessionConfig()
			config.Provider, config.Model = provider.ID, modelID
			config.Mode, config.Permission = protocol.WorkModeCode, protocol.PermissionAsk
			key := protocol.NewSecret("fixture")
			binding, err := Capture(provider, config, &key, protocol.NewSessionID())
			if err != nil {
				t.Fatal(err)
			}
			m, err := New(t.Context(), binding)
			if err != nil {
				t.Fatal(err)
			}
			call, err := BuildCall(binding, Request{System: systemText})
			if err != nil {
				t.Fatal(err)
			}
			collect(t, m, call)
			requests := server.captured()
			if len(requests) != 1 {
				t.Fatalf("got %d HTTP requests, want 1", len(requests))
			}
			request := requests[0]
			checkValue(t, request.Body, "prompt_cache_key", binding.Session.String())
			if !tc.template {
				checkValue(t, request.Body, "instructions", nil)
				checkValue(t, request.Body, "input.0.role", "developer")
				checkValue(t, request.Body, "input.0.content.0.text", systemText)
			}
			if tc.template {
				checkValue(t, request.Body, "instructions", systemText)
				checkValue(t, request.Body, "prompt_cache_options", map[string]any{"mode": "explicit", "ttl": "12h"})
				checkValue(t, request.Body, "prompt.variables.prefix.prompt_cache_breakpoint", map[string]any{"mode": "explicit", "ttl": "30m"})
			} else if bytes.Contains(request.Raw, []byte(`"prompt_cache_breakpoint"`)) || bytes.Contains(request.Raw, []byte(`"prompt_cache_options"`)) {
				t.Fatalf("implicit request included explicit cache configuration: %s", request.Raw)
			}
		})
	}
}

func TestResponsesAstraInstructionOverrides(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"sdk", "transport", "policy", "explicit cache", "removed"} {
		t.Run(source, func(t *testing.T) {
			call := requestCall(t, "chat") // System message rather than an SDK override.
			config := transportConfig{Kind: "responses", Model: "compatible/gpt-6.3-astra"}
			var expected any = "Request only"
			switch source {
			case "sdk":
				call = requestCall(t, "responses")
				expected = systemText
			case "transport":
				config.JSON = map[string]any{"instructions": expected}
			case "policy":
				call.ProviderOptions = fantasy.ProviderOptions{parametersKey: &callParameters{Body: map[string]any{"instructions": expected}}}
			case "explicit cache":
				expected = nil
				config.JSON = map[string]any{"prompt_cache_options": json.RawMessage(`{"mode":"explicit"}`)}
			case "removed":
				expected = nil
				config.Remove = []string{"instructions"}
			}
			body, err := requestJSON(config, call)
			if err != nil {
				t.Fatal(err)
			}
			checkValue(t, body, "instructions", expected)
			if source == "explicit cache" {
				checkValue(t, body, "input.0.role", "developer")
				checkValue(t, body, "input.0.content.0.text", systemText)
				checkValue(t, body, "input.0.content.0.prompt_cache_breakpoint.mode", "explicit")
				checkValue(t, body, "input.1.role", "user")
			} else {
				checkValue(t, body, "input.0.role", "user")
				checkValue(t, body, "input.1", nil)
			}
		})
	}
}
