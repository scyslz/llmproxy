package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sync"

	"llmproxy/internal/config"
	"llmproxy/internal/domain"
	"llmproxy/internal/redact"
)

// redactionHolder manages rebuilds of the redaction engine when config changes.
// The vault is preserved across rebuilds so placeholders in existing sessions
// remain restorable, while detection rules pick up new values immediately.
type redactionHolder struct {
	mu          sync.RWMutex
	cfg         *config.Manager
	engine      *redact.Engine
	fingerprint string
}

func newRedactionHolder(cfg *config.Manager) *redactionHolder {
	h := &redactionHolder{cfg: cfg}
	h.engine = redact.New(cfg.Get().Redaction, providerKeyMap(cfg.Get()))
	h.fingerprint = configFingerprint(cfg.Get())
	return h
}

func (h *redactionHolder) current() *redact.Engine {
	if h == nil {
		return nil
	}
	c := h.cfg.Get()
	fp := configFingerprint(c)
	h.mu.RLock()
	if h.fingerprint == fp && h.engine != nil {
		e := h.engine
		h.mu.RUnlock()
		return e
	}
	h.mu.RUnlock()

	h.mu.Lock()
	defer h.mu.Unlock()
	fp = configFingerprint(c)
	if h.fingerprint == fp && h.engine != nil {
		return h.engine
	}
	next := redact.New(c.Redaction, providerKeyMap(c))
	if h.engine != nil {
		next.TransferVault(h.engine)
	}
	h.engine = next
	h.fingerprint = fp
	return next
}

func configFingerprint(c *domain.Config) string {
	b, err := json.Marshal(c.Redaction)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func providerKeyMap(c *domain.Config) map[string]string {
	out := map[string]string{}
	for _, p := range c.Providers {
		if p.APIKey != "" {
			out[p.ID] = p.APIKey
		}
	}
	return out
}

// Current returns the active redaction engine, rebuilding it if config changed.
func (h *redactionHolder) Current() *redact.Engine { return h.current() }

// RedactResponseText prepares an upstream response body for logging: any real
// secret value that somehow appears in it is masked to a placeholder, but
// placeholders are never restored (logs must never contain plaintext secrets).
// In shadow mode the response is logged unchanged, matching its pass-through
// behaviour.
func RedactResponseText(e *redact.Engine, s string) string {
	if e == nil || !e.Enforce() {
		return s
	}
	out, _ := e.RedactString(s)
	return out
}

// redactRequestBody applies the same body redaction as HandleProxy to the
// direct/Playground endpoints, which carry their own request path. It returns
// the (possibly rewritten) raw body; on parse failure the original is kept.
func (a *App) redactRequestBody(h *handlerCtx, origPath string, rawBody []byte) []byte {
	if h == nil {
		return rawBody
	}
	if h.redact == nil && a != nil && a.Redact != nil {
		h.redact = a.Redact.current()
	}
	if h.redact == nil || !h.redact.Active() || len(rawBody) == 0 {
		return rawBody
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rawBody, &body); err != nil || body == nil {
		return rawBody
	}
	if h.redact.Enforce() {
		report := h.redact.RedactBodyReport(body, origPath)
		h.redactSummary = redact.FormatReport("redaction enforced:", report)
		if b, err := json.Marshal(body); err == nil {
			return b
		}
		return rawBody
	}
	report := h.redact.ShadowBodyReport(body, origPath)
	h.redactSummary = redact.FormatReport("redaction shadow:", report)
	return rawBody
}
