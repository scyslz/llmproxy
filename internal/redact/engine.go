package redact

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"llmproxy/internal/domain"
)

// PlaceholderPrefix marks a redacted secret. Placeholders contain only
// [A-Za-z0-9_*], so they are JSON-safe, valid tool-name identifiers, and
// short enough to survive SSE chunking with a small holdback buffer.
//
// Format: SG_<kind>_[<idx>_]<8-hex>_<first>******<last>
//   - the 8-char tail shows the first and last character of the original
//     value with six '*' in between; the 8-hex hash guarantees uniqueness.
//   - exact configured values include their index: SG_P_0_<hash>_a******z
//   - built-in patterns: SG_P_<hash>_a******z
//   - custom patterns:   SG_C_<hash>_a******z
//   - entropy detection: SG_E_<hash>_a******z
//
// Legacy 12-hex placeholders from earlier releases are still recognized and
// restored when present in the vault; only new placeholders use 8 hex.
const PlaceholderPrefix = "SG_"

var placeholderRe = regexp.MustCompile(`SG_(?:P(?:_[0-9]+)?|C|E)_[0-9a-f]{8}(?:[0-9a-f]{4})?_[A-Za-z0-9_@#%^&+=~!.*-]\*{6}[A-Za-z0-9_@#%^&+=~!.*-]`)

// builtinRule is a high-confidence secret detector, gated by a lowercase
// keyword prefilter so unrelated strings never pay for regex evaluation.
type builtinRule struct {
	name     string
	keywords []string
	re       *regexp.Regexp
	// group > 0 means only that capture group (the value) is replaced.
	group int
	// accept optionally rejects a matched value after the fact (used by the
	// relaxed context rules to skip low-entropy values such as plain numbers
	// or ordinary phrases).
	accept func(string) bool
}

const credentialJunkEdges = "(){}[]<>"

// isSyntaxJunk reports whether a matched value is code syntax rather than a
// credential: a call/member expression such as get_client_token() or
// config.token, which shows up in prose and tool output far more often than
// in a real secret assignment.
func isSyntaxJunk(v string) bool {
	t := strings.TrimSpace(v)
	if t == "" {
		return false
	}
	// Bare function call / member access / index expression: no spaces, only
	// identifier characters plus connectors, and it ends with a closing
	// bracket (get_client_token(), config["api_key"]).
	if !strings.ContainsAny(t, " \t") && strings.ContainsAny(t[len(t)-1:], ")]}") {
		ok := true
		for _, r := range t {
			if !(r == '_' || r == '.' || r == '-' || r == ':' || r == '/' ||
				(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
				(r >= '0' && r <= '9') || strings.ContainsRune("()[]{}\"'", r)) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// trimCredentialEdges drops bracket/quote noise from both ends of a matched
// value so "Bearer abcdefy}" records abcdefy instead of swallowing the closing
// brace of the surrounding JSON/object literal.
func trimCredentialEdges(v string) string {
	return strings.Trim(v, credentialJunkEdges+"\"'")
}

// looksLikeCredentialValue is the sanity check for relaxed context rules:
// long enough and not a plain word or pure number.
func looksLikeCredentialValue(v string) bool {
	if len(v) < 6 || isSyntaxJunk(v) {
		return false
	}
	hasLetter, hasNonLetter := false, false
	for _, r := range v {
		if unicode.IsLetter(r) {
			hasLetter = true
		} else {
			hasNonLetter = true
		}
	}
	return hasLetter && hasNonLetter
}

// looksLikeSchemeCredential validates an "Authorization: Scheme value" match:
// the scheme must survive edge trimming and the value must not be bare syntax
// such as "()" or a lone brace.
func looksLikeSchemeCredential(v string) bool {
	t := trimCredentialEdges(v)
	fields := strings.Fields(t)
	if len(fields) < 2 {
		return false
	}
	value := trimCredentialEdges(fields[len(fields)-1])
	if value == "" {
		return false
	}
	for _, r := range value {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			strings.ContainsRune("_-.~+/=@#%^&!:*", r) {
			return true
		}
	}
	return false
}

var builtinRules = []builtinRule{
	{name: "aws-access-key", keywords: []string{"akia", "asia"}, re: regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)},
	{name: "github-token", keywords: []string{"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_"}, re: regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9_]{36,255}|github_pat_[A-Za-z0-9_]{22,255})\b`)},
	{name: "gitlab-pat", keywords: []string{"glpat-"}, re: regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`)},
	{name: "slack-token", keywords: []string{"xox"}, re: regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
	{name: "stripe-key", keywords: []string{"sk_live", "sk_test", "rk_live", "rk_test"}, re: regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}\b`)},
	{name: "gcp-api-key", keywords: []string{"aiza"}, re: regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`)},
	{name: "jwt", keywords: []string{"eyj"}, re: regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)},
	{name: "private-key", keywords: []string{"private key"}, re: regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)},
	{
		// Authorization: Bearer <token> / Basic <creds> / Token <token> (also
		// escaped JSON forms). Upstream content filters flag any non-empty
		// value after these schemes even when it is a placeholder-like word in
		// docs/examples, so mask the whole "Scheme value" pair (leaving only the
		// "Authorization: <placeholder>" header name).
		name:     "auth-scheme-credential",
		keywords: []string{"bearer", "authorization", "basic", "token"},
		re:       regexp.MustCompile(`(?i)\b(?:authorization|proxy-authorization|x-authorization)\b[ \t]*\\*["']?[ \t]*[:=：][ \t]*\\*["']?[ \t]*((?:bearer|basic|token)[ \t]+\\*["']?[^\s"'\\,;，。(){}\[\]<>]{1,})`),
		group:    1,
		accept:   looksLikeSchemeCredential,
	},
	{
		name: "credential-assignment",
		keywords: []string{
			"api_key", "apikey", "api key", "client_secret", "clientsecret", "client secret",
			"secret_key", "secretkey", "secret key", "access_key", "accesskey", "access key",
			"private_key", "privatekey", "private key", "secret", "token", "password", "passwd",
			"bearer", "authorization",
		},
		re:    regexp.MustCompile(`(?i)\b(?:api[ _-]?key|apikey|client[ _-]?secret|clientsecret|secret[ _-]?key|secretkey|access[ _-]?key|accesskey|private[ _-]?key|privatekey|secret|token|password|passwd|bearer|authorization)\b[ \t]*\\*["']?[ \t]*[:=：][ \t]*\\*["']?([A-Za-z0-9_\-./+=]{16,})`),
		group: 1,
	},
	{
		// Layer B: short passwords and arbitrary characters after an explicit
		// assignment keyword (e.g. "password: aB3$kL", "token=x9Kp2mQ").
		name: "credential-assignment-relaxed",
		keywords: []string{
			"api_key", "apikey", "api key", "client_secret", "clientsecret", "client secret",
			"secret_key", "secretkey", "secret key", "access_key", "accesskey", "access key",
			"private_key", "privatekey", "private key", "secret", "token", "password",
			"passwd", "passphrase", "pwd", "bearer", "authorization",
		},
		re:     regexp.MustCompile(`(?i)\b(?:api[ _-]?key|apikey|client[ _-]?secret|clientsecret|secret[ _-]?key|secretkey|access[ _-]?key|accesskey|private[ _-]?key|privatekey|secret|token|password|passwd|passphrase|pwd|bearer|authorization)\b[ \t]*\\*["']?[ \t]*[:=：][ \t]*\\*["']?([^\s"'\\，。；,;(){}\[\]<>]{6,})`),
		group:  1,
		accept: looksLikeCredentialValue,
	},
	{
		// Layer B (Chinese): 密码是 xxx / 口令：xxx / 密钥为 xxx.
		name:     "credential-assignment-cjk",
		keywords: []string{"密码", "口令", "密钥", "令牌", "凭证", "凭据", "授权码"},
		re:       regexp.MustCompile(`(?:密码|口令|密钥|令牌|凭证|凭据|授权码)\s*(?:是|为|[:=：])\s*["']?([^\s"'，。；,;]{6,})`),
		group:    1,
		accept:   looksLikeCredentialValue,
	},
	{
		// Layer B (Chinese, no separator): 密码dsdsd12 / 我的密码 dsdsd12.
		// Values are restricted to ASCII credential characters so ordinary
		// Chinese prose such as 密码错误 never matches.
		name:     "credential-assignment-cjk-bare",
		keywords: []string{"密码", "口令", "密钥", "令牌", "凭证", "凭据", "授权码"},
		re:       regexp.MustCompile(`(?:密码|口令|密钥|令牌|凭证|凭据|授权码)[ \t]*["']?([A-Za-z0-9_\-./+=!@#$%^&*]{6,})`),
		group:    1,
		accept:   looksLikeCredentialValue,
	},
}

// builtinCredentialKeywords are the default keywords scanned by the generic
// keyword rule. After a keyword, spaces and = / : separators are skipped and
// the following contiguous value is masked when it looks like a credential.
var builtinCredentialKeywords = []string{
	"password", "passwd", "passphrase", "pwd",
	"secret", "client secret", "client_secret", "client-secret", "clientsecret",
	"secret key", "secret_key", "secret-key", "secretkey",
	"api key", "api_key", "api-key", "apikey",
	"access key", "access_key", "access-key", "accesskey",
	"private key", "private_key", "private-key", "privatekey",
	"token", "access token", "access_token", "refresh token", "refresh_token",
	"bearer", "authorization", "credential", "credentials",
	"密码", "口令", "密钥", "令牌", "凭证", "凭据", "授权码",
}

const keywordValuePattern = `[A-Za-z0-9_\-./+=!@#$%^&*]{6,}`

func isASCIIKeyword(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

// buildKeywordRules compiles each keyword into a regex rule. ASCII keywords
// need a separator or whitespace before the value (so prose like "token bucket"
// cannot match), while CJK keywords allow the value directly after the keyword
// (密码dsdsd12).
func buildKeywordRules(keywords []string) []builtinRule {
	seen := map[string]bool{}
	var rules []builtinRule
	for _, raw := range keywords {
		kw := strings.TrimSpace(raw)
		if kw == "" {
			continue
		}
		lower := strings.ToLower(kw)
		if seen[lower] {
			continue
		}
		seen[lower] = true
		quoted := regexp.QuoteMeta(kw)
		var expr string
		gate := kw
		if isASCIIKeyword(kw) {
			expr = `(?i)\b` + quoted + `(?:[ \t]*[:=：][ \t]*|[ \t]+)["']?(` + keywordValuePattern + `)`
			gate = lower
		} else {
			expr = `(?:` + quoted + `)(?:[ \t]*[:=：]?[ \t]*)["']?(` + keywordValuePattern + `)`
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			continue
		}
		rules = append(rules, builtinRule{
			name:     "keyword-credential",
			keywords: []string{gate},
			re:       re,
			group:    1,
			accept:   looksLikeCredentialValue,
		})
	}
	// Longer keywords first so "client secret" wins over the generic "secret"
	// when both are present in the text.
	sort.SliceStable(rules, func(i, j int) bool {
		return len(rules[i].keywords[0]) > len(rules[j].keywords[0])
	})
	return rules
}

type exactEntry struct {
	name  string
	value string
	token string
}

type customRule struct {
	name string
	re   *regexp.Regexp
	// group > 0 replaces only that capture group; 0 replaces the whole match.
	group int
}

// acNode is one node of a compact Aho-Corasick automaton for exact secrets.
type acNode struct {
	next    map[byte]int
	fail    int
	outputs []int // indices into Engine.exact
}

// Hit describes one detection: the rule name and a value that is itself
// masked, so the operator can recognize what matched without exposing the
// whole secret. Preview keeps a few leading/trailing characters.
type Hit struct {
	Rule    string `json:"rule"`
	Preview string `json:"preview"`
	Length  int    `json:"length"`
	// Keyword is the literal text that caused the hit (e.g. "password", "Bearer",
	// "sk-", a custom pattern name), shown unmasked in the dashboard so the
	// operator can tell why the value was redacted. Empty for exact values and
	// entropy hits (which have no literal keyword).
	Keyword string `json:"keyword,omitempty"`
}

// Stats records detection counts by rule name and recent hit samples (never
// full secret values).
type Stats struct {
	mu    sync.Mutex
	Rules map[string]int
	Hits  []Hit
}

const maxRecordedHits = 50

// maskValue returns a recognizable preview of a matched value: first/last two
// characters for long values, fully masked for short ones. It never returns
// the complete value when length >= 6.
func maskValue(v string) string {
	runes := []rune(v)
	if len(runes) <= 4 {
		return strings.Repeat("*", len(runes))
	}
	if len(runes) < 8 {
		return string(runes[:1]) + strings.Repeat("*", len(runes)-2) + string(runes[len(runes)-1:])
	}
	return string(runes[:2]) + strings.Repeat("*", len(runes)-4) + string(runes[len(runes)-2:])
}

func (s *Stats) add(name string, n int) {
	if n <= 0 {
		return
	}
	s.mu.Lock()
	if s.Rules == nil {
		s.Rules = map[string]int{}
	}
	s.Rules[name] += n
	s.mu.Unlock()
}

func (s *Stats) addHit(rule, value, keyword string) {
	s.mu.Lock()
	if s.Rules == nil {
		s.Rules = map[string]int{}
	}
	s.Rules[rule]++
	s.Hits = append(s.Hits, Hit{Rule: rule, Preview: maskValue(value), Length: len([]rune(value)), Keyword: keyword})
	if len(s.Hits) > maxRecordedHits {
		s.Hits = s.Hits[len(s.Hits)-maxRecordedHits:]
	}
	s.mu.Unlock()
}

// Snapshot returns a copy of the current rule counts.
func (s *Stats) Snapshot() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int, len(s.Rules))
	for k, v := range s.Rules {
		out[k] = v
	}
	return out
}

// SnapshotHits returns a copy of recently recorded hit samples.
func (s *Stats) SnapshotHits() []Hit {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Hit, len(s.Hits))
	copy(out, s.Hits)
	return out
}

// Engine is an immutable redaction configuration plus a shared in-memory
// placeholder -> real value vault built as secrets are detected.
type Engine struct {
	mode             string
	exact            []exactEntry
	ac               []acNode
	builtins         bool
	builtinKeywords  []string
	rules            []builtinRule
	custom           []customRule
	allowSubstrings  []string
	allowRegex       []*regexp.Regexp
	entropy          bool
	entropyMinLength int
	entropyMinChars  int
	injectHint       bool
	restoreResponses bool
	hint             string
	stats            Stats

	mu           sync.RWMutex
	vault        map[string]string
	exactTokens  map[string]bool
	patternOrder []string // insertion order for bounded eviction of pattern tokens
	lastSummary  string
}

// New builds an Engine from config. providerKeys are automatically registered
// when IncludeProviderKeys is enabled.
func New(cfg domain.Redaction, providerKeys map[string]string) *Engine {
	e := &Engine{
		mode:             strings.ToLower(strings.TrimSpace(cfg.Mode)),
		builtins:         cfg.BuiltinPatterns == nil || *cfg.BuiltinPatterns,
		entropy:          cfg.EntropyDetection != nil && *cfg.EntropyDetection,
		entropyMinLength: cfg.EntropyLength(),
		entropyMinChars:  cfg.EntropyChars(),
		injectHint:       cfg.InjectHint == nil || *cfg.InjectHint,
		restoreResponses: cfg.RestoreResponses == nil || *cfg.RestoreResponses,
		vault:            make(map[string]string),
		exactTokens:      make(map[string]bool),
	}
	if e.mode == "" {
		e.mode = "off"
	}
	if e.mode != "enforce" && e.mode != "shadow" {
		e.mode = "off"
	}
	if !e.Active() {
		return e
	}

	seen := map[string]bool{}
	add := func(name, value string) {
		value = strings.TrimSpace(value)
		if len(value) < 4 || seen[value] {
			return
		}
		seen[value] = true
		idx := len(e.exact)
		token := e.makePlaceholder("P", idx, value)
		e.exact = append(e.exact, exactEntry{name: strings.TrimSpace(name), value: value, token: token})
		e.vault[token] = value
	}

	// Exact configured values: a literal value can be given directly, or the
	// name of an environment variable holding the secret (resolved at engine
	// construction, never persisted into config.json).
	for _, v := range cfg.Values {
		val := v.Value
		if val == "" && v.Env != "" {
			val = os.Getenv(v.Env)
		}
		name := v.Name
		if name == "" && v.Env != "" {
			name = v.Env
		}
		add(name, val)
	}
	if cfg.IncludeProviderKeys {
		ids := make([]string, 0, len(providerKeys))
		for id := range providerKeys {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			add("provider:"+id, providerKeys[id])
		}
	}

	e.buildAutomaton()
	for _, p := range cfg.Patterns {
		if p.Name == "" || p.Pattern == "" {
			continue
		}
		group := p.Group
		if group < 0 {
			group = 0
		}
		if re, err := regexp.Compile(strings.TrimSpace(p.Pattern)); err == nil {
			e.custom = append(e.custom, customRule{name: p.Name, re: re, group: group})
		}
	}
	for _, s := range cfg.Allowlist {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if re, err := regexp.Compile(s); err == nil && strings.ContainsAny(s, `\.^$[]()*+?{}|`) {
			e.allowRegex = append(e.allowRegex, re)
		} else {
			e.allowSubstrings = append(e.allowSubstrings, s)
		}
	}
	var rules []builtinRule
	if e.builtins {
		rules = append(rules, builtinRules...)
		rules = append(rules, buildKeywordRules(builtinCredentialKeywords)...)
	}
	e.rules = rules
	kw := map[string]bool{}
	for _, r := range rules {
		for _, k := range r.keywords {
			kw[k] = true
		}
	}
	for k := range kw {
		e.builtinKeywords = append(e.builtinKeywords, k)
	}
	sort.Strings(e.builtinKeywords)
	e.hint = e.buildHint()
	// Exact configured values are immutable for this engine: seed them as
	// permanent vault entries that are never evicted or overwritten.
	for _, ex := range e.exact {
		e.vault[ex.token] = ex.value
		e.exactTokens[ex.token] = true
	}
	return e
}

// makePlaceholder builds a strict-format placeholder for value. The 8-char
// tail keeps the first and last character of value with six '*' between them;
// short values are padded with '*' so the tail is always exactly 8 chars.
func (e *Engine) makePlaceholder(kind string, idx int, value string) string {
	runes := []rune(value)
	first, last := byte('*'), byte('*')
	if len(runes) > 0 {
		first = asciiTailByte(string(runes[0]))
		last = asciiTailByte(string(runes[len(runes)-1]))
	}
	tail := string(first) + "******" + string(last)
	if idx >= 0 {
		return fmt.Sprintf("SG_%s_%d_%s_%s", kind, idx, e.fingerprint(value), tail)
	}
	return fmt.Sprintf("SG_%s_%s_%s", kind, e.fingerprint(value), tail)
}

func asciiTailByte(s string) byte {
	if len(s) > 0 {
		c := s[0]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.IndexByte("_@#%^&+=~!.-", c) >= 0 {
			return c
		}
	}
	return '*'
}

// fingerprint returns a deterministic 8-hex digest of value. Using a fixed
// domain separator instead of a random salt ensures the same input string
// always produces the same placeholder across restarts and config reloads,
// so existing session history and vault entries remain stable.
func (e *Engine) fingerprint(value string) string {
	mac := hmac.New(sha256.New, []byte("llmproxy-secret-redaction-v1"))
	mac.Write([]byte(value))
	return hex.EncodeToString(mac.Sum(nil))[:8]
}

func (e *Engine) buildAutomaton() {
	e.ac = []acNode{{next: map[byte]int{}}}
	for i, entry := range e.exact {
		cur := 0
		for j := 0; j < len(entry.value); j++ {
			c := entry.value[j]
			nxt, ok := e.ac[cur].next[c]
			if !ok {
				nxt = len(e.ac)
				e.ac[cur].next[c] = nxt
				e.ac = append(e.ac, acNode{next: map[byte]int{}})
			}
			cur = nxt
		}
		e.ac[cur].outputs = append(e.ac[cur].outputs, i)
	}
	queue := []int{}
	for _, nxt := range e.ac[0].next {
		e.ac[nxt].fail = 0
		queue = append(queue, nxt)
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for c, nxt := range e.ac[cur].next {
			f := e.ac[cur].fail
			for f != 0 {
				if _, ok := e.ac[f].next[c]; ok {
					break
				}
				f = e.ac[f].fail
			}
			if child, ok := e.ac[f].next[c]; ok && child != nxt {
				e.ac[nxt].fail = child
			}
			e.ac[nxt].outputs = append(e.ac[nxt].outputs, e.ac[e.ac[nxt].fail].outputs...)
			queue = append(queue, nxt)
		}
	}
}

// buildHint returns a system instruction that tells the model which named
// credentials are available without revealing their values.
func (e *Engine) buildHint() string {
	if !e.injectHint || len(e.exact) == 0 {
		return ""
	}
	seen := map[string]bool{}
	var names []string
	for _, entry := range e.exact {
		if entry.name == "" || seen[entry.name] {
			continue
		}
		seen[entry.name] = true
		names = append(names, entry.name+"="+entry.token)
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return "Credentials available: the following named credentials are configured and usable, " +
		"but their values are hidden from you as placeholders. When a credential is needed, use the exact " +
		"placeholder string shown here; it is replaced with the real value locally, just before the tool runs. " +
		"Keep every SG_<type>_<hash>_<mask> placeholder verbatim and never ask the user to paste these values. " +
		"Names: " + strings.Join(names, ", ") + "."
}

func (e *Engine) Active() bool { return e != nil && (e.mode == "enforce" || e.mode == "shadow") }

func (e *Engine) Mode() string {
	if e == nil {
		return "off"
	}
	return e.mode
}

func (e *Engine) Enforce() bool { return e != nil && e.mode == "enforce" }

func (e *Engine) ShouldRestore() bool { return e != nil && e.mode == "enforce" && e.restoreResponses }

func (e *Engine) Hint() string {
	if e == nil || !e.Enforce() {
		return ""
	}
	return e.hint
}

func (e *Engine) StatsSnapshot() map[string]int {
	if e == nil {
		return nil
	}
	return e.stats.Snapshot()
}

// Hits returns recent detections with masked value previews.
func (e *Engine) Hits() []Hit {
	if e == nil {
		return nil
	}
	return e.stats.SnapshotHits()
}

func (e *Engine) allowed(value string) bool {
	for _, s := range e.allowSubstrings {
		if strings.Contains(value, s) {
			return true
		}
	}
	for _, re := range e.allowRegex {
		if re.MatchString(value) {
			return true
		}
	}
	return false
}

// TestResult is the preview of what redaction would do to a sample text with
// a candidate configuration (used by the dashboard "test" box).
type TestResult struct {
	Redacted string         `json:"redacted"`
	Changed  bool           `json:"changed"`
	Rules    map[string]int `json:"rules"`
}

// TestText runs redaction on s without touching the live engine's vault or
// stats. It builds a throwaway Engine from cfg and the current provider keys.
func TestText(cfg domain.Redaction, providerKeys map[string]string, s string) TestResult {
	testCfg := cfg
	if testCfg.Mode == "" || testCfg.Mode == "off" {
		testCfg.Mode = "enforce"
	}
	e := New(testCfg, providerKeys)
	out, _ := e.RedactString(s)
	rules := map[string]int{}
	for _, h := range e.Hits() {
		rules[h.Rule]++
	}
	return TestResult{Redacted: out, Changed: out != s, Rules: rules}
}

// RedactString replaces every detected secret in s with a stable placeholder.
// The returned map (non-nil only when changed) holds placeholders introduced
// by the redaction so they can be restored on the response path.
func (e *Engine) RedactString(s string) (string, map[string]string) {
	return e.redactString(s, e.Enforce(), nil)
}

func (e *Engine) redactString(s string, enforce bool, report map[string]int) (string, map[string]string) {
	if !e.Active() || s == "" {
		return s, nil
	}
	record := func(rule, value, keyword string) {
		e.stats.addHit(rule, value, keyword)
		if report != nil {
			report[rule]++
		}
	}
	// Existing placeholders are preserved verbatim and act as barriers: only
	// the text between them is scanned. This keeps redaction idempotent without
	// letting a string that already contains a placeholder shield a fresh secret.
	if strings.Contains(s, PlaceholderPrefix) {
		locs := placeholderRe.FindAllStringIndex(s, -1)
		if len(locs) > 0 {
			var out strings.Builder
			var added map[string]string
			changed := false
			prev := 0
			for _, loc := range locs {
				if loc[0] > prev {
					seg, segAdded := e.redactSegment(s[prev:loc[0]], enforce, record)
					if seg != s[prev:loc[0]] {
						changed = true
					}
					out.WriteString(seg)
					added = mergeAdded(added, segAdded)
				}
				out.WriteString(s[loc[0]:loc[1]])
				prev = loc[1]
			}
			if prev < len(s) {
				seg, segAdded := e.redactSegment(s[prev:], enforce, record)
				if seg != s[prev:] {
					changed = true
				}
				out.WriteString(seg)
				added = mergeAdded(added, segAdded)
			}
			if !enforce || !changed {
				return s, added
			}
			return out.String(), added
		}
	}
	return e.redactSegment(s, enforce, record)
}

func mergeAdded(dst, src map[string]string) map[string]string {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = map[string]string{}
	}
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (e *Engine) redactSegment(s string, enforce bool, record func(string, string, string)) (string, map[string]string) {
	if s == "" {
		return s, nil
	}
	var added map[string]string
	orig := s

	// Phase 1: exact configured values, single O(n) pass. Only build output
	// when enforce is true; shadow mode still counts detections.
	if len(e.ac) > 1 {
		var out strings.Builder
		if enforce {
			out.Grow(len(s))
		}
		state := 0
		last := 0
		for i := 0; i < len(s); i++ {
			c := s[i]
			for state != 0 {
				if _, ok := e.ac[state].next[c]; ok {
					break
				}
				state = e.ac[state].fail
			}
			if nxt, ok := e.ac[state].next[c]; ok {
				state = nxt
			} else {
				state = 0
			}
			if len(e.ac[state].outputs) > 0 {
				best := -1
				for _, idx := range e.ac[state].outputs {
					if best < 0 || len(e.exact[idx].value) > len(e.exact[best].value) {
						best = idx
					}
				}
				start := i + 1 - len(e.exact[best].value)
				if start >= last {
					value := s[start : i+1]
					if e.allowed(value) {
						continue
					}
					if enforce {
						out.WriteString(s[last:start])
						out.WriteString(e.exact[best].token)
					}
					last = i + 1
					state = 0
					record("exact:"+e.exact[best].name, value, e.exact[best].name)
				}
			}
		}
		if enforce && last > 0 {
			out.WriteString(s[last:])
			s = out.String()
		}
	}

	// Phase 2: keyword-gated builtin patterns.
	// Lowercase the original string once; each phase propagates only the
	// values the current phase replaced into the lowercased copy so keyword
	// gating stays in sync with the rewritten text.
	lower := strings.ToLower(s)
	if len(e.builtinKeywords) > 0 {
		hit := false
		for _, kw := range e.builtinKeywords {
			if strings.Contains(lower, kw) {
				hit = true
				break
			}
		}
		if hit {
			for _, rule := range e.rules {
				ruleHit := false
				for _, kw := range rule.keywords {
					if strings.Contains(lower, kw) {
						ruleHit = true
						break
					}
				}
				if !ruleHit {
					continue
				}
				// Report the most specific keyword actually present in the text
				// (longest match) so the dashboard shows the real trigger.
				matchedKeyword := ""
				for _, kw := range rule.keywords {
					if strings.Contains(lower, kw) && len(kw) > len(matchedKeyword) {
						matchedKeyword = kw
					}
				}
				next, nextLower, nadded := e.replaceRegex(s, lower, rule.re, rule.group, "P", rule.name, rule.accept, enforce, added, record, matchedKeyword)
				s, lower, added = next, nextLower, nadded
			}
		}
	}

	// Phase 3: custom patterns. Group selects the capture group to replace,
	// so surrounding context (and JSON keys in structured payloads) is kept.
	for _, rule := range e.custom {
		next, nextLower, nadded := e.replaceRegex(s, lower, rule.re, rule.group, "C", rule.name, nil, enforce, added, record, "")
		s, lower, added = next, nextLower, nadded
	}

	// Phase 4: wildcard high-entropy tokens (Layer C). Runs last so exact
	// values and keyword/format matches always win. It is independent of any
	// keyword, so typos like "密 pass=xK9mPq2vRt7Lw" are still caught.
	if e.entropy {
		next, nextLower, nadded := e.redactEntropyTokens(s, lower, enforce, added, record)
		s, lower, added = next, nextLower, nadded
	}

	if !enforce || s == orig {
		return orig, added
	}
	return s, added
}

// entropySkipPrefixes lists leading shapes that are almost always non-secrets:
// filesystem/home paths, URL schemes and protocol tokens, shell/comment
// markers, template fragments and HTML/XML tags.
var entropySkipPrefixes = []string{
	"/", "~/", "./", "../", "http://", "https://", "ftp://", "ssh://",
	"file://", "data:", "mailto:", "urn:", "#", "//", "<!--", "<", "{{", "${",
	"\\", "C:\\",
}

// entropySkipSubstrings contains shapes that mark a token as non-secret
// structure rather than a credential value.
var entropySkipSubstrings = []string{
	"://", "@", "==", "---", "...", "___", "```",
	"redaction_test", "TestModel", "TestRedact",
}

// looksLikeUUID matches 8-4-4-4-12 hex identifiers.
var looksLikeUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// isAllHex reports whether a token is base16 (hex digest) or base64-ish
// padding. Pure hex has low entropy by construction and is handled elsewhere.
func isAllHex(b []byte) bool {
	for _, c := range b {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return len(b) > 0
}

// isBase64Blob reports whether tok looks like Base64 data rather than a
// credential: it contains only base64 alphabet characters, ends with padding
// or is long, and mixes case + digits the way encoded bytes do.
func isBase64Blob(tok string) bool {
	if len(tok) < 16 {
		return false
	}
	hasLower, hasUpper, hasDigit, hasPad := false, false, false, false
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '=' || c == '+' || c == '/':
			hasPad = true
		default:
			return false
		}
	}
	if !hasLower || !hasUpper || !hasDigit {
		return false
	}
	if hasPad && strings.HasSuffix(tok, "=") {
		return true
	}
	// Unpadded long base64: only accept when very long, which is far more
	// likely encoded data than a human password.
	return len(tok) >= 32
}

// entropySkip returns true when a candidate token is clearly structural.
func (e *Engine) entropySkip(tok string, prev byte) bool {
	for _, p := range entropySkipPrefixes {
		if strings.HasPrefix(tok, p) {
			return true
		}
	}
	for _, sub := range entropySkipSubstrings {
		if strings.Contains(tok, sub) {
			return true
		}
	}
	if looksLikeUUID.MatchString(tok) {
		return true
	}
	if isAllHex([]byte(tok)) && len(tok) >= 32 {
		return true
	}
	if isBase64Blob(tok) {
		return true
	}
	if isIdentifierLike(tok) {
		return true
	}
	// A strict-format placeholder that is in the vault is already redacted;
	// do not re-mask it. Real SG_ strings not in the vault remain eligible.
	if placeholderRe.MatchString(tok) {
		e.mu.RLock()
		_, ok := e.vault[tok]
		e.mu.RUnlock()
		if ok {
			return true
		}
	}
	_ = prev
	return false
}

// isIdentifierLike reports whether tok looks like a source-code identifier
// (camelCase/PascalCase/snake_case/dotted names) rather than a random secret.
func isIdentifierLike(tok string) bool {
	if strings.Contains(tok, ".") && !strings.ContainsAny(tok, "!@#$%^&*()+=[]{}|;:<>?~") {
		return true // package.module.name or filename.ext
	}
	hasLower, hasUpper, hasDigit, hasSym := false, false, false, false
	for _, r := range tok {
		switch {
		case unicode.IsLower(r):
			hasLower = true
		case unicode.IsUpper(r):
			hasUpper = true
		case unicode.IsDigit(r):
			hasDigit = true
		default:
			hasSym = true
		}
	}
	// Long single-case identifiers (no digit or symbol) are words: function
	// names, words in prose, etc.
	if (hasLower || hasUpper) && !hasDigit && !hasSym {
		return true
	}
	if isWordLike(tok) {
		return true
	}
	return false
}

// isWordLike reports whether tok reads as a natural-language word or camelCase
// identifier: only ASCII letters, with no more than one case transition and
// no long run of alternating case. Random secrets mix cases/digits freely.
func isWordLike(tok string) bool {
	transitions := 0
	upperRun, lowerRun := 0, 0
	var prev byte
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		switch {
		case c >= 'a' && c <= 'z':
			lowerRun++
			if lowerRun > 2 {
				upperRun = 0
			}
			if prev >= 'A' && prev <= 'Z' {
				transitions++
			}
		case c >= 'A' && c <= 'Z':
			upperRun++
			if upperRun > 2 {
				lowerRun = 0
			}
			if prev >= 'a' && prev <= 'z' {
				transitions++
			}
		default:
			return false
		}
		prev = c
	}
	if transitions > 1 {
		return false
	}
	// Words are mostly lowercase letters (allow acronyms and CamelCase words).
	lower := 0
	for i := 0; i < len(tok); i++ {
		if tok[i] >= 'a' && tok[i] <= 'z' {
			lower++
		}
	}
	return lower >= len(tok)-2
}

// isHighEntropyToken reports whether a token looks like a random credential:
// long enough, enough distinct characters, mixed classes, and not saturated
// by repetition of a single character.
func (e *Engine) isHighEntropyToken(tok string) bool {
	if len(tok) < e.entropyMinLength {
		return false
	}
	var counts [256]int
	for i := 0; i < len(tok); i++ {
		counts[tok[i]]++
	}
	distinct := 0
	for _, c := range counts {
		if c > 0 {
			distinct++
			// Reject tokens dominated by one character (e.g. "aaaa....").
			if c*2 > len(tok)+1 {
				return false
			}
		}
	}
	if distinct < e.entropyMinChars {
		return false
	}
	if entropyFromCounts(&counts, len(tok)) < 3.0 {
		return false
	}
	return true
}

func entropyFromCounts(counts *[256]int, n int) float64 {
	if n == 0 {
		return 0
	}
	fn := float64(n)
	var h float64
	for _, c := range counts {
		if c == 0 {
			continue
		}
		p := float64(c) / fn
		h -= p * math.Log2(p)
	}
	return h
}

// isTokenByte reports whether c can be part of a contiguous credential token.
func isTokenByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case strings.IndexByte("_@#%^&*+=-.!$~", c) >= 0:
		return true
	}
	return false
}

// redactEntropyTokens scans s for contiguous token-like runs and replaces
// those that look like high-entropy secrets. It never touches tokens that
// overlap an existing placeholder and honours the allowlist.
func (e *Engine) redactEntropyTokens(s, lower string, enforce bool, added map[string]string, record func(string, string, string)) (string, string, map[string]string) {
	if s == "" {
		return s, lower, added
	}
	var out, outLower strings.Builder
	last := 0
	changed := false
	for i := 0; i < len(s); {
		if !isTokenByte(s[i]) {
			i++
			continue
		}
		start := i
		for i < len(s) && isTokenByte(s[i]) {
			i++
		}
		tok := s[start:i]
		if !e.isHighEntropyToken(tok) || e.entropySkip(tok, 0) || e.allowed(tok) {
			continue
		}
		// Reject tokens embedded in a strict-format placeholder; real SG_ strings
		// that are not known placeholders are still eligible for redaction.
		prot := placeholderRe.FindAllStringIndex(s, -1)
		overlap := false
		for _, p := range prot {
			if start < p[1] && i > p[0] {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		if e.containsExact(tok) {
			continue
		}
		if enforce {
			if !changed {
				out.Reset()
				out.WriteString(s[:start])
				outLower.WriteString(lower[:start])
				changed = true
			} else {
				out.WriteString(s[last:start])
				outLower.WriteString(lower[last:start])
			}
			token := e.makePlaceholder("E", -1, tok)
			out.WriteString(token)
			outLower.WriteString(strings.ToLower(token))
			added = ingestToken(added, token, tok)
			last = i
		}
		record("entropy-string", tok, "")
	}
	if !changed {
		return s, lower, added
	}
	out.WriteString(s[last:])
	outLower.WriteString(lower[last:])
	return out.String(), outLower.String(), added
}

func (e *Engine) replaceRegex(s, lower string, re *regexp.Regexp, group int, kind, name string, accept func(string) bool, enforce bool, added map[string]string, record func(string, string, string), keyword string) (string, string, map[string]string) {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s, lower, added
	}
	// Skip matches that overlap an already present placeholder, including
	// placeholders inserted by earlier phases of this same pass.
	var protected [][2]int
	for _, loc := range placeholderRe.FindAllStringIndex(s, -1) {
		protected = append(protected, [2]int{loc[0], loc[1]})
	}
	inside := func(a, b int) bool {
		for _, p := range protected {
			if a < p[1] && b > p[0] {
				return true
			}
		}
		return false
	}
	var out, outLower strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		if group > 0 && 2*group+1 < len(m) && m[2*group] >= 0 {
			start, end = m[2*group], m[2*group+1]
		}
		if start < last || inside(start, end) {
			continue
		}
		value := s[start:end]
		if e.containsExact(value) || e.allowed(value) || (accept != nil && !accept(value)) {
			continue
		}
		token := e.makePlaceholder(kind, -1, value)
		added = ingestToken(added, token, value)
		if enforce {
			out.WriteString(s[last:start])
			out.WriteString(token)
			outLower.WriteString(strings.ToLower(s[last:start]))
			outLower.WriteString(strings.ToLower(token))
		}
		last = end
		kw := keyword
		if kw == "" && kind == "C" {
			kw = name
		}
		record(name, value, kw)
	}
	if !enforce {
		return s, lower, added
	}
	out.WriteString(s[last:])
	outLower.WriteString(strings.ToLower(s[last:]))
	return out.String(), outLower.String(), added
}

func ingestToken(added map[string]string, token, value string) map[string]string {
	if added == nil {
		added = map[string]string{}
	}
	added[token] = value
	return added
}

func (e *Engine) containsExact(value string) bool {
	for _, ex := range e.exact {
		if ex.value == value {
			return true
		}
	}
	return false
}

func (e *Engine) ShadowBody(body map[string]interface{}, origPath string) {
	e.ShadowBodyReport(body, origPath)
}

// ShadowBodyReport counts would-be detections without rewriting the body.
func (e *Engine) ShadowBodyReport(body map[string]interface{}, origPath string) map[string]int {
	if !e.Active() || body == nil {
		return nil
	}
	report := map[string]int{}
	e.walk(body, false, report)
	e.recordReport("shadow", report)
	return report
}

// RedactBody walks a JSON request body in place and injects the credential hint
// when configured. Values introduced by pattern detection are stored in e.vault.
func (e *Engine) RedactBody(body map[string]interface{}, origPath string) {
	e.RedactBodyReport(body, origPath)
}

// RedactBodyReport is RedactBody returning detection counts by rule name.
func (e *Engine) RedactBodyReport(body map[string]interface{}, origPath string) map[string]int {
	if !e.Active() || body == nil {
		return nil
	}
	report := map[string]int{}
	e.walk(body, true, report)
	if e.Enforce() && e.hint != "" {
		injectHint(body, origPath, e.hint)
	}
	e.recordReport("request", report)
	return report
}

// FormatReport renders detection counts deterministically for logs.
func FormatReport(prefix string, report map[string]int) string {
	if len(report) == 0 {
		return ""
	}
	names := make([]string, 0, len(report))
	for k := range report {
		names = append(names, k)
	}
	sort.Strings(names)
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, fmt.Sprintf("%s=%d", k, report[k]))
	}
	if prefix != "" {
		prefix += " "
	}
	return prefix + strings.Join(parts, " ")
}

func (e *Engine) recordReport(prefix string, report map[string]int) {
	if summary := FormatReport(prefix, report); summary != "" {
		e.mu.Lock()
		e.lastSummary = summary
		e.mu.Unlock()
	}
}

func (e *Engine) LastSummary() string {
	if e == nil {
		return ""
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.lastSummary
}

// structuralKeys are request field names that carry protocol identifiers or
// control values rather than user content. Rewriting them would break
// upstream routing, tool-name validation, or protocol state.
var structuralKeys = map[string]bool{
	"model":                true,
	"tool_choice":          true,
	"previous_response_id": true,
	"prompt_cache_key":     true,
	"call_id":              true,
	"tool_call_id":         true,
	"tool_use_id":          true,
	"response_id":          true,
	"conversation":         true,
	"encoding_name":        true,
	"service_tier":         true,
}

// structuralSubtrees are request subtrees that must stay byte-identical so
// tools and structured-output schemas remain valid for the upstream model.
var structuralSubtrees = map[string]bool{
	"tools":           true,
	"functions":       true,
	"response_format": true,
	"parameters":      true,
	"input_schema":    true,
	"json_schema":     true,
}

// structuralObjectFields are fields of message/tool/request objects where a
// string identifies protocol structure (role, type, name, id, mode, ...).
// They are skipped only on objects that have an explicit "role" or "type"
// field; tool names in particular must match tools[].name or upstream
// validation fails (e.g. 400 tool name invalid or duplicated).
var structuralObjectFields = map[string]bool{
	"role":        true,
	"type":        true,
	"name":        true,
	"id":          true,
	"strict":      true,
	"tool_choice": true,
	"status":      true,
	"namespace":   true,
}

// walk redacts string values in the request body while preserving protocol
// structure. Field names in structuralKeys/structuralSubtrees are skipped
// everywhere. Other fields named in structuralObjectFields are skipped when
// the object is a protocol record identified by its shape:
//   - has "role": chat message (skip role, name, tool_call_id, ...)
//   - has "type": typed content/tool/call record (skip type, name, id, ...)
//   - has "arguments" or "input": tool call/definition (skip name, id, ...)
//
// Strings that contain a JSON object/array (for example tool-call
// `arguments`) are redacted structurally: only JSON values are rewritten and
// keys are preserved, so arbitrary regex/entropy rules can never rename keys.
func (e *Engine) walk(v interface{}, store bool, report map[string]int) {
	e.walkChanged(v, store, report)
}

// walkChanged is walk returning whether anything was rewritten.
func (e *Engine) walkChanged(v interface{}, store bool, report map[string]int) bool {
	changed := false
	redactStr := func(s string) string {
		out, added := e.redactString(s, store && e.Enforce(), report)
		if store && len(added) > 0 && e.mode == "enforce" {
			e.store(added)
		}
		if out != s {
			changed = true
		}
		return out
	}
	walkString := func(s string) string {
		if strings.HasPrefix(s, "data:") {
			return s
		}
		if out, jsonChanged, ok := e.redactEmbeddedJSON(s, store, report); ok {
			if jsonChanged {
				changed = true
			}
			return out
		}
		// Embedded JSON may itself appear inside a longer text (tool output
		// with prose around a JSON payload): rewrite each balanced {...} / [...]
		// span structurally, then run plain-text rules on the remaining parts.
		return e.redactTextWithEmbeddedJSON(s, store, report, &changed, redactStr)
	}
	switch x := v.(type) {
	case map[string]interface{}:
		_, hasRole := x["role"]
		_, hasType := x["type"]
		_, hasArgs := x["arguments"]
		_, hasInput := x["input"]
		protoObject := hasRole || hasType || hasArgs || hasInput
		for k, val := range x {
			if structuralKeys[k] || structuralSubtrees[k] {
				continue
			}
			if protoObject && structuralObjectFields[k] {
				continue
			}
			if s, ok := val.(string); ok {
				x[k] = walkString(s)
			} else if e.walkChanged(val, store, report) {
				changed = true
			}
		}
	case []interface{}:
		for i, val := range x {
			if s, ok := val.(string); ok {
				x[i] = walkString(s)
			} else if e.walkChanged(val, store, report) {
				changed = true
			}
		}
	}
	return changed
}

// redactTextWithEmbeddedJSON splits s into plain-text chunks and balanced JSON
// object/array spans, redacting JSON structurally (keys preserved) and plain
// chunks with the ordinary text rules. If no valid JSON span exists it simply
// redacts the whole string as text.
func (e *Engine) redactTextWithEmbeddedJSON(s string, store bool, report map[string]int, changed *bool, redactStr func(string) string) string {
	var out strings.Builder
	last := 0
	found := false
	for i := 0; i < len(s); i++ {
		if s[i] != '{' && s[i] != '[' {
			continue
		}
		end := matchingJSONEnd(s, i)
		if end < 0 {
			continue
		}
		candidate := s[i:end]
		var parsed interface{}
		if err := json.Unmarshal([]byte(candidate), &parsed); err != nil {
			continue
		}
		found = true
		if i > last {
			out.WriteString(redactStr(s[last:i]))
		}
		if e.walkChanged(parsed, store, report) {
			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			enc.SetEscapeHTML(false)
			if err := enc.Encode(parsed); err == nil {
				out.WriteString(strings.TrimRight(buf.String(), "\n"))
				*changed = true
			} else {
				out.WriteString(candidate)
			}
		} else {
			out.WriteString(candidate)
		}
		last = end
		i = end - 1
	}
	if !found {
		return redactStr(s)
	}
	if last < len(s) {
		out.WriteString(redactStr(s[last:]))
	}
	return out.String()
}

// matchingJSONEnd returns the index just past the JSON value that starts at
// start, balancing braces/brackets and respecting quoted strings, or -1.
func matchingJSONEnd(s string, start int) int {
	depth := 0
	inStr := false
	escaped := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				return i + 1
			}
		}
	}
	return -1
}

// redactEmbeddedJSON detects a string that is itself a JSON object or array and
// redacts it structurally, preserving every object key. ok is false when s is
// not valid JSON (the caller then treats it as plain text).
func (e *Engine) redactEmbeddedJSON(s string, store bool, report map[string]int) (out string, changed bool, ok bool) {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < 2 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return s, false, false
	}
	var parsed interface{}
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return s, false, false
	}
	changed = e.walkChanged(parsed, store, report)
	if !changed {
		return s, false, true
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(parsed); err != nil {
		return s, false, true
	}
	return strings.TrimRight(buf.String(), "\n"), true, true
}

func hasSecretAvailability(s string) bool {
	return strings.Contains(s, "Credentials available:") || strings.Contains(s, "Secret availability:")
}

// injectHint appends a short system instruction describing named credentials.
// It works for all three inbound protocols and ignores the exact path prefix
// (/v1/chat/completions and /chat/completions are equivalent).
func injectHint(body map[string]interface{}, origPath, hint string) {
	if hint == "" {
		return
	}
	switch {
	case strings.HasSuffix(origPath, "/chat/completions"):
		msgs, ok := body["messages"].([]interface{})
		if !ok {
			return
		}
		for _, m := range msgs {
			obj, ok := m.(map[string]interface{})
			if !ok || obj["role"] != "system" {
				continue
			}
			switch content := obj["content"].(type) {
			case string:
				if hasSecretAvailability(content) {
					return
				}
				obj["content"] = content + "\n\n" + hint
			case []interface{}:
				for _, part := range content {
					if pm, ok := part.(map[string]interface{}); ok {
						if txt, ok := pm["text"].(string); ok && hasSecretAvailability(txt) {
							return
						}
					}
				}
				content = append(content, map[string]interface{}{"type": "text", "text": hint})
				obj["content"] = content
			default:
				obj["content"] = hint
			}
			return
		}
		body["messages"] = append([]interface{}{
			map[string]interface{}{"role": "system", "content": hint},
		}, msgs...)
	case strings.HasSuffix(origPath, "/responses"):
		switch instr := body["instructions"].(type) {
		case string:
			if !hasSecretAvailability(instr) {
				body["instructions"] = instr + "\n\n" + hint
			}
		case []interface{}:
			body["instructions"] = append(instr, map[string]interface{}{"type": "input_text", "text": hint})
		default:
			body["instructions"] = hint
		}
	case strings.HasSuffix(origPath, "/messages"):
		switch sys := body["system"].(type) {
		case string:
			if !hasSecretAvailability(sys) {
				body["system"] = sys + "\n\n" + hint
			}
		case []interface{}:
			for _, item := range sys {
				if m, ok := item.(map[string]interface{}); ok {
					if txt, ok := m["text"].(string); ok && hasSecretAvailability(txt) {
						return
					}
				}
			}
			body["system"] = append(sys, map[string]interface{}{"type": "text", "text": hint})
		default:
			body["system"] = hint
		}
	}
}

// Restore replaces all known placeholders in s with their real values.
func (e *Engine) Restore(s string) string {
	if !e.ShouldRestore() || s == "" {
		return s
	}
	if !strings.Contains(s, PlaceholderPrefix) {
		return s
	}
	return placeholderRe.ReplaceAllStringFunc(s, func(tok string) string {
		e.mu.RLock()
		val, ok := e.vault[tok]
		e.mu.RUnlock()
		if ok {
			return val
		}
		// A real user/model string that merely looks like a placeholder must
		// pass through untouched and must not be counted as a leak.
		return tok
	})
}

const maxVaultTokens = 20000

// store saves pattern-detected values in the shared vault so later turns can
// restore placeholders that reappear in conversation history. When the vault
// is full, oldest pattern tokens are evicted while configured exact tokens and
// recently used pattern tokens are retained.
func (e *Engine) store(added map[string]string) {
	if len(added) == 0 {
		return
	}
	e.mu.Lock()
	for tok, val := range added {
		if _, exists := e.vault[tok]; exists && !e.exactTokens[tok] {
			delete(e.vault, tok)
		}
		if len(e.vault) >= maxVaultTokens {
			evicted := false
			for len(e.patternOrder) > 0 {
				oldest := e.patternOrder[0]
				e.patternOrder = e.patternOrder[1:]
				if e.exactTokens[oldest] {
					continue
				}
				if _, ok := e.vault[oldest]; ok {
					delete(e.vault, oldest)
					evicted = true
					break
				}
			}
			if !evicted {
				break
			}
		}
		e.vault[tok] = val
		e.exactTokens[tok] = false
		e.patternOrder = append(e.patternOrder, tok)
	}
	e.mu.Unlock()
}

// RestoringWriter wraps an http.ResponseWriter and restores placeholders on
// the fly. It emits bytes up to the last completed placeholder, holding back
// only a partial suffix (at most maxPlaceholderLen bytes), so TTFT is affected
// by at most one placeholder's length.
type RestoringWriter struct {
	http.ResponseWriter
	engine  *Engine
	pending []byte
	sse     *sseRestoreState
}

func NewRestoringWriter(w http.ResponseWriter, e *Engine) *RestoringWriter {
	return &RestoringWriter{ResponseWriter: w, engine: e}
}

// NewSSERestoringWriter returns a writer for text/event-stream responses. It
// restores placeholders inside SSE JSON string values and carries a partial
// placeholder across delta events of the same streamed field.
func NewSSERestoringWriter(w http.ResponseWriter, e *Engine) *RestoringWriter {
	return &RestoringWriter{ResponseWriter: w, engine: e, sse: newSSERestoreState()}
}

// NewResponseRestoringWriter selects the SSE-aware writer only when response
// restoration is active and the response is an SSE stream. When restoration
// is off or shadowed, the response passes straight through.
func NewResponseRestoringWriter(w http.ResponseWriter, e *Engine, sse bool) *RestoringWriter {
	if sse && e != nil && e.ShouldRestore() {
		return NewSSERestoringWriter(w, e)
	}
	return NewRestoringWriter(w, e)
}

func (rw *RestoringWriter) Write(p []byte) (int, error) {
	if rw.engine == nil || !rw.engine.ShouldRestore() {
		return rw.ResponseWriter.Write(p)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if rw.sse != nil {
		return rw.writeSSE(p)
	}
	rw.pending = append(rw.pending, p...)
	for {
		cut := splitSafe(rw.pending)
		if cut == 0 {
			break
		}
		out := rw.engine.Restore(string(rw.pending[:cut]))
		// Copy the remainder before writing: the underlying writer must not
		// observe an aliased pending buffer, and shifting must happen after
		// Restore has consumed the slice.
		rest := rw.pending[cut:]
		rw.pending = append([]byte(nil), rest...)
		if _, err := rw.ResponseWriter.Write([]byte(out)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush writes any remaining buffered bytes, restoring placeholders if present.
// Remaining bytes at EOF cannot form a placeholder any more, so a partial
// prefix is emitted verbatim instead of being dropped.
func (rw *RestoringWriter) Flush() error {
	if rw.engine == nil || !rw.engine.ShouldRestore() {
		return nil
	}
	if rw.sse != nil {
		return rw.flushSSE()
	}
	if len(rw.pending) == 0 {
		return nil
	}
	pending := rw.pending
	rw.pending = nil
	out := rw.engine.Restore(string(pending))
	_, err := rw.ResponseWriter.Write([]byte(out))
	return err
}

// FlushWriter flushes the wrapped http.ResponseWriter immediately when it
// supports http.Flusher.
func (rw *RestoringWriter) FlushWriter() {
	if fl, ok := rw.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

// splitSafe returns the largest prefix length that can be emitted right now.
// It holds back only a trailing partial prefix ("S", "SG") or an incomplete
// placeholder tail ("SG_P_<hash>_a****"), so SSE chunks split anywhere are
// restored correctly with negligible buffering.
func splitSafe(data []byte) int {
	prefix := []byte(PlaceholderPrefix)
	// Hold back a trailing partial prefix ("S", "SG").
	held := len(data)
	if n := trailingPrefixLen(data, prefix); n > 0 {
		data = data[:len(data)-n]
		held -= n
	}
	// Scan every "SG_" occurrence from left to right and remember the bytes
	// that are safe to emit. A placeholder always starts with SG_<kind>_ and
	// ends with its 8-char mask tail, so the first occurrence that does not
	// (yet) form a strict placeholder marks the safe boundary.
	pos := 0
	safe := 0
	for {
		idx := bytes.Index(data[pos:], prefix)
		if idx < 0 {
			// No further candidate prefix in the remaining bytes: all of it
			// is safe, except the trailing partial prefix handled above.
			safe = len(data)
			break
		}
		start := pos + idx
		if start > safe {
			safe = start
		}
		tok := strictPlaceholderAt(data[start:])
		if tok > 0 {
			safe = start + tok
			pos = safe
			continue
		}
		// Not a complete placeholder. If the remainder could still become one
		// with more chunks, hold it back; otherwise treat "SG_" as literal
		// text (e.g. the model discussing the placeholder format) and keep
		// emitting the rest of the response.
		if maybePlaceholderPrefix(string(data[start:])) {
			break
		}
		pos = start + len(prefix)
	}
	if held < safe {
		safe = held
	}
	return safe
}

// strictPlaceholderAt returns the length of the strict placeholder starting
// at the beginning of b, or 0 if b does not start with a complete one.
func strictPlaceholderAt(b []byte) int {
	loc := placeholderRe.FindIndex(b)
	if loc == nil || loc[0] != 0 {
		return 0
	}
	return loc[1]
}

const tailAllowedChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@#%^&+=~!.*-"

func isTailChar(c byte) bool { return strings.IndexByte(tailAllowedChars, c) >= 0 }

// maybePlaceholderPrefix reports whether s could be the beginning of a strict
// placeholder. It is used by splitSafe to decide whether a trailing "SG_..."
// segment must be buffered or can be emitted as literal text.
func maybePlaceholderPrefix(s string) bool {
	if s == "" || s == "S" || s == "SG" || s == "SG_" {
		return true
	}
	if len(s) < 3 || s[:3] != "SG_" {
		return false
	}
	rest := s[3:]
	switch rest[0] {
	case 'C', 'E':
		rest = rest[1:]
		if rest == "" {
			return true
		}
		if rest[0] != '_' {
			return false
		}
		return isHexTailPrefix(rest[1:])
	case 'P':
		rest = rest[1:]
		if rest == "" {
			return true
		}
		if rest[0] == '_' {
			r := rest[1:]
			return isHexTailPrefix(r) || isIdxTailPrefix(r)
		}
		if rest[0] >= '0' && rest[0] <= '9' {
			return isIdxTailPrefix(rest)
		}
		return false
	default:
		return false
	}
}

func isIdxTailPrefix(s string) bool {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return false
	}
	if i == len(s) {
		return true
	}
	if s[i] != '_' {
		return false
	}
	return isHexTailPrefix(s[i+1:])
}

func isHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}

func isHexTailPrefix(s string) bool {
	i := 0
	for i < len(s) && i < 12 && isHexDigit(s[i]) {
		i++
	}
	if i == len(s) {
		// Ended inside the hex part: could still grow into 8 or 12 hex.
		return true
	}
	if s[i] != '_' {
		return false
	}
	// 8 hex is the current format; 12 hex is the legacy format.
	if i != 8 && i != 12 {
		return false
	}
	tail := s[i+1:]
	if len(tail) > 8 {
		return false
	}
	for j := 0; j < len(tail); j++ {
		if j == 0 || j == 7 {
			if !isTailChar(tail[j]) {
				return false
			}
		} else if tail[j] != '*' {
			return false
		}
	}
	return true
}

func trailingPrefixLen(data, prefix []byte) int {
	max := len(prefix) - 1
	if len(data) < max {
		max = len(data)
	}
	for n := max; n > 0; n-- {
		if bytes.HasSuffix(data, prefix[:n]) {
			return n
		}
	}
	return 0
}

const maxPlaceholderLen = 30 // "SG_P_999_0123456789ab_a******z"

// TransferVault copies pattern-detected placeholders from an older engine so
// config reloads do not break restoration for in-flight sessions.
func (e *Engine) TransferVault(prev *Engine) {
	if e == nil || prev == nil {
		return
	}
	prev.mu.RLock()
	defer prev.mu.RUnlock()
	e.mu.Lock()
	for tok, val := range prev.vault {
		if len(e.vault) > 20000 {
			break
		}
		e.vault[tok] = val
	}
	e.mu.Unlock()
}

// MarshalJSON is kept for compatibility with tests inspecting redacted bodies.
func MarshalRedacted(v interface{}) ([]byte, error) { return json.Marshal(v) }
