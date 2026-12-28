import React, { useState, useEffect } from "react";
import { ShieldCheck, ShieldAlert, KeyRound, Check, AlertTriangle, LogOut, Terminal, Save, Eye, EyeOff, Trash2, HardDrive } from "lucide-react";
import { apiFetch } from "../lib/api";
import { LogStatus } from "../types";

interface SecuritySettingsProps {
  enableVirtualKey: boolean;
  onToggleVirtualKey: (enabled: boolean) => void;
  enableAdminAuth: boolean;
  onUpdateAdminAuth: (enabled: boolean, newPassword?: string) => Promise<void>;
  onLogout: () => void;
}

const MB_OPTIONS = [1, 2, 5, 10, 20, 50, 100].map((n) => ({ value: n, label: `${n} MB` }));
const RECORD_OPTIONS = [10000, 50000, 100000, 200000, 500000].map((n) => ({ value: n, label: n.toLocaleString() }));

function LimitRow({ title, hint, children }: { title: string; hint: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-2 py-3.5 sm:flex-row sm:items-center sm:justify-between sm:gap-6">
      <div className="min-w-0">
        <p className="text-xs font-semibold text-neutral-800">{title}</p>
        <p className="mt-0.5 text-[11px] leading-relaxed text-neutral-500">{hint}</p>
      </div>
      <div className="shrink-0">{children}</div>
    </div>
  );
}

function LimitSelect({
  value,
  options,
  disabled,
  onApply
}: {
  value: number;
  options: { value: number; label: string }[];
  disabled?: boolean;
  onApply: (n: number) => void;
}) {
  const isPreset = options.some((o) => o.value === value);
  const [showCustom, setShowCustom] = useState(!isPreset);
  const [draft, setDraft] = useState(isPreset ? "" : String(value));
  const next = Number(draft);
  const canApply = draft.trim() !== "" && Number.isFinite(next) && next > 0;

  const apply = () => {
    if (canApply) onApply(Math.floor(next));
  };

  return (
    <div className="flex items-center gap-2">
      <select
        value={isPreset ? String(value) : "custom"}
        disabled={disabled}
        onChange={(e) => {
          if (e.target.value === "custom") {
            setShowCustom(true);
            return;
          }
          setShowCustom(false);
          setDraft("");
          onApply(Number(e.target.value));
        }}
        className="h-9 w-36 cursor-pointer rounded-xl border border-neutral-250 bg-white px-2.5 text-xs font-semibold text-neutral-800 outline-none transition-colors focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400 disabled:cursor-not-allowed disabled:opacity-50"
      >
        {options.map((o) => (
          <option key={o.value} value={o.value}>
            {o.label}
          </option>
        ))}
        <option value="custom">{isPreset ? "Custom…" : "Custom"}</option>
      </select>
      {showCustom && (
        <>
          <input
            type="number"
            min={1}
            inputMode="numeric"
            placeholder="Custom"
            value={draft}
            onChange={(e) => setDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                e.preventDefault();
                apply();
              }
            }}
            className="h-9 w-24 rounded-xl border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
          />
          <button
            type="button"
            onClick={apply}
            disabled={disabled || !canApply}
            className="h-9 rounded-xl bg-neutral-900 px-3 text-xs font-semibold text-white transition-colors hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-40"
          >
            Apply
          </button>
        </>
      )}
    </div>
  );
}

export default function SecuritySettings({
  enableVirtualKey,
  onToggleVirtualKey,
  enableAdminAuth,
  onUpdateAdminAuth,
  onLogout
}: SecuritySettingsProps) {
  const [newPassword, setNewPassword] = useState("");
  const [confirmPassword, setConfirmPassword] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [loading, setLoading] = useState(false);
  const [successMsg, setSuccessMsg] = useState<string | null>(null);
  const [errorMsg, setErrorMsg] = useState<string | null>(null);

  const [logStatus, setLogStatus] = useState<LogStatus | null>(null);
  const [selectedMaxSize, setSelectedMaxSize] = useState<number>(2);
  const [logActionLoading, setLogActionLoading] = useState(false);
  const [logDetail, setLogDetail] = useState<"off" | "basic" | "error" | "all">("basic");
  const [logBody, setLogBody] = useState<boolean>(false);
  const [requestLogCount, setRequestLogCount] = useState<number | null>(null);
  const [maxRequestLogs, setMaxRequestLogs] = useState<number>(100000);
  const [maxRequestBodyMB, setMaxRequestBodyMB] = useState<number>(10);
  const [logLoading, setLogLoading] = useState(true);
  const [allowedIpsText, setAllowedIpsText] = useState("");
  const [ipSaving, setIpSaving] = useState(false);

  // Redaction state
  const [redactionMode, setRedactionMode] = useState<"off" | "shadow" | "enforce">("off");
  const [redactionValues, setRedactionValues] = useState<{ name: string; value: string; env: string }[]>([]);
  const [redactionIncludeProviderKeys, setRedactionIncludeProviderKeys] = useState(false);
  const [redactionBuiltins, setRedactionBuiltins] = useState(true);
  const [redactionEntropy, setRedactionEntropy] = useState(false);
  const [redactionEntropyMinLength, setRedactionEntropyMinLength] = useState(12);
  const [redactionEntropyMinChars, setRedactionEntropyMinChars] = useState(4);
  const [redactionInjectHint, setRedactionInjectHint] = useState(true);
  const [redactionRestore, setRedactionRestore] = useState(true);
  const [redactionAllowlistText, setRedactionAllowlistText] = useState("");
  const [redactionPatterns, setRedactionPatterns] = useState<{ name: string; pattern: string; group: string }[]>([]);
  const [redactionShowRegistered, setRedactionShowRegistered] = useState(false);
  const [redactionTestText, setRedactionTestText] = useState("");
  const [redactionTestResult, setRedactionTestResult] = useState<{ redacted: string; changed: boolean; rules: Record<string, number> } | null>(null);
  const [redactionTesting, setRedactionTesting] = useState(false);
  const [redactionTestError, setRedactionTestError] = useState<string | null>(null);
  const [redactionSaving, setRedactionSaving] = useState(false);
  const [redactionStats, setRedactionStats] = useState<Record<string, number>>({});
  const [redactionHits, setRedactionHits] = useState<{ rule: string; preview: string; length: number }[]>([]);
  const [redactionLastSummary, setRedactionLastSummary] = useState("");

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

  const fetchLogStatusAndSettings = async () => {
    try {
      const [statusRes, setRes, reqStatsRes] = await Promise.all([
        apiFetch("/api/logs/status"),
        apiFetch("/api/settings"),
        apiFetch("/api/request-logs/stats").catch(() => null)
      ]);
      if (statusRes.ok) {
        const statusData = await statusRes.json();
        setLogStatus(statusData);
        setSelectedMaxSize(statusData.maxLogSizeMB || 2);
      }
      if (setRes.ok) {
        const setData = await setRes.json();
        setLogDetail(setData.logDetail || "basic");
        setLogBody(setData.logBody === true);
        if (typeof setData.maxRequestLogs === "number" && setData.maxRequestLogs > 0) {
          setMaxRequestLogs(setData.maxRequestLogs);
        }
        if (typeof setData.maxRequestBodyMB === "number" && setData.maxRequestBodyMB > 0) {
          setMaxRequestBodyMB(setData.maxRequestBodyMB);
        }
        setAllowedIpsText(Array.isArray(setData.allowedIps) ? setData.allowedIps.join("\n") : "");
        applyRedactionSettings(setData.redaction);
      }
      if (reqStatsRes && reqStatsRes.ok) {
        const statsData = await reqStatsRes.json();
        setRequestLogCount(statsData.count ?? null);
      }
    } catch {} finally {
      setLogLoading(false);
    }
  };

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const [statusRes, setRes, reqStatsRes] = await Promise.all([
          apiFetch("/api/logs/status"),
          apiFetch("/api/settings"),
          apiFetch("/api/request-logs/stats").catch(() => null)
        ]);
        if (cancelled) return;
        if (statusRes.ok) {
          const statusData = await statusRes.json();
          setLogStatus(statusData);
          setSelectedMaxSize(statusData.maxLogSizeMB || 2);
        }
        if (setRes.ok) {
          const setData = await setRes.json();
          setLogDetail(setData.logDetail || "basic");
          setLogBody(setData.logBody === true);
          if (typeof setData.maxRequestLogs === "number" && setData.maxRequestLogs > 0) {
            setMaxRequestLogs(setData.maxRequestLogs);
          }
          if (typeof setData.maxRequestBodyMB === "number" && setData.maxRequestBodyMB > 0) {
            setMaxRequestBodyMB(setData.maxRequestBodyMB);
          }
          setAllowedIpsText(Array.isArray(setData.allowedIps) ? setData.allowedIps.join("\n") : "");
          applyRedactionSettings(setData.redaction);
        }
        if (reqStatsRes && reqStatsRes.ok) {
          const statsData = await reqStatsRes.json();
          setRequestLogCount(statsData.count ?? null);
        }
        if (!cancelled) fetchRedactionStatus();
      } catch {} finally {
        if (!cancelled) setLogLoading(false);
      }
    })();
    return () => { cancelled = true; };
  }, []);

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
      setSuccessMsg(`Redaction saved (mode: ${redactionMode}).`);
      await fetchRedactionStatus();
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update redaction settings");
    } finally {
      setRedactionSaving(false);
    }
  };

  const handleToggleLogBody = async (val: boolean) => {
    try {
      setLogActionLoading(true);
      setLogBody(val);
      await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ logBody: val })
      });
      setSuccessMsg("Updated Log Body setting.");
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update logging setting");
    } finally {
      setLogActionLoading(false);
    }
  };

  const handleChangeLogDetail = async (val: "off" | "basic" | "error" | "all") => {
    try {
      setLogActionLoading(true);
      setLogDetail(val);
      await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ logDetail: val })
      });
      setSuccessMsg(`Updated Log Detail setting to ${val}.`);
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update logging setting");
    } finally {
      setLogActionLoading(false);
    }
  };

  const handleSaveLogSize = async (size: number) => {
    try {
      setLogActionLoading(true);
      await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ maxLogSizeMB: size })
      });
      setSelectedMaxSize(size);
      setSuccessMsg(`Max log file size updated to ${size} MB.`);
      await fetchLogStatusAndSettings();
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update max log size");
    } finally {
      setLogActionLoading(false);
    }
  };

  const handleClearLogs = async () => {
    if (!window.confirm("Are you sure you want to clear all disk and memory log files?")) return;
    try {
      setLogActionLoading(true);
      await apiFetch("/api/logs/clear", { method: "POST" });
      setSuccessMsg("All system and proxy logs have been cleared.");
      await fetchLogStatusAndSettings();
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to clear logs");
    } finally {
      setLogActionLoading(false);
    }
  };

  const handleSaveMaxRequestLogs = async (n: number) => {
    if (!Number.isFinite(n) || n <= 0) return;
    const next = Math.floor(n);
    try {
      setLogActionLoading(true);
      await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ maxRequestLogs: next })
      });
      setMaxRequestLogs(next);
      setSuccessMsg(`Max request usage records updated to ${next.toLocaleString()}.`);
      await fetchLogStatusAndSettings();
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update max request logs");
    } finally {
      setLogActionLoading(false);
    }
  };

  const handleSaveMaxRequestBodyMB = async (n: number) => {
    if (!Number.isFinite(n) || n <= 0) return;
    const next = Math.floor(n);
    try {
      setLogActionLoading(true);
      await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ maxRequestBodyMB: next })
      });
      setMaxRequestBodyMB(next);
      setSuccessMsg(`Max proxy request body updated to ${next} MB.`);
      await fetchLogStatusAndSettings();
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update max request body size");
    } finally {
      setLogActionLoading(false);
    }
  };

  const handleClearRequestLogs = async () => {
    if (!window.confirm("Are you sure you want to clear all request usage logs?")) return;
    try {
      setLogActionLoading(true);
      await apiFetch("/api/request-logs/clear", { method: "POST" });
      setRequestLogCount(0);
      setSuccessMsg("All request usage logs have been cleared.");
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to clear request usage logs");
    } finally {
      setLogActionLoading(false);
    }
  };

  const parseAllowedIps = (text: string) =>
    text.split(/\r?\n/).map((s) => s.trim()).filter((s) => s.length > 0);

  const handleSaveAllowedIps = async () => {
    const ips = parseAllowedIps(allowedIpsText);
    try {
      setIpSaving(true);
      const res = await apiFetch("/api/settings", {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ allowedIps: ips })
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        throw new Error(data.error || "Failed to update allowed IPs");
      }
      setAllowedIpsText(Array.isArray(data.allowedIps) ? data.allowedIps.join("\n") : ips.join("\n"));
      setSuccessMsg(ips.length === 0 ? "IP allowlist cleared. Virtual Key is required when the gate is on." : `Saved ${ips.length} allowlist ${ips.length === 1 ? "entry" : "entries"}.`);
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update allowed IPs");
    } finally {
      setIpSaving(false);
    }
  };

  const limitsBusy = logActionLoading || logLoading;
  const logUsagePct = logStatus
    ? Math.min(100, Math.round((logStatus.totalSize / (Math.max(selectedMaxSize, 1) * 1024 * 1024)) * 100))
    : 0;

  const formatSize = (bytes: number) => {
    if (bytes < 1024) return `${bytes} B`;
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`;
    return `${(bytes / (1024 * 1024)).toFixed(2)} MB`;
  };

  const handlePasswordSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!newPassword.trim()) {
      setErrorMsg("Password cannot be empty");
      return;
    }
    if (newPassword !== confirmPassword) {
      setErrorMsg("Passwords do not match");
      return;
    }
    try {
      setLoading(true);
      setErrorMsg(null);
      setSuccessMsg(null);
      await onUpdateAdminAuth(enableAdminAuth, newPassword.trim());
      setSuccessMsg("Admin password updated successfully. Please use the new password on next login.");
      setNewPassword("");
      setConfirmPassword("");
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to update password");
    } finally {
      setLoading(false);
    }
  };

  const handleToggleAdminAuth = async (enabled: boolean) => {
    try {
      setErrorMsg(null);
      setSuccessMsg(null);
      await onUpdateAdminAuth(enabled);
      setSuccessMsg(`Admin dashboard authentication ${enabled ? "enabled" : "disabled"}.`);
    } catch (err: any) {
      setErrorMsg(err.message || "Failed to toggle admin authentication");
    }
  };

  return (
    <div className="space-y-6 animate-fade-in">
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
        <div>
          <h3 className="font-display font-semibold text-neutral-800 text-base">Security & Access Control</h3>
          <p className="text-xs text-neutral-500">Configure management console login and API proxy authentication gates</p>
        </div>
        {enableAdminAuth && (
          <button
            onClick={onLogout}
            className="inline-flex items-center space-x-2 bg-red-50 hover:bg-red-100 text-red-600 border border-red-200 px-4 py-2 rounded-xl text-xs font-semibold transition-all self-start sm:self-auto cursor-pointer"
          >
            <LogOut className="w-3.5 h-3.5" />
            <span>Lock & Log Out</span>
          </button>
        )}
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

      <div className="grid grid-cols-1 md:grid-cols-2 gap-6">
        <div className="space-y-6">
        {/* Section 1: Management Console Auth */}
        <div className="bg-white border border-neutral-200 rounded-2xl p-6 shadow-xs flex flex-col justify-between space-y-6">
          <div className="space-y-4">
            <div className="flex items-center justify-between">
              <div className="flex items-center space-x-2.5">
                <ShieldCheck className="w-5 h-5 text-neutral-800" />
                <h3 className="font-display font-semibold text-neutral-800 text-base">Dashboard Admin Auth</h3>
              </div>
              <label className="relative inline-flex items-center cursor-pointer">
                <input
                  type="checkbox"
                  checked={enableAdminAuth}
                  onChange={(e) => handleToggleAdminAuth(e.target.checked)}
                  className="sr-only peer"
                />
                <div className="w-11 h-6 bg-neutral-250 peer-focus:outline-none rounded-full peer peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-neutral-300 after:border after:rounded-full after:h-5 after:w-5 after:transition-all peer-checked:bg-neutral-900"></div>
              </label>
            </div>
            
            <p className="text-xs text-neutral-600 leading-relaxed">
              When enabled, accessing management APIs (<code className="text-neutral-800 font-mono bg-neutral-100 border border-neutral-200 px-1 py-0.5 rounded">/api/providers</code>, <code className="text-neutral-800 font-mono bg-neutral-100 border border-neutral-200 px-1 py-0.5 rounded">/api/keys</code>, <code className="text-neutral-800 font-mono bg-neutral-100 border border-neutral-200 px-1 py-0.5 rounded">/api/settings</code>) requires logging in with an admin password.
            </p>

            <div className="p-3.5 bg-neutral-50 border border-neutral-200 rounded-xl text-xs space-y-1.5">
              <div className="flex items-center justify-between text-neutral-700 font-medium">
                <span>Current Status:</span>
                <span className={enableAdminAuth ? "text-emerald-700 font-bold" : "text-amber-700 font-bold"}>
                  {enableAdminAuth ? "Protected (Password Required)" : "Open (No Password Required)"}
                </span>
              </div>
              <p className="text-[11px] text-neutral-500">
                Note: This does not affect LLM proxy requests to <code className="text-neutral-700 font-mono">/v1/chat/completions</code> or <code className="text-neutral-700 font-mono">/v1/models</code>.
              </p>
            </div>
          </div>

          {/* Change Password Form */}
          <form onSubmit={handlePasswordSubmit} className="pt-4 border-t border-neutral-200 space-y-3">
            <h4 className="text-xs font-bold uppercase tracking-wider text-neutral-600 flex items-center space-x-1.5">
              <KeyRound className="w-3.5 h-3.5 text-neutral-800" />
              <span>Update Admin Password</span>
            </h4>
            
            <div className="space-y-2.5">
              <div className="relative">
                <input
                  type={showPassword ? "text" : "password"}
                  placeholder="New password..."
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                  className="w-full bg-white border border-neutral-300 rounded-xl pl-3 pr-10 py-2 text-xs text-neutral-800 placeholder-neutral-400 focus:outline-none focus:border-neutral-800 focus:ring-1 focus:ring-neutral-800 transition-colors"
                />
                <button
                  type="button"
                  onClick={() => setShowPassword(!showPassword)}
                  className="absolute inset-y-0 right-0 pr-3 flex items-center text-neutral-400 hover:text-neutral-700 cursor-pointer"
                >
                  {showPassword ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
                </button>
              </div>
              <input
                type={showPassword ? "text" : "password"}
                placeholder="Confirm new password..."
                value={confirmPassword}
                onChange={(e) => setConfirmPassword(e.target.value)}
                className="w-full bg-white border border-neutral-300 rounded-xl px-3 py-2 text-xs text-neutral-800 placeholder-neutral-400 focus:outline-none focus:border-neutral-800 focus:ring-1 focus:ring-neutral-800 transition-colors"
              />
            </div>

            <button
              type="submit"
              disabled={loading || !newPassword}
              className="w-full bg-neutral-900 hover:bg-neutral-800 active:bg-neutral-950 disabled:opacity-40 text-white font-semibold py-2.5 px-3 rounded-xl text-xs flex items-center justify-center space-x-1.5 transition-all shadow-xs cursor-pointer"
            >
              <Save className="w-3.5 h-3.5" />
              <span>{loading ? "Saving..." : "Save Password"}</span>
            </button>
          </form>
        </div>

          {/* Virtual Key Proxy Gate */}
          <div className="bg-white border border-neutral-200 rounded-2xl p-6 shadow-xs space-y-4">
            <div className="flex items-center justify-between">
              <div className="flex items-center space-x-2.5">
                <KeyRound className="w-5 h-5 text-neutral-800" />
                <h3 className="font-display font-semibold text-neutral-800 text-base">API Proxy Gate (Virtual Keys)</h3>
              </div>
              <label className="relative inline-flex items-center cursor-pointer">
                <input
                  type="checkbox"
                  checked={enableVirtualKey}
                  onChange={(e) => onToggleVirtualKey(e.target.checked)}
                  className="sr-only peer"
                />
                <div className="w-11 h-6 bg-neutral-250 peer-focus:outline-none rounded-full peer peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-neutral-300 after:border after:rounded-full after:h-5 after:w-5 after:transition-all peer-checked:bg-neutral-900"></div>
              </label>
            </div>

            <p className="text-xs text-neutral-600 leading-relaxed">
              Governs authentication for AI generation endpoints (<code className="text-neutral-800 font-mono bg-neutral-100 border border-neutral-200 px-1 py-0.5 rounded">/v1/chat/completions</code>). When enabled, clients must provide a valid <code className="text-neutral-700 font-mono">sk-proxy-...</code> Virtual Key, unless the client IP is on the allowlist below.
            </p>

            <div className="p-3.5 bg-neutral-50 border border-neutral-200 rounded-xl text-xs flex items-center justify-between">
              <span className="text-neutral-700 font-medium">Proxy Mode:</span>
              <span className={enableVirtualKey ? "text-emerald-700 font-bold flex items-center space-x-1" : "text-amber-700 font-bold flex items-center space-x-1"}>
                {enableVirtualKey ? (
                  <>
                    <ShieldCheck className="w-3.5 h-3.5" />
                    <span>Strict (Key or Allowlisted IP)</span>
                  </>
                ) : (
                  <>
                    <ShieldAlert className="w-3.5 h-3.5" />
                    <span>Direct Pass-Through (Open)</span>
                  </>
                )}
              </span>
            </div>

            {enableVirtualKey && (
              <div className="space-y-3 pt-1 border-t border-neutral-150">
                <div className="p-3.5 bg-neutral-50 border border-neutral-200 rounded-xl text-[11px] text-neutral-600 leading-relaxed space-y-1">
                  <p className="font-semibold text-neutral-800">How requests are verified</p>
                  <p>
                    <span className="font-semibold text-neutral-700">Internal (direct):</span> requests without X-Real-IP / X-Forwarded-For match the TCP peer address against the allowlist below. Loopback (127.0.0.1) is always trusted.
                  </p>
                  <p>
                    <span className="font-semibold text-neutral-700">External (via reverse proxy):</span> requests carrying X-Real-IP / X-Forwarded-For always require a valid Virtual Key — the allowlist does not apply.
                  </p>
                </div>
                <div className="space-y-1.5">
                  <label className="text-xs font-semibold text-neutral-800">IP allowlist (internal bypass key)</label>
                  <p className="text-[11px] text-neutral-500 leading-relaxed">
                    One IPv4/IPv6 or CIDR per line. Matching direct (internal) clients skip the Virtual Key. Empty list requires a valid key.
                  </p>
                  <textarea
                    value={allowedIpsText}
                    onChange={(e) => setAllowedIpsText(e.target.value)}
                    rows={5}
                    placeholder={"127.0.0.1\n10.0.0.0/8"}
                    className="w-full bg-white border border-neutral-250 rounded-xl px-3.5 py-2 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
                  />
                  <button
                    type="button"
                    disabled={ipSaving}
                    onClick={handleSaveAllowedIps}
                    className="w-full bg-neutral-900 hover:bg-neutral-800 active:bg-neutral-950 disabled:opacity-40 text-white font-semibold py-2.5 px-3 rounded-xl text-xs flex items-center justify-center space-x-1.5 transition-all shadow-xs cursor-pointer"
                  >
                    <Save className="w-3.5 h-3.5" />
                    <span>{ipSaving ? "Saving..." : "Save Allowlist"}</span>
                  </button>
                </div>
              </div>
            )}
          </div>

        </div>

        <div className="space-y-6">
          {/* Proxy Logging Detail */}
          <div className="bg-white border border-neutral-200 rounded-2xl p-6 shadow-xs space-y-4">
            <div className="flex items-center justify-between">
              <div className="flex items-center space-x-2.5">
                <Terminal className="w-5 h-5 text-neutral-800" />
                <h3 className="font-display font-semibold text-neutral-800 text-base">Proxy Logging Detail</h3>
              </div>
            </div>

            <p className="text-xs text-neutral-600 leading-relaxed">
              Controls how much detail is recorded for proxy forwards (/v1/*). System and management logs are always recorded.
            </p>

            <div className="pt-3 mt-3 border-t border-neutral-100 space-y-4 min-h-[228px]">
              <div className="bg-neutral-50 p-3.5 rounded-xl border border-neutral-200/80 space-y-2">
                <div className="text-xs font-semibold text-neutral-800">Log Detail</div>
                <div className="grid grid-cols-2 gap-2">
                  {([
                    ["off", "Off", "No proxy logs"],
                    ["basic", "Basic", "Summary only"],
                    ["error", "Error", "Summary + details on non-2xx"],
                    ["all", "All", "Full request/response details"]
                  ] as const).map(([val, label, hint]) => {
                    const selected = !logLoading && logDetail === val;
                    return (
                      <button
                        key={val}
                        type="button"
                        disabled={logActionLoading || logLoading}
                        onClick={() => handleChangeLogDetail(val)}
                        className={`text-left px-3 py-2 rounded-xl text-xs transition-all cursor-pointer disabled:opacity-50 ${
                          selected
                            ? "bg-neutral-900 text-white shadow-xs"
                            : "bg-white hover:bg-neutral-100 text-neutral-700 border border-neutral-200"
                        }`}
                      >
                        <div className="font-semibold">{label}</div>
                        <div className={`text-[10px] ${selected ? "text-neutral-300" : "text-neutral-500"}`}>{hint}</div>
                      </button>
                    );
                  })}
                </div>
              </div>

              <div className="flex items-center justify-between bg-neutral-50 p-3 rounded-xl border border-neutral-200/80">
                <div className="space-y-0.5">
                  <div className="text-xs font-semibold text-neutral-800">Log Body</div>
                  <div className="text-[11px] text-neutral-500">Error: bodies only on non-2xx · All: always</div>
                </div>
                <label className="relative inline-flex items-center cursor-pointer select-none">
                  <input
                    type="checkbox"
                    className="sr-only peer"
                    checked={logLoading ? false : logBody}
                    onChange={(e) => handleToggleLogBody(e.target.checked)}
                    disabled={logActionLoading || logLoading || logDetail === "off" || logDetail === "basic"}
                  />
                  <div className="w-9 h-5 bg-neutral-250 peer-focus:outline-none rounded-full peer peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-neutral-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:bg-neutral-900"></div>
                </label>
              </div>
            </div>
          </div>

          {/* Secret Redaction */}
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
                    <div className="text-[10px] text-neutral-500">Recent hits (value masked: first/last chars only)</div>
                    <div className="max-h-40 overflow-y-auto space-y-1">
                      {[...redactionHits].reverse().map((h, i) => (
                        <div key={i} className="flex items-center justify-between gap-2 rounded-lg bg-white border border-neutral-200 px-2 py-1 font-mono text-[10px]">
                          <span className="text-neutral-700 truncate">{h.rule}</span>
                          <span className="text-neutral-500 shrink-0">{h.preview} · {h.length} chars</span>
                        </div>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>

          {/* Storage & Limits */}
          <div className="bg-white border border-neutral-200 rounded-2xl p-6 shadow-xs space-y-4">
            <div className="flex items-center space-x-2.5">
              <HardDrive className="w-5 h-5 text-neutral-800" />
              <div>
                <h3 className="font-display font-semibold text-neutral-800 text-base">Storage & Limits</h3>
                <p className="text-[11px] text-neutral-500 mt-0.5">Log rotation, retention, and request caps.</p>
              </div>
            </div>

            <div className="rounded-xl border border-neutral-200 bg-neutral-50 px-4 py-3">
              <div className="flex items-center justify-between text-xs">
                <span className="font-medium text-neutral-600">System log database usage</span>
                <span className="font-mono text-neutral-800">
                  {logStatus ? formatSize(logStatus.totalSize) : "—"}
                  <span className="font-normal text-neutral-400"> / {selectedMaxSize} MB</span>
                </span>
              </div>
              <div className="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-neutral-200">
                <div
                  className={`h-full rounded-full transition-all ${logUsagePct >= 90 ? "bg-red-500" : "bg-neutral-800"}`}
                  style={{ width: `${logUsagePct}%` }}
                />
              </div>
            </div>

            <div className="divide-y divide-neutral-100">
              <LimitRow title="System log size limit" hint="Oldest log bucket is dropped once system_logs.db reaches this size.">
                <LimitSelect value={selectedMaxSize} options={MB_OPTIONS} disabled={limitsBusy} onApply={handleSaveLogSize} />
              </LimitRow>
              <LimitRow title="Max proxy request body" hint="Caps JSON bodies on /v1/* (chat sessions, images, etc.).">
                <LimitSelect value={maxRequestBodyMB} options={MB_OPTIONS} disabled={limitsBusy} onApply={handleSaveMaxRequestBodyMB} />
              </LimitRow>
              <LimitRow title="Request usage records" hint="Oldest request rows are pruned when this count is exceeded.">
                <LimitSelect value={maxRequestLogs} options={RECORD_OPTIONS} disabled={limitsBusy} onApply={handleSaveMaxRequestLogs} />
              </LimitRow>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-neutral-100 pt-3">
              <span className="text-[11px] text-neutral-500">
                {requestLogCount !== null
                  ? `${requestLogCount.toLocaleString()} / ${maxRequestLogs.toLocaleString()} request records stored`
                  : logLoading ? "Loading…" : ""}
              </span>
              <div className="flex items-center gap-2">
                <button
                  type="button"
                  onClick={handleClearRequestLogs}
                  disabled={logActionLoading}
                  className="inline-flex h-8 items-center space-x-1.5 rounded-xl border border-red-200 bg-red-50 px-3 text-xs font-semibold text-red-600 transition-colors hover:bg-red-100 disabled:opacity-50"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                  <span>Clear Usage Logs</span>
                </button>
                <button
                  type="button"
                  onClick={handleClearLogs}
                  disabled={logActionLoading}
                  className="inline-flex h-8 items-center space-x-1.5 rounded-xl border border-red-200 bg-red-50 px-3 text-xs font-semibold text-red-600 transition-colors hover:bg-red-100 disabled:opacity-50"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                  <span>Clear Disk Logs</span>
                </button>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>
  );
}
