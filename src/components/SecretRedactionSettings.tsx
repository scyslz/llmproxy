import React, { useState, useEffect } from "react";
import { ShieldCheck, Check, AlertTriangle, Save, Trash2, Plus, RefreshCw, KeyRound, Play, SlidersHorizontal, Activity, Code2 } from "lucide-react";
import { apiFetch } from "../lib/api";
import { SettingCard, Toggle } from "./SettingsControls";

interface SecretRedactionSettingsProps {
  initialRedaction?: any;
  onSaved?: (redaction: any) => void;
}

const patternExamples = [
  {
    label: "client secret",
    name: "client-secret",
    pattern: String.raw`(?i)\bclient[\s_-]*secret\s*[:=：]?\s*["']?([A-Za-z0-9_\-./+=!@#$%^&*]{6,})`
  },
  {
    label: "api key",
    name: "api-key",
    pattern: String.raw`(?i)\bapi[\s_-]*key\s*[:=：]?\s*["']?([A-Za-z0-9_\-./+=!@#$%^&*]{6,})`
  },
  {
    label: "password",
    name: "password",
    pattern: String.raw`(?i)\bpassword\s*[:=：]?\s*["']?([A-Za-z0-9_\-./+=!@#$%^&*]{6,})`
  },
  {
    label: "Bearer token",
    name: "bearer-token",
    pattern: String.raw`(?i)\b(?:authorization|bearer)\s*[:=：]?\s*["']?(?:bearer\s+)?([A-Za-z0-9_\-./+=]{6,})`
  },
  {
    label: "中文关键字",
    name: "cjk-keyword",
    pattern: String.raw`(?:密码|口令|密钥)\s*[:=：]?\s*["']?([A-Za-z0-9_\-./+=!@#$%^&*]{6,})`
  }
];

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
  const [ruleTab, setRuleTab] = useState<"patterns" | "allowlist">("patterns");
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

  const modeBadge =
    redactionMode === "enforce"
      ? "border-emerald-200 bg-emerald-50 text-emerald-700"
      : redactionMode === "shadow"
      ? "border-amber-200 bg-amber-50 text-amber-700"
      : "border-neutral-200 bg-neutral-100 text-neutral-500";
  const modeLabel = redactionMode === "enforce" ? "Enforcing" : redactionMode === "shadow" ? "Shadow" : "Off";

  const toggles: [string, string, boolean, (v: boolean) => void][] = [
    ["Include provider API keys", "Also protect upstream provider keys.", redactionIncludeProviderKeys, setRedactionIncludeProviderKeys],
    ["Built-in detectors", "Common key formats and key=value assignments.", redactionBuiltins, setRedactionBuiltins],
    ["Tell the model which credentials exist", "Injects credential names and placeholders.", redactionInjectHint, setRedactionInjectHint],
    ["Restore placeholders in responses", "Put real values back before returning.", redactionRestore, setRedactionRestore]
  ];

  return (
    <div className="space-y-4 animate-fade-in">
      {/* Page header */}
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <div className="flex items-center gap-2.5">
          <h3 className="font-display font-semibold text-neutral-800 text-base">Secret Redaction</h3>
          <span className={`rounded-full border px-2 py-0.5 text-[10px] font-bold ${modeBadge}`}>{modeLabel}</span>
        </div>
        <button
          type="button"
          disabled={redactionSaving}
          onClick={handleSaveRedaction}
          className="inline-flex h-8 w-full items-center justify-center space-x-1.5 rounded-lg bg-neutral-900 px-3.5 text-xs font-semibold text-white shadow-xs transition-all hover:bg-neutral-800 disabled:opacity-40 cursor-pointer sm:w-auto"
        >
          <Save className="w-3.5 h-3.5" />
          <span>{redactionSaving ? "Saving…" : "Save Redaction"}</span>
        </button>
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

      <div className="grid grid-cols-1 items-start gap-4 lg:grid-cols-2">
        <div className="space-y-4">
          {/* Mode */}
          <SettingCard
            icon={<ShieldCheck className="h-4 w-4" />}
            title="Mode"
            tip={"Off — pass through untouched\nShadow — count hits only, do not rewrite\nEnforce — redact secrets and restore them in responses"}
            action={
              <div className="inline-flex items-center gap-0.5 rounded-xl border border-neutral-200 bg-neutral-100 p-0.5">
                {([
                  ["off", "Off"],
                  ["shadow", "Shadow"],
                  ["enforce", "Enforce"]
                ] as const).map(([val, label]) => (
                  <button
                    key={val}
                    type="button"
                    onClick={() => setRedactionMode(val)}
                    className={`h-7 rounded-lg px-2.5 text-[11px] font-semibold transition-colors cursor-pointer ${
                      redactionMode === val ? "bg-neutral-900 text-white shadow-xs" : "text-neutral-600 hover:text-neutral-900"
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>
            }
          />

          {/* Rules */}
          <SettingCard
            icon={<Code2 className="h-4 w-4" />}
            title="Rules"
            action={
              <div className="inline-flex items-center gap-0.5 rounded-xl border border-neutral-200 bg-neutral-100 p-0.5">
                {([
                  ["patterns", "Patterns"],
                  ["allowlist", "Allowlist"]
                ] as const).map(([val, label]) => (
                  <button
                    key={val}
                    type="button"
                    onClick={() => setRuleTab(val)}
                    className={`h-7 rounded-lg px-2 text-[11px] font-semibold transition-colors cursor-pointer ${
                      ruleTab === val ? "bg-neutral-900 text-white shadow-xs" : "text-neutral-600 hover:text-neutral-900"
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>
            }
          >
            {ruleTab === "patterns" && (
              <>
                <p className="text-[11px] text-neutral-500">Go RE2 regex; optional capture group masks only that group. Use [\s:=：]* to skip spaces and = / :. Click an example to add it.</p>
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="text-[11px] text-neutral-500">Examples:</span>
                  {patternExamples.map((ex) => (
                    <button
                      key={ex.name}
                      type="button"
                      title={ex.pattern}
                      onClick={() => setRedactionPatterns([...redactionPatterns, { name: ex.name, pattern: ex.pattern, group: "1" }])}
                      className="rounded-full border border-neutral-200 bg-white px-2 py-0.5 text-[11px] font-medium text-neutral-600 transition-colors hover:border-neutral-400 hover:text-neutral-900 cursor-pointer"
                    >
                      {ex.label}
                    </button>
                  ))}
                </div>
                {redactionPatterns.length === 0 && (
                  <div className="rounded-xl border border-dashed border-neutral-200 bg-neutral-50 px-3 py-2.5 text-center text-[11px] text-neutral-500">
                    No custom patterns.
                  </div>
                )}

                {redactionPatterns.map((p, idx) => (
                  <div key={idx} className="space-y-2 rounded-xl border border-neutral-200 bg-neutral-50/60 p-2.5">
                    <div className="flex items-center justify-between">
                      <span className="text-[11px] font-semibold text-neutral-600">Pattern #{idx + 1}</span>
                      <button
                        type="button"
                        onClick={() => setRedactionPatterns(redactionPatterns.filter((_, i) => i !== idx))}
                        className="inline-flex items-center gap-1 rounded-lg border border-neutral-200 bg-white px-2 py-1 text-[11px] font-semibold text-neutral-500 hover:border-red-200 hover:text-red-600 cursor-pointer"
                      >
                        <Trash2 className="w-3 h-3" />
                        <span>Remove</span>
                      </button>
                    </div>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-[1fr_4rem]">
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
                          className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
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
                          className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                        />
                      </label>
                    </div>
                    <label className="block text-[11px] text-neutral-500">
                      Pattern
                      <input
                        placeholder="e.g. (?i)client\s+secret\s*[:=：]?\s*(\S{6,})"
                        value={p.pattern}
                        onChange={(e) => {
                          const next = [...redactionPatterns];
                          next[idx] = { ...next[idx], pattern: e.target.value };
                          setRedactionPatterns(next);
                        }}
                        className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                      />
                    </label>
                  </div>
                ))}

                <button
                  type="button"
                  onClick={() => setRedactionPatterns([...redactionPatterns, { name: "", pattern: "", group: "" }])}
                  className="inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-lg border border-dashed border-neutral-300 bg-white text-xs font-semibold text-neutral-700 transition-colors hover:border-neutral-400 hover:bg-neutral-50 cursor-pointer"
                >
                  <Plus className="w-3.5 h-3.5" />
                  <span>Add pattern</span>
                </button>
              </>
            )}

            {ruleTab === "allowlist" && (
              <>
                <p className="text-[11px] text-neutral-500">One literal or regex per line. Matching text is never redacted.</p>
                <textarea
                  value={redactionAllowlistText}
                  onChange={(e) => setRedactionAllowlistText(e.target.value)}
                  rows={3}
                  placeholder={"sk-image-generation\n^sk-[a-z-]+$"}
                  className="w-full rounded-lg border border-neutral-250 bg-white px-3 py-2 font-mono text-[11px] text-neutral-800 outline-none focus:border-neutral-400"
                />
              </>
            )}
          </SettingCard>

          {/* Registered secrets */}
          <section className="rounded-2xl border border-neutral-200 bg-white shadow-xs">
            <button
              type="button"
              onClick={() => setRedactionShowRegistered(!redactionShowRegistered)}
              className="flex w-full items-center justify-between gap-3 px-4 py-3 text-left cursor-pointer sm:px-5"
            >
              <div className="flex min-w-0 items-center gap-2.5">
                <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-lg border border-neutral-200 bg-neutral-100 text-neutral-700">
                  <KeyRound className="h-4 w-4" />
                </div>
                <div className="min-w-0">
                  <h3 className="font-display text-sm font-semibold leading-tight text-neutral-800">
                    Registered secrets{redactionValues.length > 0 ? ` (${redactionValues.length})` : ""}
                  </h3>
                  <p className="mt-0.5 text-[11px] text-neutral-500">Exact-match secrets; the model sees only the name.</p>
                </div>
              </div>
              <span className="shrink-0 text-[11px] font-semibold text-neutral-500">{redactionShowRegistered ? "Hide" : "Show"}</span>
            </button>

            {redactionShowRegistered && (
              <div className="space-y-2 px-4 pb-4 sm:px-5 sm:pb-5">
                {redactionValues.length === 0 && (
                  <div className="rounded-xl border border-dashed border-neutral-200 bg-neutral-50 px-3 py-2.5 text-center text-[11px] text-neutral-500">
                    No secrets registered.
                  </div>
                )}

                {redactionValues.map((v, idx) => (
                  <div key={idx} className="space-y-2 rounded-xl border border-neutral-200 bg-neutral-50/60 p-2.5">
                    <div className="flex items-center justify-between">
                      <span className="text-[11px] font-semibold text-neutral-600">Secret #{idx + 1}</span>
                      <button
                        type="button"
                        onClick={() => setRedactionValues(redactionValues.filter((_, i) => i !== idx))}
                        className="inline-flex items-center gap-1 rounded-lg border border-neutral-200 bg-white px-2 py-1 text-[11px] font-semibold text-neutral-500 hover:border-red-200 hover:text-red-600 cursor-pointer"
                      >
                        <Trash2 className="w-3 h-3" />
                        <span>Remove</span>
                      </button>
                    </div>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      <label className="block text-[11px] text-neutral-500">
                        Name
                        <input
                          placeholder="e.g. GITHUB_TOKEN"
                          value={v.name}
                          onChange={(e) => {
                            const next = [...redactionValues];
                            next[idx] = { ...next[idx], name: e.target.value };
                            setRedactionValues(next);
                          }}
                          className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                        />
                      </label>
                      <label className="block text-[11px] text-neutral-500">
                        Or env variable
                        <input
                          placeholder="e.g. GITHUB_TOKEN"
                          value={v.env}
                          onChange={(e) => {
                            const next = [...redactionValues];
                            next[idx] = { ...next[idx], env: e.target.value };
                            setRedactionValues(next);
                          }}
                          className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                        />
                      </label>
                    </div>
                    <label className="block text-[11px] text-neutral-500">
                      Value
                      <input
                        type="password"
                        placeholder="Leave blank to keep stored value"
                        value={v.value}
                        onChange={(e) => {
                          const next = [...redactionValues];
                          next[idx] = { ...next[idx], value: e.target.value };
                          setRedactionValues(next);
                        }}
                        className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                      />
                    </label>
                  </div>
                ))}

                <button
                  type="button"
                  onClick={() => setRedactionValues([...redactionValues, { name: "", value: "", env: "" }])}
                  className="inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-lg border border-dashed border-neutral-300 bg-white text-xs font-semibold text-neutral-700 transition-colors hover:border-neutral-400 hover:bg-neutral-50 cursor-pointer"
                >
                  <Plus className="w-3.5 h-3.5" />
                  <span>Add secret</span>
                </button>
              </div>
            )}
          </section>
        </div>

        <div className="space-y-4">
          {/* Test */}
          <SettingCard icon={<Play className="h-4 w-4" />} title="Test">
            <p className="text-[11px] text-neutral-500">Uses current settings; nothing is saved.</p>
            <textarea
              value={redactionTestText}
              onChange={(e) => setRedactionTestText(e.target.value)}
              rows={3}
              placeholder="Paste sample text to test…"
              className="w-full rounded-lg border border-neutral-250 bg-white px-3 py-2 font-mono text-[11px] text-neutral-800 outline-none focus:border-neutral-400"
            />
            <div className="flex items-center justify-between gap-3">
              <span className="min-w-0 text-[11px] text-red-600">{redactionTestError}</span>
              <button
                type="button"
                disabled={redactionTesting || !redactionTestText.trim()}
                onClick={handleTestRedaction}
                className="inline-flex h-8 shrink-0 items-center space-x-1.5 rounded-lg bg-neutral-900 px-3 text-[11px] font-semibold text-white transition-colors hover:bg-neutral-800 disabled:opacity-40 cursor-pointer"
              >
                <span>{redactionTesting ? "Testing…" : "Run test"}</span>
              </button>
            </div>
            {redactionTestResult && (
              <div className="space-y-1.5 rounded-xl border border-neutral-200 bg-neutral-50 p-2.5">
                <div className="text-[10px] font-semibold uppercase tracking-wider text-neutral-500">Result</div>
                <pre className="whitespace-pre-wrap break-all rounded-lg border border-neutral-200 bg-white px-2.5 py-2 font-mono text-[11px] text-neutral-800">{redactionTestResult.redacted}</pre>
                <div className="flex flex-wrap items-center gap-1.5">
                  {redactionTestResult.changed ? (
                    Object.entries(redactionTestResult.rules).map(([rule, n]) => (
                      <span key={rule} className="rounded-full border border-neutral-200 bg-white px-2 py-0.5 font-mono text-[10px] text-neutral-600">{rule}: {n}</span>
                    ))
                  ) : (
                    <span className="text-[11px] text-neutral-500">No matches.</span>
                  )}
                </div>
              </div>
            )}
          </SettingCard>

          {/* Detection & Restore */}
          <SettingCard icon={<SlidersHorizontal className="h-4 w-4" />} title="Detection & Restore">
            <div className="divide-y divide-neutral-100">
              {toggles.map(([label, hint, checked, setter]) => (
                <div key={label} className="flex items-center justify-between gap-4 py-2">
                  <div className="min-w-0">
                    <div className="text-xs font-semibold text-neutral-800">{label}</div>
                    <div className="mt-0.5 text-[11px] leading-snug text-neutral-500">{hint}</div>
                  </div>
                  <Toggle checked={checked} onChange={setter} />
                </div>
              ))}
              <div className="py-2">
                <div className="flex items-center justify-between gap-4">
                  <div className="min-w-0">
                    <div className="text-xs font-semibold text-neutral-800">Entropy detector</div>
                    <div className="mt-0.5 text-[11px] leading-snug text-neutral-500">Catches random-looking tokens without a keyword.</div>
                  </div>
                  <Toggle checked={redactionEntropy} onChange={setRedactionEntropy} />
                </div>
                {redactionEntropy && (
                  <div className="mt-2.5 grid grid-cols-2 gap-2">
                    <label className="text-[11px] text-neutral-500">
                      Min length
                      <input
                        type="number"
                        min={8}
                        value={redactionEntropyMinLength}
                        onChange={(e) => setRedactionEntropyMinLength(Number(e.target.value) || 12)}
                        className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                      />
                    </label>
                    <label className="text-[11px] text-neutral-500">
                      Min distinct chars
                      <input
                        type="number"
                        min={2}
                        value={redactionEntropyMinChars}
                        onChange={(e) => setRedactionEntropyMinChars(Number(e.target.value) || 4)}
                        className="mt-1 h-8 w-full rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400"
                      />
                    </label>
                  </div>
                )}
              </div>
            </div>
          </SettingCard>

          {/* Detection stats */}
          <SettingCard
            icon={<Activity className="h-4 w-4" />}
            title="Detection stats"
            action={
              <button
                type="button"
                onClick={fetchRedactionStatus}
                className="inline-flex h-8 items-center space-x-1.5 rounded-lg border border-neutral-200 bg-white px-2.5 text-[11px] font-semibold text-neutral-600 transition-colors hover:bg-neutral-50 hover:text-neutral-900 cursor-pointer"
              >
                <RefreshCw className="w-3.5 h-3.5" />
                <span>Refresh</span>
              </button>
            }
          >
            {redactionLastSummary && (
              <div className="break-all font-mono text-[11px] text-neutral-700">{redactionLastSummary}</div>
            )}
            {Object.keys(redactionStats).length > 0 && (
              <div className="flex flex-wrap gap-1.5">
                {Object.entries(redactionStats).map(([k, n]) => (
                  <span key={k} className="rounded-full border border-neutral-200 bg-neutral-50 px-2 py-0.5 font-mono text-[10px] text-neutral-600">
                    {k}: {n}
                  </span>
                ))}
              </div>
            )}
            {redactionHits.length > 0 ? (
              <div className="space-y-1.5">
                <div className="text-[11px] font-semibold text-neutral-600">Recent hits</div>
                <div className="max-h-48 space-y-1 overflow-y-auto">
                  {[...redactionHits].reverse().map((h, i) => (
                    <div
                      key={i}
                      className="grid min-w-0 grid-cols-[minmax(0,1fr)_auto] items-center gap-x-2 gap-y-0.5 rounded-lg border border-neutral-200 bg-neutral-50/60 px-2 py-1 font-mono text-[10px] sm:grid-cols-[minmax(0,1fr)_5.5rem_minmax(0,32%)_4rem] sm:gap-y-0"
                    >
                      <span className="col-start-1 row-start-1 min-w-0 truncate text-left text-neutral-700" title={h.rule}>
                        {h.rule}
                      </span>
                      <span
                        className="col-start-1 row-start-2 min-w-0 truncate text-left text-neutral-600 sm:col-start-2 sm:row-start-1"
                        title={h.keyword ? `keyword: ${h.keyword}` : "no literal keyword (exact value or entropy)"}
                      >
                        {h.keyword ? h.keyword : "—"}
                      </span>
                      <span
                        className="col-start-2 row-start-2 min-w-0 whitespace-nowrap text-right text-neutral-500 sm:col-start-3 sm:row-start-1"
                        title={h.preview}
                      >
                        {h.preview.length > 14 ? `${h.preview.slice(0, 3)}…${h.preview.slice(-3)}` : h.preview}
                      </span>
                      <span className="col-start-2 row-start-1 whitespace-nowrap text-right text-neutral-400 sm:col-start-4 sm:row-start-1">
                        {h.length} chars
                      </span>
                    </div>
                  ))}
                </div>
              </div>
            ) : (
              !redactionLastSummary && Object.keys(redactionStats).length === 0 && (
                <p className="text-[11px] text-neutral-400">No hits recorded yet.</p>
              )
            )}
          </SettingCard>
        </div>
      </div>
    </div>
  );
}
