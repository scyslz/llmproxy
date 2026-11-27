package proxy

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"llmproxy/internal/domain"
)

func TestModelsAnthropicShape(t *testing.T) {
	cfg := providerConfig("http://127.0.0.1:1", "chat")
	cfg.Providers[0].Models = []domain.Model{{ID: "claude-3-5-sonnet"}, {ID: "claude-3-5-haiku"}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("GET", "/v1/models?limit=1", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("x-api-key", "client-key")
	rec := httptest.NewRecorder()
	a.HandleModels(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data    []map[string]any `json:"data"`
		HasMore bool             `json:"has_more"`
		FirstID string           `json:"first_id"`
		LastID  string           `json:"last_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data) != 1 || out.HasMore != true {
		t.Fatalf("pagination wrong: %s", rec.Body.String())
	}
	if out.Data[0]["type"] != "model" || out.Data[0]["id"] == "" || out.Data[0]["display_name"] == "" || out.Data[0]["created_at"] == "" {
		t.Fatalf("anthropic model item wrong: %v", out.Data[0])
	}
	if out.FirstID == "" || out.LastID == "" {
		t.Fatalf("first/last id missing: %s", rec.Body.String())
	}

	// OpenAI 客户端仍拿到原结构。
	req2 := httptest.NewRequest("GET", "/v1/models", nil)
	rec2 := httptest.NewRecorder()
	a.HandleModels(rec2, req2)
	var openai struct {
		Object string           `json:"object"`
		Data   []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &openai); err != nil {
		t.Fatal(err)
	}
	if openai.Object != "list" || len(openai.Data) == 0 || openai.Data[0]["object"] != "model" {
		t.Fatalf("openai shape broken: %s", rec2.Body.String())
	}
}

func TestModelByIDAnthropicShape(t *testing.T) {
	cfg := providerConfig("http://127.0.0.1:1", "chat")
	cfg.Providers[0].Models = []domain.Model{{ID: "claude-3-5-sonnet"}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("GET", "/v1/models/claude-3-5-sonnet", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()
	a.HandleModelByID(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["type"] != "model" || out["id"] != "claude-3-5-sonnet" {
		t.Fatalf("model retrieve wrong: %s", rec.Body.String())
	}

	req2 := httptest.NewRequest("GET", "/v1/models/missing", nil)
	req2.Header.Set("anthropic-version", "2023-06-01")
	rec2 := httptest.NewRecorder()
	a.HandleModelByID(rec2, req2)
	if rec2.Code != 404 {
		t.Fatalf("missing model status = %d body=%s", rec2.Code, rec2.Body.String())
	}
	var errBody struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec2.Body.Bytes(), &errBody); err != nil || errBody.Type != "error" {
		t.Fatalf("anthropic error shape wrong: %s", rec2.Body.String())
	}
}

func TestModelsAnthropicAddsClaudePrefix(t *testing.T) {
	cfg := providerConfig("http://127.0.0.1:1", "chat")
	cfg.Providers[0].Models = []domain.Model{{ID: "cn:deepseek-v4-pro"}, {ID: "claude-3-5-sonnet"}, {ID: "my-anthropic-proxy"}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()
	a.HandleModels(rec, req)
	body := rec.Body.String()
	for _, want := range []string{`"claude-cn:deepseek-v4-pro"`, `"claude-3-5-sonnet"`, `"my-anthropic-proxy"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	if strings.Contains(body, `"id":"claude-my-anthropic-proxy"`) {
		t.Fatalf("already-anthropic id must not be prefixed: %s", body)
	}

	// OpenAI 客户端仍看到真实 ID。
	req2 := httptest.NewRequest("GET", "/v1/models", nil)
	rec2 := httptest.NewRecorder()
	a.HandleModels(rec2, req2)
	if !strings.Contains(rec2.Body.String(), `"id":"cn:deepseek-v4-pro"`) {
		t.Fatalf("openai view must keep real id: %s", rec2.Body.String())
	}
}
