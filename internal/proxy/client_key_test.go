package proxy

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"llmproxy/internal/domain"
)

func TestModelsAuthFallsBackToXAPIKey(t *testing.T) {
	cfg := providerConfig("http://127.0.0.1:1", "chat")
	cfg.Providers[0].Enabled = false // bound only, not in the global pool
	cfg.EnableVirtualKey = true
	cfg.Keys = []domain.VirtualKey{{Key: "sk-bound", Name: "bound", ProviderIDs: []string{"p"}}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	// Some clients send a non-key Authorization (OAuth token) alongside x-api-key.
	req.Header.Set("Authorization", "Bearer oauth-token-not-a-virtual-key")
	req.Header.Set("x-api-key", "sk-bound")
	rec := httptest.NewRecorder()
	a.HandleModels(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "claude-3-5-sonnet") {
		t.Fatalf("bound provider models missing: %s", rec.Body.String())
	}
}

func TestMessagesAuthFallsBackToXAPIKey(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(chatOKServer(&gotModel, "m1"))
	defer srv.Close()

	cfg := providerConfig(srv.URL, "chat")
	cfg.Providers[0].Enabled = false
	cfg.Providers[0].Models = []domain.Model{{ID: "m1"}}
	cfg.Providers[0].DefaultModel = "m1"
	cfg.EnableVirtualKey = true
	cfg.Keys = []domain.VirtualKey{{Key: "sk-bound", Name: "bound", ProviderIDs: []string{"p"}}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-m1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer oauth-token-not-a-virtual-key")
	req.Header.Set("x-api-key", "sk-bound")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if gotModel != "m1" {
		t.Fatalf("upstream model = %q", gotModel)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["type"] != "message" {
		t.Fatalf("claude response wrong: %s", rec.Body.String())
	}
}

func TestModelsUnknownKeyStill401(t *testing.T) {
	cfg := providerConfig("http://127.0.0.1:1", "chat")
	cfg.EnableVirtualKey = true
	cfg.Keys = []domain.VirtualKey{{Key: "sk-bound", Name: "bound", ProviderIDs: []string{"p"}}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	req.Header.Set("Authorization", "Bearer nope")
	req.Header.Set("x-api-key", "also-nope")
	rec := httptest.NewRecorder()
	a.HandleModels(rec, req)
	if rec.Code != 401 {
		t.Fatalf("status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
}
