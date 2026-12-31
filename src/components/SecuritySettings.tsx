import React, { useState, useEffect } from "react";
import { ShieldCheck, ShieldAlert, KeyRound, Check, AlertTriangle, LogOut, Terminal, Save, Eye, EyeOff, Trash2, HardDrive } from "lucide-react";
import { apiFetch } from "../lib/api";
import { LogStatus } from "../types";
import { InfoTip, SettingCard, Toggle } from "./SettingsControls";

interface SecuritySettingsProps {
  enableVirtualKey: boolean;
  onToggleVirtualKey: (enabled: boolean) => void;
  enableAdminAuth: boolean;
  onUpdateAdminAuth: (enabled: boolean, newPassword?: string) => Promise<void>;
  onLogout: () => void;
}

const MB_OPTIONS = [1, 2, 5, 10, 20, 50, 100].map((n) => ({ value: n, label: `${n} MB` }));
const RECORD_OPTIONS = [10000, 50000, 100000, 200000, 500000].map((n) => ({ value: n, label: n.toLocaleString() }));

function LimitRow({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-2 py-2.5 sm:flex-row sm:items-center sm:justify-between sm:gap-6">
      <p className="min-w-0 text-xs font-semibold text-neutral-800">{title}</p>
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
        className="h-8 w-32 cursor-pointer rounded-lg border border-neutral-250 bg-white px-2.5 text-xs font-semibold text-neutral-800 outline-none transition-colors focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400 disabled:cursor-not-allowed disabled:opacity-50"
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
            className="h-8 w-20 rounded-lg border border-neutral-250 bg-white px-2.5 font-mono text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
          />
          <button
            type="button"
            onClick={apply}
            disabled={disabled || !canApply}
            className="h-8 rounded-lg bg-neutral-900 px-3 text-xs font-semibold text-white transition-colors hover:bg-neutral-800 disabled:cursor-not-allowed disabled:opacity-40"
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
        }
        if (reqStatsRes && reqStatsRes.ok) {
          const statsData = await reqStatsRes.json();
          setRequestLogCount(statsData.count ?? null);
        }
      } catch {} finally {
        if (!cancelled) setLogLoading(false);
      }
    })();
    return () => { cancelled = true; };
  }, []);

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
    <div className="space-y-4 animate-fade-in">
      {/* Page header */}
      <div className="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between">
        <h3 className="font-display font-semibold text-neutral-800 text-base">Settings</h3>
        {enableAdminAuth && (
          <button
            onClick={onLogout}
            className="inline-flex items-center space-x-1.5 rounded-xl border border-red-200 bg-red-50 px-3 py-1.5 text-[11px] font-semibold text-red-600 transition-colors hover:bg-red-100 cursor-pointer self-start sm:self-auto"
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

      <div className="grid grid-cols-1 items-start gap-4 lg:grid-cols-2">
        <div className="space-y-4">
          {/* Dashboard Admin Auth */}
          <SettingCard
            icon={<ShieldCheck className="h-4.5 w-4.5" />}
            title="Dashboard Admin Auth"
            action={<Toggle checked={enableAdminAuth} onChange={handleToggleAdminAuth} />}
          >
            <div className="flex items-center justify-between gap-3 rounded-xl border border-neutral-200 bg-neutral-50 px-3 py-2.5 text-xs">
              <span className="font-medium text-neutral-500">Current status</span>
              <span className={`font-bold ${enableAdminAuth ? "text-emerald-700" : "text-amber-700"}`}>
                {enableAdminAuth ? "Protected" : "Open"}
              </span>
            </div>

            <form onSubmit={handlePasswordSubmit} className="space-y-2.5 border-t border-neutral-100 pt-3">
              <div className="flex items-center space-x-1.5 text-[11px] font-bold uppercase tracking-wider text-neutral-500">
                <KeyRound className="w-3.5 h-3.5" />
                <span>Update admin password</span>
              </div>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                <div className="relative">
                  <input
                    type={showPassword ? "text" : "password"}
                    placeholder="New password"
                    value={newPassword}
                    onChange={(e) => setNewPassword(e.target.value)}
                    className="h-8 w-full rounded-lg border border-neutral-250 bg-white pl-3 pr-9 text-xs text-neutral-800 placeholder-neutral-400 outline-none transition-colors focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
                  />
                  <button
                    type="button"
                    onClick={() => setShowPassword(!showPassword)}
                    className="absolute inset-y-0 right-0 flex items-center pr-2.5 text-neutral-400 hover:text-neutral-700 cursor-pointer"
                    title={showPassword ? "Hide password" : "Show password"}
                  >
                    {showPassword ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
                  </button>
                </div>
                <input
                  type={showPassword ? "text" : "password"}
                  placeholder="Confirm new password"
                  value={confirmPassword}
                  onChange={(e) => setConfirmPassword(e.target.value)}
                  className="h-8 w-full rounded-lg border border-neutral-250 bg-white px-3 text-xs text-neutral-800 placeholder-neutral-400 outline-none transition-colors focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
                />
              </div>
              <button
                type="submit"
                disabled={loading || !newPassword}
                className="inline-flex h-8 w-full items-center justify-center space-x-1.5 rounded-lg bg-neutral-900 px-3.5 text-xs font-semibold text-white shadow-xs transition-all hover:bg-neutral-800 active:bg-neutral-950 disabled:opacity-40 cursor-pointer sm:w-auto"
              >
                <Save className="w-3.5 h-3.5" />
                <span>{loading ? "Saving..." : "Save Password"}</span>
              </button>
            </form>
          </SettingCard>

          {/* API Proxy Gate */}
          <SettingCard
            icon={<KeyRound className="h-4.5 w-4.5" />}
            title="API Proxy Gate"
            action={<Toggle checked={enableVirtualKey} onChange={onToggleVirtualKey} />}
          >
            <div className="flex items-center justify-between gap-3 rounded-xl border border-neutral-200 bg-neutral-50 px-3 py-2.5 text-xs">
              <span className="font-medium text-neutral-500">Proxy mode</span>
              <span className={`flex items-center space-x-1 font-bold ${enableVirtualKey ? "text-emerald-700" : "text-amber-700"}`}>
                {enableVirtualKey ? (
                  <>
                    <ShieldCheck className="w-3.5 h-3.5" />
                    <span>Strict</span>
                  </>
                ) : (
                  <>
                    <ShieldAlert className="w-3.5 h-3.5" />
                    <span>Open</span>
                  </>
                )}
              </span>
            </div>

            {enableVirtualKey && (
              <div className="space-y-2 border-t border-neutral-100 pt-3">
                <label className="block text-xs font-semibold text-neutral-800">IP allowlist</label>
                <textarea
                  value={allowedIpsText}
                  onChange={(e) => setAllowedIpsText(e.target.value)}
                  rows={3}
                  placeholder={"127.0.0.1\n10.0.0.0/8"}
                  className="w-full rounded-lg border border-neutral-250 bg-white px-3 py-2 text-xs font-mono text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
                />
                <button
                  type="button"
                  disabled={ipSaving}
                  onClick={handleSaveAllowedIps}
                  className="inline-flex h-8 w-full items-center justify-center space-x-1.5 rounded-lg bg-neutral-900 px-3.5 text-xs font-semibold text-white shadow-xs transition-all hover:bg-neutral-800 active:bg-neutral-950 disabled:opacity-40 cursor-pointer sm:w-auto"
                >
                  <Save className="w-3.5 h-3.5" />
                  <span>{ipSaving ? "Saving..." : "Save Allowlist"}</span>
                </button>
              </div>
            )}
          </SettingCard>
        </div>

        <div className="space-y-4">
          {/* Proxy Logging Detail */}
          <SettingCard
            icon={<Terminal className="h-4.5 w-4.5" />}
            title="Proxy Logging Detail"
          >
            <div className="flex flex-col gap-2 sm:flex-row sm:items-center sm:justify-between sm:gap-4">
              <div className="flex items-center gap-1.5">
                <span className="text-xs font-semibold text-neutral-800">Log detail</span>
                <InfoTip text={"Off — no logs\nBasic — summary only\nError — summary + details on non-2xx\nAll — full request/response details"} />
              </div>
              <div className="inline-flex w-fit items-center gap-0.5 rounded-xl border border-neutral-200 bg-neutral-100 p-0.5">
                {([
                  ["off", "Off"],
                  ["basic", "Basic"],
                  ["error", "Error"],
                  ["all", "All"]
                ] as const).map(([val, label]) => {
                  const selected = !logLoading && logDetail === val;
                  return (
                    <button
                      key={val}
                      type="button"
                      disabled={logActionLoading || logLoading}
                      onClick={() => handleChangeLogDetail(val)}
                      className={`h-7 rounded-lg px-2.5 text-[11px] font-semibold transition-colors cursor-pointer disabled:opacity-50 ${
                        selected ? "bg-neutral-900 text-white shadow-xs" : "text-neutral-600 hover:text-neutral-900"
                      }`}
                    >
                      {label}
                    </button>
                  );
                })}
              </div>
            </div>

            <div className="flex items-center justify-between gap-4 border-t border-neutral-100 pt-3">
              <span className="text-xs font-semibold text-neutral-800">Log Body</span>
              <Toggle
                checked={logLoading ? false : logBody}
                onChange={handleToggleLogBody}
                disabled={logActionLoading || logLoading || logDetail === "off" || logDetail === "basic"}
              />
            </div>
          </SettingCard>

          {/* Storage & Limits */}
          <SettingCard
            icon={<HardDrive className="h-4.5 w-4.5" />}
            title="Storage & Limits"
          >
            <div className="rounded-xl border border-neutral-200 bg-neutral-50 px-3 py-2.5">
              <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 text-xs">
                <span className="font-medium text-neutral-600">System log database usage</span>
                <span className="whitespace-nowrap font-mono text-neutral-800">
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
              <LimitRow title="System log size limit">
                <LimitSelect value={selectedMaxSize} options={MB_OPTIONS} disabled={limitsBusy} onApply={handleSaveLogSize} />
              </LimitRow>
              <LimitRow title="Max proxy request body">
                <LimitSelect value={maxRequestBodyMB} options={MB_OPTIONS} disabled={limitsBusy} onApply={handleSaveMaxRequestBodyMB} />
              </LimitRow>
              <LimitRow title="Request usage records">
                <LimitSelect value={maxRequestLogs} options={RECORD_OPTIONS} disabled={limitsBusy} onApply={handleSaveMaxRequestLogs} />
              </LimitRow>
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3 border-t border-neutral-100 pt-3">
              <span className="text-[11px] text-neutral-500">
                {requestLogCount !== null
                  ? `${requestLogCount.toLocaleString()} / ${maxRequestLogs.toLocaleString()} request records stored`
                  : logLoading ? "Loading…" : ""}
              </span>
              <div className="flex flex-wrap items-center gap-2">
                <button
                  type="button"
                  onClick={handleClearRequestLogs}
                  disabled={logActionLoading}
                  className="inline-flex h-8 items-center space-x-1.5 rounded-xl border border-red-200 bg-red-50 px-3 text-xs font-semibold text-red-600 transition-colors hover:bg-red-100 disabled:opacity-50 cursor-pointer"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                  <span>Clear Usage Logs</span>
                </button>
                <button
                  type="button"
                  onClick={handleClearLogs}
                  disabled={logActionLoading}
                  className="inline-flex h-8 items-center space-x-1.5 rounded-xl border border-red-200 bg-red-50 px-3 text-xs font-semibold text-red-600 transition-colors hover:bg-red-100 disabled:opacity-50 cursor-pointer"
                >
                  <Trash2 className="w-3.5 h-3.5" />
                  <span>Clear Disk Logs</span>
                </button>
              </div>
            </div>
          </SettingCard>
        </div>
      </div>
    </div>
  );
}
