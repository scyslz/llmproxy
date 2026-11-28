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

// TestCascadeForwardsClientKey 验证 L1 provider 未配置 apiKey 时，会把客户端
// 的虚拟密钥透传给下一级 llmproxy。
func TestCascadeForwardsClientKey(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer mock.Close()

	// Level 2: requires a virtual key, bound to a non-global provider.
	l2cfg := providerConfig(mock.URL, "chat")
	l2cfg.Providers[0].ID = "p2"
	l2cfg.Providers[0].Models = []domain.Model{{ID: "m1"}}
	l2cfg.Providers[0].DefaultModel = "m1"
	l2cfg.Providers[0].APIKey = "upstream-key"
	l2cfg.EnableVirtualKey = true
	l2cfg.Keys = []domain.VirtualKey{{Key: "sk-cascade", Name: "cascade", ProviderIDs: []string{"p2"}}}
	l2 := newInboundTestApp(t, l2cfg)

	var l2Auth string
	l2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l2Auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/chat/completions":
			l2.HandleProxy(w, r)
		case "/v1/models":
			l2.HandleModels(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer l2srv.Close()

	// Level 1: no provider apiKey, so it must pass the client key through.
	l1cfg := providerConfig(l2srv.URL, "chat")
	l1cfg.Providers[0].ID = "p1"
	l1cfg.Providers[0].Models = []domain.Model{{ID: "m1"}}
	l1cfg.Providers[0].DefaultModel = "m1"
	l1cfg.Providers[0].APIKey = ""
	l1cfg.EnableVirtualKey = true
	l1cfg.Keys = []domain.VirtualKey{{Key: "sk-cascade", Name: "cascade", ProviderIDs: []string{"p1"}}}
	l1 := newInboundTestApp(t, l1cfg)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer sk-cascade")
	rec := httptest.NewRecorder()
	l1.HandleProxy(rec, req)
	if rec.Code != 200 {
		t.Fatalf("cascade status = %d body=%s", rec.Code, rec.Body.String())
	}
	if l2Auth != "Bearer sk-cascade" {
		t.Fatalf("level 2 saw Authorization=%q, want client key", l2Auth)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["object"] != "chat.completion" {
		t.Fatalf("response wrong: %s", rec.Body.String())
	}
}

// TestCascadeProviderKeyWins 验证 provider.apiKey 优先于客户端密钥。
func TestCascadeProviderKeyWins(t *testing.T) {
	var l2Auth string
	l2srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l2Auth = r.Header.Get("Authorization")
		if l2Auth != "Bearer sk-level2" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"bad key"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer l2srv.Close()

	l1cfg := providerConfig(l2srv.URL, "chat")
	l1cfg.Providers[0].Models = []domain.Model{{ID: "m1"}}
	l1cfg.Providers[0].DefaultModel = "m1"
	l1cfg.Providers[0].APIKey = "sk-level2"
	l1cfg.EnableVirtualKey = false
	l1 := newInboundTestApp(t, l1cfg)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Authorization", "Bearer sk-client")
	rec := httptest.NewRecorder()
	l1.HandleProxy(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if l2Auth != "Bearer sk-level2" {
		t.Fatalf("level 2 saw Authorization=%q, want provider key", l2Auth)
	}
}
