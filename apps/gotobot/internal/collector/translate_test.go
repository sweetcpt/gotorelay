package collectors

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAICompatibleTranslatorUsesConfiguredEndpointModelPromptAndHeader(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-LLM-Key"); got != "secret-key" {
			t.Fatalf("API key header = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		var request struct {
			Model    string              `json:"model"`
			Messages []map[string]string `json:"messages"`
		}
		if err := json.Unmarshal(body, &request); err != nil {
			t.Fatalf("decode request: %v", err)
		}
		if request.Model != "local-model" || len(request.Messages) != 2 || !strings.Contains(request.Messages[0]["content"], "CUSTOM PROMPT") {
			t.Fatalf("request model/messages = %#v", request)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"text\":\"你好\",\"alt_texts\":[\"图片\"]}"}}]}`))
	}))
	defer server.Close()

	translator, err := NewConfiguredTranslator(TranslatorConfig{Provider: "openai-compatible", APIKey: "secret-key", APIKeyHeader: "X-LLM-Key", Endpoint: server.URL, Model: "local-model", Prompt: "CUSTOM PROMPT", HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewConfiguredTranslator: %v", err)
	}
	result, err := translator.Translate(context.Background(), "hello", []string{"image"})
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if result.Text != "你好" || len(result.AltTexts) != 1 || result.AltTexts[0] != "图片" {
		t.Fatalf("translation result = %#v", result)
	}
}

func TestGeminiTranslatorKeepsOptionalProviderAndParsesJSONMarkdown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("X-Goog-Api-Key"); got != "gemini-key" {
			t.Fatalf("Gemini key header = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		response := map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]string{"text": "```json\n{\"text\":\"你好\",\"alt_texts\":[]}\n```"}}}}}}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()

	translator, err := NewConfiguredTranslator(TranslatorConfig{Provider: "gemini", APIKey: "gemini-key", Endpoint: server.URL, HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewConfiguredTranslator: %v", err)
	}
	result, err := translator.Translate(context.Background(), "hello", nil)
	if err != nil {
		t.Fatalf("Translate: %v", err)
	}
	if result.Text != "你好" {
		t.Fatalf("translation result = %#v", result)
	}
}

func TestOpenAICompatibleTranslatorRejectsNonJSONAndPreservesFallbackBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"I cannot return JSON"}}]}`))
	}))
	defer server.Close()
	translator, err := NewConfiguredTranslator(TranslatorConfig{Provider: "openai-compatible", APIKey: "secret", Endpoint: server.URL, Model: "test", HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewConfiguredTranslator: %v", err)
	}
	if _, err := translator.Translate(context.Background(), "hello", nil); err == nil {
		t.Fatal("Translate accepted a non-JSON provider response")
	}
}

func TestCustomPromptCannotRemoveJSONContract(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), "output contract is mandatory") || !strings.Contains(string(body), "CUSTOM WITHOUT JSON RULES") {
			t.Fatalf("request did not preserve custom prompt and mandatory contract: %s", body)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"text\":\"ok\",\"alt_texts\":[]}"}}]}`))
	}))
	defer server.Close()
	translator, err := NewConfiguredTranslator(TranslatorConfig{Provider: "openai-compatible", APIKey: "secret", Endpoint: server.URL, Model: "test", Prompt: "CUSTOM WITHOUT JSON RULES", HTTPClient: server.Client()})
	if err != nil {
		t.Fatalf("NewConfiguredTranslator: %v", err)
	}
	if _, err := translator.Translate(context.Background(), "hello", nil); err != nil {
		t.Fatalf("Translate: %v", err)
	}
}

func TestTranslationRejectsTrailingJSONValues(t *testing.T) {
	_, err := parseTranslationContent(`{"text":"ok","alt_texts":[]}{"text":"second","alt_texts":[]}`, 0)
	if err == nil {
		t.Fatal("parseTranslationContent accepted multiple JSON values")
	}
}
