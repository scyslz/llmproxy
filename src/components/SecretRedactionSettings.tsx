import React, { useState, useEffect } from "react";
import { ShieldCheck, Check, AlertTriangle, Save, Trash2 } from "lucide-react";
import { apiFetch } from "../lib/api";

interface SecretRedactionSettingsProps {
  initialRedaction?: any;
  onSaved?: (redaction: any) => void;
}

export default function SecretRedactionSettings({ initialRedaction, onSaved }: SecretRedactionSettingsProps = {}) {
  const r0 = initialRedaction || {};
  const [redactionMode, setRedactionMode] = useState<"off" | "shadow" | "enforce">(
    r0.mode === "shadow" || r0.mode === "enforce" ? r0.mode : "off"
  );
  const [redactionValues, setRedactionValues] = useState<{ name: string; value: string; env: string }[]>(
    Array.isArray(r0.values)
      ? r0.values.map((v: any) => ({ name: v.name || "", value: v.value || "", env: v.env || "" }))
      : []
  );
  const [redactionIncludeProviderKeys, setRedactionIncludeProviderKeys] = useState(r0.includeProviderKeys === true);
  const [redactionBuiltins, setRedactionBuiltins] = useState(r0.builtinPatterns !== false);
  const [redactionEntropy, setRedactionEntropy] = useState(r0.entropyDetection === true);
  const [redactionEntropyMinLength, setRedactionEntropyMinLength] = useState(r0.entropyMinLength || 12);
  const [redactionEntropyMinChars, setRedactionEntropyMinChars] = useState(r0.entropyMinChars || 4);
  const [redactionInjectHint, setRedactionInjectHint] = useState(r0.injectHint !== false);
  const [redactionRestore, setRedactionRestore] = useState(r0.restoreResponses !== false);
  const [redactionAllowlistText, setRedactionAllowlistText] = useState(
    Array.isArray(r0.allowlist) ? r0.allowlist.join("\n") : ""
  );
  const [redactionPatterns, setRedactionPatterns] = useState<{ name: string; pattern: string; group: string }[]>(
    Array.isArray(r0.patterns)
      ? r0.patterns.map((p: any) => ({
          name: p.name || "",
          pattern: p.pattern || "",
          group: p.group ? String(p.group) : "",
        }))
      : []
  );
  const [redactionShowRegistered, setRedactionShowRegistered] = useState(false);
  const [redactionTestText, setRedactionTestText] = useState("");
  const [redactionTestResult, setRedactionTestResult] = useState<{ redacted: string; changed: boolean; rules: Record<string, number> } | null>(null);
  const [redactionTesting, setRedactionTesting] = useState(false);
  const [redactionTestError, setRedactionTestError] = useState<string | null>(null);
  const [redactionSaving, setRedactionSaving] = useState(false);
  const [redactionStats, setRedactionStats] = useState<Record<string, number>>({});
  const [redactionHits, setRedactionHits] = useState<{ rule: string; preview: string; length: number; keyword?: string }[]>([]);
  const [redactionLastSummary, setRedactionLastSummary] = useState("");

  const [successMsg, setSuccessMsg] = useState<string | null>(null);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        // App already loaded settings before mounting this panel; only fetch
        // when mounted standalone (no initial values passed).
        if (!initialRedaction) {
          const setRes = await apiFetch("/api/settings");
          if (!cancelled && setRes.ok) {
            const setData = await setRes.json();
            applyRedactionSettings(setData.redaction);
          }
        }
        if (!cancelled) await fetchRedactionStatus();
      } catch {}
    })();
    return () => { cancelled = true; };
  }, []);

  const applyRedactionSettings = (r: any) => {
    if (!r) return;
    setRedactionMode(r.mode === "shadow" || r.mode === "enforce" ? r.mode : "off");
    setRedactionIncludeProviderKeys(r.includeProviderKeys === true);
    setRedactionBuiltins(r.builtinPatterns !== false);
    setRedactionEntropy(r.entropyDetection === true);
    setRedactionEntropyMinLength(r.entropyMinLength || 12);
    setRedactionEntropyMinChars(r.entropyMinChars || 4);
    setRedactionInjectHint(r.injectHint !== false);
    setRedactionRestore(r.restoreResponses !== false);
    setRedactionValues(
      Array.isArray(r.values)
        ? r.values.map((v: any) => ({ name: v.name || "", value: v.value || "", env: v.env || "" }))
        : []
    );
    setRedactionAllowlistText(Array.isArray(r.allowlist) ? r.allowlist.join("\n") : "");
    setRedactionPatterns(
      Array.isArray(r.patterns)
        ? r.patterns.map((p: any) => ({
            name: p.name || "",
            pattern: p.pattern || "",
            group: p.group ? String(p.group) : "",
          }))
        : []
    );
  };

  const fetchRedactionStatus = async () => {
    try {
      const res = await apiFetch("/api/redaction/status");
      if (!res.ok) return;
      const data = await res.json();
      setRedactionStats(data.stats || {});
      setRedactionHits(Array.isArray(data.hits) ? data.hits : []);
      setRedactionLastSummary(data.lastSummary || "");
    } catch {}
  };

  const parseLines = (text: string) =>
    text.split(/\r?\n/).map((s) => s.trim()).filter((s) => s.length > 0);

  const buildRedactionPayload = () => ({
    mode: redactionMode,
    includeProviderKeys: redactionIncludeProviderKeys,
    builtinPatterns: redactionBuiltins,
    entropyDetection: redactionEntropy,
    entropyMinLength: redactionEntropyMinLength,
    entropyMinChars: redactionEntropyMinChars,
    injectHint: redactionInjectHint,
    restoreResponses: redactionRestore,
    patterns: redactionPatterns
      .map((p) => ({
        name: p.name.trim(),
        pattern: p.pattern.trim(),
        group: p.group.trim() === "" ? 0 : Math.max(0, Math.floor(Number(p.group))),
      }))
      .filter((p) => p.name !== "" && p.pattern !== ""),
  });

  const handleTestRedaction = async () => {
    if (!redactionTestText.trim()) return;
    try {
      setRedactionTesting(true);
      setRedactionTestError(null);
      const res = await apiFetch("/api/redaction/test", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          text: redactionTestText,
          redaction: buildRedactionPayload(),
          allowlist: parseLines(redactionAllowlistText),
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || "Test failed");
      setRedactionTestResult({
        redacted: data.redacted || "",
        changed: data.changed === true,
        rules: data.rules || {},
      });
    } catch (err: any) {
      setRedactionTestError(err.message || "Test failed");
      setRedactionTestResult(null);
    } finally {
      setRedactionTesting(false);
    }
  };

  const handleSaveRedaction = async () => {
    try {
      setRedactionSaving(true);
      setErrorMsg(null);
      const values = redactionValues
        .map((v) => ({ name: v.name.trim(), value: v.value.trim(), env: v.env.trim() }))
        .filter((v) => v.value !== "" || v.env !== "");
      const res = await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          redaction: buildRedactionPayload(),
          secretValues: values,
          redactionAllowlist: parseLines(redactionAllowlistText),
        }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || "Failed to update redaction settings");
      applyRedactionSettings(data.redaction);
      onSaved?.(data.redaction);
      setSuccessMsg(`Redaction saved (mode: ${redactionMode}).`);
      await fetchRedactionStatus();
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update redaction settings");
    } finally {
      setRedactionSaving(false);
    }
  };


  return (
    <div className="space-y-6 animate-fade-in">
      <div>
        <h3 className="font-display font-semibold text-neutral-800 text-base">Secret Redaction</h3>
        <p className="text-xs text-neutral-500">Replace secrets in requests with placeholders, then restore them in responses</p>
      </div>

      {successMsg && (
        <div className="bg-emerald-50 border border-emerald-200 text-emerald-800 text-xs px-4 py-3 rounded-xl flex items-center justify-between shadow-xs">
          <div className="flex items-center space-x-2">
            <Check className="w-4 h-4 text-emerald-600 shrink-0" />
            <span className="font-medium">{successMsg}</span>
          </div>
          <button onClick={() => setSuccessMsg(null)} className="text-emerald-600 hover:text-emerald-800 text-xs font-bold px-1 cursor-pointer">✕</button>
        </div>
      )}

      {errorMsg && (
        <div className="bg-red-50 border border-red-200 text-red-800 text-xs px-4 py-3 rounded-xl flex items-center justify-between shadow-xs">
          <div className="flex items-center space-x-2">
            <AlertTriangle className="w-4 h-4 text-red-600 shrink-0" />
            <span className="font-medium">{errorMsg}</span>
          </div>
          <button onClick={() => setErrorMsg(null)} className="text-red-600 hover:text-red-800 text-xs font-bold px-1 cursor-pointer">✕</button>
        </div>
      )}

      <div className="bg-white border border-neutral-200 rounded-2xl p-4 sm:p-6 shadow-xs space-y-4 min-w-0">
        <div className="flex items-start justify-between gap-2">
          <div className="flex items-center space-x-2.5 min-w-0">
            <ShieldCheck className="w-5 h-5 text-neutral-800 shrink-0" />
            <div className="min-w-0">
              <h3 className="font-display font-semibold text-neutral-800 text-base">Secret Redaction</h3>
              <p className="text-[11px] text-neutral-500">Replace secrets in requests with placeholders, then restore them in responses</p>
            </div>
          </div>
          <span className={`shrink-0 rounded-full px-2 py-0.5 text-[10px] font-bold ${
            redactionMode === "enforce"
              ? "bg-emerald-50 text-emerald-700 border border-emerald-200"
              : redactionMode === "shadow"
              ? "bg-amber-50 text-amber-700 border border-amber-200"
              : "bg-neutral-100 text-neutral-500 border border-neutral-200"
          }`}>
            {redactionMode === "enforce" ? "Enforcing" : redactionMode === "shadow" ? "Shadow" : "Off"}
          </span>
        </div>

        {/* Mode */}
        <div className="space-y-2">
          <div className="text-xs font-semibold text-neutral-800">Mode</div>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2">
            {([
              ["off", "Off", "Pass through untouched"],
              ["shadow", "Shadow", "Count hits only, do not rewrite"],
              ["enforce", "Enforce", "Redact + restore"]
            ] as const).map(([val, label, hint]) => (
              <button
                key={val}
                type="button"
                onClick={() => setRedactionMode(val)}
                className={`text-left px-3 py-2.5 rounded-xl text-xs transition-all cursor-pointer w-full ${
                  redactionMode === val
                    ? "bg-neutral-900 text-white shadow-xs"
                    : "bg-white hover:bg-neutral-100 text-neutral-700 border border-neutral-200"
                }`}
              >
                <div className="font-semibold">{label}</div>
                <div className={`text-[10px] leading-snug mt-0.5 ${redactionMode === val ? "text-neutral-300" : "text-neutral-500"}`}>{hint}</div>
              </button>
            ))}
          </div>
          <p className="text-[11px] text-neutral-500 leading-relaxed">
            Start in Shadow to review hit counts, then switch to Enforce once no false positives are seen.
          </p>
        </div>

        {/* Custom regex patterns */}
        <div className="space-y-2 pt-1 border-t border-neutral-100">
          <div className="min-w-0">
            <div className="text-xs font-semibold text-neutral-800">Custom regex patterns</div>
            <div className="text-[11px] text-neutral-500 leading-relaxed">
              Go RE2 regular expressions. Matched text is replaced with a placeholder and restored in responses.
              JSON keys are never rewritten; only values (including JSON inside tool arguments) are masked.
              Capture group (optional) replaces only that group, keeping surrounding text.
            </div>
          </div>
          {redactionPatterns.length === 0 && (
            <div className="rounded-xl border border-dashed border-neutral-200 bg-neutral-50 px-3 py-3 text-[11px] text-neutral-500 text-center">
              No custom patterns. Example: name <code className="font-mono text-neutral-700">cjk-token</code>{" "}
              pattern <code className="font-mono text-neutral-700">…([A-Za-z0-9]{"{4,}"})</code> — see the API docs for details.
            </div>
          )}
          {redactionPatterns.map((p, idx) => (
            <div key={idx} className="rounded-xl border border-neutral-200 bg-neutral-50/60 p-2.5 space-y-2">
              <div className="flex items-center justify-between">
                <span className="text-[11px] font-semibold text-neutral-600">Pattern #{idx + 1}</span>
                <button
                  type="button"
                  onClick={() => setRedactionPatterns(redactionPatterns.filter((_, i) => i !== idx))}
                  className="inline-flex items-center gap-1 rounded-lg border border-neutral-200 bg-white px-2 py-1 text-[11px] font-semibold text-neutral-500 hover:text-red-600 hover:border-red-200 cursor-pointer"
                >
                  <Trash2 className="w-3 h-3" />
                  Remove
                </button>
              </div>
              <div className="grid grid-cols-1 sm:grid-cols-[1fr_4rem] gap-2">
                <label className="block text-[11px] text-neutral-500">
                  Name
                  <input
                    placeholder="e.g. cjk-token"
                    value={p.name}
                    onChange={(e) => {
                      const next = [...redactionPatterns];
                      next[idx] = { ...next[idx], name: e.target.value };
                      setRedactionPatterns(next);
                    }}
                    className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400"
                  />
                </label>
                <label className="block text-[11px] text-neutral-500">
                  Group
                  <input
                    placeholder="0"
                    inputMode="numeric"
                    value={p.group}
                    onChange={(e) => {
                      const next = [...redactionPatterns];
                      next[idx] = { ...next[idx], group: e.target.value };
                      setRedactionPatterns(next);
                    }}
                    className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400"
                  />
                </label>
              </div>
              <label className="block text-[11px] text-neutral-500">
                Pattern (RE2)
                <input
                  placeholder="e.g. [A-Za-z0-9_]{6,}"
                  value={p.pattern}
                  onChange={(e) => {
                    const next = [...redactionPatterns];
                    next[idx] = { ...next[idx], pattern: e.target.value };
                    setRedactionPatterns(next);
                  }}
                  className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400"
                />
              </label>
            </div>
          ))}
          <button
            type="button"
            onClick={() => setRedactionPatterns([...redactionPatterns, { name: "", pattern: "", group: "" }])}
            className="w-full h-9 rounded-xl border border-dashed border-neutral-300 bg-white text-xs font-semibold text-neutral-700 hover:border-neutral-400 hover:bg-neutral-50 cursor-pointer"
          >
            ＋ Add pattern
          </button>
          <div className="space-y-1.5 pt-2 border-t border-neutral-100">
            <label className="text-xs font-semibold text-neutral-800">Allowlist (never redact)</label>
            <p className="text-[11px] text-neutral-500 leading-relaxed">One per line: literal substring or regex (e.g. sk-image-generation or ^sk-[a-z-]+$).</p>
            <textarea
              value={redactionAllowlistText}
              onChange={(e) => setRedactionAllowlistText(e.target.value)}
              rows={2}
              placeholder="e.g. ^sk-[a-z-]+$"
              className="w-full bg-white border border-neutral-250 rounded-xl px-3 py-2 text-[11px] font-mono text-neutral-800 outline-none focus:border-neutral-400"
            />
          </div>

          <div className="space-y-1.5 pt-2 border-t border-neutral-100">
            <label className="text-xs font-semibold text-neutral-800">Test</label>
            <p className="text-[11px] text-neutral-500 leading-relaxed">Paste sample text to preview what would be redacted with the current (unsaved) settings. Saved config is not changed.</p>
            <textarea
              value={redactionTestText}
              onChange={(e) => setRedactionTestText(e.target.value)}
              rows={2}
              placeholder="e.g. 你好啊 abcggf234mjjj / sk-image-generation"
              className="w-full bg-white border border-neutral-250 rounded-xl px-3 py-2 text-[11px] font-mono text-neutral-800 outline-none focus:border-neutral-400"
            />
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11px] text-neutral-500">{redactionTestError ? <span className="text-red-600">{redactionTestError}</span> : "Runs against the settings above, not the last save."}</span>
              <button
                type="button"
                disabled={redactionTesting || !redactionTestText.trim()}
                onClick={handleTestRedaction}
                className="inline-flex items-center space-x-1.5 rounded-xl border border-neutral-300 bg-white px-3 py-1.5 text-[11px] font-semibold text-neutral-700 hover:border-neutral-400 hover:bg-neutral-50 disabled:opacity-40 cursor-pointer"
              >
                <span>{redactionTesting ? "Testing…" : "Run test"}</span>
              </button>
            </div>
            {redactionTestResult && (
              <div className="rounded-xl border border-neutral-200 bg-neutral-50 p-2.5 space-y-1.5">
                <div className="text-[10px] font-semibold uppercase tracking-wider text-neutral-500">Result</div>
                <pre className="whitespace-pre-wrap break-all rounded-lg bg-white border border-neutral-200 px-2.5 py-2 text-[11px] font-mono text-neutral-800">{redactionTestResult.redacted}</pre>
                <div className="flex flex-wrap items-center gap-1.5">
                  {redactionTestResult.changed ? (
                    Object.entries(redactionTestResult.rules).map(([rule, n]) => (
                      <span key={rule} className="rounded-full bg-white border border-neutral-200 px-2 py-0.5 font-mono text-[10px] text-neutral-600">{rule}: {n}</span>
                    ))
                  ) : (
                    <span className="text-[11px] text-neutral-500">No matches — text would pass through unchanged.</span>
                  )}
                </div>
              </div>
            )}
          </div>
        </div>

        {/* Registered secrets (advanced, collapsed by default) */}
        <details
          className="pt-1 border-t border-neutral-100"
          open={redactionShowRegistered}
          onToggle={(e) => setRedactionShowRegistered((e.currentTarget as HTMLDetailsElement).open)}
        >
          <summary className="cursor-pointer select-none flex items-center justify-between gap-2 list-none">
            <div className="min-w-0">
              <div className="text-xs font-semibold text-neutral-800">Registered secrets <span className="ml-1 text-[10px] font-normal text-neutral-400">(advanced)</span></div>
              <div className="text-[11px] text-neutral-500">Exact-match secrets (short passwords, env vars). The model sees only the name{redactionValues.length > 0 ? ` · ${redactionValues.length} configured` : ""}.</div>
            </div>
            <span className="shrink-0 text-[10px] font-semibold text-neutral-500">{redactionShowRegistered ? "Hide" : "Show"}</span>
          </summary>

          <div className="space-y-2 pt-3">
          {redactionValues.length === 0 && (
            <div className="rounded-xl border border-dashed border-neutral-200 bg-neutral-50 px-3 py-3 text-[11px] text-neutral-500 text-center">
              No secrets registered yet. Example: name <code className="font-mono text-neutral-700">GITHUB_TOKEN</code>, env var <code className="font-mono text-neutral-700">GITHUB_TOKEN</code>.
            </div>
          )}

          {redactionValues.map((v, idx) => (
            <div key={idx} className="rounded-xl border border-neutral-200 bg-neutral-50/60 p-2.5 space-y-2">
              <div className="flex items-center justify-between">
                <span className="text-[11px] font-semibold text-neutral-600">Secret #{idx + 1}</span>
                <button
                  type="button"
                  onClick={() => setRedactionValues(redactionValues.filter((_, i) => i !== idx))}
                  className="inline-flex items-center gap-1 rounded-lg border border-neutral-200 bg-white px-2 py-1 text-[11px] font-semibold text-neutral-500 hover:text-red-600 hover:border-red-200 cursor-pointer"
                >
                  <Trash2 className="w-3 h-3" />
                  Remove
                </button>
              </div>
              <div className="grid grid-cols-1 gap-2">
                <label className="block text-[11px] text-neutral-500">
                  Name (shown to the model, not the value)
                  <input
                    placeholder="e.g. GITHUB_TOKEN"
                    value={v.name}
                    onChange={(e) => {
                      const next = [...redactionValues];
                      next[idx] = { ...next[idx], name: e.target.value };
                      setRedactionValues(next);
                    }}
                    className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400"
                  />
                </label>
                <label className="block text-[11px] text-neutral-500">
                  Value (write it here, or use an env var below)
                  <input
                    type="password"
                    placeholder="literal value (not shown again)"
                    value={v.value}
                    onChange={(e) => {
                      const next = [...redactionValues];
                      next[idx] = { ...next[idx], value: e.target.value };
                      setRedactionValues(next);
                    }}
                    className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400"
                  />
                </label>
                <label className="block text-[11px] text-neutral-500">
                  Or: environment variable (recommended, no plaintext in config.json)
                  <input
                    placeholder="e.g. GITHUB_TOKEN"
                    value={v.env}
                    onChange={(e) => {
                      const next = [...redactionValues];
                      next[idx] = { ...next[idx], env: e.target.value };
                      setRedactionValues(next);
                    }}
                    className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400"
                  />
                </label>
              </div>
            </div>
          ))}

          <button
            type="button"
            onClick={() => setRedactionValues([...redactionValues, { name: "", value: "", env: "" }])}
            className="w-full h-9 rounded-xl border border-dashed border-neutral-300 bg-white text-xs font-semibold text-neutral-700 hover:border-neutral-400 hover:bg-neutral-50 cursor-pointer"
          >
            ＋ Add secret
          </button>
          <p className="text-[11px] text-neutral-500 leading-relaxed">
            Leave the value blank to keep a stored one; use Remove to delete the row.
          </p>
          </div>
        </details>

        {/* Toggles */}
        <div className="space-y-1 pt-1 border-t border-neutral-100">
          <div className="text-xs font-semibold text-neutral-800">Detection & Restore</div>
          {[
            ["Include provider API keys", "Also protect the upstream apiKey values configured on providers.", redactionIncludeProviderKeys, setRedactionIncludeProviderKeys],
            ["Built-in detectors", "Auto-detect common key formats (GitHub / AWS / Stripe / OpenAI …) and key=value assignments such as password=...", redactionBuiltins, setRedactionBuiltins],
            ["Tell the model which credentials exist", "Injects a system note listing credential names and their placeholders.", redactionInjectHint, setRedactionInjectHint],
            ["Restore placeholders in responses", "Replace placeholders with real values before returning to the client.", redactionRestore, setRedactionRestore]
          ].map(([label, hint, checked, setter]: any) => (
            <div key={label} className="flex items-start justify-between gap-3 py-2">
              <div className="min-w-0">
                <div className="text-xs font-semibold text-neutral-800">{label}</div>
                <div className="text-[11px] text-neutral-500 leading-relaxed">{hint}</div>
              </div>
              <label className="relative inline-flex shrink-0 items-center cursor-pointer select-none mt-0.5">
                <input
                  type="checkbox"
                  className="sr-only peer"
                  checked={checked}
                  onChange={(e) => setter(e.target.checked)}
                />
                <div className="w-9 h-5 bg-neutral-250 peer-focus:outline-none rounded-full peer peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-neutral-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:bg-neutral-900"></div>
              </label>
            </div>
          ))}
          <div className="flex items-start justify-between gap-3 py-2">
            <div className="min-w-0">
              <div className="text-xs font-semibold text-neutral-800">Entropy detector (no keyword needed)</div>
              <div className="text-[11px] text-neutral-500 leading-relaxed">
                Replaces long random-looking tokens even without a keyword (catches typos like “密 pass”). Skips URLs, paths, UUIDs, hex digests, Base64 blobs and code identifiers. Off by default; try Shadow mode first.
              </div>
            </div>
            <label className="relative inline-flex shrink-0 items-center cursor-pointer select-none mt-0.5">
              <input
                type="checkbox"
                className="sr-only peer"
                checked={redactionEntropy}
                onChange={(e) => setRedactionEntropy(e.target.checked)}
              />
              <div className="w-9 h-5 bg-neutral-250 peer-focus:outline-none rounded-full peer peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-neutral-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:bg-neutral-900"></div>
            </label>
          </div>
          {redactionEntropy && (
            <div className="grid grid-cols-1 sm:grid-cols-2 gap-2 pb-1">
              <label className="text-[11px] text-neutral-500">
                Min length (default 12)
                <input
                  type="number"
                  min={8}
                  value={redactionEntropyMinLength}
                  onChange={(e) => setRedactionEntropyMinLength(Number(e.target.value) || 12)}
                  className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                />
              </label>
              <label className="text-[11px] text-neutral-500">
                Min distinct chars (default 4)
                <input
                  type="number"
                  min={2}
                  value={redactionEntropyMinChars}
                  onChange={(e) => setRedactionEntropyMinChars(Number(e.target.value) || 4)}
                  className="mt-1 h-9 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                />
              </label>
            </div>
          )}
        </div>

        {/* Save + stats */}
        <div className="flex items-center justify-between gap-2 pt-2 border-t border-neutral-100">
          <button
            type="button"
            onClick={fetchRedactionStatus}
            className="text-[11px] font-semibold text-neutral-600 hover:text-neutral-900 cursor-pointer"
          >
            Refresh stats
          </button>
          <button
            type="button"
            disabled={redactionSaving}
            onClick={handleSaveRedaction}
            className="inline-flex items-center space-x-1.5 rounded-xl bg-neutral-900 px-3 py-2 text-xs font-semibold text-white hover:bg-neutral-800 disabled:opacity-40 cursor-pointer"
          >
            <Save className="w-3.5 h-3.5" />
            <span>{redactionSaving ? "Saving…" : "Save Redaction"}</span>
          </button>
        </div>

        {(redactionLastSummary || redactionHits.length > 0 || Object.keys(redactionStats).length > 0) && (
          <div className="rounded-xl border border-neutral-200 bg-neutral-50 p-3 text-[11px] space-y-2">
            <div className="text-[11px] font-semibold text-neutral-600">Detection stats</div>
            {redactionLastSummary && (
              <div className="font-mono text-neutral-700 break-all">{redactionLastSummary}</div>
            )}
            {Object.keys(redactionStats).length > 0 && (
              <div className="flex flex-wrap gap-1.5">
                {Object.entries(redactionStats).map(([k, n]) => (
                  <span key={k} className="rounded-full bg-white border border-neutral-200 px-2 py-0.5 font-mono text-[10px] text-neutral-600">
                    {k}: {n}
                  </span>
                ))}
              </div>
            )}
            {redactionHits.length > 0 && (
              <div className="space-y-1 pt-1 border-t border-neutral-200">
                <div className="text-[10px] text-neutral-500">Recent hits — matched value is masked (first/last chars); the keyword shows what triggered the rule</div>
                <div className="max-h-40 overflow-y-auto space-y-1">
                  {[...redactionHits].reverse().map((h, i) => (
                    <div
                      key={i}
                      className="grid grid-cols-[minmax(0,1fr)_auto] sm:grid-cols-[minmax(0,1fr)_5.5rem_minmax(0,32%)_4rem] items-center gap-x-2 gap-y-0.5 sm:gap-y-0 rounded-lg bg-white border border-neutral-200 px-2 py-1 font-mono text-[10px] min-w-0"
                    >
                      <span
                        className="col-start-1 row-start-1 text-neutral-700 truncate min-w-0 text-left"
                        title={h.rule}
                      >
                        {h.rule}
                      </span>
                      <span
                        className="col-start-1 row-start-2 sm:col-start-2 sm:row-start-1 text-neutral-600 truncate min-w-0 text-left"
                        title={h.keyword ? `keyword: ${h.keyword}` : "no literal keyword (exact value or entropy)"}
                      >
                        {h.keyword ? h.keyword : "—"}
                      </span>
                      <span
                        className="col-start-2 row-start-2 sm:col-start-3 sm:row-start-1 text-neutral-500 min-w-0 text-right whitespace-nowrap"
                        title={h.preview}
                      >
                        {h.preview.length > 14
                          ? `${h.preview.slice(0, 3)}…${h.preview.slice(-3)}`
                          : h.preview}
                      </span>
                      <span className="col-start-2 row-start-1 sm:col-start-4 sm:row-start-1 text-neutral-400 text-right whitespace-nowrap">
                        {h.length} chars
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    </div>
  );
}