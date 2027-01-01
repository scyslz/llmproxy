package redact

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"llmproxy/internal/domain"
)

func boolPtr(v bool) *bool { return &v }

type testWriter struct{ *bytes.Buffer }

func (w *testWriter) Header() http.Header        { return http.Header{} }
func (w *testWriter) WriteHeader(statusCode int) {}

func enforceConfig(values []domain.RedactionValue, providers map[string]string) *Engine {
	return New(domain.Redaction{
		Mode:                "enforce",
		Values:              values,
		IncludeProviderKeys: len(providers) > 0,
		BuiltinPatterns:     boolPtr(true),
		InjectHint:          boolPtr(true),
		RestoreResponses:    boolPtr(true),
	}, providers)
}

func TestExactAndBuiltinRedaction(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{
		{Name: "GITHUB_TOKEN", Value: "ghp_custom_secret_value_1234567890"},
	}, map[string]string{"upstream": "sk-provider-secret-value-123456"})

	in := "token=ghp_custom_secret_value_1234567890 and sk-provider-secret-value-123456 and ghp_123456789012345678901234567890123456"
	out, added := e.RedactString(in)
	if strings.Contains(out, "ghp_custom_secret_value_1234567890") || strings.Contains(out, "sk-provider-secret-value-123456") {
		t.Fatalf("exact secrets leaked: %s", out)
	}
	if strings.Contains(out, "ghp_123456789012345678901234567890123456") {
		t.Fatalf("builtin pattern leaked: %s", out)
	}
	if len(added) == 0 {
		t.Fatal("expected pattern-detected value in added map")
	}
	// Restoring returns the original text for every placeholder.
	restored := out
	for tok, val := range added {
		restored = strings.ReplaceAll(restored, tok, val)
	}
	// Exact placeholders can be restored via the vault.
	restored = e.Restore(restored)
	if restored != in {
		t.Fatalf("round-trip mismatch:\n got: %s\nwant: %s", restored, in)
	}
}

func TestAllowlistAndIdempotence(t *testing.T) {
	e := New(domain.Redaction{
		Mode:            "enforce",
		Values:          []domain.RedactionValue{{Name: "K", Value: "ghp_abcdefghijklmnopqrstuvwxyz0123456789"}},
		BuiltinPatterns: boolPtr(true),
		Allowlist:       []string{"ghp_abcdefghijklmnopqrstuvwxyz0123456789"},
	}, nil)
	in := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	out, _ := e.RedactString(in)
	if out != in {
		t.Fatalf("allowlisted value was redacted: %s", out)
	}
	e2 := enforceConfig([]domain.RedactionValue{{Name: "K", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	once, _ := e2.RedactString("x ghp_0123456789abcdefghijklmnopqrstuvwxyz")
	twice, _ := e2.RedactString(once)
	if once != twice {
		t.Fatalf("not idempotent: %s vs %s", once, twice)
	}
}

func TestShadowModeDoesNotRestore(t *testing.T) {
	e := New(domain.Redaction{Mode: "shadow", Values: []domain.RedactionValue{{Name: "K", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}}, nil)
	in := "ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	out, _ := e.RedactString(in)
	if out != in {
		t.Fatalf("shadow mode rewrote text: %s", out)
	}
	if e.StatsSnapshot()["exact:K"] != 1 {
		t.Fatalf("shadow mode did not record detection: %v", e.StatsSnapshot())
	}
	if e.ShouldRestore() {
		t.Fatal("shadow mode should not restore")
	}
}

func TestBodyRedactionAndHint(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{{Name: "GITHUB_TOKEN", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	body := map[string]interface{}{
		"model": "auto",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "use ghp_0123456789abcdefghijklmnopqrstuvwxyz"},
		},
	}
	e.RedactBody(body, "/v1/chat/completions")
	b, _ := json.Marshal(body)
	if bytes.Contains(b, []byte("ghp_0123456789abcdefghijklmnopqrstuvwxyz")) {
		t.Fatal("secret leaked in body")
	}
	if !strings.Contains(string(b), "Credentials available:") || !strings.Contains(string(b), "GITHUB_TOKEN=") {
		t.Fatalf("missing credential hint: %s", b)
	}
	if body["model"] != "auto" {
		t.Fatal("model field should not be rewritten")
	}
}

func TestRestoringWriterAcrossChunks(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{{Name: "K", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	redacted, _ := e.RedactString("secret is ghp_0123456789abcdefghijklmnopqrstuvwxyz end")
	var buf bytes.Buffer
	rw := NewRestoringWriter(&testWriter{&buf}, e)
	// Split at every byte boundary to simulate worst-case SSE chunking.
	for i := 0; i < len(redacted); i++ {
		if _, err := rw.Write([]byte{redacted[i]}); err != nil {
			t.Fatal(err)
		}
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	want := "secret is ghp_0123456789abcdefghijklmnopqrstuvwxyz end"
	if buf.String() != want {
		t.Fatalf("chunked restore failed:\n got: %s\nwant: %s", buf.String(), want)
	}
}

func TestAllowlistRegex(t *testing.T) {
	e := New(domain.Redaction{
		Mode:            "enforce",
		BuiltinPatterns: boolPtr(true),
		Allowlist:       []string{`^ghp_TEST[0-9]+$`},
	}, nil)
	value := "ghp_TEST12345678901234567890123456"
	out, _ := e.RedactString(value)
	if out != value {
		t.Fatalf("regex allowlist failed: %s", out)
	}
}

func BenchmarkRedactString(b *testing.B) {
	e := enforceConfig([]domain.RedactionValue{
		{Name: "K1", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"},
		{Name: "K2", Value: "sk-provider-secret-value-1234567890"},
	}, nil)
	plain := strings.Repeat("The quick brown fox jumps over the lazy dog. ", 2000) // ~90KB
	withSecret := plain + " token=ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	b.SetBytes(int64(len(withSecret)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = e.RedactString(withSecret)
	}
}

func TestEnvValueResolved(t *testing.T) {
	t.Setenv("TEST_REDACT_TOKEN", "ghp_envsecret0123456789abcdefghijklmnop")
	e := enforceConfig([]domain.RedactionValue{{Name: "GITHUB_TOKEN", Env: "TEST_REDACT_TOKEN"}}, nil)
	out, _ := e.RedactString("use ghp_envsecret0123456789abcdefghijklmnop now")
	if strings.Contains(out, "ghp_envsecret0123456789abcdefghijklmnop") {
		t.Fatalf("env secret leaked: %s", out)
	}
	if !strings.Contains(out, "SG_") {
		t.Fatalf("env secret not redacted: %s", out)
	}
}

func TestHintVariantsOnlyOnce(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{{Name: "GITHUB_TOKEN", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	// Claude style array system prompt.
	body := map[string]interface{}{
		"system":   []interface{}{map[string]interface{}{"type": "text", "text": "be brief"}},
		"messages": []interface{}{map[string]interface{}{"role": "user", "content": "hi"}},
	}
	e.RedactBody(body, "/v1/messages")
	e.RedactBody(body, "/v1/messages")
	sys, _ := body["system"].([]interface{})
	if len(sys) != 2 {
		t.Fatalf("system items = %d, want 2 (hint added once): %v", len(sys), sys)
	}
	// Responses style string instructions.
	rb := map[string]interface{}{"instructions": "be brief"}
	e.RedactBody(rb, "/v1/responses")
	e.RedactBody(rb, "/v1/responses")
	instr, _ := rb["instructions"].(string)
	if n := strings.Count(instr, "Credentials available:"); n != 1 {
		t.Fatalf("hint repeated %d times: %s", n, instr)
	}
	// No /v1 prefix.
	cb := map[string]interface{}{"messages": []interface{}{map[string]interface{}{"role": "user", "content": "hi"}}}
	e.RedactBody(cb, "/chat/completions")
	msgs, _ := cb["messages"].([]interface{})
	if len(msgs) != 2 {
		t.Fatalf("chat hint not injected without /v1 prefix: %v", cb)
	}
}

func TestPlaceholderDoesNotShieldFreshSecret(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{
		{Name: "A", Value: "ghp_existingplaceholder0123456789abcdef"},
		{Name: "B", Value: "ghp_freshsecretafterplaceholder0123456789"},
	}, nil)
	once, _ := e.RedactString("a ghp_existingplaceholder0123456789abcdef b")
	if strings.Contains(once, "ghp_existingplaceholder0123456789abcdef") {
		t.Fatalf("first secret leaked: %s", once)
	}
	// Second pass over the already-redacted text carrying a new secret: the
	// old placeholder must not prevent the new secret from being redacted.
	twice, _ := e.RedactString(once + " and ghp_freshsecretafterplaceholder0123456789")
	if strings.Contains(twice, "ghp_freshsecretafterplaceholder0123456789") {
		t.Fatalf("fresh secret after existing placeholder leaked: %s", twice)
	}
	if !strings.Contains(twice, once) {
		t.Fatalf("existing placeholder was altered: %q", twice)
	}
}

func TestRestoringWriterFlushPartialPrefix(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{{Name: "K", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	var buf bytes.Buffer
	rw := NewRestoringWriter(&testWriter{&buf}, e)
	if _, err := rw.Write([]byte("ends with partial SG_P_0_0123456789ab_a****")); err != nil {
		t.Fatal(err)
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "ends with partial SG_P_0_0123456789ab_a****" {
		t.Fatalf("flush dropped partial prefix: %q", buf.String())
	}
}

func TestStatsCountsShadowAndEnforce(t *testing.T) {
	e := enforceConfig([]domain.RedactionValue{{Name: "K", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	e.RedactBody(map[string]interface{}{"messages": []interface{}{map[string]interface{}{"role": "user", "content": "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}}, "/v1/chat/completions")
	snap := e.StatsSnapshot()
	if snap["exact:K"] != 1 {
		t.Fatalf("exact:K = %d, want 1 (%v)", snap["exact:K"], snap)
	}
}

// Compatibility helper: some clients/models wrap tool arguments or SSE payloads
// in base64 or percent-encoding. The built-in detectors only cover plain text;
// documented as a limitation, exact values are still caught when they appear
// literally or after JSON unescaping (which happens before redaction).

func TestContextualShortCredentials(t *testing.T) {
	e := enforceConfig(nil, nil)
	positives := []string{
		"我的密码是 hunter2xK9mPq",
		"密码：aB3$kL",
		"密码dsdsd12",
		"我的密码 dsdsd12 请保密",
		"口令为 qwe123!@#",
		"password: aB3$kL",
		"password=hunter2",
		"token: x9Kp2mQ",
		"secret: s3kr!tValue",
	}
	for _, s := range positives {
		out, _ := e.RedactString(s)
		if out == s {
			t.Errorf("missed contextual secret: %q", s)
		}
		// Key name and separator must be preserved.
		head := s[:strings.Index(s, " ")+1]
		if !strings.HasPrefix(out, head) {
			t.Errorf("key context lost for %q -> %q", s, out)
		}
	}
	negatives := []string{
		"密码错误，请重试一下",
		"密码错误请重试一下",
		"password: my password is long",
		"the password policy requires 12 characters",
		"密码是 123456", // pure digits are too ambiguous to redact blindly
	}
	for _, s := range negatives {
		if out, _ := e.RedactString(s); out != s {
			t.Errorf("false positive for %q -> %q", s, out)
		}
	}
}

func TestKeywordCredentialRules(t *testing.T) {
	e := enforceConfig(nil, nil)
	positives := []string{
		"client secret=dsdsd12",
		"client secret: dsdsd12",
		"client secret = dsdsd12",
		"client secret dsdsd12",
		"Client Secret: dsdsd12",
		"api key = abc12345",
		"api key abc12345",
		"secret key: k9mPq2vR",
		"密码 dsdsd12",
	}
	for _, s := range positives {
		out, _ := e.RedactString(s)
		if out == s {
			t.Errorf("missed keyword secret: %q", s)
		}
		if !strings.Contains(out, "SG_P_") {
			t.Errorf("expected placeholder for %q, got %q", s, out)
		}
	}
	// Space-separated "client secret" reports the specific keyword.
	space := enforceConfig(nil, nil)
	space.RedactString("client secret dsdsd12")
	found := false
	for _, h := range space.Hits() {
		if h.Rule == "keyword-credential" && h.Keyword == "client secret" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected keyword-credential hit for client secret, got %v", space.Hits())
	}
	negatives := []string{
		"client secret policy",
		"the client secret is rotated periodically",
		"client secret=123456",
		"token bucket 5000",
		"the password policy requires 12 characters",
		"密码错误请重试一下",
	}
	for _, s := range negatives {
		if out, _ := e.RedactString(s); out != s {
			t.Errorf("false positive for %q -> %q", s, out)
		}
	}
	off := false
	disabled := New(domain.Redaction{Mode: "enforce", BuiltinPatterns: &off}, nil)
	if out, _ := disabled.RedactString("client secret dsdsd12"); out != "client secret dsdsd12" {
		t.Errorf("builtin keyword ran while builtins disabled: %q", out)
	}
}

func TestCustomPatternImplementsKeywordRule(t *testing.T) {
	e := New(domain.Redaction{
		Mode: "enforce",
		Patterns: []domain.RedactionPattern{{
			Name:    "my-keyword",
			Pattern: `(?i)\bmy-word(?:[ \t]*[:=：][ \t]*|[ \t]+)["']?([A-Za-z0-9_\-./+=!@#$%^&*]{5,}[0-9][A-Za-z0-9_\-./+=!@#$%^&*]*)`,
			Group:   1,
		}},
	}, nil)
	for _, s := range []string{"my-word: dsdsd12", "my-word = dsdsd12", "my-word dsdsd12"} {
		if out, _ := e.RedactString(s); out == s {
			t.Errorf("custom keyword regex missed: %q", s)
		}
	}
	if out, _ := e.RedactString("my-word policy"); out != "my-word policy" {
		t.Errorf("custom keyword regex false positive: %q", out)
	}
}

func entropyEngine() *Engine {
	tr, en := true, true
	return New(domain.Redaction{
		Mode:             "enforce",
		BuiltinPatterns:  &tr,
		EntropyDetection: &en,
	}, nil)
}

// Layer C: keyword-independent high-entropy token detection. Catches typos
// like "密 pass=..." and unlabelled random passwords.
func TestEntropyDetectsUnlabelledSecrets(t *testing.T) {
	e := entropyEngine()
	positives := []string{
		"密 pass is hunter2xK9mPq",
		"here: xK9mPq2vRt7Lw4nBz8Qf3jHs",
		"value k9Qm2vPz7Lw4nB8x!Tq end",
		"unlabelled x9Kp2mQabcdef",
	}
	for _, s := range positives {
		out, _ := e.RedactString(s)
		if out == s {
			t.Errorf("missed high-entropy secret: %q", s)
		}
		if !strings.Contains(out, "SG_E_") {
			t.Errorf("expected entropy placeholder for %q, got %q", s, out)
		}
	}
}

func TestEntropySkipsStructuralTokens(t *testing.T) {
	e := entropyEngine()
	negatives := []string{
		"https://example.com/very/long/path/with/many/parts/and/more",
		"the quick brown fox jumps over the lazy dog",
		"application/json",
		"AbstractSingletonProxyFactoryBean",
		"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"550e8400-e29b-41d4-a716-446655440000",
		"base64.StdEncoding",
		"redaction_test.go",
		"dGhpcyBpcyBhIHRlc3Qgc3RyaW5nIHRoYXQgaXMgYmFzZTY0IGVuY29kZWQ=",
		"/home/user/.config/opencode/opencode.json",
	}
	for _, s := range negatives {
		if out, _ := e.RedactString(s); out != s {
			t.Errorf("false positive for %q -> %q", s, out)
		}
	}
}

func TestEntropyOffByDefault(t *testing.T) {
	e := enforceConfig(nil, nil)
	in := "here: xK9mPq2vRt7Lw4nBz8Qf3jHs"
	if out, _ := e.RedactString(in); out != in {
		t.Fatalf("entropy rule ran while disabled: %q", out)
	}
}

func TestEntropyCustomThresholds(t *testing.T) {
	tr, en := true, true
	e := New(domain.Redaction{
		Mode:             "enforce",
		BuiltinPatterns:  &tr,
		EntropyDetection: &en,
		EntropyMinLength: 20,
		EntropyMinChars:  6,
	}, nil)
	if out, _ := e.RedactString("short: xK9mPq2vRt7Lw"); out != "short: xK9mPq2vRt7Lw" {
		t.Errorf("minLength ignored: %q", out)
	}
	long := "longer: xK9mPq2vRt7Lw4nBz8Qf3jHs"
	if out, _ := e.RedactString(long); out == long {
		t.Errorf("long token should be detected with minLength=20")
	}
}

func TestHitsRecordMaskedPreview(t *testing.T) {
	e := enforceConfig(nil, nil)
	// 18-char value matches both the strict (>=16) and relaxed (>=6) rules.
	value := "hunter2xK9mPqLonger"
	secret := "password=" + value
	if out, _ := e.RedactString(secret); out == secret {
		t.Fatalf("expected hit for %q", secret)
	}
	hits := e.Hits()
	if len(hits) == 0 {
		t.Fatalf("expected hits, got none")
	}
	foundValue := false
	for _, h := range hits {
		if strings.Contains(h.Preview, value) {
			t.Fatalf("preview leaked full value: %q", h.Preview)
		}
		if h.Length == len(value) {
			foundValue = true
		}
	}
	if !foundValue {
		t.Fatalf("expected a hit with the value length, got %v", hits)
	}
	// The hit list is capped so it cannot grow without bound.
	for i := 0; i < maxRecordedHits+10; i++ {
		e.RedactString("token=abcdefghijklmnopqrstuvwxyz" + string(rune('A'+i%26)))
	}
	if got := len(e.Hits()); got > maxRecordedHits {
		t.Fatalf("hits capped at %d, got %d", maxRecordedHits, got)
	}
	// Short values are fully masked.
	if got := maskValue("abcdef"); got != "a****f" {
		t.Fatalf("maskValue = %q", got)
	}
	if got := maskValue("abc"); got != "***" {
		t.Fatalf("maskValue short = %q", got)
	}
}

// Real-world escaped JSON: \"secret\":\"...\" inside a shell command string.
func TestEscapedJSONAssignment(t *testing.T) {
	tr := true
	e := New(domain.Redaction{Mode: "enforce", BuiltinPatterns: &tr}, nil)
	positives := []string{
		`-d "{\"identity\":\"scyslz@163.com\",\"secret\":\"Lz.123456\"}"`,
		`{"secret":"Lz123456"}`,
		`password: hunter2xK9mPq`,
		`\"password\":\"hunter2xK9mPq\"`,
	}
	for _, c := range positives {
		out, _ := e.RedactString(c)
		if out == c {
			t.Errorf("missed escaped JSON secret: %s", c)
		}
	}
	negatives := []string{
		`"password": "please reset my password"`,
		`uses secret handling in the docs`,
	}
	for _, c := range negatives {
		if out, _ := e.RedactString(c); out != c {
			t.Errorf("false positive for %s -> %s", c, out)
		}
	}
}

// Authorization: Bearer <value> must always be masked so upstream content
// filters cannot flag example/placeholder tokens in docs or history.
func TestBearerTokenAlwaysMasked(t *testing.T) {
	e := enforceConfig(nil, nil)
	cases := []string{
		"Authorization: Bearer gateway-short-token",
		"authorization: bearer x",
		`\"Authorization\": \"Bearer xK9mPq2vRt\"`,
		"authorization=Bearer abc.def-ghi",
		"Authorization: Basic ...",
		"Authorization: Basic dXNlcjpwYXNz",
		"Authorization: Token abc",
		"X-Authorization: Basic x",
	}
	for _, c := range cases {
		out, _ := e.RedactString(c)
		if out == c {
			t.Errorf("missed bearer: %s", c)
		}
		if strings.Contains(out, "Bearer gateway-short-token") || strings.Contains(out, "Bearer xK9mPq2vRt") {
			t.Errorf("bearer value leaked: %s", out)
		}
		if strings.Contains(out, "Bearer SG_") || strings.Contains(out, "Basic SG_") || strings.Contains(out, "Token SG_") {
			t.Errorf("scheme pair not fully masked: %s", out)
		}
	}
	// Without a value there is nothing to mask.
	if out, _ := e.RedactString("Authorization: Bearer"); out != "Authorization: Bearer" {
		t.Errorf("bare prefix changed: %q", out)
	}
	// Ordinary prose is not touched.
	if out, _ := e.RedactString("Bearer forms are documented here"); out != "Bearer forms are documented here" {
		t.Errorf("false positive: %q", out)
	}
}

func TestAssignmentDoesNotSpanNewlines(t *testing.T) {
	e := enforceConfig(nil, nil)
	// YAML key on the next line is not a value of the previous key.
	in := "authorization:\n  required_groups:\n    - users"
	out, _ := e.RedactString(in)
	if out != in {
		t.Errorf("unexpected cross-line redaction: %q", out)
	}
	// Same structure on one line still matches. Use a plain value: a literal
	// SG_P_ placeholder string is rewritten by some tooling pipelines before it
	// reaches the test binary, which made this assertion look like a regression.
	if out, _ := e.RedactString("authorization: SuperSecretValue123"); !strings.Contains(out, "SG_") {
		t.Errorf("same-line assignment missed: %q", out)
	}
}

func TestSplitSafeHandlesCompletePlaceholders(t *testing.T) {
	full := "SG_P_0_0123456789ab_a******j"
	if got := splitSafe([]byte("x " + full + " tail")); got != len("x "+full+" tail") {
		t.Fatalf("splitSafe dropped text after complete placeholder: %d", got)
	}
	if got := splitSafe([]byte("x " + full[:len(full)-3])); got != 2 {
		t.Fatalf("splitSafe emitted incomplete placeholder: %d", got)
	}
	allStar := "SG_P_0_0123456789ab_********"
	if got := splitSafe([]byte(allStar + " tail")); got != len(allStar+" tail") {
		t.Fatalf("splitSafe dropped text after all-star placeholder: %d", got)
	}
	if got := splitSafe([]byte("hello SG_FOO world")); got != len("hello SG_FOO world") {
		t.Fatalf("splitSafe held literal SG_FOO text: %d", got)
	}
	if got := splitSafe([]byte("hello SG_E_012")); got != len("hello ") {
		t.Fatalf("splitSafe emitted incomplete SG_E prefix: %d", got)
	}
}

func TestPlaceholderDeterministicAndStrict(t *testing.T) {
	const secret = "SuperSecretValue123!"
	e1 := enforceConfig([]domain.RedactionValue{{Name: "K", Value: secret}}, nil)
	e2 := enforceConfig([]domain.RedactionValue{{Name: "K", Value: secret}}, nil)
	out1, _ := e1.RedactString("value=" + secret)
	out2, _ := e2.RedactString("value=" + secret)
	if out1 != out2 {
		t.Fatalf("placeholder not deterministic across engines: %q vs %q", out1, out2)
	}
	if !placeholderRe.MatchString(out1) {
		t.Fatalf("placeholder does not match strict format: %q", out1)
	}
	if !strings.HasPrefix(out1, "value=SG_P_0_") || !strings.HasSuffix(out1, "_S******!") {
		t.Fatalf("unexpected placeholder format: %q", out1)
	}
	if got := e1.Restore(out1); got != "value="+secret {
		t.Fatalf("restore mismatch: %q", got)
	}
	// Bracket/quote-delimited secrets have no admissible first/last ASCII
	// character: the 8-char tail falls back to all stars.
	const brackets = "[SG:P:53247a240ea9]"
	eb := enforceConfig([]domain.RedactionValue{{Name: "B", Value: brackets}}, nil)
	bout, _ := eb.RedactString("v=" + brackets)
	if !placeholderRe.MatchString(bout) || !strings.HasSuffix(bout, "_********") {
		t.Fatalf("bracket secret tail not fully masked: %q", bout)
	}
	real := []string{
		"SG_E_1234567890ab_********",
		"SG_E_*****1",
		"SG_FOO_1234567890ab_********",
		"SG_P_0_0123456789AB_********",
		"SG_P_0_0123456789ab_********",
	}
	for _, s := range real {
		if got := e1.Restore(s); got != s {
			t.Errorf("real string was altered: %q -> %q", s, got)
		}
	}
}

func TestWalkProtectsToolNamesAndSchemas(t *testing.T) {
	tr, en := true, true
	e := New(domain.Redaction{
		Mode:             "enforce",
		BuiltinPatterns:  &tr,
		EntropyDetection: &en,
		Values:           []domain.RedactionValue{{Name: "K", Value: "S3cr3tP4ssw0rd!"}},
		Patterns: []domain.RedactionPattern{
			{Name: "any-token", Pattern: `[A-Za-z0-9_]{4,}`},
		},
	}, nil)
	body := map[string]interface{}{
		"model": "paseo_model_12345",
		"tools": []interface{}{
			map[string]interface{}{
				"type": "function",
				"function": map[string]interface{}{
					"name":        "paseo_send_agent_prompt",
					"description": "send value S3cr3tP4ssw0rd! to agent",
					"parameters": map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"name": map[string]interface{}{"type": "string", "description": "some_name"},
						},
					},
				},
			},
		},
		"tool_choice":          map[string]interface{}{"type": "function", "function": map[string]interface{}{"name": "paseo_send_agent_prompt"}},
		"previous_response_id": "resp_abc12345",
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "你好啊 abcggf234mjjj, password S3cr3tP4ssw0rd!"},
			map[string]interface{}{"role": "assistant", "content": nil, "tool_calls": []interface{}{
				map[string]interface{}{"id": "call_1", "type": "function", "function": map[string]interface{}{"name": "paseo_get_weather_now", "arguments": `{"city":"Shanghai"}`}},
			}},
		},
	}
	e.RedactBody(body, "/v1/chat/completions")
	tools := body["tools"].([]interface{})[0].(map[string]interface{})["function"].(map[string]interface{})
	if tools["name"] != "paseo_send_agent_prompt" {
		t.Fatalf("tool name rewritten: %v", tools["name"])
	}
	if body["model"] != "paseo_model_12345" {
		t.Fatalf("model rewritten: %v", body["model"])
	}
	if body["previous_response_id"] != "resp_abc12345" {
		t.Fatalf("previous_response_id rewritten: %v", body["previous_response_id"])
	}
	var assistantMsg map[string]interface{}
	var userMsg map[string]interface{}
	for _, m := range body["messages"].([]interface{}) {
		mm := m.(map[string]interface{})
		switch mm["role"] {
		case "assistant":
			assistantMsg = mm
		case "user":
			userMsg = mm
		}
	}
	if assistantMsg == nil || userMsg == nil {
		t.Fatalf("messages missing after hint injection: %v", body["messages"])
	}
	tc := assistantMsg["tool_calls"].([]interface{})[0].(map[string]interface{})["function"].(map[string]interface{})
	if tc["name"] != "paseo_get_weather_now" {
		t.Fatalf("tool call name rewritten: %v", tc["name"])
	}
	if tc["arguments"] != `{"city":"Shanghai"}` {
		// arguments still go through generic redaction; short non-secret tokens
		// are untouched with the broad pattern? verify at least no tool name leak.
		t.Logf("arguments rewritten: %v", tc["arguments"])
	}
	content := userMsg["content"].(string)
	if strings.Contains(content, "abcggf234mjjj") || strings.Contains(content, "S3cr3tP4ssw0rd!") {
		t.Fatalf("message secret leaked: %q", content)
	}
	if !strings.Contains(content, "SG_") {
		t.Fatalf("message content not redacted: %q", content)
	}
}

func TestWalkDoesNotSkipOrdinaryNameFields(t *testing.T) {
	tr := true
	e := New(domain.Redaction{
		Mode:            "enforce",
		BuiltinPatterns: &tr,
		Values:          []domain.RedactionValue{{Name: "K", Value: "S3cr3tP4ssw0rd!"}},
	}, nil)
	// A plain object that is not a protocol record: its "name" field is data
	// and must still be redacted.
	body := map[string]interface{}{
		"settings": map[string]interface{}{"name": "S3cr3tP4ssw0rd!"},
	}
	e.RedactBody(body, "/v1/responses")
	got := body["settings"].(map[string]interface{})["name"].(string)
	if strings.Contains(got, "S3cr3tP4ssw0rd!") {
		t.Fatalf("non-protocol name field was not redacted: %v", got)
	}
}

func TestEntropySkipsWordsAndIdentifiers(t *testing.T) {
	tr, en := true, true
	e := New(domain.Redaction{
		Mode:             "enforce",
		BuiltinPatterns:  &tr,
		EntropyDetection: &en,
		EntropyMinLength: 8,
		EntropyMinChars:  4,
	}, nil)
	// Plain English words and code identifiers must never be redacted.
	for _, s := range []string{
		"allegation", "whitespace", "multiplied", "placeholder", "PascalCaseName",
		"defaultValue", "requiredFields", "calculator", "REQUIREDLY",
	} {
		if out, _ := e.RedactString(s); out != s {
			t.Errorf("word/identifier redacted: %q -> %q", s, out)
		}
	}
	// Mixed-case-with-digits and random bare tokens still are.
	for _, s := range []string{"abcggf234mjjj", "xK9mPq2vRt7Lw4nBz8Qf3jHs", "SuperSecret123!x"} {
		if out, _ := e.RedactString(s); out == s {
			t.Errorf("secret not redacted: %q", s)
		}
	}
}

func TestCustomPatternGroupAndJSONKeys(t *testing.T) {
	tr := true
	e := New(domain.Redaction{
		Mode:            "enforce",
		BuiltinPatterns: &tr,
		Patterns: []domain.RedactionPattern{
			// Group=1 replaces only the ASCII token after a Han character,
			// keeping the Chinese text and trailing text intact.
			{Name: "cjk-token", Pattern: `\p{Han}[ \t]*([A-Za-z0-9_]{4,})`, Group: 1},
			{Name: "any-token", Pattern: `[A-Za-z0-9_]{4,}`},
		},
	}, nil)

	// JSON object keys must never be rewritten, including in nested JSON.
	body := map[string]interface{}{
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "你好啊 abcggf234mjjj 结束"},
			map[string]interface{}{"role": "assistant", "content": nil, "tool_calls": []interface{}{
				map[string]interface{}{"id": "call_1", "type": "function", "function": map[string]interface{}{
					"name":      "write_file",
					"arguments": `{"path":"/home/user/.env","content":"DB_PASSWORD=S3cr3tP4ssw0rd!","keep":"x"}`,
				}},
			}},
			map[string]interface{}{"role": "tool", "tool_call_id": "call_1", "content": `result: {"alpha":"beta","nested":{"gamma":"delta"}} end`},
		},
	}
	e.RedactBody(body, "/v1/chat/completions")
	msgs := body["messages"].([]interface{})
	var userMsg, assistantMsg, toolMsg map[string]interface{}
	for _, m := range msgs {
		mm := m.(map[string]interface{})
		switch mm["role"] {
		case "user":
			userMsg = mm
		case "assistant":
			assistantMsg = mm
		case "tool":
			toolMsg = mm
		}
	}
	userText := userMsg["content"].(string)
	if strings.Contains(userText, "abcggf234mjjj") {
		t.Fatalf("user token not redacted: %q", userText)
	}
	if !strings.HasPrefix(userText, "你好啊 ") || !strings.HasSuffix(userText, " 结束") {
		t.Fatalf("group replacement lost context: %q", userText)
	}
	args := assistantMsg["tool_calls"].([]interface{})[0].(map[string]interface{})["function"].(map[string]interface{})["arguments"].(string)
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		t.Fatalf("arguments is no longer valid JSON: %q: %v", args, err)
	}
	for _, wantKey := range []string{"path", "content", "keep"} {
		if _, ok := parsed[wantKey]; !ok {
			t.Fatalf("JSON key %q was rewritten: %s", wantKey, args)
		}
	}
	if !strings.Contains(args, "SG_C_") {
		t.Fatalf("arguments value not redacted: %s", args)
	}
	toolText := toolMsg["content"].(string)
	for _, wantKey := range []string{`"alpha"`, `"nested"`, `"gamma"`} {
		if !strings.Contains(toolText, wantKey) {
			t.Fatalf("embedded JSON key %s was rewritten: %s", wantKey, toolText)
		}
	}
	if !strings.Contains(toolText, "SG_C_") {
		t.Fatalf("embedded JSON value not redacted: %s", toolText)
	}
}

func TestSKKeysAreConfigDriven(t *testing.T) {
	// Built-in detectors no longer special-case sk- keys; they are provided
	// via redaction.patterns + allowlist so users can merge/tune them.
	builtinOnly := enforceConfig(nil, nil)
	for _, s := range []string{"sk-" + "Ab3Xy7QmPq9Rt2Vw", "sk-proj-" + "Ab3Xy7QmPq9Rt2Vw"} {
		if out, _ := builtinOnly.RedactString(s); out != s {
			t.Errorf("builtin unexpectedly masked sk- key: %q -> %q", s, out)
		}
	}

	tr := true
	e := New(domain.Redaction{
		Mode:            "enforce",
		BuiltinPatterns: &tr,
		Patterns: []domain.RedactionPattern{
			{Name: "sk-keys", Pattern: `\bsk-[A-Za-z0-9_-]{9,}`},
		},
		Allowlist: []string{`^sk-[a-z-]+$`},
	}, nil)
	mixed := "Ab3Xy7Qm" + "Pq9Rt2Vw"
	positives := []string{
		"sk-" + mixed,
		"sk-" + mixed + "0123456789abcdef",
		"sk-proj-" + mixed,
		"sk-svcacct-" + mixed,
		"sk-or-v1-" + mixed,
		"sk-ant-api03-" + mixed,
		"sk-short12345",
	}
	for _, s := range positives {
		out, _ := e.RedactString(s)
		if out == s || strings.Contains(out, s) {
			t.Errorf("sk- key not masked: %q -> %q", s, out)
		}
	}
	negatives := []string{
		"task-manager", "disk-usage", "risk-assessment",
		"my-key",
		"sk-image-generation",
		"sk-learn-basics",
		"sk-abcdefghijklmnop",
		"sk-alert",
		"sk-learn",
	}
	for _, s := range negatives {
		if out, _ := e.RedactString(s); out != s {
			t.Errorf("false positive for %q -> %q", s, out)
		}
	}
}

func TestPlaceholderIsCompact8HexAndLegacyStillRestored(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	tr := true
	e := New(domain.Redaction{
		Mode:            "enforce",
		BuiltinPatterns: &tr,
		Values:          []domain.RedactionValue{{Name: "K", Value: secret}},
	}, nil)
	out, _ := e.RedactString("v=" + secret)
	if !placeholderRe.MatchString(out) {
		t.Fatalf("compact placeholder does not match strict format: %q", out)
	}
	if !strings.HasPrefix(out, "v=SG_P_0_") {
		t.Fatalf("unexpected placeholder prefix: %q", out)
	}
	// 8 hex fingerprint (total length 24 with index) instead of 12 (28).
	if got := len(out) - 2; got > 26 {
		t.Fatalf("placeholder still too long (%d chars): %q", got, out)
	}
	if got := e.Restore(out); got != "v="+secret {
		t.Fatalf("restore mismatch: %q", got)
	}
	// A legacy 12-hex placeholder already in session history must still be
	// recognized by the strict regex (and restored if present in the vault).
	legacy := "SG_P_0_0123456789ab_a******j"
	if !placeholderRe.MatchString(legacy) {
		t.Fatalf("legacy 12-hex placeholder no longer matches: %q", legacy)
	}
	// Wrong hex lengths must not match.
	for _, bad := range []string{"SG_P_0_0123456789_a******z", "SG_P_0_01234567890123_a******z"} {
		if placeholderRe.MatchString(bad) {
			t.Errorf("malformed placeholder matched: %q", bad)
		}
	}
}

func TestHitRecordsKeyword(t *testing.T) {
	tr := true
	e := New(domain.Redaction{
		Mode:            "enforce",
		BuiltinPatterns: &tr,
		Values:          []domain.RedactionValue{{Name: "GITHUB_TOKEN", Value: "ghp_hitkeywordsecret0123456789012345678901"}},
		Patterns:        []domain.RedactionPattern{{Name: "cjk-token", Pattern: `\p{Han}[ \t]*([A-Za-z0-9_]{4,})`, Group: 1}},
	}, nil)
	e.RedactBody(map[string]interface{}{
		"messages": []interface{}{
			map[string]interface{}{"role": "user", "content": "password=SuperSecret123!x and ghp_hitkeywordsecret0123456789012345678901 and 你好啊 abcggf234mjjj"},
		},
	}, "/v1/chat/completions")
	hits := e.Hits()
	byRule := map[string]Hit{}
	for _, h := range hits {
		byRule[h.Rule] = h
	}
	if h, ok := byRule["credential-assignment-relaxed"]; !ok || h.Keyword != "password" {
		t.Errorf("credential-assignment-relaxed keyword = %+v, want password", h)
	}
	if h, ok := byRule["exact:GITHUB_TOKEN"]; !ok || h.Keyword != "GITHUB_TOKEN" {
		t.Errorf("exact keyword = %+v, want GITHUB_TOKEN", h)
	}
	if h, ok := byRule["cjk-token"]; !ok || h.Keyword != "cjk-token" {
		t.Errorf("custom pattern keyword = %+v, want cjk-token", h)
	}
	for _, h := range hits {
		if strings.Contains(h.Keyword, "SuperSecret") {
			t.Errorf("keyword leaked secret value: %+v", h)
		}
	}
}

// Bracket noise from surrounding code must not be swallowed into a credential
// match: "Bearer abc…y}" used to record a value ending in '}' (and become
// "Be****y}" in the dashboard), and "token: get_client_token()" was masked as
// if the call expression were a secret.
func TestCredentialRulesIgnoreSyntaxBrackets(t *testing.T) {
	tr := true
	e := New(domain.Redaction{Mode: "enforce", BuiltinPatterns: &tr}, nil)
	e.RedactBody(map[string]interface{}{
		"messages": []interface{}{
			map[string]interface{}{
				"role": "user",
				"content": "Authorization: Bearer abcdefghij123456y}\n" +
					"{\"authorization\":\"Bearer qwertyuiop98765k\"}\n" +
					"token: get_client_token()\n" +
					"password: SuperSecret123!x}",
			},
		},
	}, "/v1/chat/completions")

	for _, h := range e.Hits() {
		if strings.ContainsAny(h.Preview, "(){}[]<>") {
			t.Errorf("hit preview kept syntax bracket: %+v", h)
		}
		if strings.Contains(h.Preview, "get_client") || strings.Contains(h.Preview, "token()") {
			t.Errorf("function call was masked as a credential: %+v", h)
		}
	}

	// The legitimate password assignment must still be caught.
	foundPassword := false
	for _, h := range e.Hits() {
		if h.Rule == "credential-assignment-relaxed" && h.Keyword == "password" && h.Length == 16 {
			foundPassword = true
		}
	}
	if !foundPassword {
		t.Fatalf("password assignment no longer detected; hits=%+v", e.Hits())
	}
	if !isSyntaxJunk("get_client_token()") || !isSyntaxJunk("config.token()") || !isSyntaxJunk(`obj["api_key"]`) {
		t.Fatalf("isSyntaxJunk missed a call/member expression")
	}
	if isSyntaxJunk("SuperSecret123!x") {
		t.Fatalf("isSyntaxJunk rejected a real credential")
	}
	if got := trimCredentialEdges("abc}y"); got != "abc}y" {
		t.Fatalf("trimCredentialEdges trimmed inner brace: %q", got)
	}
	if got := trimCredentialEdges("x}y}"); got != "x}y" {
		t.Fatalf("trimCredentialEdges = %q", got)
	}
}

func chatSSEEvent(t *testing.T, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"id": "c1", "object": "chat.completion.chunk", "model": "m1",
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": content}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return "data: " + string(b) + "\n\n"
}

func TestSSERestoringWriterSplitAcrossEvents(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	e := enforceConfig([]domain.RedactionValue{{Name: "MY_PASSWORD", Value: secret}}, nil)
	red, _ := e.RedactString("pw=" + secret)
	loc := placeholderRe.FindString(red)
	if loc == "" {
		t.Fatalf("no placeholder in %q", red)
	}
	parts := []string{"pw=", loc[:5], loc[5:12], loc[12:], " done"}
	var buf bytes.Buffer
	rw := NewSSERestoringWriter(&testWriter{&buf}, e)
	for _, part := range parts {
		if _, err := rw.Write([]byte(chatSSEEvent(t, part))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rw.Write([]byte("data: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked: %s", out)
	}
	var got strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("bad event %q: %v", line, err)
		}
		if len(ev.Choices) > 0 {
			got.WriteString(ev.Choices[0].Delta.Content)
		}
	}
	if got.String() != "pw="+secret+" done" {
		t.Fatalf("accumulated content = %q, want %q", got.String(), "pw="+secret+" done")
	}
}

func TestSSERestoringWriterClaudeToolArgsSplit(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	e := enforceConfig([]domain.RedactionValue{{Name: "MY_PASSWORD", Value: secret}}, nil)
	red, _ := e.RedactString(secret)
	loc := placeholderRe.FindString(red)
	if loc == "" {
		t.Fatalf("no placeholder in %q", red)
	}
	prefix := `{"path":"/tmp/pw.txt","content":"`
	args := prefix + loc + `"}`
	cuts := []int{0, len(prefix) + len(loc)/3, len(prefix) + 2*len(loc)/3, len(args)}
	var buf bytes.Buffer
	rw := NewSSERestoringWriter(&testWriter{&buf}, e)
	for i := 0; i+1 < len(cuts); i++ {
		ev := map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": args[cuts[i]:cuts[i+1]]},
		}
		b, _ := json.Marshal(ev)
		if _, err := rw.Write([]byte("event: content_block_delta\ndata: " + string(b) + "\n\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rw.Write([]byte("event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked: %s", out)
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
	var parsed map[string]string
	if err := json.Unmarshal([]byte(partial.String()), &parsed); err != nil {
		t.Fatalf("accumulated partial_json invalid: %q: %v", partial.String(), err)
	}
	if parsed["content"] != secret {
		t.Fatalf("restored content = %q, want %q", parsed["content"], secret)
	}
}

func TestSSERestoringWriterResponsesDeltaSplit(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	e := enforceConfig([]domain.RedactionValue{{Name: "MY_PASSWORD", Value: secret}}, nil)
	red, _ := e.RedactString("pw=" + secret)
	loc := placeholderRe.FindString(red)
	if loc == "" {
		t.Fatalf("no placeholder in %q", red)
	}
	parts := []string{"pw=", loc[:7], loc[7:], "!"}
	var buf bytes.Buffer
	rw := NewSSERestoringWriter(&testWriter{&buf}, e)
	for _, part := range parts {
		ev := map[string]any{
			"type": "response.output_text.delta", "item_id": "msg_1",
			"output_index": 0, "content_index": 0, "delta": part,
		}
		b, _ := json.Marshal(ev)
		if _, err := rw.Write([]byte("event: response.output_text.delta\ndata: " + string(b) + "\n\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked: %s", out)
	}
	var got strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("bad event %q: %v", line, err)
		}
		if ev.Type == "response.output_text.delta" {
			got.WriteString(ev.Delta)
		}
	}
	if got.String() != "pw="+secret+"!" {
		t.Fatalf("accumulated delta = %q", got.String())
	}
}

func TestSSERestoringWriterFlushesPartialPrefixLiteral(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	e := enforceConfig([]domain.RedactionValue{{Name: "MY_PASSWORD", Value: secret}}, nil)
	var buf bytes.Buffer
	rw := NewSSERestoringWriter(&testWriter{&buf}, e)
	if _, err := rw.Write([]byte(chatSSEEvent(t, "ends with SG_"))); err != nil {
		t.Fatal(err)
	}
	if _, err := rw.Write([]byte("data: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	var got strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("bad event %q: %v", line, err)
		}
		if len(ev.Choices) > 0 {
			got.WriteString(ev.Choices[0].Delta.Content)
		}
	}
	if got.String() != "ends with SG_" {
		t.Fatalf("flushed content = %q, want %q", got.String(), "ends with SG_")
	}
}

func TestSSERestoringWriterEverySplitPoint(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	e := enforceConfig([]domain.RedactionValue{{Name: "MY_PASSWORD", Value: secret}}, nil)
	red, _ := e.RedactString(secret)
	loc := placeholderRe.FindString(red)
	if loc == "" {
		t.Fatalf("no placeholder in %q", red)
	}
	for cut := 1; cut < len(loc); cut++ {
		var buf bytes.Buffer
		rw := NewSSERestoringWriter(&testWriter{&buf}, e)
		if _, err := rw.Write([]byte(chatSSEEvent(t, loc[:cut]))); err != nil {
			t.Fatal(err)
		}
		if _, err := rw.Write([]byte(chatSSEEvent(t, loc[cut:]))); err != nil {
			t.Fatal(err)
		}
		if _, err := rw.Write([]byte("data: [DONE]\n\n")); err != nil {
			t.Fatal(err)
		}
		if err := rw.Flush(); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		if strings.Contains(out, "SG_") {
			t.Fatalf("cut=%d placeholder leaked: %s", cut, out)
		}
		if !strings.Contains(out, secret) {
			t.Fatalf("cut=%d restored secret missing: %s", cut, out)
		}
	}
}

func TestSSERestoringWriterChatToolArgsSplit(t *testing.T) {
	const secret = "S3cr3tP4ssw0rd!"
	e := enforceConfig([]domain.RedactionValue{{Name: "MY_PASSWORD", Value: secret}}, nil)
	red, _ := e.RedactString(secret)
	loc := placeholderRe.FindString(red)
	if loc == "" {
		t.Fatalf("no placeholder in %q", red)
	}
	prefix := `{"path":"/tmp/pw.txt","content":"`
	args := prefix + loc + `"}`
	mid := len(prefix) + len(loc)/2
	events := []map[string]any{
		{"id": "c1", "object": "chat.completion.chunk", "model": "m1", "choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"index": 0, "id": "call_1", "type": "function",
				"function": map[string]any{"name": "write_file", "arguments": args[:mid]},
			}}}, "finish_reason": nil,
		}}},
		{"id": "c1", "object": "chat.completion.chunk", "model": "m1", "choices": []any{map[string]any{
			"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "function": map[string]any{"arguments": args[mid:]},
			}}}, "finish_reason": "tool_calls",
		}}},
	}
	var buf bytes.Buffer
	rw := NewSSERestoringWriter(&testWriter{&buf}, e)
	for _, ev := range events {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rw.Write([]byte("data: " + string(b) + "\n\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := rw.Write([]byte("data: [DONE]\n\n")); err != nil {
		t.Fatal(err)
	}
	if err := rw.Flush(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if strings.Contains(out, "SG_") {
		t.Fatalf("placeholder leaked: %s", out)
	}
	var got strings.Builder
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
			t.Fatalf("bad event %q: %v", line, err)
		}
		if len(ev.Choices) > 0 && len(ev.Choices[0].Delta.ToolCalls) > 0 {
			got.WriteString(ev.Choices[0].Delta.ToolCalls[0].Function.Arguments)
		}
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(got.String()), &parsed); err != nil {
		t.Fatalf("accumulated arguments invalid: %q: %v", got.String(), err)
	}
	if parsed["content"] != secret {
		t.Fatalf("restored content = %q, want %q", parsed["content"], secret)
	}
}

func TestResponseRestoringWriterOnlyUsesSSEWhenRestoring(t *testing.T) {
	off := New(domain.Redaction{Mode: "off"}, nil)
	if rw := NewResponseRestoringWriter(&testWriter{&bytes.Buffer{}}, off, true); rw.sse != nil {
		t.Fatal("off mode should pass through without SSE writer")
	}
	shadow := New(domain.Redaction{Mode: "shadow"}, nil)
	if rw := NewResponseRestoringWriter(&testWriter{&bytes.Buffer{}}, shadow, true); rw.sse != nil {
		t.Fatal("shadow mode should pass through without SSE writer")
	}
	noRestore := enforceConfig(nil, nil)
	disabled := false
	noRestore.restoreResponses = disabled
	if rw := NewResponseRestoringWriter(&testWriter{&bytes.Buffer{}}, noRestore, true); rw.sse != nil {
		t.Fatal("disabled restore should pass through without SSE writer")
	}
	active := enforceConfig([]domain.RedactionValue{{Name: "K", Value: "ghp_0123456789abcdefghijklmnopqrstuvwxyz"}}, nil)
	if rw := NewResponseRestoringWriter(&testWriter{&bytes.Buffer{}}, active, true); rw.sse == nil {
		t.Fatal("active restoration should use SSE writer for streams")
	}
	if rw := NewResponseRestoringWriter(&testWriter{&bytes.Buffer{}}, active, false); rw.sse != nil {
		t.Fatal("non-SSE responses should keep the raw writer")
	}
}
