package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"llmproxy/internal/config"
	"llmproxy/internal/domain"
	"llmproxy/internal/logging"
	"llmproxy/internal/logstore"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "logs")
	sys, err := logstore.OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	req, err := logstore.OpenRequest(dir, 1000)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	t.Cleanup(func() { sys.Close(); req.Close() })

	cfg := &domain.Config{Listen: ":3000", MaxLogSizeMB: 2, MaxRequestLogs: 1000, ActiveLogFile: 1}
	cfgDir := t.TempDir()
	mgr, err := config.New(cfgDir)
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	_ = mgr.Replace(cfg)

	return &Manager{Cfg: mgr, SysStore: sys, ReqStore: req, Log: logging.New(mgr, sys)}
}

func doGet(m *Manager, path string) (*httptest.ResponseRecorder, *http.Request) {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	w := httptest.NewRecorder()
	return w, req
}

func TestHandleListRequestLogs(t *testing.T) {
	m := newTestManager(t)
	base := time.Now().UnixMilli()
	ins := func(ts int64, id, key, model string, status int) {
		_ = m.ReqStore.Insert(&logstore.RequestLog{
			ID: id, Timestamp: time.UnixMilli(ts).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: key, Model: model, Provider: "p", TotalTokens: 10, Status: status,
		})
	}
	ins(base, "id-1", "alice", "gpt", 200)
	ins(base+1, "id-2", "bob", "claude", 500)

	w, req := doGet(m, "/api/request-logs?limit=10")
	m.HandleListRequestLogs(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	var logs []logstore.RequestLog
	if err := json.Unmarshal(w.Body.Bytes(), &logs); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(logs) != 2 {
		t.Fatalf("len = %d, want 2", len(logs))
	}
	if logs[0].ID != "id-2" {
		t.Fatalf("newest first wrong: %s", logs[0].ID)
	}

	// status filter
	w2, req2 := doGet(m, "/api/request-logs?status=2xx")
	m.HandleListRequestLogs(w2, req2)
	var f []logstore.RequestLog
	_ = json.Unmarshal(w2.Body.Bytes(), &f)
	if len(f) != 1 || f[0].ID != "id-1" {
		t.Fatalf("2xx filter wrong: %+v", f)
	}

	// time range filter (from)
	from := time.UnixMilli(base + 1).UTC().Format("2006-01-02T15:04:05.000Z")
	w3, req3 := doGet(m, "/api/request-logs?from="+from)
	m.HandleListRequestLogs(w3, req3)
	var t2 []logstore.RequestLog
	_ = json.Unmarshal(w3.Body.Bytes(), &t2)
	if len(t2) != 1 || t2[0].ID != "id-2" {
		t.Fatalf("from filter wrong: %+v", t2)
	}
}

func TestHandleRequestLogsStats(t *testing.T) {
	m := newTestManager(t)
	base := time.Now().UnixMilli()
	ins := func(ts int64, id string, pt, ct, cached int) {
		_ = m.ReqStore.Insert(&logstore.RequestLog{
			ID: id, Timestamp: time.UnixMilli(ts).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: "k", Model: "m", PromptTokens: pt, CompletionToks: ct, CachedTokens: cached, TotalTokens: pt + ct,
		})
	}
	ins(base, "id-1", 10, 20, 5)
	ins(base+1, "id-2", 100, 50, 0)

	w, req := doGet(m, "/api/request-logs/stats")
	m.HandleRequestLogsStats(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d", w.Code)
	}
	var out map[string]int64
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out["count"] != 2 || out["promptTokens"] != 110 || out["completionTokens"] != 70 || out["cachedTokens"] != 5 || out["totalTokens"] != 180 {
		t.Fatalf("stats wrong: %+v", out)
	}
}

func TestHandleLogsStatus(t *testing.T) {
	m := newTestManager(t)
	rid := "req-x"
	_ = m.SysStore.Insert(time.Now().UnixMilli(), "info", "proxy", 1, "log", &rid)

	w, req := doGet(m, "/api/logs/status")
	m.HandleLogsStatus(w, req)
	var out map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out["totalLogs"].(float64) != 1 {
		t.Fatalf("totalLogs = %v, want 1", out["totalLogs"])
	}
	if out["maxLogSizeMB"].(float64) != 2 {
		t.Fatalf("maxLogSizeMB = %v, want 2", out["maxLogSizeMB"])
	}
	if out["totalSize"].(float64) <= 0 {
		t.Fatalf("totalSize should be > 0")
	}
}

func TestResolveLogDetailRealtime(t *testing.T) {
	m := newTestManager(t)
	base := time.Now().UnixMilli()
	_ = m.ReqStore.Insert(&logstore.RequestLog{
		ID: "id-1", Timestamp: time.UnixMilli(base).UTC().Format("2006-01-02T15:04:05.000Z"),
		KeyName: "k", Model: "m", RequestID: "req-1", HasDetail: true,
	})
	_ = m.ReqStore.Insert(&logstore.RequestLog{
		ID: "id-2", Timestamp: time.UnixMilli(base + 1).UTC().Format("2006-01-02T15:04:05.000Z"),
		KeyName: "k", Model: "m", RequestID: "req-2", HasDetail: true,
	})

	// no system logs yet -> both should resolve to false
	w, req := doGet(m, "/api/request-logs?limit=10")
	m.HandleListRequestLogs(w, req)
	var logs []logstore.RequestLog
	_ = json.Unmarshal(w.Body.Bytes(), &logs)
	if logs[0].HasDetail || logs[1].HasDetail {
		t.Fatalf("hasDetail should be false without system logs: %+v", logs)
	}

	// add system log for req-1
	rid := "req-1"
	_ = m.SysStore.Insert(time.Now().UnixMilli(), "info", "proxy", 1, "x", &rid)

	w2, req2 := doGet(m, "/api/request-logs?limit=10")
	m.HandleListRequestLogs(w2, req2)
	var logs2 []logstore.RequestLog
	_ = json.Unmarshal(w2.Body.Bytes(), &logs2)
	// newest (id-2/req-2) has no system logs -> false; id-1/req-1 has -> true
	if logs2[0].HasDetail {
		t.Fatalf("id-2 should resolve to false: %+v", logs2[0])
	}
	if !logs2[1].HasDetail {
		t.Fatalf("id-1 should resolve to true: %+v", logs2[1])
	}
}

func TestHandleUpdateSettingsMaxRequestBodyMB(t *testing.T) {
	m := newTestManager(t)
	body, _ := json.Marshal(map[string]int{"maxRequestBodyMB": 32})
	req := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(body))
	w := httptest.NewRecorder()
	m.HandleUpdateSettings(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var out map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out["maxRequestBodyMB"].(float64) != 32 {
		t.Fatalf("maxRequestBodyMB = %v, want 32", out["maxRequestBodyMB"])
	}
	if m.Cfg.Get().MaxRequestBodyMB != 32 {
		t.Fatalf("config maxRequestBodyMB = %d, want 32", m.Cfg.Get().MaxRequestBodyMB)
	}
}

func TestHandleUpdateSettingsAllowedIPs(t *testing.T) {
	m := newTestManager(t)
	body, _ := json.Marshal(map[string]interface{}{
		"allowedIps": []string{"127.0.0.1", "10.0.0.0/8"},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(body))
	w := httptest.NewRecorder()
	m.HandleUpdateSettings(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	cfg := m.Cfg.Get()
	if len(cfg.AllowedIPs) != 2 || cfg.AllowedIPs[0] != "127.0.0.1" || cfg.AllowedIPs[1] != "10.0.0.0/8" {
		t.Fatalf("allowedIps = %#v", cfg.AllowedIPs)
	}

	bad, _ := json.Marshal(map[string]interface{}{"allowedIps": []string{"not-an-ip"}})
	w2 := httptest.NewRecorder()
	m.HandleUpdateSettings(w2, httptest.NewRequest(http.MethodPut, "/api/settings", bytes.NewReader(bad)))
	if w2.Code != 400 {
		t.Fatalf("invalid CIDR status = %d, want 400", w2.Code)
	}
}

func postJSON(m *Manager, path, body string, handler func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func putJSON(m *Manager, path, body string, handler func(http.ResponseWriter, *http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPut, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler(w, req)
	return w
}

func TestHandleCreateKeyWithCustomKey(t *testing.T) {
	m := newTestManager(t)
	w := postJSON(m, "/api/keys", `{"name":"custom","key":"my-own_key.1","providerIds":["all"]}`, m.HandleCreateKey)
	if w.Code != 201 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var created domain.VirtualKey
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Custom values get the fixed prefix prepended when missing.
	if created.Key != "sk-proxy-my-own_key.1" {
		t.Fatalf("key = %q, want sk-proxy-my-own_key.1", created.Key)
	}
	cfg := m.Cfg.Get()
	if len(cfg.Keys) != 1 || cfg.Keys[0].Key != "sk-proxy-my-own_key.1" {
		t.Fatalf("stored keys = %+v", cfg.Keys)
	}

	// Already-prefixed values are stored verbatim (prefix never duplicated).
	w2 := postJSON(m, "/api/keys", `{"name":"prefixed","key":"sk-proxy-team-a"}`, m.HandleCreateKey)
	if w2.Code != 201 {
		t.Fatalf("prefixed status = %d, body = %s", w2.Code, w2.Body.String())
	}
	var prefixed domain.VirtualKey
	_ = json.Unmarshal(w2.Body.Bytes(), &prefixed)
	if prefixed.Key != "sk-proxy-team-a" {
		t.Fatalf("key = %q, want unchanged sk-proxy-team-a", prefixed.Key)
	}

	// Duplicate custom key is rejected and does not append.
	w3 := postJSON(m, "/api/keys", `{"name":"dup","key":"sk-proxy-my-own_key.1"}`, m.HandleCreateKey)
	if w3.Code != 409 {
		t.Fatalf("duplicate status = %d, want 409", w3.Code)
	}
	if got := len(m.Cfg.Get().Keys); got != 2 {
		t.Fatalf("keys after duplicate = %d, want 2", got)
	}

	// Invalid custom key is rejected.
	w4 := postJSON(m, "/api/keys", `{"name":"bad","key":"bad key"}`, m.HandleCreateKey)
	if w4.Code != 400 {
		t.Fatalf("invalid status = %d, want 400", w4.Code)
	}
}

func TestHandleCreateKeyAlwaysUsesFixedPrefix(t *testing.T) {
	m := newTestManager(t)

	// The prefix is no longer configurable; a legacy keyPrefix field is ignored
	// and never exposed by the settings API.
	w := putJSON(m, "/api/settings", `{"keyPrefix":"sk-mine-"}`, m.HandleUpdateSettings)
	if w.Code != 200 {
		t.Fatalf("settings status = %d, body = %s", w.Code, w.Body.String())
	}
	var settings map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &settings)
	if _, ok := settings["keyPrefix"]; ok {
		t.Fatal("settings must not expose keyPrefix")
	}

	w2 := postJSON(m, "/api/keys", `{"name":"gen","providerIds":["all"]}`, m.HandleCreateKey)
	if w2.Code != 201 {
		t.Fatalf("create status = %d, body = %s", w2.Code, w2.Body.String())
	}
	var created domain.VirtualKey
	_ = json.Unmarshal(w2.Body.Bytes(), &created)
	if len(created.Key) <= len("sk-proxy-") || created.Key[:len("sk-proxy-")] != "sk-proxy-" {
		t.Fatalf("generated key = %q, want sk-proxy- prefix", created.Key)
	}
}

func TestHandleCreateProviderSanitizesModelEntries(t *testing.T) {
	m := newTestManager(t)
	body := `{"id":"p1","name":"P1","baseUrl":"http://up","models":[
		{"id":" m1 ","contextLength":128000,"maxOutputTokens":16384},
		{"id":"m1"},
		{"id":""},
		{"id":"m2","maxOutputTokens":-5,"protocol":"bogus"}
	]}`
	w := postJSON(m, "/api/providers", body, m.HandleCreateProvider)
	if w.Code != 201 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	var created domain.Provider
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(created.Models) != 2 {
		t.Fatalf("models = %+v, want 2 entries", created.Models)
	}
	if created.Models[0].ID != "m1" || created.Models[0].ContextLength != 128000 || created.Models[0].MaxOutputTokens != 16384 {
		t.Fatalf("first model = %+v", created.Models[0])
	}
	if created.Models[1].ID != "m2" || created.Models[1].MaxOutputTokens != 0 || created.Models[1].Protocol != "" {
		t.Fatalf("second model not sanitized: %+v", created.Models[1])
	}
}

func TestHandleUpdateProviderClearsProbedProtocols(t *testing.T) {
	m := newTestManager(t)
	if err := m.Cfg.Update(func(c *domain.Config) {
		c.Providers = append(c.Providers, domain.Provider{
			ID: "p1", Name: "P1", BaseURL: "http://up", Enabled: true,
			Models: []domain.Model{
				{ID: "m1", ContextLength: 1000, Protocol: "responses"},
				{ID: "m2", Protocol: "chat"},
			},
		})
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	w := putJSON(m, "/api/providers/p1", `{"models":[{"id":"m1","contextLength":2000},{"id":"m2"}]}`, func(w http.ResponseWriter, r *http.Request) {
		m.HandleUpdateProvider(w, r, "p1")
	})
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	cfg := m.Cfg.Get()
	p := cfg.Providers[0]
	if len(p.Models) != 2 || p.Models[0].ContextLength != 2000 {
		t.Fatalf("models not updated: %+v", p.Models)
	}
	for _, model := range p.Models {
		if model.Protocol != "" {
			t.Fatalf("probed protocol was not cleared on save: %+v", model)
		}
	}
}

func TestHandleUpdateSettingsRedactionNestedAndLegacy(t *testing.T) {
	m := newTestManager(t)

	// Legacy flat keys.
	w := putJSON(m, "/api/settings", `{"redactionMode":"shadow","secretValues":[{"name":"GH","value":"ghp_abc"},{"name":"EMPTY"}],"redactionAllowlist":["example"]}`, m.HandleUpdateSettings)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	cfg := m.Cfg.Get()
	if cfg.Redaction.Mode != "shadow" {
		t.Fatalf("mode = %q", cfg.Redaction.Mode)
	}
	if len(cfg.Redaction.Values) != 1 || cfg.Redaction.Values[0].Name != "GH" || cfg.Redaction.Values[0].Value != "ghp_abc" {
		t.Fatalf("values = %+v", cfg.Redaction.Values)
	}
	if len(cfg.Redaction.Allowlist) != 1 {
		t.Fatalf("allowlist = %+v", cfg.Redaction.Allowlist)
	}

	// Settings API must never return literal secret values.
	var settings map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &settings)
	raw, _ := json.Marshal(settings)
	if strings.Contains(string(raw), "ghp_abc") {
		t.Fatalf("settings response leaked secret value: %s", raw)
	}
	red, _ := settings["redaction"].(map[string]any)
	if red == nil || red["mode"] != "shadow" {
		t.Fatalf("redaction block missing: %v", settings)
	}

	// Nested redaction object toggles booleans and patterns.
	w2 := putJSON(m, "/api/settings", `{"redaction":{"mode":"enforce","includeProviderKeys":true,"builtinPatterns":false,"injectHint":false,"restoreResponses":false,"patterns":[{"name":"good","pattern":"XYZ-[0-9]+"},{"name":"bad","pattern":"("}]}}`, m.HandleUpdateSettings)
	if w2.Code != 200 {
		t.Fatalf("status = %d body=%s", w2.Code, w2.Body.String())
	}
	cfg = m.Cfg.Get()
	r := cfg.Redaction
	if r.Mode != "enforce" || !r.IncludeProviderKeys || r.BuiltinPatterns == nil || *r.BuiltinPatterns || r.InjectHint == nil || *r.InjectHint || r.RestoreResponses == nil || *r.RestoreResponses {
		t.Fatalf("nested toggles wrong: %+v", r)
	}
	if len(r.Patterns) != 1 || r.Patterns[0].Name != "good" || r.Patterns[0].Pattern != "XYZ-[0-9]+" {
		t.Fatalf("invalid pattern was not filtered: %+v", r.Patterns)
	}
}

func TestHandleUpdateSettingsRedactionPatternsGroupRoundTrip(t *testing.T) {
	m := newTestManager(t)
	w := putJSON(m, "/api/settings", `{"redaction":{"patterns":[{"name":"cjk","pattern":"\\p{Han}[ \\t]*([A-Za-z0-9_]{4,})","group":1}]}}`, m.HandleUpdateSettings)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	w2, req := doGet(m, "/api/settings")
	m.HandleGetSettings(w2, req)
	if w2.Code != 200 {
		t.Fatalf("GET status = %d", w2.Code)
	}
	var settings map[string]any
	if err := json.Unmarshal(w2.Body.Bytes(), &settings); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	red, _ := settings["redaction"].(map[string]any)
	patterns, _ := red["patterns"].([]any)
	if len(patterns) != 1 {
		t.Fatalf("patterns missing from settings: %s", w2.Body.String())
	}
	p0, _ := patterns[0].(map[string]any)
	if p0["pattern"] != `\p{Han}[ \t]*([A-Za-z0-9_]{4,})` || p0["group"] != float64(1) {
		t.Fatalf("pattern not round-tripped: %+v", p0)
	}
}

func TestRedactionSettingsNeverSerializePlaintext(t *testing.T) {
	m := newTestManager(t)
	if err := m.Cfg.Update(func(c *domain.Config) {
		c.Redaction.Mode = "enforce"
		c.Redaction.Values = []domain.RedactionValue{{Name: "GH", Value: "ghp_supersecret"}, {Name: "OPENAI", Env: "OPENAI_API_KEY"}}
	}); err != nil {
		t.Fatal(err)
	}
	w, req := doGet(m, "/api/settings")
	m.HandleGetSettings(w, req)
	if strings.Contains(w.Body.String(), "ghp_supersecret") {
		t.Fatalf("GET /api/settings leaked secret: %s", w.Body.String())
	}
	var settings domain.Settings
	if err := json.Unmarshal(w.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Redaction.Mode != "enforce" || len(settings.Redaction.Values) != 2 {
		t.Fatalf("settings redaction wrong: %+v", settings.Redaction)
	}
	if settings.Redaction.Values[0].Value != "" || settings.Redaction.Values[1].Env != "OPENAI_API_KEY" {
		t.Fatalf("values should carry names/env only: %+v", settings.Redaction.Values)
	}
}

func TestHandleUpdateSettingsKeepsStoredSecretWhenBlank(t *testing.T) {
	m := newTestManager(t)
	if err := m.Cfg.Update(func(c *domain.Config) {
		c.Redaction.Values = []domain.RedactionValue{{Name: "GH", Value: "ghp_keepme"}}
	}); err != nil {
		t.Fatal(err)
	}
	// Simulate the dashboard re-saving the masked row without a new value.
	w := putJSON(m, "/api/settings", `{"secretValues":[{"name":"GH"}]}`, m.HandleUpdateSettings)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	cfg := m.Cfg.Get()
	if len(cfg.Redaction.Values) != 1 || cfg.Redaction.Values[0].Value != "ghp_keepme" {
		t.Fatalf("stored secret was erased: %+v", cfg.Redaction.Values)
	}
	// Explicitly replacing the value works.
	w2 := putJSON(m, "/api/settings", `{"secretValues":[{"name":"GH","value":"ghp_new"}]}`, m.HandleUpdateSettings)
	if w2.Code != 200 {
		t.Fatalf("status = %d", w2.Code)
	}
	if got := m.Cfg.Get().Redaction.Values[0].Value; got != "ghp_new" {
		t.Fatalf("value not updated: %q", got)
	}
}

func TestHandleUpdateSettingsEntropy(t *testing.T) {
	m := newTestManager(t)
	w := putJSON(m, "/api/settings", `{"redaction":{"mode":"shadow","entropyDetection":true,"entropyMinLength":18,"entropyMinChars":6}}`, m.HandleUpdateSettings)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	r := m.Cfg.Get().Redaction
	if r.EntropyDetection == nil || !*r.EntropyDetection || r.EntropyMinLength != 18 || r.EntropyMinChars != 6 {
		t.Fatalf("entropy update failed: %+v", r)
	}
	// Out-of-range thresholds are ignored, not stored.
	w2 := putJSON(m, "/api/settings", `{"redaction":{"entropyMinLength":2,"entropyMinChars":1}}`, m.HandleUpdateSettings)
	if w2.Code != 200 {
		t.Fatalf("status = %d", w2.Code)
	}
	r = m.Cfg.Get().Redaction
	if r.EntropyMinLength != 18 || r.EntropyMinChars != 6 {
		t.Fatalf("invalid thresholds were stored: %+v", r)
	}
}

func TestHandleRedactionTestPreview(t *testing.T) {
	m := newTestManager(t)
	m.Cfg.Update(func(c *domain.Config) {
		c.Redaction.Mode = "enforce"
		tr := true
		c.Redaction.BuiltinPatterns = &tr
	})
	body := `{"text":"你好啊 abcggf234mjjj","redaction":{"patterns":[{"name":"cjk","pattern":"\\p{Han}[ \\t]*([A-Za-z0-9_]{4,})","group":1}]}}`
	w := postJSON(m, "/api/redaction/test", body, m.HandleRedactionTest)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		Redacted string         `json:"redacted"`
		Changed  bool           `json:"changed"`
		Rules    map[string]int `json:"rules"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Changed || out.Redacted == "你好啊 abcggf234mjjj" {
		t.Fatalf("expected preview redaction, got %+v", out)
	}
	if out.Rules["cjk"] == 0 {
		t.Fatalf("expected cjk rule hit, got %+v", out.Rules)
	}
	// Unsaved preview must not mutate live config.
	if len(m.Cfg.Get().Redaction.Patterns) != 0 {
		t.Fatalf("test mutated live config: %+v", m.Cfg.Get().Redaction.Patterns)
	}
}

func TestHandleRedactionTestBuiltinKeyword(t *testing.T) {
	m := newTestManager(t)
	m.Cfg.Update(func(c *domain.Config) {
		c.Redaction.Mode = "enforce"
		tr := true
		c.Redaction.BuiltinPatterns = &tr
	})
	body := `{"text":"client secret dsdsd12 and 我的密码dsdsd12"}`
	w := postJSON(m, "/api/redaction/test", body, m.HandleRedactionTest)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var out struct {
		Redacted string         `json:"redacted"`
		Changed  bool           `json:"changed"`
		Rules    map[string]int `json:"rules"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !out.Changed || strings.Contains(out.Redacted, "dsdsd12") {
		t.Fatalf("expected keyword redaction, got %+v", out)
	}
	if out.Rules["keyword-credential"] < 1 || out.Rules["credential-assignment-cjk-bare"] < 1 {
		t.Fatalf("expected builtin keyword hits, got %+v", out.Rules)
	}
	falsePos := postJSON(m, "/api/redaction/test", `{"text":"client secret policy"}`, m.HandleRedactionTest)
	var fp struct {
		Changed bool `json:"changed"`
	}
	if err := json.Unmarshal(falsePos.Body.Bytes(), &fp); err != nil {
		t.Fatalf("decode false positive: %v", err)
	}
	if fp.Changed {
		t.Fatalf("false positive: %s", falsePos.Body.String())
	}
}

func TestHandleRequestLogModels(t *testing.T) {
	m := newTestManager(t)
	base := time.Now().UnixMilli()
	for i, model := range []string{"gpt-4o", "claude-3", "gpt-4o"} {
		_ = m.ReqStore.Insert(&logstore.RequestLog{
			ID: "m-" + string(rune('a'+i)), Timestamp: time.UnixMilli(base + int64(i)).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: "k", Model: model, Status: 200,
		})
	}
	w, req := doGet(m, "/api/request-logs/models")
	m.HandleRequestLogModels(w, req)
	if w.Code != 200 {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var models []string
	if err := json.Unmarshal(w.Body.Bytes(), &models); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(models) != 2 || models[0] != "claude-3" || models[1] != "gpt-4o" {
		t.Fatalf("models = %v, want [claude-3 gpt-4o]", models)
	}
}
