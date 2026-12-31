import { useState, useEffect, useCallback, useRef, memo } from "react";
import { RequestLog, RequestLogStats, VirtualKey, Provider } from "../types";
import { RefreshCw, Filter, Activity, ArrowDownToLine, ArrowUpFromLine, Database, Cpu, FileSearch, Timer, Gauge } from "lucide-react";
import { apiFetch } from "../lib/api";

interface RequestLogsProps {
  virtualKeys: VirtualKey[];
  providers: Provider[];
  onViewLogs?: (requestId: string, hasDetail: boolean) => void;
}

function RequestLogs({ virtualKeys, providers, onViewLogs }: RequestLogsProps) {
  const [logs, setLogs] = useState<RequestLog[]>([]);
  const [stats, setStats] = useState<RequestLogStats | null>(null);
  const [loading, setLoading] = useState(false);
  const seqRef = useRef(0);
  const [keyFilter, setKeyFilter] = useState("");
  const [providerFilter, setProviderFilter] = useState("");
  const [modelFilter, setModelFilter] = useState("");
  const [statusFilter, setStatusFilter] = useState("");
  const [timeRange, setTimeRange] = useState("thismonth");
  const [page, setPage] = useState(1);
  const [modelOptions, setModelOptions] = useState<string[]>([]);
  const statsSigRef = useRef("");
  const forceStatsRef = useRef(false);
  const PAGE_SIZE = 20;

  const TIME_RANGES = [
    { id: "all", label: "All Time" },
    { id: "15m", label: "Last 15 minutes" },
    { id: "1h", label: "Last 1 hour" },
    { id: "6h", label: "Last 6 hours" },
    { id: "24h", label: "Last 24 hours" },
    { id: "7d", label: "Last 7 days" },
    { id: "1mo", label: "Last 1 month" },
    { id: "today", label: "Today" },
    { id: "thismonth", label: "This Month" }
  ];

  const buildQuery = useCallback((p: number) => {
    const params = new URLSearchParams();
    if (keyFilter.trim()) params.set("key", keyFilter.trim());
    if (providerFilter) params.set("provider", providerFilter);
    if (modelFilter.trim()) params.set("model", modelFilter.trim());
    if (statusFilter) params.set("status", statusFilter);
    if (timeRange !== "all") {
      const now = new Date();
      let from: Date | null = null;
      if (timeRange === "today") {
        from = new Date(now.getFullYear(), now.getMonth(), now.getDate());
      } else if (timeRange === "thismonth") {
        from = new Date(now.getFullYear(), now.getMonth(), 1);
      } else {
        const minutes: Record<string, number> = { "15m": 15, "1h": 60, "6h": 360, "24h": 1440, "7d": 10080, "1mo": 43200 };
        if (minutes[timeRange]) from = new Date(now.getTime() - minutes[timeRange] * 60000);
      }
      if (from) params.set("from", from.toISOString());
    }
    params.set("limit", String(PAGE_SIZE));
    if (p > 1) params.set("offset", String((p - 1) * PAGE_SIZE));
    return params.toString();
  }, [keyFilter, providerFilter, modelFilter, statusFilter, timeRange]);

  const filterSignature = useCallback(
    () => JSON.stringify([keyFilter, providerFilter, modelFilter, statusFilter, timeRange]),
    [keyFilter, providerFilter, modelFilter, statusFilter, timeRange]
  );

  const fetchLogs = useCallback(async (p: number, forceStats = false) => {
    const seq = ++seqRef.current;
    const q = buildQuery(p);
    const sig = filterSignature();
    const withStats = forceStats || sig !== statsSigRef.current;
    setLoading(true);
    try {
      const [logsRes, statsRes] = await Promise.all([
        apiFetch(`/api/request-logs?${q}`),
        withStats ? apiFetch(`/api/request-logs/stats?${q}`) : Promise.resolve(null),
      ]);
      const [logsData, statsData] = await Promise.all([
        logsRes.ok ? logsRes.json() : null,
        statsRes && statsRes.ok ? statsRes.json() : null,
      ]);
      // 忽略过期响应：快速切换分页/筛选时只采用最后一次请求的结果。
      if (seq !== seqRef.current) return;
      if (logsData) setLogs(logsData);
      if (statsData) {
        setStats(statsData);
        statsSigRef.current = sig;
      }
    } catch {
      // ignore polling errors
    } finally {
      if (seq === seqRef.current) setLoading(false);
    }
  }, [buildQuery, filterSignature]);

  const fetchModelOptions = useCallback(async () => {
    try {
      const res = await apiFetch("/api/request-logs/models");
      if (res.ok) {
        const data = await res.json();
        if (Array.isArray(data)) {
          setModelOptions(data.map(String));
          return;
        }
      }
    } catch {}
    const fallback = Array.from(
      new Set(providers.flatMap((p) => (p.models || []).map((m) => m.id)))
    ).sort();
    setModelOptions(fallback);
  }, [providers]);

  useEffect(() => {
    fetchModelOptions();
  }, [fetchModelOptions]);

  useEffect(() => {
    const force = forceStatsRef.current;
    forceStatsRef.current = false;
    fetchLogs(page, force);
  }, [timeRange, statusFilter, page]);

  const handleApplyFilter = async () => {
    if (page !== 1) {
      forceStatsRef.current = true;
      setPage(1);
      return;
    }
    await fetchLogs(1, true);
  };

  const handleRefresh = async () => {
    await Promise.all([fetchLogs(page, true), fetchModelOptions()]);
  };

  const fmtNum = (n: number) => (n || 0).toLocaleString();
  const fmtCompact = (n: number) => {
    const v = n || 0;
    const units = ["", "K", "M", "G"];
    let scaled = v;
    let i = 0;
    while (scaled >= 1000 && i < units.length - 1) {
      scaled /= 1000;
      i++;
    }
    if (i === 0) return String(Math.round(scaled));
    // 四舍五入后进位到 1000 时再升一级，避免出现 "1000.0K"
    if (Number(scaled.toFixed(1)) >= 1000 && i < units.length - 1) {
      scaled /= 1000;
      i++;
    }
    return scaled.toFixed(1) + units[i];
  };
  const fmtTime = (ts: string) =>
    new Date(ts).toLocaleString([], { year: "2-digit", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit" });
  // 自动按 ms / s / min 换算并保留一位小数；zeroAsDash 用于“无数据”场景（如 TTFT）
  const fmtDuration = (ms: number, zeroAsDash = false) => {
    const v = ms || 0;
    if (v <= 0) return zeroAsDash ? "—" : "0ms";
    if (v < 1000) {
      const r = Math.round(v);
      return r < 1000 ? `${r}ms` : "1.0s";
    }
    if (v < 60000) {
      const s = v / 1000;
      if (Number(s.toFixed(1)) >= 60) return `${(v / 60000).toFixed(1)}min`;
      return `${s.toFixed(1)}s`;
    }
    return `${(v / 60000).toFixed(1)}min`;
  };
  const fmtSpeed = (tps?: number) => {
    const v = tps || 0;
    return v > 0 ? String(Math.round(v)) : "—";
  };

  return (
    <div className="space-y-4">
      {/* Filter / control bar */}
      <div className="bg-white border border-neutral-200 rounded-2xl shadow-sm p-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center space-x-2">
            <div className="p-2 rounded-xl bg-blue-50 text-blue-600">
              <Activity className="w-4 h-4" />
            </div>
            <h4 className="text-xs font-bold uppercase tracking-wider text-neutral-600">Request Filters</h4>
          </div>
          <div className="flex items-center space-x-2">
            <button
              onClick={handleApplyFilter}
              title="Apply filters & refresh"
              className="px-2.5 py-1 rounded-lg text-[10px] uppercase font-bold tracking-wider bg-neutral-900 text-white hover:bg-neutral-800 transition-colors cursor-pointer"
            >
              {loading ? "..." : "Apply"}
            </button>
            <button
              onClick={handleRefresh}
              title="Refresh request logs"
              className="p-1.5 hover:bg-neutral-100 rounded-lg text-neutral-500 hover:text-neutral-800 transition-colors cursor-pointer"
            >
              <RefreshCw className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>

        <div className="mt-3 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-5 gap-3">
          <div className="space-y-1">
            <label className="text-[10px] font-bold uppercase tracking-wider text-neutral-400">Key</label>
            <select
              value={keyFilter}
              onChange={(e) => setKeyFilter(e.target.value)}
              className="select w-full bg-white border border-neutral-200 rounded-lg px-3 py-1.5 text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400 cursor-pointer"
            >
              <option value="">All Keys</option>
              {virtualKeys.map((k) => (
                <option key={k.key} value={k.name}>{k.name}</option>
              ))}
            </select>
          </div>
          <div className="space-y-1">
            <label className="text-[10px] font-bold uppercase tracking-wider text-neutral-400">Model</label>
            <select
              value={modelFilter}
              onChange={(e) => setModelFilter(e.target.value)}
              className="select w-full bg-white border border-neutral-200 rounded-lg px-3 py-1.5 text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400 cursor-pointer"
            >
              <option value="">All Models</option>
              {modelOptions.map((m) => (
                <option key={m} value={m}>{m}</option>
              ))}
            </select>
          </div>
          <div className="space-y-1">
            <label className="text-[10px] font-bold uppercase tracking-wider text-neutral-400">Provider</label>
            <select
              value={providerFilter}
              onChange={(e) => setProviderFilter(e.target.value)}
              className="select w-full bg-white border border-neutral-200 rounded-lg px-3 py-1.5 text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400 cursor-pointer"
            >
              <option value="">All Providers</option>
              {providers.map((p) => (
                <option key={p.id} value={p.name}>{p.name}</option>
              ))}
            </select>
          </div>
          <div className="space-y-1">
            <label className="text-[10px] font-bold uppercase tracking-wider text-neutral-400">Time Range</label>
            <select
              value={timeRange}
              onChange={(e) => { setTimeRange(e.target.value); setPage(1); }}
              className="select w-full bg-white border border-neutral-200 rounded-lg px-3 py-1.5 text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400"
            >
              {TIME_RANGES.map((r) => (
                <option key={r.id} value={r.id}>{r.label}</option>
              ))}
            </select>
          </div>
          <div className="space-y-1">
            <label className="text-[10px] font-bold uppercase tracking-wider text-neutral-400">Status</label>
            <select
              value={statusFilter}
              onChange={(e) => { setStatusFilter(e.target.value); setPage(1); }}
              className="select w-full bg-white border border-neutral-200 rounded-lg px-3 py-1.5 text-xs text-neutral-800 outline-none focus:border-neutral-400 focus:ring-1 focus:ring-neutral-400 cursor-pointer"
            >
              <option value="">All</option>
              <option value="2xx">2xx</option>
              <option value="4xx">4xx</option>
              <option value="5xx">5xx</option>
            </select>
          </div>
        </div>
      </div>

      {/* Stats summary */}
      <div className="grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-3">
        {[
          { label: "Requests", value: fmtCompact(stats?.count || 0), icon: <Activity className="w-4 h-4" />, color: "text-neutral-700 bg-neutral-100" },
          { label: "Read", value: fmtCompact(stats?.promptTokens || 0), icon: <ArrowDownToLine className="w-4 h-4" />, color: "text-blue-700 bg-blue-50" },
          { label: "Cached", value: fmtCompact(stats?.cachedTokens || 0), icon: <Database className="w-4 h-4" />, color: "text-violet-700 bg-violet-50" },
          { label: "Write", value: fmtCompact(stats?.completionTokens || 0), icon: <ArrowUpFromLine className="w-4 h-4" />, color: "text-emerald-700 bg-emerald-50" },
          { label: "Total", value: fmtCompact(stats?.totalTokens || 0), icon: <Cpu className="w-4 h-4" />, color: "text-amber-700 bg-amber-50" },
          { label: "Avg TTFT", value: fmtDuration(stats?.avgFirstTokenMs || 0, true), icon: <Timer className="w-4 h-4" />, color: "text-sky-700 bg-sky-50" },
          { label: "Avg Speed", value: fmtSpeed(stats?.avgTokensPerSec), icon: <Gauge className="w-4 h-4" />, color: "text-rose-700 bg-rose-50" }
        ].map((s) => (
          <div key={s.label} className="bg-white border border-neutral-200 rounded-2xl shadow-sm p-4">
            <div className="flex items-center space-x-2">
              <span className={`p-2 rounded-lg ${s.color}`}>{s.icon}</span>
              <span className="text-[10px] font-bold uppercase tracking-wider text-neutral-400">{s.label}</span>
            </div>
            <p className="mt-2 text-lg font-bold text-neutral-800 font-mono">{s.value}</p>
          </div>
        ))}
      </div>

      {/* Log table */}
      <div className="bg-white border border-neutral-200 rounded-2xl shadow-sm overflow-hidden">
        <div className="bg-neutral-50 px-5 py-3 border-b border-neutral-200 flex items-center space-x-2">
          <Filter className="w-3.5 h-3.5 text-neutral-400" />
          <span className="text-xs font-bold uppercase tracking-wider text-neutral-600">Request Usage Logs</span>
          <span className="text-[10px] text-neutral-400">({stats?.count || 0} total · page {page} of {Math.max(1, Math.ceil((stats?.count || 0) / PAGE_SIZE))})</span>
        </div>
        {logs.length === 0 ? (
          <div className="p-10 text-center text-neutral-400 text-xs">
            No request logs match the current filters. API calls routed through <code className="font-mono bg-neutral-100 px-1 py-0.5 rounded">/v1/*</code> will appear here.
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left border-collapse min-w-[1120px]">
              <thead>
                <tr className="border-b border-neutral-150 text-[10px] uppercase font-bold tracking-wider text-neutral-400">
                  <th className="py-3 pl-5 pr-3">Time</th>
                  <th className="py-3 px-3">Key</th>
                  <th className="py-3 px-3">Model</th>
                  <th className="py-3 px-3">Upstream Model</th>
                  <th className="py-3 px-3">Provider</th>
                  <th className="py-3 px-3">Request ID</th>
                  <th className="py-3 px-3 text-right">Read</th>
                  <th className="py-3 px-3 text-right">Cached</th>
                  <th className="py-3 px-3 text-right">Write</th>
                  <th className="py-3 px-3 text-right">Total</th>
                  <th className="py-3 px-3 text-center">Status</th>
                  <th className="py-3 px-3 text-right">Duration</th>
                  <th className="py-3 px-3 text-right" title="Time to first content token (streaming requests)">TTFT</th>
                  <th className="py-3 px-3 text-right" title="Output tokens per second (streaming requests)">Speed <span className="normal-case font-normal text-neutral-400">tok/s</span></th>
                  <th className="py-3 pl-3 pr-5 text-center">Logs</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-neutral-100 text-xs text-neutral-700">
                {logs.map((log) => (
                  <tr key={log.id} className="hover:bg-neutral-50/50 transition-colors align-top">
                    <td className="py-2.5 pl-5 pr-3 font-mono text-[10px] text-neutral-500 whitespace-nowrap">{fmtTime(log.timestamp)}</td>
                    <td className="py-2.5 px-3">
                      <span className="inline-flex items-center space-x-1">
                        <span className="font-semibold text-neutral-800">{log.keyName || <span className="text-neutral-400 font-normal">—</span>}</span>
                        {log.keyId && (
                          <span className="font-mono text-[9px] text-neutral-400" title="Masked API key">{log.keyId}</span>
                        )}
                      </span>
                    </td>
                    <td className="py-2.5 px-3 font-mono text-[11px] text-blue-700 whitespace-nowrap">{log.model || "—"}</td>
                    <td className="py-2.5 px-3 font-mono text-[11px] text-neutral-500 whitespace-nowrap" title="Model actually returned by upstream">
                      {log.upstreamModel && log.upstreamModel !== log.model ? log.upstreamModel : "—"}
                    </td>
                    <td className="py-2.5 px-3 text-neutral-600 whitespace-nowrap">{log.provider || "—"}</td>
                    <td className="py-2.5 px-3 whitespace-nowrap">
                      {log.requestId ? (
                        <span
                          className="font-mono text-[10px] text-neutral-500 hover:text-blue-600 transition-colors cursor-pointer"
                          title={`Request ID: ${log.requestId} — retries and provider fallbacks of the same client request share this ID`}
                          onClick={() => onViewLogs?.(log.requestId!, !!log.hasDetail)}
                        >
                          #{log.requestId.slice(0, 8)}
                        </span>
                      ) : (
                        <span className="text-neutral-300 text-[10px]">—</span>
                      )}
                    </td>
                    <td className="py-2.5 px-3 text-right font-mono text-neutral-700" title={fmtNum(log.promptTokens)}>{fmtCompact(log.promptTokens)}</td>
                    <td className="py-2.5 px-3 text-right font-mono text-violet-600" title={fmtNum(log.cachedTokens)}>{fmtCompact(log.cachedTokens)}</td>
                    <td className="py-2.5 px-3 text-right font-mono text-emerald-700" title={fmtNum(log.completionTokens)}>{fmtCompact(log.completionTokens)}</td>
                    <td className="py-2.5 px-3 text-right font-mono font-bold text-neutral-800" title={fmtNum(log.totalTokens)}>{fmtCompact(log.totalTokens)}</td>
                    <td className="py-2.5 px-3 text-center">
                      <span className={`px-1.5 py-0.5 rounded-full text-[9px] font-bold ${log.status >= 200 && log.status < 300 ? "bg-emerald-100 text-emerald-700" : log.status >= 400 ? "bg-rose-100 text-rose-700" : "bg-amber-100 text-amber-700"}`}>
                        {log.status || "ERR"}
                      </span>
                      {log.stream && <span className="ml-1 text-[9px] text-neutral-400">stream</span>}
                    </td>
                    <td className="py-2.5 px-3 text-right font-mono text-neutral-500 whitespace-nowrap" title={`${fmtNum(log.durationMs)} ms`}>{fmtDuration(log.durationMs)}</td>
                    <td className="py-2.5 px-3 text-right font-mono text-sky-700 whitespace-nowrap" title={log.firstTokenMs ? `${fmtNum(log.firstTokenMs)} ms` : undefined}>{fmtDuration(log.firstTokenMs || 0, true)}</td>
                    <td className="py-2.5 px-3 text-right font-mono text-rose-600 whitespace-nowrap">{fmtSpeed(log.tokensPerSec)}</td>
                    <td className="py-2.5 pl-3 pr-5 text-center whitespace-nowrap">
                      {log.requestId && onViewLogs && log.hasDetail ? (
                        <button
                          onClick={() => onViewLogs(log.requestId!, !!log.hasDetail)}
                          title="View related system logs for this request"
                          className="inline-flex items-center space-x-1 px-2 py-1 rounded-lg text-[10px] font-bold bg-neutral-900 text-white hover:bg-neutral-800 transition-colors cursor-pointer"
                        >
                          <FileSearch className="w-3 h-3" />
                          <span>Detail</span>
                        </button>
                      ) : (
                        <span className="text-neutral-300 text-[10px]">—</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {Math.ceil((stats?.count || 0) / PAGE_SIZE) > 1 && (
          <div className="px-5 py-3 border-t border-neutral-200 flex items-center justify-between">
            <span className="text-[10px] text-neutral-400">
              Showing {(page - 1) * PAGE_SIZE + 1}–{Math.min(page * PAGE_SIZE, stats?.count || 0)} of {stats?.count || 0}
            </span>
            <div className="flex items-center space-x-1">
              <button
                onClick={() => setPage((p) => Math.max(1, p - 1))}
                disabled={page <= 1}
                className="px-2.5 py-1 rounded-lg text-[10px] font-bold uppercase tracking-wider bg-neutral-900 text-white hover:bg-neutral-800 disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
              >
                Prev
              </button>
              {Array.from({ length: Math.ceil((stats?.count || 0) / PAGE_SIZE) }, (_, i) => i + 1)
                .filter((p) => p === 1 || p === Math.ceil((stats?.count || 0) / PAGE_SIZE) || Math.abs(p - page) <= 1)
                .reduce<number[]>((acc, p) => {
                  if (acc.length && p - acc[acc.length - 1] > 1) acc.push(NaN);
                  acc.push(p);
                  return acc;
                }, [])
                .map((p, i) =>
                  Number.isNaN(p) ? (
                    <span key={`ellipsis-${i}`} className="px-1 text-[10px] text-neutral-400">…</span>
                  ) : (
                    <button
                      key={p}
                      onClick={() => setPage(p)}
                      className={`w-6 h-6 rounded-lg text-[10px] font-bold transition-colors cursor-pointer ${p === page ? "bg-neutral-900 text-white" : "text-neutral-500 hover:bg-neutral-100"}`}
                    >
                      {p}
                    </button>
                  )
                )}
              <button
                onClick={() => setPage((p) => p + 1)}
                disabled={page >= Math.ceil((stats?.count || 0) / PAGE_SIZE)}
                className="px-2.5 py-1 rounded-lg text-[10px] font-bold uppercase tracking-wider bg-neutral-900 text-white hover:bg-neutral-800 disabled:opacity-40 disabled:cursor-not-allowed transition-colors cursor-pointer"
              >
                Next
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

// 父组件每 2.5s 轮询系统日志会重渲染；这里避免 Usage 表格跟着重绘。
export default memo(RequestLogs);
