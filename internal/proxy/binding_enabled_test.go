package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llmproxy/internal/domain"
)

func TestBoundDisabledProviderStillRoutes(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(chatOKServer(&gotModel, "m1"))
	defer srv.Close()

	cfg := providerConfig(srv.URL, "chat")
	cfg.Providers[0].Models = []domain.Model{{ID: "m1"}}
	cfg.Providers[0].DefaultModel = "m1"
	cfg.Providers[0].Enabled = false
	cfg.EnableVirtualKey = true
	cfg.Keys = []domain.VirtualKey{
		{Key: "sk-bound", Name: "bound", ProviderIDs: []string{"p"}},
		{Key: "sk-all", Name: "all", ProviderIDs: []string{"all"}},
	}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-m1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-bound")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != 200 {
		t.Fatalf("bound provider must route even when enabled=false: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotModel != "m1" {
		t.Fatalf("upstream model = %q", gotModel)
	}

	modelsReq := httptest.NewRequest("GET", "/v1/models", nil)
	modelsReq.Header.Set("x-api-key", "sk-bound")
	modelsReq.Header.Set("anthropic-version", "2023-06-01")
	modelsRec := httptest.NewRecorder()
	a.HandleModels(modelsRec, modelsReq)
	if !strings.Contains(modelsRec.Body.String(), "claude-m1") {
		t.Fatalf("bound disabled provider models must stay visible: %s", modelsRec.Body.String())
	}

	// 未绑定 key（全局池）不能使用 disabled provider。
	globalReq := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-m1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	globalReq.Header.Set("x-api-key", "sk-all")
	globalRec := httptest.NewRecorder()
	a.HandleProxy(globalRec, globalReq)
	if globalRec.Code != 503 {
		t.Fatalf("global pool must ignore disabled provider: status=%d body=%s", globalRec.Code, globalRec.Body.String())
	}
}

func TestBoundMissingProviderReturns503(t *testing.T) {
	cfg := providerConfig("http://127.0.0.1:1", "chat")
	cfg.EnableVirtualKey = true
	cfg.Keys = []domain.VirtualKey{{Key: "sk-missing", Name: "missing", ProviderIDs: []string{"nope"}}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-missing")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != 503 {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
}

func TestBoundGroupUsesAllEntriesRegardlessOfEnabled(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(chatOKServer(&gotModel, "m-ok"))
	defer srv.Close()

	cfg := providerConfig(srv.URL, "chat")
	cfg.Providers[0].Enabled = true
	cfg.Providers[0].Models = []domain.Model{{ID: "m-ok"}}
	cfg.Providers[0].DefaultModel = "m-ok"
	disabled := cfg.Providers[0]
	disabled.ID = "off"
	disabled.Name = "Off"
	disabled.Enabled = false
	disabled.BaseURL = "http://127.0.0.1:1"
	cfg.Providers = append([]domain.Provider{disabled}, cfg.Providers...)
	cfg.EnableVirtualKey = true
	cfg.Groups = []domain.ProviderGroup{{ID: "g", Name: "G", Entries: []domain.GroupEntry{
		{ProviderID: "off"},
		{ProviderID: "p"},
	}}}
	cfg.Keys = []domain.VirtualKey{{Key: "sk-group", Name: "g", GroupID: "g"}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-m-ok","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-group")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotModel != "m-ok" {
		t.Fatalf("upstream model = %q", gotModel)
	}

	modelsReq := httptest.NewRequest("GET", "/v1/models", nil)
	modelsReq.Header.Set("x-api-key", "sk-group")
	modelsReq.Header.Set("anthropic-version", "2023-06-01")
	modelsRec := httptest.NewRecorder()
	a.HandleModels(modelsRec, modelsReq)
	if !strings.Contains(modelsRec.Body.String(), "claude-m-ok") {
		t.Fatalf("enabled bound model missing: %s", modelsRec.Body.String())
	}
}

func chatOKServer(gotModel *string, model string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		if s, ok := body["model"].(string); ok {
			*gotModel = s
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"` + model + `","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}
}
