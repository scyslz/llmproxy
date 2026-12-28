package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"llmproxy/internal/circuit"
	"llmproxy/internal/config"
	"llmproxy/internal/domain"
	"llmproxy/internal/lazyhealth"
	"llmproxy/internal/logging"
	"llmproxy/internal/logstore"
)

func newInboundTestApp(t *testing.T, cfg *domain.Config) *App {
	t.Helper()
	tmp := t.TempDir()
	cm, err := config.New(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if err := cm.Replace(cfg); err != nil {
		t.Fatal(err)
	}
	reqStore, err := logstore.OpenRequest(tmp+"/requests.db", 100)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reqStore.Close() })
	sysStore, err := logstore.OpenSystem(tmp + "/system.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysStore.Close() })
	return &App{
		Cfg: cm, Breaker: circuit.NewBreaker(), Client: NewClient(),
		Logger: logging.New(cm, sysStore), ReqLog: reqStore, Health: lazyhealth.New(),
		Redact: newRedactionHolder(cm),
	}
}

func providerConfig(baseURL, protocol string) *domain.Config {
	return &domain.Config{
		Listen:           ":0",
		EnableVirtualKey: false,
		LogDetail:        "off",
		Providers: []domain.Provider{{
			ID: "p", Name: "P", BaseURL: baseURL, APIKey: "upstream-key",
			Enabled: true, Models: domain.Models("claude-3-5-sonnet"), DefaultModel: "claude-3-5-sonnet",
			Protocol: protocol, Timeout: 5000,
		}},
	}
}

func TestClaudeInboundToChatNonStream(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"claude-3-5-sonnet","choices":[{"index":0,"message":{"role":"assistant","content":"hello from chat"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`))
	}))
	defer srv.Close()

	a := newInboundTestApp(t, providerConfig(srv.URL, "chat"))
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":100,"system":"be brief","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "client-key")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q", gotPath)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("system/messages not converted: %v", gotBody["messages"])
	}
	var out struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if out.Type != "message" || out.StopReason != "end_turn" {
		t.Fatalf("claude response wrong: %s", rec.Body.String())
	}
	if len(out.Content) != 1 || out.Content[0].Text != "hello from chat" {
		t.Fatalf("content wrong: %s", rec.Body.String())
	}
}

func TestClaudeInboundStreamFromChat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, ev := range []string{
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"claude-3-5-sonnet\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Hel\"}}]}\n\n",
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"claude-3-5-sonnet\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"lo\"}}]}\n\n",
			"data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"claude-3-5-sonnet\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n",
			"data: [DONE]\n\n",
		} {
			_, _ = w.Write([]byte(ev))
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()

	a := newInboundTestApp(t, providerConfig(srv.URL, "chat"))
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "client-key")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"event: message_start", "event: content_block_start", "text_delta", "event: content_block_stop", "event: message_delta", "event: message_stop"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in stream:\n%s", want, body)
		}
	}
	var text string
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Text string `json:"text"`
			} `json:"delta"`
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev) == nil && ev.Type == "content_block_delta" {
			text += ev.Delta.Text
		}
	}
	if text != "Hello" {
		t.Fatalf("stream text = %q body=\n%s", text, body)
	}
}

func TestClaudeInboundPassthroughToClaudeUpstream(t *testing.T) {
	var gotPath, gotKey, gotVersion string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-3-5-sonnet","stop_reason":"end_turn","content":[{"type":"text","text":"native claude"}],"usage":{"input_tokens":1,"output_tokens":2}}`))
	}))
	defer srv.Close()

	cfg := providerConfig(srv.URL, "claude")
	cfg.EnableVirtualKey = true
	cfg.Keys = []domain.VirtualKey{{Key: "sk-ant-client", Name: "cc"}}
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "sk-ant-client")
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1/messages" || gotKey != "upstream-key" || gotVersion == "" {
		t.Fatalf("upstream request wrong: path=%q key=%q version=%q", gotPath, gotKey, gotVersion)
	}
	if gotBody["messages"] == nil {
		t.Fatalf("native claude body not forwarded: %v", gotBody)
	}
	if !strings.Contains(rec.Body.String(), "native claude") {
		t.Fatalf("upstream response not passed through: %s", rec.Body.String())
	}
}

func TestCountTokensEndpoint(t *testing.T) {
	a := newInboundTestApp(t, providerConfig("http://127.0.0.1:1", "chat"))
	req := httptest.NewRequest("POST", "/v1/messages/count_tokens", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hello world"}]}`))
	rec := httptest.NewRecorder()
	a.HandleCountTokens(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.InputTokens <= 0 {
		t.Fatalf("input_tokens = %d", out.InputTokens)
	}
}

func TestClaudeInboundFromResponsesNonStream(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","model":"claude-3-5-sonnet","status":"completed","output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello responses"}]}],"usage":{"input_tokens":3,"output_tokens":4,"total_tokens":7}}`))
	}))
	defer srv.Close()

	a := newInboundTestApp(t, providerConfig(srv.URL, "responses"))
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`))
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotPath != "/v1/responses" {
		t.Fatalf("upstream path = %q", gotPath)
	}
	if !strings.Contains(rec.Body.String(), `"type":"message"`) || !strings.Contains(rec.Body.String(), "hello responses") {
		t.Fatalf("claude response wrong: %s", rec.Body.String())
	}
}

func TestClaudeInboundStreamFromResponses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, ev := range []string{
			"event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\",\"model\":\"claude-3-5-sonnet\",\"created_at\":1700000000,\"status\":\"in_progress\"}}\n\n",
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Hi\"}\n\n",
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"model\":\"claude-3-5-sonnet\",\"created_at\":1700000000,\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"Hi\"}]}],\"usage\":{\"input_tokens\":3,\"output_tokens\":1,\"total_tokens\":4}}}\n\n",
		} {
			_, _ = w.Write([]byte(ev))
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()

	a := newInboundTestApp(t, providerConfig(srv.URL, "responses"))
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"event: message_start", "text_delta", "event: message_stop"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in:\n%s", want, body)
		}
	}
	if !strings.Contains(body, `"text":"Hi"`) {
		t.Fatalf("text lost:\n%s", body)
	}
}

func TestClaudeInboundStripsAutoModelPrefix(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		gotModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"cn:deepseek-v4-pro","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := providerConfig(srv.URL, "chat")
	cfg.Providers[0].Models = []domain.Model{{ID: "cn:deepseek-v4-pro"}}
	cfg.Providers[0].DefaultModel = "cn:deepseek-v4-pro"
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-cn:deepseek-v4-pro","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "client-key")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotModel != "cn:deepseek-v4-pro" {
		t.Fatalf("upstream model = %q, want cn:deepseek-v4-pro", gotModel)
	}
}

func TestClaudeInboundKeepsRealClaudeModel(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(b, &body)
		gotModel, _ = body["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","model":"claude-3-5-sonnet","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := providerConfig(srv.URL, "chat")
	cfg.Providers[0].Models = []domain.Model{{ID: "claude-3-5-sonnet"}}
	cfg.Providers[0].DefaultModel = "claude-3-5-sonnet"
	a := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("x-api-key", "client-key")
	rec := httptest.NewRecorder()
	a.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if gotModel != "claude-3-5-sonnet" {
		t.Fatalf("real claude model must not be stripped, got %q", gotModel)
	}
}
