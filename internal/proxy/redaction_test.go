package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"llmproxy/internal/domain"
)

func redactionConfig(baseURL, protocol string, redaction domain.Redaction) *domain.Config {
	cfg := providerConfig(baseURL, protocol)
	cfg.Redaction = redaction
	return cfg
}

func enforceRedaction(values ...domain.RedactionValue) domain.Redaction {
	t := true
	return domain.Redaction{
		Mode:                "enforce",
		Values:              values,
		BuiltinPatterns:     &t,
		InjectHint:          &t,
		RestoreResponses:    &t,
		IncludeProviderKeys: false,
	}
}

// The upstream must never see the literal secret, and the client must receive
// the real value back in the response (non-streaming). The upstream echoes the
// placeholder it received; the proxy restores it to the real secret.
func TestRedactionNonStreamRoundTrip(t *testing.T) {
	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	var upstreamBody map[string]any
	var seenPlaceholder string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &upstreamBody)
		if strings.Contains(string(raw), secret) {
			t.Errorf("secret leaked upstream: %s", raw)
		}
		// Find the placeholder the proxy sent so the response can echo it.
		for _, m := range upstreamBody["messages"].([]any) {
			obj, _ := m.(map[string]any)
			if obj["role"] == "user" {
				if txt, _ := obj["content"].(string); strings.Contains(txt, "SG_") {
					seenPlaceholder = regexp.MustCompile(`SG_(?:P(?:_[0-9]+)?|C|E)_[0-9a-f]{8}(?:[0-9a-f]{4})?_[A-Za-z0-9_@#%^&+=~!.*-]\*{6}[A-Za-z0-9_@#%^&+=~!.*-]`).FindString(txt)
				}
			}
		}
		resp := `{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"token is ` + seenPlaceholder + `"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(resp))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "GITHUB_TOKEN", Value: secret}))
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	app := newInboundTestApp(t, cfg)

	body := `{"model":"m1","messages":[{"role":"user","content":"use ` + secret + `"}]}`
	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) == false {
		t.Fatalf("response should carry restored secret, got: %s", rec.Body.String())
	}
	msgs, _ := upstreamBody["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("expected injected system hint, got %v", upstreamBody["messages"])
	}
	var sawHint, sawRedacted bool
	for _, m := range msgs {
		obj, _ := m.(map[string]any)
		if obj["role"] == "system" {
			if txt, _ := obj["content"].(string); strings.Contains(txt, "GITHUB_TOKEN=") && strings.Contains(txt, "Credentials available:") {
				sawHint = true
			}
		}
		if txt, _ := obj["content"].(string); regexp.MustCompile(`SG_(?:P(?:_[0-9]+)?|C|E)_[0-9a-f]{8}(?:[0-9a-f]{4})?_[A-Za-z0-9_@#%^&+=~!.*-]\*{6}[A-Za-z0-9_@#%^&+=~!.*-]`).MatchString(txt) && !strings.Contains(txt, secret) {
			sawRedacted = true
		}
	}
	if !sawHint || !sawRedacted {
		t.Fatalf("hint=%v redacted=%v upstream=%v", sawHint, sawRedacted, upstreamBody)
	}
}

// SSE chunks that split a placeholder across boundaries must still be restored
// and must never leak the placeholder to the client.
func TestRedactionStreamAcrossChunks(t *testing.T) {
	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	var placeholder string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if loc := regexp.MustCompile(`SG_(?:P(?:_[0-9]+)?|C|E)_[0-9a-f]{8}(?:[0-9a-f]{4})?_[A-Za-z0-9_@#%^&+=~!.*-]\*{6}[A-Za-z0-9_@#%^&+=~!.*-]`).FindString(string(raw)); loc != "" {
			placeholder = loc
		}
		if strings.Contains(string(raw), secret) {
			t.Errorf("secret leaked upstream: %s", raw)
		}
		if placeholder == "" {
			t.Errorf("no placeholder in upstream request: %s", raw)
			placeholder = "SG_P_00000000_a******z"
		}
		// Split the placeholder across three SSE chunks at arbitrary byte offsets.
		mid := len(placeholder) / 2
		chunks := []string{
			"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"key=",
			placeholder[:mid],
			placeholder[mid:] + "\"},\"finish_reason\":null}]}\n\n",
			"data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"m1\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n",
			"data: [DONE]\n\n",
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, c := range chunks {
			_, _ = w.Write([]byte(c))
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "GITHUB_TOKEN", Value: secret}))
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	app := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m1","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked to client: %s", out)
	}
	if !strings.Contains(out, secret) {
		t.Fatalf("restored secret missing from stream: %s", out)
	}
}

// Request bodies written to the system log (logBody) must contain placeholders,
// never the literal secret.
func TestRedactionLogBodyNeverContainsSecret(t *testing.T) {
	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "GITHUB_TOKEN", Value: secret}))
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	cfg.LogDetail = "all"
	cfg.LogBody = true
	app := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"use `+secret+`"}]}`))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Read system logs; none of the persisted proxy lines may contain the secret.
	sysLogs, _, err := app.Logger.System().Query("", "", "", 0, 500)
	if err != nil {
		t.Fatalf("query logs: %v", err)
	}
	if len(sysLogs) == 0 {
		t.Fatal("expected proxy logs to be written")
	}
	for _, l := range sysLogs {
		if strings.Contains(l.Message, secret) {
			t.Fatalf("secret leaked into system log: %s", l.Message)
		}
	}
}

// Claude-inbound system prompt must receive the credential hint even though the
// path is /v1/messages and system may be a content-block array.
func TestRedactionHintClaudeArraySystem(t *testing.T) {
	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	var upstream map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &upstream)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "GITHUB_TOKEN", Value: secret}))
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	app := newInboundTestApp(t, cfg)

	body := `{"model":"m1","max_tokens":32,"system":[{"type":"text","text":"be brief"}],"messages":[{"role":"user","content":"use ` + secret + `"}]}`
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	msgs, _ := upstream["messages"].([]any)
	if len(msgs) == 0 {
		t.Fatalf("no messages upstream: %v", upstream)
	}
	found := false
	for _, m := range msgs {
		obj, _ := m.(map[string]any)
		if obj["role"] != "system" {
			continue
		}
		if txt, _ := obj["content"].(string); strings.Contains(txt, "GITHUB_TOKEN=") {
			found = true
		}
	}
	if !found {
		t.Fatalf("claude hint missing upstream: %v", upstream)
	}
	raw, _ := json.Marshal(upstream)
	if strings.Contains(string(raw), secret) {
		t.Fatalf("secret leaked upstream: %s", raw)
	}
}

// Shadow mode must not rewrite the request or the response.
func TestRedactionShadowModePassesThrough(t *testing.T) {
	const secret = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	var upstream string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		upstream = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c1","object":"chat.completion","model":"m1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", domain.Redaction{
		Mode:   "shadow",
		Values: []domain.RedactionValue{{Name: "GITHUB_TOKEN", Value: secret}},
	})
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	app := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m1","messages":[{"role":"user","content":"use `+secret+`"}]}`))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(upstream, secret) {
		t.Fatalf("shadow mode should not rewrite body: %s", upstream)
	}
	stats := app.Redact.Current().StatsSnapshot()
	if stats["exact:GITHUB_TOKEN"] == 0 {
		t.Fatalf("shadow mode should count detections: %v", stats)
	}
}

var testPlaceholderRe = regexp.MustCompile(`SG_(?:P(?:_[0-9]+)?|C|E)_[0-9a-f]{8}(?:[0-9a-f]{4})?_[A-Za-z0-9_@#%^&+=~!.*-]\*{6}[A-Za-z0-9_@#%^&+=~!.*-]`)

func writeChatSSE(w http.ResponseWriter, content string, finish any) {
	b, _ := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion.chunk", "model": "m1",
		"choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"content": content}, "finish_reason": finish,
		}},
	})
	_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

// A placeholder split across separate SSE delta events (the normal shape of
// model token streaming) must still be restored before the client sees it.
func TestRedactionStreamSplitAcrossDeltaEvents(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	var placeholder string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		placeholder = testPlaceholderRe.FindString(string(raw))
		if placeholder == "" {
			t.Errorf("no placeholder in upstream request: %s", raw)
			return
		}
		if strings.Contains(string(raw), secret) {
			t.Errorf("secret leaked upstream: %s", raw)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		mid := len(placeholder) / 2
		writeChatSSE(w, "password=", nil)
		writeChatSSE(w, placeholder[:mid], nil)
		writeChatSSE(w, placeholder[mid:], nil)
		writeChatSSE(w, " done", "stop")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "MY_PASSWORD", Value: secret}))
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	app := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"m1","stream":true,"messages":[{"role":"user","content":"write the password to a file"}]}`))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked to client: %s", out)
	}
	if !strings.Contains(out, secret) {
		t.Fatalf("restored secret missing from stream: %s", out)
	}
}

// Claude tool_use arguments converted from a chat upstream: the placeholder
// inside input_json_delta is split across two Claude events and must be
// restored so the client writes the real password, not SG_....
func TestRedactionClaudeToolCallSplitRestored(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	var placeholder string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		placeholder = testPlaceholderRe.FindString(string(raw))
		if placeholder == "" {
			t.Errorf("no placeholder in upstream request: %s", raw)
			return
		}
		if strings.Contains(string(raw), secret) {
			t.Errorf("secret leaked upstream: %s", raw)
		}
		mid := len(placeholder) / 2
		args1 := `{"path":"/tmp/pw.txt","content":"` + placeholder[:mid]
		args2 := placeholder[mid:] + `"}`
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		chunks := []map[string]any{
			{"id": "c1", "object": "chat.completion.chunk", "model": "m1", "choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
					"index": 0, "id": "call_1", "type": "function",
					"function": map[string]any{"name": "write_file", "arguments": args1},
				}}}, "finish_reason": nil,
			}}},
			{"id": "c1", "object": "chat.completion.chunk", "model": "m1", "choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
					"index": 0, "function": map[string]any{"arguments": args2},
				}}}, "finish_reason": nil,
			}}},
			{"id": "c1", "object": "chat.completion.chunk", "model": "m1", "choices": []any{map[string]any{
				"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls",
			}}},
		}
		for _, chunk := range chunks {
			b, _ := json.Marshal(chunk)
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
			if fl != nil {
				fl.Flush()
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "MY_PASSWORD", Value: secret}))
	app := newInboundTestApp(t, cfg)

	body := `{"model":"claude-3-5-sonnet","max_tokens":100,"stream":true,"messages":[{"role":"user","content":"write the password to /tmp/pw.txt"}],"tools":[{"name":"write_file","input_schema":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}}}}]}`
	req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked to Claude client: %s", out)
	}
	var partial strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			continue
		}
		if ev.Type == "content_block_delta" && ev.Delta.Type == "input_json_delta" {
			partial.WriteString(ev.Delta.PartialJSON)
		}
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(partial.String()), &args); err != nil {
		t.Fatalf("accumulated input_json_delta invalid: %q: %v", partial.String(), err)
	}
	if args["content"] != secret {
		t.Fatalf("tool argument content = %q, want %q", args["content"], secret)
	}
}

// Responses streaming deltas split across events must also restore.
func TestRedactionResponsesStreamSplitAcrossDeltas(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	var placeholder string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		placeholder = testPlaceholderRe.FindString(string(raw))
		if placeholder == "" {
			t.Errorf("no placeholder in upstream request: %s", raw)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		mid := len(placeholder) / 2
		writeChatSSE(w, "password=", nil)
		writeChatSSE(w, placeholder[:mid], nil)
		writeChatSSE(w, placeholder[mid:], nil)
		writeChatSSE(w, "", "stop")
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	cfg := redactionConfig(srv.URL, "chat", enforceRedaction(domain.RedactionValue{Name: "MY_PASSWORD", Value: secret}))
	cfg.Providers[0].Models = domain.Models("m1")
	cfg.Providers[0].DefaultModel = "m1"
	app := newInboundTestApp(t, cfg)

	req := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"m1","stream":true,"input":"write the password to a file"}`))
	rec := httptest.NewRecorder()
	app.HandleProxy(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	out := rec.Body.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked to client: %s", out)
	}
	if !strings.Contains(out, secret) {
		t.Fatalf("restored secret missing from Responses stream: %s", out)
	}
}
