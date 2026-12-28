package proxy

import (
	"encoding/json"
	"io"
	"regexp"
	"net/http"
	"net/http/httptest"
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

