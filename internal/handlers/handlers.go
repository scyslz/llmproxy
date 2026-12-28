package handlers

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"llmproxy/internal/auth"
	"llmproxy/internal/config"
	"llmproxy/internal/domain"
	"llmproxy/internal/logging"
	"llmproxy/internal/logstore"
	"llmproxy/internal/proxy"
	"llmproxy/internal/redact"
)

// Manager 持有管理 API 所需的所有依赖。
type Manager struct {
	Cfg      *config.Manager
	SysStore *logstore.SystemStore
	ReqStore *logstore.RequestStore
	Log      *logging.Logger
	Auth     *auth.Admin
	ProxyApp *proxy.App
}

// NewManager 构造管理 API 处理者。
func NewManager(cfg *config.Manager, sys *logstore.SystemStore, req *logstore.RequestStore,
	log *logging.Logger, adm *auth.Admin, app *proxy.App) *Manager {
	return &Manager{Cfg: cfg, SysStore: sys, ReqStore: req, Log: log, Auth: adm, ProxyApp: app}
}

// --- Admin ---

func (m *Manager) HandleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request"})
		return
	}
	cfg := m.Cfg.Get()
	if !cfg.EnableAdminAuth {
		writeJSON(w, 200, map[string]interface{}{"success": true, "token": "no-auth-required", "enableAdminAuth": false})
		return
	}
	if m.Auth.Blocked() {
		m.Log.Log(logging.LevelWarn, "Login blocked: too many failed attempts (5 in 10 minutes). Restart required.", "system", "")
		writeJSON(w, 429, map[string]string{"error": "Too many failed login attempts. Service restart required."})
		return
	}
	target := cfg.AdminPassword
	if target == "" {
		target = "admin"
	}
	if body.Password == target {
		m.Auth.ResetFailures()
		token := m.Auth.CreateSession()
		m.Log.Log(logging.LevelInfo, "Admin login successful.", "system", "")
		writeJSON(w, 200, map[string]interface{}{"success": true, "token": token, "enableAdminAuth": true})
		return
	}
	m.Auth.RecordFailure()
	m.Log.Log(logging.LevelWarn, "Failed admin login attempt ("+itoa(m.Auth.FailureCount())+"/5 in 10 minutes).", "system", "")
	writeJSON(w, 401, map[string]string{"error": "Invalid admin password"})
}

func (m *Manager) HandleLogout(w http.ResponseWriter, r *http.Request) {
	token := extractToken(r)
	if token != "" {
		m.Auth.Destroy(token)
	}
	m.Log.Log(logging.LevelInfo, "Admin logged out.", "system", "")
	writeJSON(w, 200, map[string]interface{}{"success": true})
}

func (m *Manager) HandleStatus(w http.ResponseWriter, r *http.Request) {
	cfg := m.Cfg.Get()
	token := extractToken(r)
	authenticated := !cfg.EnableAdminAuth || m.Auth.Validate(token)
	writeJSON(w, 200, map[string]interface{}{
		"enableAdminAuth": cfg.EnableAdminAuth,
		"isAuthenticated": authenticated,
	})
}

// --- Providers ---

func (m *Manager) HandleListProviders(w http.ResponseWriter, _ *http.Request) {
	cfg := m.Cfg.Get()
	writeJSON(w, 200, cfg.Providers)
}

func (m *Manager) HandleCreateProvider(w http.ResponseWriter, r *http.Request) {
	var p domain.Provider
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	if p.ID == "" || p.Name == "" || p.BaseURL == "" {
		writeJSON(w, 400, map[string]string{"error": "Missing required fields (id, name, baseUrl)"})
		return
	}
	p.Enabled = false
	p.Models = domain.SanitizeModels(p.Models)
	// 新建时清空已探测的模型协议，等待重新探测
	for i := range p.Models {
		p.Models[i].Protocol = ""
	}
	if err := m.Cfg.Update(func(c *domain.Config) {
		c.Providers = append(c.Providers, p)
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	m.Log.Log(logging.LevelInfo, "Created provider: "+p.Name+" ("+p.ID+")", "system", "")
	writeJSON(w, 201, p)
}

func (m *Manager) HandleGetProvider(w http.ResponseWriter, r *http.Request, id string) {
	cfg := m.Cfg.Get()
	for _, p := range cfg.Providers {
		if p.ID == id {
			writeJSON(w, 200, p)
			return
		}
	}
	writeJSON(w, 404, map[string]string{"error": "Provider not found"})
}

func (m *Manager) HandleUpdateProvider(w http.ResponseWriter, r *http.Request, id string) {
	var body map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Providers {
			if c.Providers[i].ID == id {
				applyPatch(&c.Providers[i], body)
				c.Providers[i].ID = id // prevent id change
				// 保存时清空已探测的模型协议，等待重新探测
				for j := range c.Providers[i].Models {
					c.Providers[i].Models[j].Protocol = ""
				}
				break
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	cfg := m.Cfg.Get()
	for _, p := range cfg.Providers {
		if p.ID == id {
			m.Log.Log(logging.LevelInfo, "Updated provider: "+p.Name+" ("+p.ID+")", "system", "")
			writeJSON(w, 200, p)
			return
		}
	}
	writeJSON(w, 404, map[string]string{"error": "Provider not found"})
}

// parseModels converts a JSON "models" array into provider model entries.
// Unknown fields are ignored; ids are trimmed and deduped by SanitizeModels.
func parseModels(arr []interface{}) []domain.Model {
	out := make([]domain.Model, 0, len(arr))
	for _, item := range arr {
		obj, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		var m domain.Model
		if s, ok := obj["id"].(string); ok {
			m.ID = s
		}
		if n, ok := obj["contextLength"].(float64); ok {
			m.ContextLength = int(n)
		}
		if n, ok := obj["maxOutputTokens"].(float64); ok {
			m.MaxOutputTokens = int(n)
		}
		if s, ok := obj["protocol"].(string); ok {
			m.Protocol = s
		}
		out = append(out, m)
	}
	return out
}

func (m *Manager) HandleDeleteProvider(w http.ResponseWriter, _ *http.Request, id string) {
	deleted := false
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Providers {
			if c.Providers[i].ID == id {
				c.Providers = append(c.Providers[:i], c.Providers[i+1:]...)
				deleted = true
				return
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if !deleted {
		writeJSON(w, 404, map[string]string{"error": "Provider not found"})
		return
	}
	m.Log.Log(logging.LevelInfo, "Deleted provider: "+id, "system", "")
	writeJSON(w, 200, map[string]interface{}{"deleted": true})
}

func (m *Manager) HandleEnableProvider(w http.ResponseWriter, _ *http.Request, id string) {
	found := false
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Providers {
			c.Providers[i].Enabled = (c.Providers[i].ID == id)
			if c.Providers[i].ID == id {
				found = true
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, 404, map[string]string{"error": "Provider not found"})
		return
	}
	m.Log.Log(logging.LevelInfo, "Enabled provider: "+id+", others disabled.", "system", "")
	writeJSON(w, 200, map[string]interface{}{"enabled": id})
}

// --- Settings ---

func (m *Manager) HandleGetSettings(w http.ResponseWriter, _ *http.Request) {
	cfg := m.Cfg.Get()
	writeJSON(w, 200, cfg.ToSettings())
}

// redactionPatch is the nested redaction object accepted by the settings PUT.
// Pointers distinguish "not supplied" from an explicit false/empty value.
type redactionPatch struct {
	Mode                *string                    `json:"mode"`
	IncludeProviderKeys *bool                      `json:"includeProviderKeys"`
	BuiltinPatterns     *bool                      `json:"builtinPatterns"`
	EntropyDetection    *bool                      `json:"entropyDetection"`
	EntropyMinLength    *int                       `json:"entropyMinLength"`
	EntropyMinChars     *int                       `json:"entropyMinChars"`
	InjectHint          *bool                      `json:"injectHint"`
	RestoreResponses    *bool                      `json:"restoreResponses"`
	Patterns            *[]domain.RedactionPattern `json:"patterns"`
}

func (m *Manager) HandleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var body struct {
		EnableVirtualKey *bool     `json:"enableVirtualKey"`
		EnableAdminAuth  *bool     `json:"enableAdminAuth"`
		AdminPassword    *string   `json:"adminPassword"`
		LogDetail        *string   `json:"logDetail"`
		LogBody          *bool     `json:"logBody"`
		MaxLogSizeMB     *int      `json:"maxLogSizeMB"`
		MaxRequestLogs   *int      `json:"maxRequestLogs"`
		MaxRequestBodyMB *int      `json:"maxRequestBodyMB"`
		AllowedIps       *[]string `json:"allowedIps"`
		// Redaction settings. redactionMode/secretValues/redactionAllowlist are
		// the legacy flat keys; the nested redaction object is preferred.
		RedactionMode  *string                  `json:"redactionMode"`
		SecretValues   *[]domain.RedactionValue `json:"secretValues"`
		RedactionAllow *[]string                `json:"redactionAllowlist"`
		Redaction      *redactionPatch          `json:"redaction"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	var normalizedIPs []string
	if body.AllowedIps != nil {
		n, err := auth.NormalizeAllowedIPs(*body.AllowedIps)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		normalizedIPs = n
	}
	if err := m.Cfg.Update(func(c *domain.Config) {
		if body.EnableVirtualKey != nil {
			c.EnableVirtualKey = *body.EnableVirtualKey
		}
		if body.EnableAdminAuth != nil {
			if c.EnableAdminAuth != *body.EnableAdminAuth {
				m.Auth.Clear()
			}
			c.EnableAdminAuth = *body.EnableAdminAuth
		}
		if body.AdminPassword != nil && strings.TrimSpace(*body.AdminPassword) != "" {
			c.AdminPassword = strings.TrimSpace(*body.AdminPassword)
			m.Auth.Clear()
			m.Log.Log(logging.LevelInfo, "Admin password updated. All existing sessions cleared.", "system", "")
		}
		if body.LogDetail != nil {
			valid := map[string]bool{"off": true, "basic": true, "error": true, "all": true}
			if valid[*body.LogDetail] {
				c.LogDetail = *body.LogDetail
			}
		}
		if body.LogBody != nil {
			c.LogBody = *body.LogBody
		}
		if body.MaxLogSizeMB != nil && *body.MaxLogSizeMB > 0 {
			c.MaxLogSizeMB = *body.MaxLogSizeMB
		}
		if body.MaxRequestLogs != nil && *body.MaxRequestLogs > 0 {
			c.MaxRequestLogs = *body.MaxRequestLogs
		}
		if body.MaxRequestBodyMB != nil && *body.MaxRequestBodyMB > 0 {
			c.MaxRequestBodyMB = *body.MaxRequestBodyMB
		}
		if body.AllowedIps != nil {
			c.AllowedIPs = normalizedIPs
		}
		if body.RedactionMode != nil {
			mode := strings.ToLower(strings.TrimSpace(*body.RedactionMode))
			if mode == "off" || mode == "shadow" || mode == "enforce" {
				c.Redaction.Mode = mode
			}
		}
		if body.SecretValues != nil {
			// Literal values are write-only: GET /api/settings only returns
			// names/env. If the UI submits a row with the same name and no new
			// value/env, keep the stored secret instead of erasing it.
			previous := map[string]domain.RedactionValue{}
			for _, v := range c.Redaction.Values {
				if v.Name != "" {
					previous[v.Name] = v
				}
			}
			values := make([]domain.RedactionValue, 0, len(*body.SecretValues))
			for _, v := range *body.SecretValues {
				name := strings.TrimSpace(v.Name)
				val := strings.TrimSpace(v.Value)
				env := strings.TrimSpace(v.Env)
				if val == "" && env == "" {
					if old, ok := previous[name]; ok {
						values = append(values, old)
					}
					continue
				}
				values = append(values, domain.RedactionValue{Name: name, Value: val, Env: env})
			}
			c.Redaction.Values = values
		}
		if body.RedactionAllow != nil {
			c.Redaction.Allowlist = *body.RedactionAllow
		}
		if rp := body.Redaction; rp != nil {
			if rp.Mode != nil {
				mode := strings.ToLower(strings.TrimSpace(*rp.Mode))
				if mode == "off" || mode == "shadow" || mode == "enforce" {
					c.Redaction.Mode = mode
				}
			}
			if rp.IncludeProviderKeys != nil {
				c.Redaction.IncludeProviderKeys = *rp.IncludeProviderKeys
			}
			if rp.BuiltinPatterns != nil {
				v := *rp.BuiltinPatterns
				c.Redaction.BuiltinPatterns = &v
			}
			if rp.EntropyDetection != nil {
				v := *rp.EntropyDetection
				c.Redaction.EntropyDetection = &v
			}
			if rp.EntropyMinLength != nil && *rp.EntropyMinLength >= 8 {
				c.Redaction.EntropyMinLength = *rp.EntropyMinLength
			}
			if rp.EntropyMinChars != nil && *rp.EntropyMinChars >= 2 {
				c.Redaction.EntropyMinChars = *rp.EntropyMinChars
			}
			if rp.InjectHint != nil {
				v := *rp.InjectHint
				c.Redaction.InjectHint = &v
			}
			if rp.RestoreResponses != nil {
				v := *rp.RestoreResponses
				c.Redaction.RestoreResponses = &v
			}
			if rp.Patterns != nil {
				c.Redaction.Patterns = filterPatterns(*rp.Patterns)
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	cfg := m.Cfg.Get()
	if body.MaxRequestLogs != nil && *body.MaxRequestLogs > 0 && m.ReqStore != nil {
		m.ReqStore.SetMax(cfg.MaxRequestLogs)
	}
	m.Log.Log(logging.LevelInfo, "Settings updated: enableVirtualKey="+btoa(cfg.EnableVirtualKey)+", enableAdminAuth="+btoa(cfg.EnableAdminAuth)+", logDetail="+cfg.LogDetail+", logBody="+btoa(cfg.LogBody)+", maxLogSizeMB="+itoa(cfg.MaxLogSizeMB)+", maxRequestLogs="+itoa(cfg.MaxRequestLogs)+", maxRequestBodyMB="+itoa(cfg.MaxRequestBodyMB)+", allowedIps="+itoa(len(cfg.AllowedIPs)), "system", "")
	writeJSON(w, 200, cfg.ToSettings())
}

// redactionSummary logs a short, value-free summary of the redaction engine
// for the dashboard: mode, configured names, and current rule hit counts.
func (m *Manager) HandleRedactionStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, 405, map[string]string{"error": "Method not allowed"})
		return
	}
	cfg := m.Cfg.Get()
	out := map[string]interface{}{
		"mode":                cfg.Redaction.Mode,
		"configured":          len(cfg.Redaction.Values),
		"includeProviderKeys": cfg.Redaction.IncludeProviderKeys,
		"builtinPatterns":     cfg.Redaction.BuiltinPatterns == nil || *cfg.Redaction.BuiltinPatterns,
		"entropyDetection":    cfg.Redaction.EntropyDetection != nil && *cfg.Redaction.EntropyDetection,
		"entropyMinLength":    cfg.Redaction.EntropyLength(),
		"entropyMinChars":     cfg.Redaction.EntropyChars(),
		"injectHint":          cfg.Redaction.InjectHint == nil || *cfg.Redaction.InjectHint,
		"restoreResponses":    cfg.Redaction.RestoreResponses == nil || *cfg.Redaction.RestoreResponses,
	}
	if m.ProxyApp != nil && m.ProxyApp.Redact != nil {
		if e := m.ProxyApp.Redact.Current(); e != nil {
			out["stats"] = e.StatsSnapshot()
			out["hits"] = e.Hits()
			out["lastSummary"] = e.LastSummary()
		}
	}
	writeJSON(w, 200, out)
}

// redactionTestRequest is the body of POST /api/redaction/test.
type redactionTestRequest struct {
	Text      string                     `json:"text"`
	Redaction *redactionPatch            `json:"redaction"`
	Patterns  *[]domain.RedactionPattern `json:"patterns"`
	Allowlist []string                   `json:"allowlist"`
}

// HandleRedactionTest runs a candidate redaction config over sample text and
// returns the rewritten text plus per-rule hit counts, without saving config.
func (m *Manager) HandleRedactionTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, 405, map[string]string{"error": "Method not allowed"})
		return
	}
	var body redactionTestRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	cfg := m.Cfg.Get()
	red := cfg.Redaction
	// Overlay the candidate (unsaved) patch onto the live config so the test
	// reflects what the user is about to save.
	if rp := body.Redaction; rp != nil {
		if rp.Mode != nil {
			mode := strings.ToLower(strings.TrimSpace(*rp.Mode))
			if mode == "off" || mode == "shadow" || mode == "enforce" {
				red.Mode = mode
			}
		}
		if rp.IncludeProviderKeys != nil {
			red.IncludeProviderKeys = *rp.IncludeProviderKeys
		}
		if rp.BuiltinPatterns != nil {
			v := *rp.BuiltinPatterns
			red.BuiltinPatterns = &v
		}
		if rp.EntropyDetection != nil {
			v := *rp.EntropyDetection
			red.EntropyDetection = &v
		}
		if rp.EntropyMinLength != nil && *rp.EntropyMinLength >= 8 {
			red.EntropyMinLength = *rp.EntropyMinLength
		}
		if rp.EntropyMinChars != nil && *rp.EntropyMinChars >= 2 {
			red.EntropyMinChars = *rp.EntropyMinChars
		}
		if rp.InjectHint != nil {
			v := *rp.InjectHint
			red.InjectHint = &v
		}
		if rp.RestoreResponses != nil {
			v := *rp.RestoreResponses
			red.RestoreResponses = &v
		}
		if rp.Patterns != nil {
			red.Patterns = filterPatterns(*rp.Patterns)
		}
	}
	if body.Patterns != nil {
		red.Patterns = filterPatterns(*body.Patterns)
	}
	if body.Allowlist != nil {
		red.Allowlist = body.Allowlist
	}
	// A test always evaluates the enforcement result regardless of the saved
	// mode (off/shadow would not rewrite).
	red.Mode = "enforce"
	result := redact.TestText(red, providerKeysForTest(cfg), body.Text)
	writeJSON(w, 200, result)
}

func filterPatterns(in []domain.RedactionPattern) []domain.RedactionPattern {
	out := make([]domain.RedactionPattern, 0, len(in))
	for _, p := range in {
		name := strings.TrimSpace(p.Name)
		pat := strings.TrimSpace(p.Pattern)
		if name == "" || pat == "" {
			continue
		}
		if _, err := regexp.Compile(pat); err != nil {
			continue
		}
		group := p.Group
		if group < 0 {
			group = 0
		}
		out = append(out, domain.RedactionPattern{Name: name, Pattern: pat, Group: group})
	}
	return out
}

// providerKeysForTest mirrors the direct key map used by the proxy when
// IncludeProviderKeys is on. TestText only runs on the request body so this is
// a lightweight helper (no proxy dependency needed).
func providerKeysForTest(cfg *domain.Config) map[string]string {
	out := map[string]string{}
	for _, p := range cfg.Providers {
		if p.APIKey != "" {
			out[p.ID] = p.APIKey
		}
	}
	return out
}

// --- Keys ---

func (m *Manager) HandleListKeys(w http.ResponseWriter, _ *http.Request) {
	cfg := m.Cfg.Get()
	if cfg.Keys == nil {
		writeJSON(w, 200, []domain.VirtualKey{})
		return
	}
	writeJSON(w, 200, cfg.Keys)
}

func (m *Manager) HandleCreateKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name        string   `json:"name"`
		Key         string   `json:"key"` // optional: caller-supplied key, stored verbatim
		ProviderIDs []string `json:"providerIds"`
		GroupID     string   `json:"groupId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	if body.Name == "" {
		writeJSON(w, 400, map[string]string{"error": "Key name is required"})
		return
	}
	key, err := m.resolveNewKey(body.Key)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	vk := domain.VirtualKey{
		Key:         key,
		Name:        body.Name,
		GroupID:     body.GroupID,
		ProviderIDs: body.ProviderIDs,
		CreatedAt:   time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
	}
	duplicate := false
	if err := m.Cfg.Update(func(c *domain.Config) {
		for _, existing := range c.Keys {
			if existing.Key == key {
				duplicate = true
				return
			}
		}
		c.Keys = append(c.Keys, vk)
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if duplicate {
		writeJSON(w, 409, map[string]string{"error": "Virtual key already exists"})
		return
	}
	m.Log.Log(logging.LevelInfo, "Created virtual key: "+body.Name+" ("+maskKey(key)+")", "system", "")
	writeJSON(w, 201, vk)
}

// resolveNewKey returns the key to store for a new virtual key. A caller-supplied
// value is kept as given, with the fixed "sk-proxy-" prefix prepended when it is
// missing; otherwise a random key with that prefix is generated.
func (m *Manager) resolveNewKey(custom string) (string, error) {
	if strings.TrimSpace(custom) != "" {
		return config.EnsureKeyPrefix(custom)
	}
	return config.GenerateKey()
}

// maskKey shortens a key for log output without ever logging it in full.
func maskKey(key string) string {
	const visible = 12
	if len(key) <= visible {
		return key
	}
	return key[:visible] + "..."
}

func (m *Manager) HandleDeleteKey(w http.ResponseWriter, _ *http.Request, key string) {
	deleted := false
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Keys {
			if c.Keys[i].Key == key {
				c.Keys = append(c.Keys[:i], c.Keys[i+1:]...)
				deleted = true
				return
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if !deleted {
		writeJSON(w, 404, map[string]string{"error": "Virtual key not found"})
		return
	}
	m.Log.Log(logging.LevelInfo, "Deleted virtual key", "system", "")
	writeJSON(w, 200, map[string]interface{}{"deleted": true})
}

func (m *Manager) HandleUpdateKey(w http.ResponseWriter, r *http.Request, key string) {
	var body struct {
		Name        string   `json:"name"`
		ProviderIDs []string `json:"providerIds"`
		GroupID     string   `json:"groupId"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	if body.Name == "" {
		writeJSON(w, 400, map[string]string{"error": "Key name is required"})
		return
	}
	found := false
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Keys {
			if c.Keys[i].Key == key {
				c.Keys[i].Name = body.Name
				c.Keys[i].ProviderIDs = body.ProviderIDs
				c.Keys[i].GroupID = body.GroupID
				found = true
				return
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if !found {
		writeJSON(w, 404, map[string]string{"error": "Virtual key not found"})
		return
	}
	cfg := m.Cfg.Get()
	for _, k := range cfg.Keys {
		if k.Key == key {
			m.Log.Log(logging.LevelInfo, "Updated virtual key: "+body.Name, "system", "")
			writeJSON(w, 200, k)
			return
		}
	}
	writeJSON(w, 404, map[string]string{"error": "Virtual key not found"})
}

// --- System Logs ---

func (m *Manager) HandleListLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 500 {
		limit = 15
	}
	sinceID, _ := strconv.ParseInt(q.Get("since"), 10, 64)
	logs, total, err := m.SysStore.Query(q.Get("level"), q.Get("category"), q.Get("requestId"), sinceID, limit)
	if err != nil {
		// 回退到空结果而不是报错
		logs = []logstore.SystemLog{}
	}
	writeJSON(w, 200, map[string]interface{}{
		"logs":  logs,
		"total": total,
	})
}

func (m *Manager) HandleLogsStatus(w http.ResponseWriter, _ *http.Request) {
	count, _ := m.SysStore.Count()
	writeJSON(w, 200, map[string]interface{}{
		"totalSize":    m.SysStore.Size(),
		"maxLogSizeMB": m.Cfg.Get().MaxLogSizeMB,
		"totalLogs":    count,
	})
}

func (m *Manager) HandleClearLogs(w http.ResponseWriter, _ *http.Request) {
	_ = m.SysStore.Clear()
	m.Log.Log(logging.LevelInfo, "All system and proxy logs cleared.", "system", "")
	writeJSON(w, 200, map[string]interface{}{"success": true})
}

func (m *Manager) HandleRotateLogs(w http.ResponseWriter, _ *http.Request) {
	next := 2
	if m.Cfg.Get().ActiveLogFile == 2 {
		next = 1
	}
	_ = m.Cfg.Update(func(c *domain.Config) { c.ActiveLogFile = next })
	_ = m.SysStore.ClearFile(next)
	m.Log.Log(logging.LevelInfo, "Manual log rotation triggered. Active log file switched to file "+itoa(next)+".", "system", "")
	writeJSON(w, 200, map[string]interface{}{"success": true, "activeFile": next})
}

// --- Request Logs ---

func (m *Manager) HandleListRequestLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > 1000 {
		limit = 500
	}
	offset, _ := strconv.Atoi(q.Get("offset"))
	if offset < 0 {
		offset = 0
	}
	f := logstore.QueryFilter{
		Key:      q.Get("key"),
		Model:    q.Get("model"),
		Provider: q.Get("provider"),
		Status:   q.Get("status"),
	}
	if fromStr := q.Get("from"); fromStr != "" {
		if t, err := time.Parse(time.RFC3339, fromStr); err == nil {
			ms := t.UnixMilli()
			f.From = &ms
		}
	}
	if toStr := q.Get("to"); toStr != "" {
		if tt, err := time.Parse(time.RFC3339, toStr); err == nil {
			ms := tt.UnixMilli()
			f.To = &ms
		}
	}
	logs, err := m.ReqStore.Query(f, limit, offset)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	m.resolveLogDetail(logs)
	writeJSON(w, 200, logs)
}

// resolveLogDetail overwrites the persisted has_detail flags with a real-time
// check against the system log store, so stale or buffered values don't drive
// the Detail buttons in the UI.
func (m *Manager) resolveLogDetail(logs []logstore.RequestLog) {
	ids := make([]string, 0, len(logs))
	for _, l := range logs {
		ids = append(ids, l.RequestID)
	}
	if len(ids) == 0 {
		return
	}
	present, err := m.SysStore.HasRequestIDs(ids)
	if err != nil {
		return
	}
	for i := range logs {
		logs[i].HasDetail = present[logs[i].RequestID]
	}
}

func (m *Manager) HandleRequestLogsStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := logstore.QueryFilter{
		Key:      q.Get("key"),
		Model:    q.Get("model"),
		Provider: q.Get("provider"),
		Status:   q.Get("status"),
	}
	if fromStr := q.Get("from"); fromStr != "" {
		if t, err := time.Parse(time.RFC3339, fromStr); err == nil {
			ms := t.UnixMilli()
			f.From = &ms
		}
	}
	if toStr := q.Get("to"); toStr != "" {
		if tt, err := time.Parse(time.RFC3339, toStr); err == nil {
			ms := tt.UnixMilli()
			f.To = &ms
		}
	}
	count, prompt, completion, cached, total, avgTTFT, avgTPS, timedCount, err := m.ReqStore.StatsSummary(f)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]interface{}{
		"count":            count,
		"promptTokens":     prompt,
		"completionTokens": completion,
		"cachedTokens":     cached,
		"totalTokens":      total,
		"avgFirstTokenMs":  avgTTFT,
		"avgTokensPerSec":  avgTPS,
		"timedCount":       timedCount,
	})
}

func (m *Manager) HandleClearRequestLogs(w http.ResponseWriter, _ *http.Request) {
	_ = m.ReqStore.Clear()
	m.Log.Log(logging.LevelInfo, "All request usage logs cleared.", "system", "")
	writeJSON(w, 200, map[string]interface{}{"success": true})
}

// --- Helpers ---

func extractToken(r *http.Request) string {
	if t := r.Header.Get("x-admin-token"); t != "" {
		return t
	}
	return auth.ExtractBearer(r.Header.Get("Authorization"))
}

func applyPatch(p *domain.Provider, body map[string]interface{}) {
	if v, ok := body["name"].(string); ok {
		p.Name = v
	}
	if v, ok := body["baseUrl"].(string); ok {
		p.BaseURL = v
	}
	if v, ok := body["apiKey"].(string); ok {
		p.APIKey = v
	}
	if v, ok := body["enabled"].(bool); ok {
		p.Enabled = v
	}
	if v, ok := body["concurrency"].(float64); ok {
		p.Concurrency = int(v)
	}
	if v, ok := body["timeout"].(float64); ok {
		p.Timeout = int(v)
	}
	if v, ok := body["chatEndpoint"].(string); ok {
		p.ChatEndpoint = v
	}
	if v, ok := body["responsesEndpoint"].(string); ok {
		p.ResponsesEndpoint = v
	}
	if v, ok := body["messagesEndpoint"].(string); ok {
		p.MessagesEndpoint = v
	}
	if v, ok := body["defaultModel"].(string); ok {
		p.DefaultModel = v
	}
	if v, ok := body["models"]; ok {
		if arr, ok := v.([]interface{}); ok {
			p.Models = domain.SanitizeModels(parseModels(arr))
		}
	}
	if v, ok := body["protocol"].(string); ok {
		switch v {
		case "", "chat", "responses", "claude":
			p.Protocol = v
			// 协议变更后清空按模型的探测结果，等待重新探测
			for i := range p.Models {
				p.Models[i].Protocol = ""
			}
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func itoa(n int) string { return strconv.Itoa(n) }

func btoa(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// Package-level init guards
var _ = os.DevNull
var _ = filepath.Separator

// --- Groups ---

type groupResult struct {
	ProviderID  string `json:"providerId"`
	Model       string `json:"model"`
	Available   bool   `json:"available"`
	FailCount   int    `json:"failCount"`
	CooldownMs  int64  `json:"cooldownMs"`
	RemainingMs int64  `json:"remainingMs"`
}

func (m *Manager) HandleListGroups(w http.ResponseWriter, _ *http.Request) {
	cfg := m.Cfg.Get()
	if cfg.Groups == nil {
		cfg.Groups = []domain.ProviderGroup{}
	}
	writeJSON(w, 200, cfg.Groups)
}

func (m *Manager) HandleCreateGroup(w http.ResponseWriter, r *http.Request) {
	var g domain.ProviderGroup
	if err := json.NewDecoder(r.Body).Decode(&g); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	if g.ID == "" || g.Name == "" {
		writeJSON(w, 400, map[string]string{"error": "Missing required fields (id, name)"})
		return
	}
	if g.Entries == nil {
		g.Entries = []domain.GroupEntry{}
	}
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Groups {
			if c.Groups[i].ID == g.ID {
				c.Groups[i].Name = g.Name
				c.Groups[i].Entries = g.Entries
				return
			}
		}
		g.CreatedAt = time.Now().UTC().Format(time.RFC3339)
		c.Groups = append(c.Groups, g)
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	m.Log.Log(logging.LevelInfo, "Created group: "+g.Name+" ("+g.ID+")", "system", "")
	writeJSON(w, 201, g)
}

func (m *Manager) HandleUpdateGroup(w http.ResponseWriter, r *http.Request, id string) {
	var body map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]string{"error": "Invalid request body"})
		return
	}
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Groups {
			if c.Groups[i].ID == id {
				if v, ok := body["name"].(string); ok {
					c.Groups[i].Name = v
				}
				if v, ok := body["entries"].([]interface{}); ok {
					entries := make([]domain.GroupEntry, 0, len(v))
					for _, e := range v {
						mm, _ := e.(map[string]interface{})
						pe, _ := mm["providerId"].(string)
						var me []string
						if mv, ok := mm["models"].([]interface{}); ok {
							me = make([]string, len(mv))
							for j, m := range mv {
								if s, ok := m.(string); ok {
									me[j] = s
								}
							}
						}
						entries = append(entries, domain.GroupEntry{ProviderID: pe, Models: me})
					}
					c.Groups[i].Entries = entries
				}
				break
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	cfg := m.Cfg.Get()
	for i := range cfg.Groups {
		if cfg.Groups[i].ID == id {
			m.Log.Log(logging.LevelInfo, "Updated group: "+cfg.Groups[i].Name+" ("+id+")", "system", "")
			writeJSON(w, 200, cfg.Groups[i])
			return
		}
	}
	writeJSON(w, 404, map[string]string{"error": "Group not found"})
}

func (m *Manager) HandleDeleteGroup(w http.ResponseWriter, _ *http.Request, id string) {
	deleted := false
	if err := m.Cfg.Update(func(c *domain.Config) {
		for i := range c.Groups {
			if c.Groups[i].ID == id {
				c.Groups = append(c.Groups[:i], c.Groups[i+1:]...)
				deleted = true
				return
			}
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if !deleted {
		writeJSON(w, 404, map[string]string{"error": "Group not found"})
		return
	}
	m.Log.Log(logging.LevelInfo, "Deleted group: "+id, "system", "")
	writeJSON(w, 200, map[string]interface{}{"deleted": true})
}

func (m *Manager) HandleGroupHealth(w http.ResponseWriter, _ *http.Request, id string) {
	cfg := m.Cfg.Get()
	var grp *domain.ProviderGroup
	for i := range cfg.Groups {
		if cfg.Groups[i].ID == id {
			grp = &cfg.Groups[i]
			break
		}
	}
	if grp == nil {
		writeJSON(w, 404, map[string]string{"error": "Group not found"})
		return
	}
	providerMap := map[string]domain.Provider{}
	for _, p := range cfg.Providers {
		providerMap[p.ID] = p
	}
	results := []groupResult{}
	snap := m.ProxyApp.Health.Snapshot()
	for _, e := range grp.Entries {
		p, ok := providerMap[e.ProviderID]
		if !ok {
			results = append(results, groupResult{ProviderID: e.ProviderID, Available: false})
			continue
		}
		models := e.Models
		if len(models) == 0 {
			models = p.ModelIDs()
			if len(models) == 0 && p.DefaultModel != "" {
				models = []string{p.DefaultModel}
			}
		}
		for _, model := range models {
			if model == "" {
				continue
			}
			if s, ok := snap[e.ProviderID+"|"+model]; ok {
				results = append(results, groupResult{
					ProviderID:  e.ProviderID,
					Model:       model,
					Available:   false,
					FailCount:   s.FailCount,
					CooldownMs:  s.CooldownMs,
					RemainingMs: s.RemainingMs,
				})
			} else {
				results = append(results, groupResult{ProviderID: e.ProviderID, Model: model, Available: true})
			}
		}
	}
	writeJSON(w, 200, results)
}

// testResult holds per-model one-shot test outcome.
type testResult struct {
	ProviderID string `json:"providerId"`
	Model      string `json:"model"`
	OK         bool   `json:"ok"`
	Status     int    `json:"status"`
	DurationMS int64  `json:"durationMs"`
	Error      string `json:"error,omitempty"`
}

func (m *Manager) HandleGroupTest(w http.ResponseWriter, r *http.Request, id string) {
	cfg := m.Cfg.Get()
	var grp *domain.ProviderGroup
	for i := range cfg.Groups {
		if cfg.Groups[i].ID == id {
			grp = &cfg.Groups[i]
			break
		}
	}
	if grp == nil {
		writeJSON(w, 404, map[string]string{"error": "Group not found"})
		return
	}
	providerMap := map[string]*proxy.Provider{}
	for _, p := range cfg.Providers {
		providerMap[p.ID] = proxy.ProviderFromDomain(&p)
	}
	results := []testResult{}
	for _, e := range grp.Entries {
		p, ok := providerMap[e.ProviderID]
		if !ok {
			results = append(results, testResult{ProviderID: e.ProviderID, OK: false, Error: "provider not found"})
			continue
		}
		models := e.Models
		if len(models) == 0 {
			models = p.ModelIDs()
			if len(models) == 0 && p.DefaultModel != "" {
				models = []string{p.DefaultModel}
			}
		}
		for _, model := range models {
			if model == "" {
				continue
			}
			okRes, status, dur, errMsg := m.ProxyApp.ProbeChat(r.Context(), p, model, true)
			results = append(results, testResult{
				ProviderID: e.ProviderID, Model: model,
				OK: okRes, Status: status, DurationMS: dur, Error: errMsg,
			})
		}
	}
	writeJSON(w, 200, results)
}
