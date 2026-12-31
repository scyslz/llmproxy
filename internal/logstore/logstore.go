package logstore

import (
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const maxOpenConns = 4

const (
	// maxValidTokensPerSec excludes obviously bogus throughput samples
	// (tiny completions / millisecond rounding) from the average speed.
	maxValidTokensPerSec = 500.0
	statsCacheTTL        = 5 * time.Second
	statsCacheMaxEntries = 64
)

// SystemLog is the row model for the system_logs table.
type SystemLog struct {
	ID        int64   `json:"id"`
	Timestamp string  `json:"timestamp"`
	Level     string  `json:"level"`
	Category  string  `json:"category"`
	File      int     `json:"file"`
	Message   string  `json:"message"`
	RequestID *string `json:"requestId"`
}

// RequestLog mirrors the request_logs table.
type RequestLog struct {
	ID             string `json:"id"`
	Timestamp      string `json:"timestamp"`
	KeyName        string `json:"keyName"`
	KeyID          string `json:"keyId"`
	Model          string `json:"model"`
	UpstreamModel  string `json:"upstreamModel,omitempty"`
	Provider       string `json:"provider"`
	Path           string `json:"path"`
	Method         string `json:"method"`
	PromptTokens   int    `json:"promptTokens"`
	CompletionToks int    `json:"completionTokens"`
	CachedTokens   int    `json:"cachedTokens"`
	TotalTokens    int    `json:"totalTokens"`
	Status         int    `json:"status"`
	DurationMS     int    `json:"durationMs"`
	// FirstTokenMS is the time from request start to the first streamed
	// content token (TTFT). Zero means unknown (non-stream or failed request).
	FirstTokenMS int `json:"firstTokenMs"`
	// TokensPerSec is the output throughput measured over the generation
	// window (duration minus TTFT). Zero means unknown.
	TokensPerSec float64 `json:"tokensPerSec"`
	Stream       bool    `json:"stream"`
	Error        string  `json:"error,omitempty"`
	RequestID    string  `json:"requestId,omitempty"`
	HasDetail    bool    `json:"hasDetail"`
}

// QueryFilter carries the optional filters for request log queries.
// Key, Model and Provider are exact matches; From/To are inclusive epoch-ms bounds.
type QueryFilter struct {
	Key      string
	Model    string
	Provider string
	From     *int64
	To       *int64
	Status   string // "", "2xx", "4xx", "5xx"
}

// SystemStore persists system/proxy logs.
type SystemStore struct {
	mu       sync.RWMutex
	db       *sql.DB
	sizePath string
}

// RequestStore persists per-request usage logs.
type RequestStore struct {
	mu    sync.RWMutex
	db    *sql.DB
	max   int
	count int // cached row count so Insert doesn't COUNT(*) the whole table

	cacheMu    sync.Mutex
	statsCache map[statsCacheKey]statsCacheEntry
}

type statsCacheKey struct {
	key, model, provider, status string
	from, to                     int64
}

type statsCacheEntry struct {
	at     time.Time
	result statsResult
}

type statsResult struct {
	count, prompt, completion, cached, total, avgFirstTokenMS int64
	avgTokensPerSec                                           float64
	samples                                                   int64
}

func openDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)" +
		"&_pragma=mmap_size(268435456)&_pragma=cache_size(-65536)&_pragma=temp_store(MEMORY)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(2)
	db.SetConnMaxLifetime(0)
	return db, nil
}

// ensureColumn migrates legacy tables by adding a column if it is missing.
func ensureColumn(db *sql.DB, table, column, ddl string) error {
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt interface{}
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == column {
			return nil
		}
	}
	_, err = db.Exec("ALTER TABLE " + table + " ADD COLUMN " + ddl)
	return err
}

// OpenSystem opens (creating if needed) the system log database at path.
func OpenSystem(path string) (*SystemStore, error) {
	db, err := openDB(path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS system_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			time INTEGER NOT NULL,
			level TEXT NOT NULL,
			category TEXT,
			file INTEGER,
			message TEXT,
			request_id TEXT
		);
		CREATE INDEX IF NOT EXISTS idx_syslog_time ON system_logs(time);
		CREATE INDEX IF NOT EXISTS idx_syslog_level ON system_logs(level);
	`); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumn(db, "system_logs", "request_id", "request_id TEXT"); err != nil {
		db.Close()
		return nil, err
	}
	// Index after ensureColumn so legacy tables upgraded above also get it.
	if _, err := db.Exec("CREATE INDEX IF NOT EXISTS idx_syslog_request_id ON system_logs(request_id)"); err != nil {
		db.Close()
		return nil, err
	}
	return &SystemStore{db: db, sizePath: path}, nil
}

// Size returns the current on-disk size in bytes of the database file,
// including any un-checkpointed WAL data.
func (s *SystemStore) Size() int64 {
	fi, err := os.Stat(s.sizePath)
	if err != nil {
		return 0
	}
	size := fi.Size()
	if fi2, err := os.Stat(s.sizePath + "-wal"); err == nil {
		size += fi2.Size()
	}
	return size
}

// Insert appends a system log row.
func (s *SystemStore) Insert(ts int64, level, category string, file int, message string, requestID *string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(
		"INSERT INTO system_logs (time, level, category, file, message, request_id) VALUES (?,?,?,?,?,?)",
		ts, level, nullStr(category), nullInt(file), message, nullStrPtr(requestID))
	return err
}

// HasRequestIDs returns the subset of request ids that have at least one
// system-log row, queried in real time from the database.
func (s *SystemStore) HasRequestIDs(ids []string) (map[string]bool, error) {
	present := make(map[string]bool, len(ids))
	var valid []string
	seen := make(map[string]bool)
	for _, id := range ids {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		valid = append(valid, id)
	}
	if len(valid) == 0 {
		return present, nil
	}
	placeholders := strings.Repeat("?,", len(valid))
	placeholders = placeholders[:len(placeholders)-1]
	args := make([]interface{}, len(valid))
	for i, id := range valid {
		args[i] = id
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(
		"SELECT DISTINCT request_id FROM system_logs WHERE request_id IN ("+placeholders+")",
		args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		present[id] = true
	}
	return present, rows.Err()
}

// Query returns system logs filtered by the given criteria.
// With sinceID the rows are returned ascending (live polling); otherwise newest
// first, then reversed into ascending order for the dashboard.
func (s *SystemStore) Query(level, category, requestID string, sinceID int64, limit int) (logs []SystemLog, total int64, err error) {
	var clauses []string
	var args []interface{}
	if sinceID > 0 {
		clauses = append(clauses, "id > ?")
		args = append(args, sinceID)
	}
	if level != "" {
		clauses = append(clauses, "level = ?")
		args = append(args, level)
	}
	if category != "" {
		clauses = append(clauses, "category = ?")
		args = append(args, category)
	}
	if requestID != "" {
		clauses = append(clauses, "request_id = ?")
		args = append(args, requestID)
	}
	where := ""
	if len(clauses) > 0 {
		where = " WHERE "
		for i, c := range clauses {
			if i > 0 {
				where += " AND "
			}
			where += c
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if sinceID <= 0 {
		if err := s.db.QueryRow("SELECT COUNT(*) FROM system_logs"+where, args...).Scan(&total); err != nil {
			return nil, 0, err
		}
	}

	order := "DESC"
	if sinceID > 0 {
		order = "ASC"
	}
	query := "SELECT id, time, level, category, file, message, request_id FROM system_logs" +
		where + " ORDER BY id " + order + " LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, total, err
	}
	defer rows.Close()
	logs = []SystemLog{}
	for rows.Next() {
		var l SystemLog
		var t int64
		var reqID sql.NullString
		var file sql.NullInt64
		var category sql.NullString
		if err := rows.Scan(&l.ID, &t, &l.Level, &category, &file, &l.Message, &reqID); err != nil {
			return nil, total, err
		}
		l.Category = category.String
		l.Timestamp = time.UnixMilli(t).UTC().Format("2006-01-02T15:04:05.000Z")
		if file.Valid {
			l.File = int(file.Int64)
		}
		if reqID.Valid && reqID.String != "" {
			l.RequestID = &reqID.String
		}
		logs = append(logs, l)
	}
	if err := rows.Err(); err != nil {
		return nil, total, err
	}
	// Reverse to ascending order unless there was an explicit sinceID (live tail).
	if sinceID <= 0 {
		for i, j := 0, len(logs)-1; i < j; i, j = i+1, j-1 {
			logs[i], logs[j] = logs[j], logs[i]
		}
	}
	return logs, total, nil
}

// Clear removes all system logs and resets the autoincrement sequence.
func (s *SystemStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec("DELETE FROM system_logs"); err != nil {
		return err
	}
	_, _ = s.db.Exec("DELETE FROM sqlite_sequence WHERE name = 'system_logs'")
	// Checkpoint to fold any WAL frames back, then VACUUM reclaims the freed
	// pages so Size() reflects the real footprint.
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	_, _ = s.db.Exec("VACUUM")
	return nil
}

// ClearFile drops logs belonging to the given file bucket (log rotation)
// and reclaims the freed pages, so subsequent Size() checks reflect the
// surviving bucket instead of the pre-rotation peak.
func (s *SystemStore) ClearFile(file int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec("DELETE FROM system_logs WHERE file = ? OR file IS NULL", file); err != nil {
		return err
	}
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	_, _ = s.db.Exec("VACUUM")
	return nil
}

// Count returns the total number of stored system logs.
func (s *SystemStore) Count() (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var c int64
	err := s.db.QueryRow("SELECT COUNT(*) FROM system_logs").Scan(&c)
	return c, err
}

// Close closes the underlying database.
func (s *SystemStore) Close() error { return s.db.Close() }

// OpenRequest opens (creating if needed) the request log database at path.
func OpenRequest(path string, max int) (*RequestStore, error) {
	db, err := openDB(path)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS request_logs (
			id TEXT PRIMARY KEY,
			time INTEGER NOT NULL,
			key_name TEXT,
			key_id TEXT,
			model TEXT,
			upstream_model TEXT,
			provider TEXT,
			path TEXT,
			method TEXT,
			prompt_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0,
			cached_tokens INTEGER NOT NULL DEFAULT 0,
			total_tokens INTEGER NOT NULL DEFAULT 0,
			status INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			first_token_ms INTEGER NOT NULL DEFAULT 0,
			tokens_per_sec REAL NOT NULL DEFAULT 0,
			stream INTEGER NOT NULL DEFAULT 0,
			error TEXT,
			request_id TEXT,
			has_detail INTEGER NOT NULL DEFAULT 0
		);
		CREATE INDEX IF NOT EXISTS idx_req_time ON request_logs(time);
		CREATE INDEX IF NOT EXISTS idx_req_key_time ON request_logs(key_name, time);
		CREATE INDEX IF NOT EXISTS idx_req_model_time ON request_logs(model, time);
		CREATE INDEX IF NOT EXISTS idx_req_provider_time ON request_logs(provider, time);
		DROP INDEX IF EXISTS idx_req_status_time;
		DROP INDEX IF EXISTS idx_req_key;
		DROP INDEX IF EXISTS idx_req_model;
	`); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumn(db, "request_logs", "request_id", "request_id TEXT"); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumn(db, "request_logs", "has_detail", "has_detail INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumn(db, "request_logs", "upstream_model", "upstream_model TEXT"); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumn(db, "request_logs", "first_token_ms", "first_token_ms INTEGER NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if err := ensureColumn(db, "request_logs", "tokens_per_sec", "tokens_per_sec REAL NOT NULL DEFAULT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if max <= 0 {
		max = 100000
	}
	var count int
	_ = db.QueryRow("SELECT COUNT(*) FROM request_logs").Scan(&count)
	return &RequestStore{db: db, max: max, count: count}, nil
}

func (s *RequestStore) SetMax(max int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if max <= 0 {
		max = 100000
	}
	s.max = max
}

// Insert appends a request log and trims the oldest rows above the max.
func (s *RequestStore) Insert(l *RequestLog) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts := parseISOTime(l.Timestamp)
	stream := 0
	if l.Stream {
		stream = 1
	}
	detail := 0
	if l.HasDetail {
		detail = 1
	}
	if _, err := s.db.Exec(`
		INSERT INTO request_logs
		  (id, time, key_name, key_id, model, upstream_model, provider, path, method,
		   prompt_tokens, completion_tokens, cached_tokens, total_tokens,
		   status, duration_ms, first_token_ms, tokens_per_sec, stream, error, request_id, has_detail)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		l.ID, ts, nullStr(l.KeyName), nullStr(l.KeyID), nullStr(l.Model), nullStr(l.UpstreamModel),
		nullStr(l.Provider), nullStr(l.Path), nullStr(l.Method),
		l.PromptTokens, l.CompletionToks, l.CachedTokens, l.TotalTokens,
		l.Status, l.DurationMS, l.FirstTokenMS, l.TokensPerSec, stream, nullStr(l.Error), nullStr(l.RequestID), detail); err != nil {
		return err
	}
	s.count++
	if s.max > 0 && s.count > s.max {
		excess := s.count - s.max
		if res, derr := s.db.Exec(
			"DELETE FROM request_logs WHERE id IN (SELECT id FROM request_logs ORDER BY time ASC LIMIT ?)",
			excess); derr == nil {
			if n, aerr := res.RowsAffected(); aerr == nil {
				s.count -= int(n)
			}
		} else {
			// Keep count in sync even if trimming failed so the next insert retries.
			var actual int
			if serr := s.db.QueryRow("SELECT COUNT(*) FROM request_logs").Scan(&actual); serr == nil {
				s.count = actual
			}
		}
	}
	return nil
}

// Query returns request logs with filters, newest first, paginated.
func (s *RequestStore) Query(f QueryFilter, limit, offset int) ([]RequestLog, error) {
	where, args := buildFilters(f)
	rows, err := s.db.Query(
		"SELECT id, time, key_name, key_id, model, upstream_model, provider, path, method, "+
			"prompt_tokens, completion_tokens, cached_tokens, total_tokens, status, duration_ms, first_token_ms, tokens_per_sec, stream, error, request_id, has_detail FROM request_logs"+
			where+" ORDER BY time DESC LIMIT ? OFFSET ?",
		append(args, limit, offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RequestLog, 0)
	for rows.Next() {
		var l RequestLog
		var t int64
		var id string
		var keyName, keyID, model, upstreamModel, provider, path, method sql.NullString
		var pt, ct, cat, tt, dur, ft, stream int
		var tps float64
		var status int
		var hasDetail int
		var errCol, rid sql.NullString
		if err := rows.Scan(&id, &t, &keyName, &keyID, &model, &upstreamModel, &provider, &path, &method,
			&pt, &ct, &cat, &tt, &status, &dur, &ft, &tps, &stream, &errCol, &rid, &hasDetail); err != nil {
			return nil, err
		}
		l = RequestLog{
			ID: id, Timestamp: time.UnixMilli(t).UTC().Format("2006-01-02T15:04:05.000Z"),
			KeyName: keyName.String, KeyID: keyID.String, Model: model.String,
			UpstreamModel: upstreamModel.String, Provider: provider.String,
			Path: path.String, Method: method.String, PromptTokens: pt, CompletionToks: ct,
			CachedTokens: cat, TotalTokens: tt, Status: status, DurationMS: dur,
			FirstTokenMS: ft, TokensPerSec: tps,
			Stream: stream == 1, Error: errCol.String, HasDetail: hasDetail == 1,
			RequestID: rid.String,
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// StatsSummary aggregates token usage, request count and latency metrics in a
// single scan of the filtered rows. Rows without a recorded first token
// (non-stream or failed requests) are excluded from the latency averages.
// Avg Speed ignores rows without a speed sample and outliers above
// maxValidTokensPerSec.
func (s *RequestStore) StatsSummary(f QueryFilter) (count, prompt, completion, cached, total, avgFirstTokenMS int64, avgTokensPerSec float64, samples int64, err error) {
	where, args := buildFilters(f)
	var ttft, tps float64
	err = s.db.QueryRow(
		"SELECT COUNT(*), COALESCE(SUM(prompt_tokens),0), COALESCE(SUM(completion_tokens),0), "+
			"COALESCE(SUM(cached_tokens),0), COALESCE(SUM(total_tokens),0), "+
			"COALESCE(AVG(CASE WHEN first_token_ms > 0 THEN first_token_ms END),0), "+
			"COALESCE(AVG(CASE WHEN tokens_per_sec > 0 AND tokens_per_sec <= ? THEN tokens_per_sec END),0), "+
			"COALESCE(SUM(CASE WHEN first_token_ms > 0 THEN 1 ELSE 0 END),0) "+
			"FROM request_logs"+where, append([]interface{}{maxValidTokensPerSec}, args...)...).
		Scan(&count, &prompt, &completion, &cached, &total, &ttft, &tps, &samples)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, 0, err
	}
	avgFirstTokenMS = int64(math.Round(ttft))
	avgTokensPerSec = math.Round(tps*10) / 10
	return count, prompt, completion, cached, total, avgFirstTokenMS, avgTokensPerSec, samples, nil
}

func makeStatsCacheKey(f QueryFilter) statsCacheKey {
	k := statsCacheKey{key: f.Key, model: f.Model, provider: f.Provider, status: f.Status, from: -1, to: -1}
	if f.From != nil {
		k.from = *f.From
	}
	if f.To != nil {
		k.to = *f.To
	}
	return k
}

// StatsSummaryCached serves StatsSummary results from a short-lived in-memory
// cache so repeated dashboard refreshes and pagination don't re-scan the table.
func (s *RequestStore) StatsSummaryCached(f QueryFilter) (count, prompt, completion, cached, total, avgFirstTokenMS int64, avgTokensPerSec float64, samples int64, err error) {
	key := makeStatsCacheKey(f)
	s.cacheMu.Lock()
	if entry, ok := s.statsCache[key]; ok && time.Since(entry.at) < statsCacheTTL {
		r := entry.result
		s.cacheMu.Unlock()
		return r.count, r.prompt, r.completion, r.cached, r.total, r.avgFirstTokenMS, r.avgTokensPerSec, r.samples, nil
	}
	s.cacheMu.Unlock()

	count, prompt, completion, cached, total, avgFirstTokenMS, avgTokensPerSec, samples, err = s.StatsSummary(f)
	if err != nil {
		return 0, 0, 0, 0, 0, 0, 0, 0, err
	}

	s.cacheMu.Lock()
	if s.statsCache == nil {
		s.statsCache = make(map[statsCacheKey]statsCacheEntry)
	}
	if len(s.statsCache) >= statsCacheMaxEntries {
		for k, entry := range s.statsCache {
			if time.Since(entry.at) >= statsCacheTTL {
				delete(s.statsCache, k)
			}
		}
		if len(s.statsCache) >= statsCacheMaxEntries {
			s.statsCache = make(map[statsCacheKey]statsCacheEntry)
		}
	}
	s.statsCache[key] = statsCacheEntry{
		at: time.Now(),
		result: statsResult{
			count: count, prompt: prompt, completion: completion, cached: cached, total: total,
			avgFirstTokenMS: avgFirstTokenMS, avgTokensPerSec: avgTokensPerSec, samples: samples,
		},
	}
	s.cacheMu.Unlock()
	return count, prompt, completion, cached, total, avgFirstTokenMS, avgTokensPerSec, samples, nil
}

// DistinctModels returns the distinct model names present in request logs.
func (s *RequestStore) DistinctModels() ([]string, error) {
	rows, err := s.db.Query("SELECT DISTINCT model FROM request_logs WHERE model IS NOT NULL AND model != '' ORDER BY model")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := make([]string, 0)
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		models = append(models, m)
	}
	return models, rows.Err()
}

// Stats aggregates token usage over filtered rows.
func (s *RequestStore) Stats(f QueryFilter) (count, prompt, completion, cached, total int64, err error) {
	count, prompt, completion, cached, total, _, _, _, err = s.StatsSummary(f)
	return
}

// LatencyStats aggregates TTFT and output throughput over filtered rows.
// samples reports how many rows contributed.
func (s *RequestStore) LatencyStats(f QueryFilter) (avgFirstTokenMS int64, avgTokensPerSec float64, samples int64, err error) {
	_, _, _, _, _, avgFirstTokenMS, avgTokensPerSec, samples, err = s.StatsSummary(f)
	return
}

// Clear removes all request logs.
func (s *RequestStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec("DELETE FROM request_logs"); err != nil {
		return err
	}
	s.count = 0
	s.cacheMu.Lock()
	s.statsCache = nil
	s.cacheMu.Unlock()
	// Checkpoint then VACUUM so the on-disk size reflects reality.
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	_, _ = s.db.Exec("VACUUM")
	return nil
}

// Close closes the underlying database.
func (s *RequestStore) Close() error { return s.db.Close() }

func buildFilters(f QueryFilter) (string, []interface{}) {
	var clauses []string
	var args []interface{}
	if f.Key != "" {
		clauses = append(clauses, "key_name = ?")
		args = append(args, f.Key)
	}
	if f.Model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, f.Model)
	}
	if f.Provider != "" {
		clauses = append(clauses, "provider = ?")
		args = append(args, f.Provider)
	}
	if f.From != nil {
		clauses = append(clauses, "time >= ?")
		args = append(args, *f.From)
	}
	if f.To != nil {
		clauses = append(clauses, "time <= ?")
		args = append(args, *f.To)
	}
	switch f.Status {
	case "2xx":
		clauses = append(clauses, "status >= 200 AND status < 300")
	case "4xx":
		clauses = append(clauses, "status >= 400 AND status < 500")
	case "5xx":
		clauses = append(clauses, "status >= 500 AND status < 600")
	}
	if len(clauses) == 0 {
		return "", args
	}
	where := " WHERE "
	for i, c := range clauses {
		if i > 0 {
			where += " AND "
		}
		where += c
	}
	return where, args
}

func nullStr(s string) interface{} {
	if s == "" {
		return nil
	}
	return s
}

func nullStrPtr(s *string) interface{} {
	if s == nil || *s == "" {
		return nil
	}
	return *s
}

func nullInt(v int) interface{} {
	if v == 0 {
		return nil
	}
	return v
}

func parseISOTime(s string) int64 {
	if t, err := time.Parse("2006-01-02T15:04:05.000Z", s); err == nil {
		return t.UnixMilli()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixMilli()
	}
	return time.Now().UnixMilli()
}
