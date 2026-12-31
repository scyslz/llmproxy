package logstore

import (
	"path/filepath"
	"testing"
	"time"
)

func tempDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "logs")
}

func TestSystemStoreCRUDAndQuery(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	defer s.Close()

	rid := "req-abc"
	now := time.Now().UnixMilli()
	if err := s.Insert(now, "info", "proxy", 1, "hello", &rid); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if err := s.Insert(now+1, "error", "system", 1, "boom", nil); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	logs, total, err := s.Query("", "", "", 0, 10)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if total != 2 {
		t.Fatalf("total = %d, want 2", total)
	}
	// newest first then reversed ascending -> logs[0] is oldest
	if len(logs) != 2 {
		t.Fatalf("len = %d, want 2", len(logs))
	}
	if logs[0].Message != "hello" || logs[1].Message != "boom" {
		t.Fatalf("order wrong: %+v", logs)
	}
	if logs[0].RequestID == nil || *logs[0].RequestID != rid {
		t.Fatalf("requestID not preserved: %v", logs[0].RequestID)
	}

	filtered, _, err := s.Query("error", "", "", 0, 10)
	if err != nil {
		t.Fatalf("Query level: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Message != "boom" {
		t.Fatalf("level filter wrong: %+v", filtered)
	}

	byRID, _, err := s.Query("", "", rid, 0, 10)
	if err != nil {
		t.Fatalf("Query requestID: %v", err)
	}
	if len(byRID) != 1 || byRID[0].Message != "hello" {
		t.Fatalf("requestID filter wrong: %+v", byRID)
	}
}

func TestSystemStoreLiveTailSinceID(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	defer s.Close()

	now := time.Now().UnixMilli()
	if err := s.Insert(now, "info", "proxy", 1, "one", nil); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	logs, _, err := s.Query("", "", "", 0, 10)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	lastID := logs[len(logs)-1].ID

	if err := s.Insert(now+1, "info", "proxy", 1, "two", nil); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	tail, _, err := s.Query("", "", "", lastID, 10)
	if err != nil {
		t.Fatalf("Query since: %v", err)
	}
	if len(tail) != 1 || tail[0].Message != "two" {
		t.Fatalf("tail wrong: %+v", tail)
	}
}

func TestSystemStoreClearShrinksFile(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	defer s.Close()

	now := time.Now().UnixMilli()
	for i := 0; i < 2000; i++ {
		if err := s.Insert(now+int64(i), "info", "proxy", 1, "fill fill fill fill fill fill fill fill fill fill fill fill fill fill fill fill", nil); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}
	before := s.Size()
	if before == 0 {
		t.Fatal("size should be non-zero before clear")
	}
	if err := s.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	after := s.Size()
	if after >= before {
		t.Fatalf("size did not shrink after clear: before=%d after=%d", before, after)
	}
	cnt, err := s.Count()
	if err != nil {
		t.Fatalf("Count: %v", err)
	}
	if cnt != 0 {
		t.Fatalf("count after clear = %d, want 0", cnt)
	}
}

func TestSystemStoreClearFile(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	defer s.Close()

	now := time.Now().UnixMilli()
	_ = s.Insert(now, "info", "proxy", 1, "f1", nil)
	_ = s.Insert(now+1, "info", "proxy", 2, "f2", nil)
	if err := s.ClearFile(1); err != nil {
		t.Fatalf("ClearFile: %v", err)
	}
	logs, _, err := s.Query("", "", "", 0, 10)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(logs) != 1 || logs[0].Message != "f2" {
		t.Fatalf("ClearFile(1) wrong: %+v", logs)
	}
}

// TestSystemStoreClearFileReclaimsSize verifies that rotation (ClearFile)
// actually shrinks the database file, so the size-based rotate check does not
// stay pinned above the threshold after switching buckets.
func TestSystemStoreClearFileReclaimsSize(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	defer s.Close()

	now := time.Now().UnixMilli()
	for i := 0; i < 2000; i++ {
		if err := s.Insert(now+int64(i), "info", "proxy", 1, "fill fill fill fill fill fill fill fill fill fill fill fill fill fill fill fill", nil); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}
	before := s.Size()
	if before == 0 {
		t.Fatal("size should be non-zero before clear")
	}
	if err := s.ClearFile(1); err != nil {
		t.Fatalf("ClearFile: %v", err)
	}
	after := s.Size()
	if after >= before {
		t.Fatalf("size did not shrink after ClearFile: before=%d after=%d", before, after)
	}
}

func TestSystemStoreHasRequestIDs(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem: %v", err)
	}
	defer s.Close()

	r1 := "req-1"
	now := time.Now().UnixMilli()
	_ = s.Insert(now, "info", "proxy", 1, "a", &r1)
	_ = s.Insert(now+1, "info", "proxy", 1, "b", &r1)
	_ = s.Insert(now+2, "info", "proxy", 1, "c", nil)

	present, err := s.HasRequestIDs([]string{"req-1", "req-2", "", "req-1"})
	if err != nil {
		t.Fatalf("HasRequestIDs: %v", err)
	}
	if !present["req-1"] {
		t.Error("req-1 should be present")
	}
	if present["req-2"] {
		t.Error("req-2 should not be present")
	}

	empty, err := s.HasRequestIDs(nil)
	if err != nil {
		t.Fatalf("HasRequestIDs(nil): %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("expected empty map, got %v", empty)
	}
}

func TestRequestStoreCRUDAndStats(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenRequest(dir, 100)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	defer s.Close()

	base := time.Now().UnixMilli()
	mk := func(ts int64, id, key, model string, pt, ct, cached int, status int) *RequestLog {
		return &RequestLog{
			ID: id, Timestamp: time.UnixMilli(ts).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: key, Model: model, UpstreamModel: model + "-upstream", Provider: "p", PromptTokens: pt, CompletionToks: ct,
			CachedTokens: cached, TotalTokens: pt + ct, Status: status, DurationMS: 10,
			RequestID: "req-" + model,
		}
	}
	_ = s.Insert(mk(base, "id-1", "alice", "gpt-4o", 10, 20, 5, 200))
	_ = s.Insert(mk(base+1, "id-2", "bob", "claude", 100, 50, 0, 500))
	_ = s.Insert(mk(base+2, "id-3", "alice", "gpt-4o", 30, 40, 7, 200))

	logs, err := s.Query(QueryFilter{}, 10, 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(logs) != 3 {
		t.Fatalf("len = %d, want 3", len(logs))
	}
	// newest first
	if logs[0].Model != "gpt-4o" {
		t.Fatalf("newest first wrong: %+v", logs[0])
	}
	if logs[0].UpstreamModel != "gpt-4o-upstream" {
		t.Fatalf("upstream model = %q, want gpt-4o-upstream", logs[0].UpstreamModel)
	}

	filtered, err := s.Query(QueryFilter{Key: "alice"}, 10, 0)
	if err != nil {
		t.Fatalf("Query key: %v", err)
	}
	if len(filtered) != 2 {
		t.Fatalf("key filter len = %d, want 2", len(filtered))
	}

	status2xx, err := s.Query(QueryFilter{Status: "2xx"}, 10, 0)
	if err != nil {
		t.Fatalf("Query status: %v", err)
	}
	if len(status2xx) != 2 {
		t.Fatalf("status 2xx len = %d, want 2", len(status2xx))
	}

	count, prompt, completion, cached, total, err := s.Stats(QueryFilter{})
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	if count != 3 || prompt != 140 || completion != 110 || cached != 12 || total != 250 {
		t.Fatalf("stats mismatch: count=%d prompt=%d completion=%d cached=%d total=%d",
			count, prompt, completion, cached, total)
	}

	countA, _, _, _, _, _ := s.Stats(QueryFilter{Key: "alice"})
	if countA != 2 {
		t.Fatalf("stats key filter count = %d, want 2", countA)
	}
}

func TestRequestStoreLatencyStats(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenRequest(dir, 100)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	defer s.Close()

	base := time.Now().UnixMilli()
	mk := func(i int, ft int, tps float64, stream bool) *RequestLog {
		return &RequestLog{
			ID: "lat-" + itoa2(i), Timestamp: time.UnixMilli(base + int64(i)).UTC().Format("2006-01-02T15:04:05.000Z"),
			Model: "m", Status: 200, DurationMS: 2000, FirstTokenMS: ft, TokensPerSec: tps, Stream: stream,
			CompletionToks: 100, TotalTokens: 100,
		}
	}
	_ = s.Insert(mk(1, 200, 50, true))
	_ = s.Insert(mk(2, 400, 70, true))
	_ = s.Insert(mk(3, 0, 0, false)) // non-stream: must be excluded

	logs, err := s.Query(QueryFilter{}, 10, 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(logs) != 3 {
		t.Fatalf("len = %d, want 3", len(logs))
	}
	// newest first: id-3 is the non-stream row.
	if logs[0].FirstTokenMS != 0 || logs[0].TokensPerSec != 0 {
		t.Fatalf("non-stream row should have zero latency metrics: %+v", logs[0])
	}
	if logs[2].FirstTokenMS != 200 || logs[2].TokensPerSec != 50 {
		t.Fatalf("latency metrics not persisted: %+v", logs[2])
	}

	avgTTFT, avgTPS, samples, err := s.LatencyStats(QueryFilter{})
	if err != nil {
		t.Fatalf("LatencyStats: %v", err)
	}
	if samples != 2 || avgTTFT != 300 || avgTPS != 60 {
		t.Fatalf("LatencyStats = %d/%v/%d, want 300/60/2", avgTTFT, avgTPS, samples)
	}
}

func TestRequestStoreTrimAndClear(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenRequest(dir, 5)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	defer s.Close()

	base := time.Now().UnixMilli()
	for i := 0; i < 20; i++ {
		_ = s.Insert(&RequestLog{
			ID: "id" + itoa2(i), Timestamp: time.UnixMilli(base + int64(i)).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: "k", Model: "m", TotalTokens: 1, Status: 200,
		})
	}
	logs, err := s.Query(QueryFilter{}, 50, 0)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(logs) != 5 {
		t.Fatalf("trimmed len = %d, want 5", len(logs))
	}
	if logs[0].ID != "id19" {
		t.Fatalf("newest should be kept, got %s", logs[0].ID)
	}

	if err := s.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	logs, err = s.Query(QueryFilter{}, 10, 0)
	if err != nil {
		t.Fatalf("Query after clear: %v", err)
	}
	if len(logs) != 0 {
		t.Fatalf("len after clear = %d, want 0", len(logs))
	}
}

func itoa2(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestOpenRequestMigratesLegacySchema(t *testing.T) {
	dir := tempDir(t)
	legacy, err := openDB(dir)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE request_logs (
		id TEXT PRIMARY KEY,
		time INTEGER NOT NULL,
		key_name TEXT,
		key_id TEXT,
		model TEXT,
		provider TEXT,
		path TEXT,
		method TEXT,
		prompt_tokens INTEGER NOT NULL DEFAULT 0,
		completion_tokens INTEGER NOT NULL DEFAULT 0,
		cached_tokens INTEGER NOT NULL DEFAULT 0,
		total_tokens INTEGER NOT NULL DEFAULT 0,
		status INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		stream INTEGER NOT NULL DEFAULT 0,
		error TEXT
	)`); err != nil {
		t.Fatalf("create legacy: %v", err)
	}
	legacy.Close()

	// legacy rows with NULL text columns
	db, err := openDB(dir)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	_, _ = db.Exec("INSERT INTO request_logs (id, time, model, status) VALUES ('legacy-1', ?, 'm', 200)", time.Now().UnixMilli())
	db.Close()

	s, err := OpenRequest(dir, 100)
	if err != nil {
		t.Fatalf("OpenRequest migrate: %v", err)
	}
	defer s.Close()
	logs, err := s.Query(QueryFilter{}, 10, 0)
	if err != nil {
		t.Fatalf("Query legacy: %v", err)
	}
	if len(logs) != 1 {
		t.Fatalf("legacy rows = %d, want 1", len(logs))
	}
	if logs[0].ID != "legacy-1" || logs[0].HasDetail {
		t.Fatalf("legacy row wrong: %+v", logs[0])
	}
}

func TestOpenSystemMigratesLegacySchema(t *testing.T) {
	dir := tempDir(t)
	legacy, err := openDB(dir)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE system_logs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		time INTEGER NOT NULL,
		level TEXT NOT NULL,
		category TEXT,
		file INTEGER,
		message TEXT
	)`); err != nil {
		t.Fatalf("create legacy: %v", err)
	}
	legacy.Close()

	s, err := OpenSystem(dir)
	if err != nil {
		t.Fatalf("OpenSystem migrate: %v", err)
	}
	defer s.Close()
	if err := s.Insert(time.Now().UnixMilli(), "info", "system", 1, "post-migrate", nil); err != nil {
		t.Fatalf("Insert after migrate: %v", err)
	}
	logs, _, err := s.Query("", "", "", 0, 10)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if len(logs) != 1 || logs[0].Message != "post-migrate" {
		t.Fatalf("unexpected: %+v", logs)
	}
}

func TestRequestStoreExactFiltersAndModels(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenRequest(dir, 100)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	defer s.Close()

	base := time.Now().UnixMilli()
	ins := func(i int, id, key, model string) {
		if err := s.Insert(&RequestLog{
			ID: id, Timestamp: time.UnixMilli(base + int64(i)).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: key, Model: model, Status: 200, TotalTokens: 1,
		}); err != nil {
			t.Fatalf("Insert %s: %v", id, err)
		}
	}
	ins(1, "a", "alice", "gpt-4o")
	ins(2, "b", "alice-admin", "gpt-4o-mini")
	ins(3, "c", "bob", "gpt-4o")

	byKey, err := s.Query(QueryFilter{Key: "alice"}, 10, 0)
	if err != nil {
		t.Fatalf("Query key: %v", err)
	}
	if len(byKey) != 1 || byKey[0].ID != "a" {
		t.Fatalf("exact key filter = %+v, want only id a", byKey)
	}

	byModel, err := s.Query(QueryFilter{Model: "gpt-4o"}, 10, 0)
	if err != nil {
		t.Fatalf("Query model: %v", err)
	}
	if len(byModel) != 2 {
		t.Fatalf("exact model filter len = %d, want 2", len(byModel))
	}
	for _, l := range byModel {
		if l.Model != "gpt-4o" {
			t.Fatalf("exact model filter returned %q", l.Model)
		}
	}

	models, err := s.DistinctModels()
	if err != nil {
		t.Fatalf("DistinctModels: %v", err)
	}
	if len(models) != 2 || models[0] != "gpt-4o" || models[1] != "gpt-4o-mini" {
		t.Fatalf("DistinctModels = %v, want [gpt-4o gpt-4o-mini]", models)
	}
}

func TestRequestStoreSpeedOutlierExcluded(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenRequest(dir, 100)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	defer s.Close()

	base := time.Now().UnixMilli()
	mk := func(i int, tps float64) *RequestLog {
		return &RequestLog{
			ID: "speed-" + itoa2(i), Timestamp: time.UnixMilli(base + int64(i)).UTC().Format("2006-01-02T15:04:05.000Z"),
			Model: "m", Status: 200, DurationMS: 2000, FirstTokenMS: 200, TokensPerSec: tps, Stream: true,
			CompletionToks: 100, TotalTokens: 100,
		}
	}
	for i, tps := range []float64{40, 80, 500, 501, 1200} {
		if err := s.Insert(mk(i+1, tps)); err != nil {
			t.Fatalf("Insert: %v", err)
		}
	}

	avgTTFT, avgTPS, samples, err := s.LatencyStats(QueryFilter{})
	if err != nil {
		t.Fatalf("LatencyStats: %v", err)
	}
	if samples != 5 || avgTTFT != 200 {
		t.Fatalf("samples/avgTTFT = %d/%d, want 5/200", samples, avgTTFT)
	}
	wantTPS := 206.7 // (40 + 80 + 500) / 3; 501 and 1200 are outliers
	if avgTPS != wantTPS {
		t.Fatalf("avgTPS = %v, want %v", avgTPS, wantTPS)
	}
}

func TestRequestStoreStatsCache(t *testing.T) {
	dir := tempDir(t)
	s, err := OpenRequest(dir, 100)
	if err != nil {
		t.Fatalf("OpenRequest: %v", err)
	}
	defer s.Close()

	base := time.Now().UnixMilli()
	mk := func(i int, id string) *RequestLog {
		return &RequestLog{
			ID: id, Timestamp: time.UnixMilli(base + int64(i)).UTC().Format("2006-01-02T15:04:05.000Z"),
			Model: "m", Status: 200, TotalTokens: 10,
		}
	}
	_ = s.Insert(mk(1, "c1"))
	cachedCount, _, _, _, _, _, _, _, err := s.StatsSummaryCached(QueryFilter{})
	if err != nil || cachedCount != 1 {
		t.Fatalf("StatsSummaryCached first = %d, err=%v", cachedCount, err)
	}

	_ = s.Insert(mk(2, "c2"))
	cachedCount, _, _, _, _, _, _, _, _ = s.StatsSummaryCached(QueryFilter{})
	if cachedCount != 1 {
		t.Fatalf("StatsSummaryCached should serve cached count 1, got %d", cachedCount)
	}
	rawCount, _, _, _, _, _, _, _, _ := s.StatsSummary(QueryFilter{})
	if rawCount != 2 {
		t.Fatalf("StatsSummary raw count = %d, want 2", rawCount)
	}

	otherCount, _, _, _, _, _, _, _, _ := s.StatsSummaryCached(QueryFilter{Provider: "p"})
	if otherCount != 0 {
		t.Fatalf("StatsSummaryCached other filter = %d, want 0", otherCount)
	}

	if err := s.Clear(); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	cachedCount, _, _, _, _, _, _, _, _ = s.StatsSummaryCached(QueryFilter{})
	if cachedCount != 0 {
		t.Fatalf("StatsSummaryCached after Clear = %d, want 0", cachedCount)
	}
}
