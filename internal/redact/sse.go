package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// sseRestoreState restores placeholders in Server-Sent Events at the JSON
// string level. Streaming providers wrap each delta in its own JSON event, so
// a placeholder split across model tokens is no longer contiguous in the raw
// byte stream; this state buffers the trailing partial placeholder and
// reattaches it to the next delta of the same streamed field.
type sseRestoreState struct {
	buf   []byte
	holds map[string]*sseHold
}

type sseHold struct {
	text     string
	template []byte
	segs     []any
	prefix   string
	eol      string
}

type sseLine struct {
	text string
	data bool
}

type parsedSSEBlock struct {
	raw     string
	eol     string
	lines   []sseLine
	data    string
	hasData bool
	prefix  string
}

func newSSERestoreState() *sseRestoreState {
	return &sseRestoreState{holds: map[string]*sseHold{}}
}

func (rw *RestoringWriter) writeSSE(p []byte) (int, error) {
	st := rw.sse
	st.buf = append(st.buf, p...)
	if err := st.drain(rw.ResponseWriter, rw.engine); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (rw *RestoringWriter) flushSSE() error {
	st := rw.sse
	if err := st.flushAllHolds(rw.ResponseWriter); err != nil {
		return err
	}
	if len(st.buf) > 0 {
		leftover := string(st.buf)
		st.buf = nil
		if out := rw.engine.Restore(leftover); out != "" {
			if _, err := io.WriteString(rw.ResponseWriter, out); err != nil {
				return err
			}
		}
	}
	return nil
}

func (st *sseRestoreState) drain(w http.ResponseWriter, e *Engine) error {
	for {
		block, rest, ok := takeSSEBlock(st.buf)
		if !ok {
			break
		}
		st.buf = rest
		if err := st.emitBlock(w, e, block); err != nil {
			return err
		}
	}
	return nil
}

func takeSSEBlock(buf []byte) (block, rest []byte, ok bool) {
	n := len(buf)
	for i := 0; i < n; i++ {
		if buf[i] == '\n' && i+1 < n && buf[i+1] == '\n' {
			return buf[:i+2], buf[i+2:], true
		}
		if buf[i] == '\r' && i+3 < n && buf[i+1] == '\n' && buf[i+2] == '\r' && buf[i+3] == '\n' {
			return buf[:i+4], buf[i+4:], true
		}
	}
	return nil, buf, false
}

func parseSSEBlock(raw string) *parsedSSEBlock {
	p := &parsedSSEBlock{raw: raw, eol: "\n"}
	body := raw
	switch {
	case strings.HasSuffix(raw, "\r\n\r\n"):
		p.eol = "\r\n"
		body = raw[:len(raw)-4]
	case strings.HasSuffix(raw, "\n\n"):
		p.eol = "\n"
		body = raw[:len(raw)-2]
	default:
		if strings.Contains(raw, "\r\n") {
			p.eol = "\r\n"
		}
		body = strings.TrimRight(raw, "\r\n")
	}
	var dataParts []string
	var prefix strings.Builder
	if body != "" {
		for _, line := range strings.Split(body, p.eol) {
			line = strings.TrimSuffix(line, "\r")
			if strings.HasPrefix(line, "data:") {
				p.hasData = true
				payload := strings.TrimPrefix(line, "data:")
				if strings.HasPrefix(payload, " ") {
					payload = payload[1:]
				}
				dataParts = append(dataParts, payload)
				p.lines = append(p.lines, sseLine{text: line, data: true})
				continue
			}
			p.lines = append(p.lines, sseLine{text: line})
			prefix.WriteString(line)
			prefix.WriteString(p.eol)
		}
	}
	p.data = strings.Join(dataParts, "\n")
	p.prefix = prefix.String()
	return p
}

func (p *parsedSSEBlock) render(dataJSON []byte) string {
	var b strings.Builder
	inserted := false
	for _, ln := range p.lines {
		if ln.data {
			if !inserted {
				b.WriteString("data: ")
				b.Write(dataJSON)
				b.WriteString(p.eol)
				inserted = true
			}
			continue
		}
		b.WriteString(ln.text)
		b.WriteString(p.eol)
	}
	if !inserted {
		b.WriteString("data: ")
		b.Write(dataJSON)
		b.WriteString(p.eol)
	}
	b.WriteString(p.eol)
	return b.String()
}

func (st *sseRestoreState) emitBlock(w http.ResponseWriter, e *Engine, block []byte) error {
	if len(st.holds) == 0 && !bytes.Contains(block, []byte("SG")) &&
		!bytes.Contains(block, []byte("S\"")) && !bytes.Contains(block, []byte("S\\\"")) {
		_, err := w.Write(block)
		return err
	}
	p := parseSSEBlock(string(block))
	if !p.hasData || strings.TrimSpace(p.data) == "[DONE]" {
		if err := st.flushAllHolds(w); err != nil {
			return err
		}
		_, err := io.WriteString(w, e.Restore(p.raw))
		return err
	}
	root, err := unmarshalSSEJSON([]byte(p.data))
	if err != nil {
		if err := st.flushAllHolds(w); err != nil {
			return err
		}
		_, err := io.WriteString(w, e.Restore(p.raw))
		return err
	}
	rootType := sseRootType(root)
	ctx := &sseWalkCtx{
		st:       st,
		engine:   e,
		rootType: rootType,
		touched:  map[string]bool{},
		pending:  map[string]sseHold{},
	}
	switch x := root.(type) {
	case map[string]any, []any:
		ctx.walk(x, nil, "")
	case string:
		if out := e.Restore(x); out != x {
			root = out
			ctx.changed = true
		}
	}
	if len(ctx.pending) > 0 {
		if tmpl, err := marshalSSEJSON(root); err == nil {
			for key, h := range ctx.pending {
				h.template = tmpl
				h.prefix = p.prefix
				h.eol = p.eol
				st.holds[key] = &h
			}
		}
	}
	var stale []string
	for key := range st.holds {
		if !ctx.touched[key] {
			stale = append(stale, key)
		}
	}
	sort.Strings(stale)
	for _, key := range stale {
		if err := st.flushHold(w, key); err != nil {
			return err
		}
	}
	if !ctx.changed {
		_, err := io.WriteString(w, p.raw)
		return err
	}
	out, err := marshalSSEJSON(root)
	if err != nil {
		_, err = io.WriteString(w, p.raw)
		return err
	}
	_, err = io.WriteString(w, p.render(out))
	return err
}

type sseWalkCtx struct {
	st       *sseRestoreState
	engine   *Engine
	rootType string
	touched  map[string]bool
	pending  map[string]sseHold
	changed  bool
}

func (c *sseWalkCtx) walk(v any, segs []any, keyPrefix string) {
	switch x := v.(type) {
	case map[string]any:
		base := keyPrefix
		if id := sseIdentity(x); id != "" {
			base = keyPrefix + "@" + id
		}
		for k, val := range x {
			childSegs := appendSeg(segs, k)
			switch sv := val.(type) {
			case string:
				key := base + "/" + k
				if isStreamTextField(segs, k, c.rootType) {
					c.touched[key] = true
					out, suffix := c.processStreamText(key, sv)
					if suffix != "" {
						c.pending[key] = sseHold{text: suffix, segs: childSegs}
					}
					if out != sv {
						x[k] = out
						c.changed = true
					}
				} else if out := c.engine.Restore(sv); out != sv {
					x[k] = out
					c.changed = true
				}
			default:
				c.walk(val, childSegs, base+"/"+k)
			}
		}
	case []any:
		for i, val := range x {
			arrID := strconv.Itoa(i)
			if m, ok := val.(map[string]any); ok {
				if idx, ok := m["index"]; ok && scalarString(idx) != "" {
					arrID = "i=" + scalarString(idx)
				}
			}
			childPrefix := keyPrefix + "[" + arrID + "]"
			childSegs := appendSeg(segs, i)
			switch sv := val.(type) {
			case string:
				if out := c.engine.Restore(sv); out != sv {
					x[i] = out
					c.changed = true
				}
			default:
				c.walk(val, childSegs, childPrefix)
			}
		}
	}
}

func (c *sseWalkCtx) processStreamText(key, s string) (string, string) {
	combined := s
	if h := c.st.holds[key]; h != nil && h.text != "" {
		combined = h.text + s
	}
	safe, suffix := splitTrailingPlaceholderSuffix(combined)
	out := c.engine.Restore(safe)
	if suffix == "" {
		delete(c.st.holds, key)
	}
	return out, suffix
}

func appendSeg(segs []any, seg any) []any {
	out := make([]any, len(segs)+1)
	copy(out, segs)
	out[len(segs)] = seg
	return out
}

func hasKeySeg(segs []any, key string) bool {
	for _, seg := range segs {
		if s, ok := seg.(string); ok && s == key {
			return true
		}
	}
	return false
}

func isStreamTextField(segs []any, field, rootType string) bool {
	switch field {
	case "partial_json", "thinking":
		return hasKeySeg(segs, "delta")
	case "arguments":
		return hasKeySeg(segs, "function")
	case "content", "reasoning_content", "reasoning", "refusal":
		return hasKeySeg(segs, "delta")
	case "text":
		if hasKeySeg(segs, "delta") {
			return true
		}
		return len(segs) == 2 && segs[0] == "choices"
	case "delta":
		return strings.HasSuffix(strings.ToLower(rootType), ".delta")
	}
	return false
}

func sseRootType(root any) string {
	m, ok := root.(map[string]any)
	if !ok {
		return ""
	}
	if t, ok := m["type"].(string); ok {
		return t
	}
	if t, ok := m["Type"].(string); ok {
		return t
	}
	if payload, ok := m["Payload"].(map[string]any); ok {
		if t, ok := payload["type"].(string); ok {
			return t
		}
		if t, ok := payload["Type"].(string); ok {
			return t
		}
	}
	return ""
}

func sseIdentity(m map[string]any) string {
	var parts []string
	for _, k := range []string{"item_id", "output_index", "content_index", "summary_index", "index"} {
		if v, ok := m[k]; ok {
			if sv := scalarString(v); sv != "" {
				parts = append(parts, k+"="+sv)
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sort.Strings(parts)
	return strings.Join(parts, ",")
}

func scalarString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	}
	return ""
}

func splitTrailingPlaceholderSuffix(s string) (string, string) {
	if s == "" {
		return s, ""
	}
	tailStart := 0
	if locs := placeholderRe.FindAllStringIndex(s, -1); len(locs) > 0 {
		tailStart = locs[len(locs)-1][1]
	}
	tail := s[tailStart:]
	if tail == "" {
		return s, ""
	}
	if idx := strings.LastIndex(tail, "SG_"); idx >= 0 {
		cand := tail[idx:]
		if strictPlaceholderAt([]byte(cand)) == 0 && maybePlaceholderPrefix(cand) {
			return s[:tailStart+idx], cand
		}
	}
	if strings.HasSuffix(tail, "SG") {
		idx := len(tail) - 2
		return s[:tailStart+idx], tail[idx:]
	}
	if strings.HasSuffix(tail, "S") {
		idx := len(tail) - 1
		return s[:tailStart+idx], tail[idx:]
	}
	return s, ""
}

func (st *sseRestoreState) flushAllHolds(w http.ResponseWriter) error {
	if len(st.holds) == 0 {
		return nil
	}
	keys := make([]string, 0, len(st.holds))
	for k := range st.holds {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if err := st.flushHold(w, key); err != nil {
			return err
		}
	}
	return nil
}

func (st *sseRestoreState) flushHold(w http.ResponseWriter, key string) error {
	h := st.holds[key]
	if h == nil {
		return nil
	}
	delete(st.holds, key)
	if h.text == "" {
		return nil
	}
	b, ok := buildSSEContinuation(h.template, h.segs, h.text)
	if !ok {
		return nil
	}
	block := h.prefix + "data: " + string(b) + h.eol + h.eol
	_, err := io.WriteString(w, block)
	return err
}

func buildSSEContinuation(template []byte, segs []any, text string) ([]byte, bool) {
	root, err := unmarshalSSEJSON(template)
	if err != nil {
		return nil, false
	}
	rootMap, _ := root.(map[string]any)
	if len(segs) >= 3 && segs[0] == "choices" {
		if segs[2] == "text" {
			out := map[string]any{}
			for _, k := range []string{"id", "object", "created", "model", "system_fingerprint"} {
				if v, ok := rootMap[k]; ok {
					out[k] = v
				}
			}
			choice := map[string]any{"index": segs[1], "text": text, "finish_reason": nil}
			out["choices"] = []any{choice}
			b, err := marshalSSEJSON(out)
			return b, err == nil
		}
		if segs[2] == "delta" {
			choiceOrig := chatChoiceAt(rootMap, intOf(segs[1]))
			out := map[string]any{}
			for _, k := range []string{"id", "object", "created", "model", "system_fingerprint"} {
				if v, ok := rootMap[k]; ok {
					out[k] = v
				}
			}
			choice := map[string]any{"index": segs[1], "finish_reason": nil}
			if v, ok := choiceOrig["index"]; ok {
				choice["index"] = v
			}
			if len(segs) >= 4 {
				field, _ := segs[3].(string)
				if field == "tool_calls" && len(segs) >= 7 {
					tcIdx := any(intOf(segs[4]))
					if tcArr, ok := mapAt(choiceOrig, "delta", "tool_calls").([]any); ok {
						if ti := intOf(segs[4]); ti >= 0 && ti < len(tcArr) {
							if tcm, ok := tcArr[ti].(map[string]any); ok {
								if v, ok := tcm["index"]; ok {
									tcIdx = v
								}
							}
						}
					}
					choice["delta"] = map[string]any{
						"tool_calls": []any{map[string]any{
							"index":    tcIdx,
							"function": map[string]any{"arguments": text},
						}},
					}
				} else if field != "" {
					choice["delta"] = map[string]any{field: text}
				}
			}
			out["choices"] = []any{choice}
			b, err := marshalSSEJSON(out)
			return b, err == nil
		}
	}
	if len(segs) == 2 && segs[0] == "delta" {
		field, _ := segs[1].(string)
		out := map[string]any{}
		if rootMap != nil {
			if v, ok := rootMap["type"]; ok {
				out["type"] = v
			}
			if v, ok := rootMap["index"]; ok {
				out["index"] = v
			}
			if delta, ok := rootMap["delta"].(map[string]any); ok {
				if v, ok := delta["type"]; ok {
					out["delta"] = map[string]any{"type": v, field: text}
					b, err := marshalSSEJSON(out)
					return b, err == nil
				}
			}
		}
		out["delta"] = map[string]any{field: text}
		b, err := marshalSSEJSON(out)
		return b, err == nil
	}
	if rootMap != nil && len(segs) == 1 {
		if t, ok := rootMap["type"].(string); ok && strings.HasPrefix(t, "response.") {
			field, _ := segs[0].(string)
			out := map[string]any{}
			for _, k := range []string{"type", "item_id", "output_index", "content_index", "summary_index"} {
				if v, ok := rootMap[k]; ok {
					out[k] = v
				}
			}
			out[field] = text
			b, err := marshalSSEJSON(out)
			return b, err == nil
		}
	}
	setPathValue(root, segs, text)
	b, err := marshalSSEJSON(root)
	return b, err == nil
}

func intOf(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case float64:
		return int(x)
	case int64:
		return int(x)
	case json.Number:
		if n, err := strconv.Atoi(x.String()); err == nil {
			return n
		}
	}
	return -1
}

func chatChoiceAt(root map[string]any, idx int) map[string]any {
	if root == nil {
		return nil
	}
	arr, ok := root["choices"].([]any)
	if !ok || idx < 0 || idx >= len(arr) {
		return nil
	}
	m, _ := arr[idx].(map[string]any)
	return m
}

func mapAt(m map[string]any, keys ...string) any {
	var cur any = m
	for _, k := range keys {
		mm, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = mm[k]
	}
	return cur
}

func setPathValue(root any, segs []any, val string) {
	if len(segs) == 0 {
		return
	}
	cur := root
	for i, seg := range segs {
		last := i == len(segs)-1
		switch key := seg.(type) {
		case string:
			m, ok := cur.(map[string]any)
			if !ok {
				return
			}
			if last {
				m[key] = val
				return
			}
			cur = m[key]
		case int:
			arr, ok := cur.([]any)
			if !ok || key < 0 || key >= len(arr) {
				return
			}
			if last {
				arr[key] = val
				return
			}
			cur = arr[key]
		default:
			return
		}
	}
}

func unmarshalSSEJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("unexpected trailing JSON data")
	}
	return v, nil
}

func marshalSSEJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
