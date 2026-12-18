import React, { useEffect, useState } from "react";
import { Model, Provider, HelloTestEntry } from "../types";
import { Layers, Plus, Trash2, Edit2, Play, CheckCircle2, Shield, Eye, EyeOff, Globe, RefreshCw, Search, Check, X, Sparkles, Zap } from "lucide-react";
import { apiFetch } from "../lib/api";

interface ProviderCardProps {
  providers: Provider[];
  onEnable: (id: string) => void;
  onCreate: (provider: Omit<Provider, "enabled">) => void;
  onUpdate: (id: string, provider: Partial<Provider>) => void;
  onDelete: (id: string) => void;
}

// Token limits are shown in compact form (128k, 12.5k, 1m). This is display
// only — the stored value is always the exact token count.
const formatTokenLimit = (n: number): string => {
  if (!n || n <= 0) return "";
  const compact = (v: number) => String(Number(v.toFixed(2)));
  if (n >= 1000000) return compact(n / 1000000) + "m";
  if (n >= 1000) return compact(n / 1000) + "k";
  return String(n);
};

const parseTokenLimit = (raw: string): number => {
  const s = raw.trim().toLowerCase().replace(/[,_\s]/g, "");
  if (!s) return 0;
  const m = /^(\d+(?:\.\d+)?)([km])?$/.exec(s);
  if (!m) return -1; // invalid input: keep the user's text as-is
  const v = Number(m[1]) * (m[2] === "m" ? 1000000 : m[2] === "k" ? 1000 : 1);
  return Number.isFinite(v) ? Math.round(v) : -1;
};

const PRESETS = [
  {
    id: "gemini",
    name: "Google Gemini",
    baseUrl: "https://generativelanguage.googleapis.com/v1beta/openai",
    models: ["gemini-2.5-flash", "gemini-2.5-pro", "gemini-1.5-flash"]
  },
  {
    id: "openai",
    name: "OpenAI",
    baseUrl: "https://api.openai.com",
    models: ["gpt-4o", "gpt-4o-mini", "o1-mini"]
  },
  {
    id: "deepseek",
    name: "DeepSeek",
    baseUrl: "https://api.deepseek.com",
    models: ["deepseek-chat", "deepseek-reasoner"]
  },
  {
    id: "anthropic",
    name: "Anthropic (via Proxy)",
    baseUrl: "https://api.anthropic.com",
    models: ["claude-3-5-sonnet-latest", "claude-3-5-haiku-latest"]
  }
];

const slugifyProviderId = (name: string) =>
  name
    .trim()
    .toLowerCase()
    .replace(/[^\p{L}\p{N}]+/gu, "-")
    .replace(/^-+|-+$/g, "");

// generateProviderId derives a unique provider id from the display name,
// appending -2, -3, ... when the slug is already taken.
const generateProviderId = (name: string, existingIds: string[], excludeId?: string | null) => {
  const base = slugifyProviderId(name) || "provider";
  const taken = new Set(existingIds.filter((id) => id && id !== excludeId));
  if (!taken.has(base)) return base;
  let n = 2;
  while (taken.has(`${base}-${n}`)) n++;
  return `${base}-${n}`;
};

export default function ProviderCard({
  providers,
  onEnable,
  onCreate,
  onUpdate,
  onDelete
}: ProviderCardProps) {
  const [isEditing, setIsEditing] = useState<string | null>(null); // id of editing, or 'new'
  const [formData, setFormData] = useState({
    id: "",
    name: "",
    baseUrl: "",
    apiKey: "",
    modelsString: "",
      concurrency: 0,
      chatEndpoint: "",
      responsesEndpoint: "",
        messagesEndpoint: "",
      defaultModel: "",
      protocol: "",
      modelContextLengths: {} as Record<string, number>,
      modelMaxOutputs: {} as Record<string, number>
  });
  const [showApiKeyId, setShowApiKeyId] = useState<string | null>(null);
  const [showApiKeyForm, setShowApiKeyForm] = useState(false);
  // For new providers: once the user edits the ID manually, stop regenerating
  // it from the display name. Display Name is the single source of truth.
  const [idTouched, setIdTouched] = useState(false);

  // New states for API model fetching and keyword filtering
  const [isFetchingModels, setIsFetchingModels] = useState(false);
  const [isLookingUpContext, setIsLookingUpContext] = useState(false);
  const [isTestingHello, setIsTestingHello] = useState(false);
  const [helloResults, setHelloResults] = useState<HelloTestEntry[] | null>(null);
  const [helloError, setHelloError] = useState<string | null>(null);
  const [fetchError, setFetchError] = useState<string | null>(null);
  const [lookupNote, setLookupNote] = useState<string | null>(null);
  const [modelKeyword, setModelKeyword] = useState("");
  const [availableRemoteModels, setAvailableRemoteModels] = useState<string[]>([]);
  const [cardSearchKeywords, setCardSearchKeywords] = useState<Record<string, string>>({});
  // Raw text while a limit input is being edited, so "1." / "k" don't get
  // rewritten mid-typing. Keys are "ctx:<model>" / "out:<model>".
  const [limitDrafts, setLimitDrafts] = useState<Record<string, string>>({});
  const [syncingCardId, setSyncingCardId] = useState<string | null>(null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);

  const resetModalState = () => {
    setIsFetchingModels(false);
    setIsLookingUpContext(false);
    setIsTestingHello(false);
    setHelloResults(null);
    setHelloError(null);
    setFetchError(null);
    setLookupNote(null);
    setModelKeyword("");
    setAvailableRemoteModels([]);
    setLimitDrafts({});
    setIdTouched(false);
  };

  const providerIds = providers.map((p) => p.id);

  const applyPreset = (preset: typeof PRESETS[0]) => {
    resetModalState();
    setFormData({
      id: generateProviderId(preset.name, providerIds),
      name: preset.name,
      baseUrl: preset.baseUrl,
      apiKey: "",
        modelsString: preset.models.join(", "),
        concurrency: 0,
        chatEndpoint: "",
        responsesEndpoint: "",
        messagesEndpoint: "",
        defaultModel: "",
        protocol: "",
        modelContextLengths: {},
        modelMaxOutputs: {}
    });
  };

  const handleEditClick = (p: Provider) => {
    resetModalState();
    setFormData({
      id: p.id || "",
      name: p.name || "",
      baseUrl: p.baseUrl || "",
      apiKey: p.apiKey || "",
      modelsString: (p.models || []).map((m) => m.id).join(", "),
      concurrency: p.concurrency || 0,
        chatEndpoint: p.chatEndpoint || "",
        responsesEndpoint: p.responsesEndpoint || "",
        messagesEndpoint: p.messagesEndpoint || "",
      defaultModel: p.defaultModel || "",
      protocol: p.protocol || "",
      modelContextLengths: Object.fromEntries(
        (p.models || [])
          .filter((m) => (m.contextLength || 0) > 0)
          .map((m) => [m.id, m.contextLength as number])
      ),
      modelMaxOutputs: Object.fromEntries(
        (p.models || [])
          .filter((m) => (m.maxOutputTokens || 0) > 0)
          .map((m) => [m.id, m.maxOutputTokens as number])
      )
    });
    setIsEditing(p.id);
  };

  const handleCreateClick = () => {
    resetModalState();
    setFormData({
      id: "",
      name: "",
      baseUrl: "",
      apiKey: "",
        modelsString: "",
        concurrency: 0,
        chatEndpoint: "",
        responsesEndpoint: "",
        messagesEndpoint: "",
        defaultModel: "",
        protocol: "",
        modelContextLengths: {},
        modelMaxOutputs: {}
    });
    setIsEditing("new");
  };

  const handleFetchRemoteModels = async () => {
    if (!formData.baseUrl) {
      setFetchError("Please enter a Base URL first.");
      return;
    }
    setIsFetchingModels(true);
    setFetchError(null);
    try {
      const res = await apiFetch("/api/providers/fetch-remote-models", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: formData.id || (isEditing !== "new" && isEditing ? isEditing : ""),
          baseUrl: formData.baseUrl,
          apiKey: formData.apiKey
        })
      });
      const data = await res.json();
      if (!res.ok || data.error) {
        throw new Error(data.error || "Failed to fetch models");
      }
      const fetched = (data.models || []) as Model[];
      if (fetched.length > 0) {
        setAvailableRemoteModels(fetched.map((m) => m.id));
        const currentList = (formData.modelsString || "")
          .split(",")
          .map(m => (m || "").trim())
          .filter(Boolean);
        const merged = Array.from(new Set([...currentList, ...fetched.map((m) => m.id)]));
        const incomingCtx: Record<string, number> = {};
        const incomingOut: Record<string, number> = {};
        for (const m of fetched) {
          if ((m.contextLength || 0) > 0) incomingCtx[m.id] = m.contextLength as number;
          if ((m.maxOutputTokens || 0) > 0) incomingOut[m.id] = m.maxOutputTokens as number;
        }
        setFormData(prev => ({
          ...prev,
          modelsString: merged.join(", "),
          modelContextLengths: { ...(prev.modelContextLengths || {}), ...incomingCtx },
          modelMaxOutputs: { ...(prev.modelMaxOutputs || {}), ...incomingOut }
        }));
      } else {
        setFetchError("No models returned from provider endpoint.");
      }
    } catch (err: any) {
      setFetchError(err.message || "Failed to fetch models from API");
    } finally {
      setIsFetchingModels(false);
    }
  };

  const handleAutoLookupContext = async () => {
    const models = currentSelectedModels;
    if (models.length === 0) {
      setFetchError("Add at least one model before looking up context lengths.");
      return;
    }
    setIsLookingUpContext(true);
    setFetchError(null);
    setLookupNote(null);
    try {
      const llmModel = (formData.defaultModel || models[0] || "").trim();
      const llm = (formData.baseUrl && formData.apiKey && llmModel)
        ? { baseUrl: formData.baseUrl, apiKey: formData.apiKey, model: llmModel }
        : undefined;
      const res = await apiFetch("/api/models/lookup-context", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ models, useLLM: true, llm })
      });
      const data = await res.json();
      if (!res.ok || data.error) {
        throw new Error(data.error || "Failed to look up context lengths");
      }
      const incoming = (data.contextLengths || {}) as Record<string, number>;
      const fallbacks = (data.fallbacks || []) as string[];
      if (Object.keys(incoming).length === 0) {
        setLookupNote("No context data available; defaults applied where possible.");
        return;
      }
      setFormData(prev => ({
        ...prev,
        modelContextLengths: { ...(prev.modelContextLengths || {}), ...incoming },
        modelMaxOutputs: { ...(prev.modelMaxOutputs || {}), ...((data.maxOutputs || {}) as Record<string, number>) }
      }));
      const notes: string[] = [];
      if (fallbacks.length > 0) {
        notes.push(`Default limits applied to: ${fallbacks.join(", ")}`);
      }
      if (data.llmError) {
        notes.push(`LLM lookup unavailable, defaults used instead.`);
      }
      if (notes.length > 0) {
        setLookupNote(notes.join(" | "));
      }
    } catch (err: any) {
      setLookupNote(`Lookup failed (${err.message || "unknown error"}); no values were changed.`);
    } finally {
      setIsLookingUpContext(false);
    }
  };

  // Send a minimal "hello" chat request to every selected model. Results are
  // shown as green/red status icons on the Selected Models rows; the form and
  // the selection are never changed automatically.
  const handleTestHello = async () => {
    const models = currentSelectedModels;
    if (models.length === 0) {
      setHelloError("Select at least one model before testing.");
      setHelloResults(null);
      return;
    }
    if (!formData.baseUrl.trim()) {
      setHelloError("Please enter a Base URL first.");
      setHelloResults(null);
      return;
    }
    setIsTestingHello(true);
    setHelloError(null);
    setHelloResults(null);
    try {
      const res = await apiFetch("/api/models/test-chat", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          models,
          providerId: formData.id || (isEditing !== "new" && isEditing ? isEditing : ""),
          baseUrl: formData.baseUrl.trim(),
          apiKey: formData.apiKey,
          chatEndpoint: formData.chatEndpoint,
          responsesEndpoint: formData.responsesEndpoint,
          messagesEndpoint: formData.messagesEndpoint,
          protocol: formData.protocol
        })
      });
      const data = await res.json();
      if (!res.ok || data.error) {
        throw new Error(data.error || "Failed to test models");
      }
      setHelloResults(data as HelloTestEntry[]);
    } catch (err: any) {
      setHelloError(`Test failed (${err.message || "unknown error"}).`);
    } finally {
      setIsTestingHello(false);
    }
  };

  // Numeric stores stay in real tokens; drafts hold the raw "128k"/"1m" text
  // while the user types. On blur, the draft is dropped and the stored value
  // is re-rendered in compact form.
  const updateLimit = (
    field: "modelContextLengths" | "modelMaxOutputs",
    model: string,
    raw: string
  ) => {
    const key = `${field === "modelContextLengths" ? "ctx" : "out"}:${model}`;
    setLimitDrafts(prev => {
      const next = { ...prev };
      if (raw === "") delete next[key];
      else next[key] = raw;
      return next;
    });
    const value = parseTokenLimit(raw);
    if (value < 0) return; // incomplete/invalid text: keep draft, don't touch store
    setFormData(prev => {
      const next = { ...(prev[field] || {}) };
      if (value > 0) next[model] = value;
      else delete next[model];
      return { ...prev, [field]: next };
    });
  };

  const clearLimitDraft = (key: string) => {
    setLimitDrafts(prev => {
      if (!(key in prev)) return prev;
      const next = { ...prev };
      delete next[key];
      return next;
    });
  };

  const handleQuickSyncCard = async (p: Provider) => {
    setSyncingCardId(p.id);
    try {
      const res = await apiFetch("/api/providers/fetch-remote-models", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          id: p.id,
          baseUrl: p.baseUrl,
          apiKey: p.apiKey
        })
      });
      const data = await res.json();
      const fetched = (data.models || []) as Model[];
      if (res.ok && fetched.length > 0) {
        onUpdate(p.id, { models: fetched });
      } else {
        alert(data.error || "No models returned from provider endpoint.");
      }
    } catch (err: any) {
      alert(err.message || "Failed to sync models");
    } finally {
      setSyncingCardId(null);
    }
  };

  const currentSelectedModels = (formData.modelsString || "")
    .split(",")
    .map(m => (m || "").trim())
    .filter(Boolean);

  const allKnownModels = Array.from(new Set([...currentSelectedModels, ...availableRemoteModels])).sort();

  const filteredModels = allKnownModels.filter(m =>
    m.toLowerCase().includes(modelKeyword.toLowerCase())
  );
  const helloByModel = new Map<string, HelloTestEntry>((helloResults || []).map((r) => [r.model, r]));
  // Drop editing drafts for models that were removed from the selection.
  useEffect(() => {
    setLimitDrafts(prev => {
      const keys = Object.keys(prev).filter(k => currentSelectedModels.includes(k.slice(k.indexOf(":") + 1)));
      if (keys.length === Object.keys(prev).length) return prev;
      return Object.fromEntries(keys.map(k => [k, prev[k]]));
    });
  }, [formData.modelsString]);
  const pendingModel = modelKeyword.trim();
  const canAddPending = pendingModel !== "" && !allKnownModels.includes(pendingModel);

  // Enter in the picker: exact known id wins, a single partial match is
  // accepted as-is, otherwise the typed value is added as a custom model id.
  const submitKeyword = () => {
    const q = modelKeyword.trim();
    if (!q) return;
    const exact = allKnownModels.find((m) => m.toLowerCase() === q.toLowerCase());
    if (exact) {
      addModels(exact);
      return;
    }
    if (filteredModels.length === 1) {
      addModels(filteredModels[0]);
      return;
    }
    addModels(q);
  };

  // All model-list mutations go through one functional updater so the selected
  // list and its limits always stay in sync, regardless of render timing.
  const updateModels = (fn: (ids: string[]) => string[]) => {
    setFormData((prev) => {
      const current = (prev.modelsString || "")
        .split(",")
        .map((m) => m.trim())
        .filter(Boolean);
      const next = Array.from(new Set(fn(current)));

      const ctx = { ...(prev.modelContextLengths || {}) };
      const out = { ...(prev.modelMaxOutputs || {}) };
      for (const id of Object.keys(ctx)) {
        if (!next.includes(id)) delete ctx[id];
      }
      for (const id of Object.keys(out)) {
        if (!next.includes(id)) delete out[id];
      }

      return {
        ...prev,
        modelsString: next.join(", "),
        defaultModel: next.includes(prev.defaultModel) ? prev.defaultModel : "",
        modelContextLengths: ctx,
        modelMaxOutputs: out
      };
    });
  };

  const addModels = (raw: string) => {
    const incoming = (raw || "")
      .split(",")
      .map((m) => m.trim())
      .filter(Boolean);
    if (incoming.length === 0) return;
    updateModels((ids) => [...ids, ...incoming]);
    setModelKeyword("");
  };

  const removeModel = (model: string) => {
    updateModels((ids) => ids.filter((m) => m !== model));
  };

  const toggleModelSelection = (model: string) => {
    updateModels((ids) => (ids.includes(model) ? ids.filter((m) => m !== model) : [...ids, model]));
  };

  const selectAllFiltered = () => {
    updateModels((ids) => [...ids, ...filteredModels]);
  };

  const deselectAllFiltered = () => {
    updateModels((ids) => ids.filter((id) => !filteredModels.includes(id)));
  };

  const clearAllModels = () => {
    updateModels(() => []);
  };

  const handleSave = (e: React.FormEvent) => {
    e.preventDefault();
    const models = (formData.modelsString || "")
      .split(",")
      .map((m) => (m || "").trim())
      .filter((m) => m !== "");

    const dm = (formData.defaultModel || "").trim();
    const defaultModel = (dm && models.includes(dm)) ? dm : undefined;
    const modelEntries: Model[] = models.map((id) => {
      const ctx = formData.modelContextLengths?.[id];
      const out = formData.modelMaxOutputs?.[id];
      return {
        id,
        ...(ctx && ctx > 0 ? { contextLength: ctx } : {}),
        ...(out && out > 0 ? { maxOutputTokens: out } : {})
      };
    });

    const submissionData = {
      id: (formData.id || "").toLowerCase().trim(),
      name: (formData.name || "").trim(),
      baseUrl: (formData.baseUrl || "").trim(),
      apiKey: (formData.apiKey || "").trim(),
      models: modelEntries,
      concurrency: formData.concurrency || 0,
      chatEndpoint: (formData.chatEndpoint || "").trim() || undefined,
      responsesEndpoint: (formData.responsesEndpoint || "").trim() || undefined,
      messagesEndpoint: (formData.messagesEndpoint || "").trim() || undefined,
      defaultModel,
      protocol: formData.protocol || undefined
    };

    if (isEditing === "new") {
      onCreate(submissionData);
    } else if (isEditing) {
      onUpdate(isEditing, submissionData);
    }
    setIsEditing(null);
    resetModalState();
  };

  const renderEditModal = () => {
    if (!isEditing) return null;
    return (
      <div className="fixed inset-0 z-50 flex items-center justify-center p-4 bg-neutral-900/20 backdrop-blur-sm animate-fade-in">
        <div className="bg-white rounded-2xl shadow-xl max-w-2xl w-full max-h-[90vh] flex flex-col overflow-hidden border border-neutral-200">
          <div className="flex justify-between items-center px-6 py-4 bg-neutral-50 border-b border-neutral-200 text-neutral-800 shrink-0">
            <div className="flex items-center space-x-2.5">
              <Layers className="w-5 h-5 text-neutral-700" />
              <h4 className="font-display font-semibold text-base">
                {isEditing === "new" ? "New Provider" : `Edit ${formData.name}`}
              </h4>
            </div>
            <button
              type="button"
              onClick={() => { setIsEditing(null); resetModalState(); }}
              className="text-neutral-400 hover:text-neutral-700 transition-colors p-1 rounded-lg hover:bg-neutral-100 cursor-pointer"
              title="Close modal"
            >
              <X className="w-5 h-5" />
            </button>
          </div>

          <form onSubmit={handleSave} className="p-6 overflow-y-auto space-y-5 flex-1 bg-white">
            {/* Preset Buttons */}
            {isEditing === "new" && (
              <div className="space-y-2 bg-white p-4 rounded-xl border border-neutral-200/80 shadow-2xs">
                <label className="text-[11px] font-bold uppercase tracking-wider text-neutral-500 block">Quick Presets (Auto-fill configuration)</label>
                <div className="flex flex-wrap gap-2">
                  {PRESETS.map((preset) => (
                    <button
                      key={preset.id}
                      type="button"
                      onClick={() => applyPreset(preset)}
                      className="px-3 py-1.5 bg-neutral-50 hover:bg-emerald-50 hover:text-emerald-700 border border-neutral-200 hover:border-emerald-300 text-neutral-700 rounded-xl text-xs font-semibold transition-all shadow-2xs cursor-pointer"
                    >
                      {preset.name}
                    </button>
                  ))}
                </div>
              </div>
            )}

            <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Display Name</label>
                <input
                  type="text"
                  required
                  placeholder="e.g. OpenAI Production"
                  value={formData.name}
                  onChange={(e) => {
                    const name = e.target.value;
                    setFormData((prev) => ({
                      ...prev,
                      name,
                      ...(isEditing === "new" && !idTouched
                        ? { id: name.trim() ? generateProviderId(name, providerIds) : "" }
                        : {}),
                    }));
                  }}
                  className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 shadow-2xs"
                />
              </div>

              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Unique Provider ID</label>
                <input
                  type="text"
                  disabled={isEditing !== "new"}
                  placeholder="Auto from Display Name"
                  value={formData.id}
                  onChange={(e) => {
                    const raw = e.target.value;
                    setIdTouched(raw.trim().length > 0);
                    setFormData((prev) => {
                      const next = { ...prev, id: raw };
                      // Clearing a manual ID falls back to auto-generation from the name.
                      if (isEditing === "new" && raw.trim().length === 0) {
                        next.id = prev.name.trim() ? generateProviderId(prev.name, providerIds) : "";
                      }
                      return next;
                    });
                  }}
                  className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 disabled:bg-neutral-100 disabled:text-neutral-400 font-mono shadow-2xs"
                />
                <p className="text-[10px] text-neutral-500">Auto-generated from Display Name; edit to override, clear to regenerate.</p>
              </div>
            </div>

            <div className="space-y-1.5">
              <label className="text-xs font-semibold text-neutral-700">Protocol</label>
              <select
                value={formData.protocol}
                onChange={(e) => setFormData({ ...formData, protocol: e.target.value })}
                className="select w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 cursor-pointer shadow-2xs"
              >
                <option value="">Auto (probe on 404)</option>
                <option value="chat">Chat Completions (/v1/chat/completions)</option>
                <option value="responses">Responses (/v1/responses)</option>
                <option value="claude">Claude Messages (/v1/messages)</option>
              </select>
              <p className="text-[10px] text-neutral-500">Declare the provider's conversation protocol. Leave empty to auto-detect per model via a one-time 404 probe.</p>
            </div>

            <div className="space-y-1.5">
              <label className="text-xs font-semibold text-neutral-700">Base URL (OpenAI-Compatible endpoint)</label>
              <input
                type="url"
                required
                placeholder="https://api.openai.com/v1"
                value={formData.baseUrl}
                onChange={(e) => setFormData({ ...formData, baseUrl: e.target.value })}
                className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 font-mono shadow-2xs"
              />
            </div>

            {formData.protocol !== "responses" && formData.protocol !== "claude" && (
              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Chat Path (optional)</label>
                <input
                  type="text"
                  placeholder="/chat/completions"
                  value={formData.chatEndpoint}
                  onChange={(e) => setFormData({ ...formData, chatEndpoint: e.target.value })}
                  className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 font-mono shadow-2xs"
                />
                <p className="text-[10px] text-neutral-500">Optional. Overrides the default /chat/completions path.</p>
              </div>
            )}
            {formData.protocol !== "chat" && formData.protocol !== "claude" && (
              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Responses Path (optional)</label>
                <input
                  type="text"
                  placeholder="/responses"
                  value={formData.responsesEndpoint}
                  onChange={(e) => setFormData({ ...formData, responsesEndpoint: e.target.value })}
                  className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 font-mono shadow-2xs"
                />
                <p className="text-[10px] text-neutral-500">Optional. Overrides the default /responses path.</p>
              </div>
            )}
            {formData.protocol !== "chat" && formData.protocol !== "responses" && (
              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Messages Path (optional)</label>
                <input
                  type="text"
                  placeholder="/messages"
                  value={formData.messagesEndpoint}
                  onChange={(e) => setFormData({ ...formData, messagesEndpoint: e.target.value })}
                  className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 font-mono shadow-2xs"
                />
                <p className="text-[10px] text-neutral-500">Optional. Overrides the default /v1/messages path (Claude Messages protocol).</p>
              </div>
            )}

            <div className="space-y-1.5">
              <label className="text-xs font-semibold text-neutral-700">API Key / Token (Saved Server-Side)</label>
              <div className="relative">
                <input
                  type={showApiKeyForm ? "text" : "password"}
                  placeholder="Bearer Key (Leave empty to use client keys)"
                  value={formData.apiKey}
                  onChange={(e) => setFormData({ ...formData, apiKey: e.target.value })}
                  className="w-full bg-white border border-neutral-300 rounded-xl pl-3.5 pr-12 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 font-mono shadow-2xs"
                />
                <button
                  type="button"
                  onClick={() => setShowApiKeyForm(!showApiKeyForm)}
                  className="absolute inset-y-0 right-0 px-3 flex items-center text-neutral-400 hover:text-neutral-700 transition-colors cursor-pointer"
                  title={showApiKeyForm ? "Hide key" : "Show key"}
                >
                  {showApiKeyForm ? <EyeOff className="w-4 h-4" /> : <Eye className="w-4 h-4" />}
                </button>
              </div>
            </div>

            <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Max Concurrency</label>
                <input
                  type="number"
                  min="0"
                  placeholder="0 = unlimited"
                  value={formData.concurrency}
                  onChange={(e) => setFormData({ ...formData, concurrency: parseInt(e.target.value) || 0 })}
                  className="w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 font-mono shadow-2xs"
                />
                <p className="text-[10px] text-neutral-500">Max concurrent requests to this provider. 0 = unlimited.</p>
              </div>
            </div>

            {/* Model Section with API Fetching & Keyword Filtering */}
            <div className="space-y-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0">
                  <label className="text-xs font-bold text-neutral-800 block">Supported Models</label>
                  <p className="text-[11px] text-neutral-500">First model listed will act as the substitution fallback.</p>
                </div>
                <div className="flex flex-nowrap items-center gap-2 shrink-0">
                  <button
                    type="button"
                    onClick={handleFetchRemoteModels}
                    disabled={isFetchingModels || !formData.baseUrl}
                    className="inline-flex items-center space-x-1.5 text-xs font-semibold bg-emerald-600 hover:bg-emerald-500 disabled:bg-neutral-300 text-white px-3 py-1.5 rounded-lg shadow-sm transition-colors cursor-pointer whitespace-nowrap"
                    title="Fetch available models directly from provider API"
                  >
                    <RefreshCw className={`w-3.5 h-3.5 ${isFetchingModels ? "animate-spin" : ""}`} />
                    <span>{isFetchingModels ? "Fetching..." : "Fetch API"}</span>
                  </button>
                  <button
                    type="button"
                    onClick={handleAutoLookupContext}
                    disabled={isLookingUpContext || currentSelectedModels.length === 0}
                    className="inline-flex items-center space-x-1.5 text-xs font-semibold bg-indigo-600 hover:bg-indigo-500 disabled:bg-neutral-300 text-white px-3 py-1.5 rounded-lg shadow-sm transition-colors cursor-pointer whitespace-nowrap"
                    title="Look up each model's max context length: searches a public model database, then asks the model itself for anything missing"
                  >
                    <Sparkles className={`w-3.5 h-3.5 ${isLookingUpContext ? "animate-pulse" : ""}`} />
                    <span>{isLookingUpContext ? "Looking up..." : "Auto Context"}</span>
                  </button>
                  <button
                    type="button"
                    onClick={handleTestHello}
                    disabled={isTestingHello || isLookingUpContext || isFetchingModels || currentSelectedModels.length === 0}
                    className="inline-flex items-center justify-center bg-sky-600 hover:bg-sky-500 disabled:bg-neutral-300 text-white w-7 h-7 rounded-lg shadow-sm transition-colors cursor-pointer shrink-0"
                    title="Test selected models: send one minimal 'hello' request to each and mark the rows green/red"
                    aria-label="Test selected models with hello"
                  >
                    <Zap className={`w-3.5 h-3.5 ${isTestingHello ? "animate-pulse" : ""}`} />
                  </button>
                </div>
              </div>

              {fetchError && (
                <div className="text-xs text-red-600 bg-red-50 border border-red-200 rounded-lg p-2.5 font-medium">
                  {fetchError}
                </div>
              )}
              {lookupNote && (
                <div className="text-xs text-neutral-600 bg-neutral-50 border border-neutral-200 rounded-lg p-2.5">
                  {lookupNote}
                </div>
              )}
              {helloError && (
                <div className="text-xs text-red-600 bg-red-50 border border-red-200 rounded-lg p-2.5 font-medium">
                  {helloError}
                </div>
              )}

              {/* Model picker: one box with search, bulk actions and results */}
              <div className="overflow-hidden rounded-xl border border-neutral-200 bg-white">
                <div className="flex items-center gap-2 border-b border-neutral-100 px-2.5 py-1.5">
                  <Search className="h-3.5 w-3.5 shrink-0 text-neutral-400" />
                  <input
                    type="text"
                    placeholder={allKnownModels.length > 0 ? "Search or add a model id (Enter to add)…" : "Type a model id and press Enter to add…"}
                    value={modelKeyword}
                    spellCheck={false}
                    onChange={(e) => setModelKeyword(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") {
                        e.preventDefault();
                        submitKeyword();
                      }
                    }}
                    className="min-w-0 flex-1 bg-transparent py-1 font-mono text-[11px] text-neutral-800 outline-none placeholder:font-sans placeholder:text-neutral-400"
                  />
                  {modelKeyword && (
                    <button
                      type="button"
                      onClick={() => setModelKeyword("")}
                      className="shrink-0 cursor-pointer rounded p-0.5 text-neutral-400 hover:bg-neutral-100 hover:text-neutral-600"
                      title="Clear search"
                    >
                      <X className="h-3.5 w-3.5" />
                    </button>
                  )}
                </div>

                <div className="flex flex-wrap items-center gap-2 border-b border-neutral-100 bg-neutral-50/60 px-2.5 py-1">
                  <span className="mr-auto text-[10px] text-neutral-500">
                    {currentSelectedModels.length} selected · {allKnownModels.length} known
                  </span>
                  <button
                    type="button"
                    onClick={selectAllFiltered}
                    className="cursor-pointer rounded-md bg-white px-2 py-0.5 text-[10px] font-semibold text-neutral-700 ring-1 ring-neutral-200 transition-colors hover:bg-neutral-100"
                  >
                    Select shown
                  </button>
                  <button
                    type="button"
                    onClick={deselectAllFiltered}
                    disabled={filteredModels.every((m) => !currentSelectedModels.includes(m))}
                    className="cursor-pointer rounded-md bg-white px-2 py-0.5 text-[10px] font-semibold text-neutral-700 ring-1 ring-neutral-200 transition-colors hover:bg-neutral-100 disabled:cursor-not-allowed disabled:opacity-40"
                  >
                    Deselect shown
                  </button>
                </div>

                <div className="flex max-h-40 flex-wrap gap-1.5 overflow-y-auto p-2.5">
                  {canAddPending && (
                    <button
                      type="button"
                      onClick={() => addModels(pendingModel)}
                      className="flex cursor-pointer items-center gap-1 rounded-md border border-dashed border-neutral-400 bg-white px-2.5 py-1 font-mono text-[11px] text-neutral-700 transition-colors hover:border-neutral-900 hover:bg-neutral-900 hover:text-white"
                      title="Add this model id"
                    >
                      <Plus className="h-3 w-3 shrink-0" />
                      <span className="max-w-[220px] truncate">{pendingModel}</span>
                    </button>
                  )}
                  {filteredModels.map((m) => {
                    const isSelected = currentSelectedModels.includes(m);
                    return (
                      <button
                        key={m}
                        type="button"
                        onClick={() => toggleModelSelection(m)}
                        className={`flex cursor-pointer items-center space-x-1.5 rounded-md px-2.5 py-1 font-mono text-[11px] transition-all ${
                          isSelected
                            ? "bg-neutral-900 font-medium text-white shadow-2xs"
                            : "border border-neutral-200 bg-white text-neutral-600 hover:border-neutral-400"
                        }`}
                      >
                        <span>{m}</span>
                        {isSelected ? (
                          <Check className="h-3 w-3 shrink-0 text-white" />
                        ) : (
                          <Plus className="h-3 w-3 shrink-0 text-neutral-400" />
                        )}
                      </button>
                    );
                  })}
                  {!canAddPending && filteredModels.length === 0 && (
                    <span className="py-1 text-[11px] italic text-neutral-400">
                      {allKnownModels.length === 0
                        ? "No models yet — type an id above and press Enter."
                        : `No model matches “${modelKeyword}” — press Enter to add it.`}
                    </span>
                  )}
                </div>
              </div>

              {/* Selected models: ids and their limits live in one list */}
              <div className="border border-neutral-200 rounded-xl overflow-hidden bg-white">
                <div className="flex items-center justify-between gap-2 border-b border-neutral-200 bg-neutral-50 px-3 py-2">
                  <span className="text-[11px] font-bold text-neutral-700">
                    Selected Models ({currentSelectedModels.length})
                  </span>
                  <div className="flex items-center gap-2">
                    <span className="text-[10px] text-neutral-500">
                      {currentSelectedModels.filter((m) => (formData.modelContextLengths?.[m] || 0) > 0).length}/
                      {currentSelectedModels.length} limits set
                    </span>
                    <button
                      type="button"
                      onClick={clearAllModels}
                      disabled={currentSelectedModels.length === 0}
                      className="cursor-pointer rounded-md bg-white px-2 py-0.5 text-[10px] font-semibold text-red-600 ring-1 ring-red-200 transition-colors hover:bg-red-50 disabled:cursor-not-allowed disabled:opacity-40"
                      title="Remove every selected model and its limits"
                    >
                      Clear all
                    </button>
                  </div>
                </div>

                {currentSelectedModels.length === 0 ? (
                  <p className="px-3 py-3 text-[11px] text-neutral-400 italic">
                    No models selected — search for a model above.
                  </p>
                ) : (
                  <div className="max-h-56 overflow-y-auto divide-y divide-neutral-100">
                    {currentSelectedModels.map((m) => {
                      const ctx = formData.modelContextLengths?.[m] || 0;
                      const out = formData.modelMaxOutputs?.[m] || 0;
                      const test = helloByModel.get(m);
                      // Test status lives on the model name's color/tooltip —
                      // no icon column stealing width from long model ids.
                      const nameClass = test
                        ? (test.ok ? "text-emerald-700" : "text-red-600")
                        : "text-neutral-700";
                      const nameTitle = test
                        ? (test.ok
                            ? `Hello OK · HTTP ${test.status} · ${test.durationMs}ms` + (test.reply ? ` · ${test.reply}` : "")
                            : `Hello failed · HTTP ${test.status || "—"} · ${test.durationMs}ms` + (test.error ? ` · ${test.error}` : ""))
                        : m;
                      return (
                        <div key={m} className="flex items-center gap-1.5 px-3 py-1.5">
                          <span className={`min-w-0 flex-1 truncate font-mono text-[11px] ${nameClass}`} title={nameTitle}>
                            {m}
                          </span>
                          <input
                            type="text"
                            inputMode="decimal"
                            placeholder="ctx"
                            title="Max context length (tokens) — supports k/m, e.g. 128k or 1m"
                            value={limitDrafts[`ctx:${m}`] ?? formatTokenLimit(ctx)}
                            onChange={(e) => updateLimit("modelContextLengths", m, e.target.value)}
                            onBlur={() => clearLimitDraft(`ctx:${m}`)}
                            className="w-12 shrink-0 rounded-md border border-neutral-200 bg-white px-0.5 py-0.5 text-right font-mono text-[10px] text-neutral-800 outline-none focus:border-neutral-400"
                          />
                          <input
                            type="text"
                            inputMode="decimal"
                            placeholder="out"
                            title="Max output tokens — supports k/m, e.g. 16k or 1m"
                            value={limitDrafts[`out:${m}`] ?? formatTokenLimit(out)}
                            onChange={(e) => updateLimit("modelMaxOutputs", m, e.target.value)}
                            onBlur={() => clearLimitDraft(`out:${m}`)}
                            className="w-12 shrink-0 rounded-md border border-neutral-200 bg-white px-0.5 py-0.5 text-right font-mono text-[10px] text-neutral-800 outline-none focus:border-neutral-400"
                          />
                          <button
                            type="button"
                            onClick={() => removeModel(m)}
                            className="shrink-0 cursor-pointer rounded p-0.5 text-neutral-400 transition-colors hover:bg-red-50 hover:text-red-500"
                            title="Remove model"
                          >
                            <X className="w-3.5 h-3.5" />
                          </button>
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>

              <p className="text-[10px] text-neutral-500">
                Limits are optional. Auto Context searches a public model database by model name, then asks the model
                for anything still missing, and fills both fields. The lightning button sends one minimal <code>hello</code>
                chat request to every selected model and colors each model name green/red (hover the name for details) — the
                selection is never changed automatically. Limits accept <code>k</code>/<code>m</code> suffixes
                (e.g. <code>128k</code>, <code>12.5k</code>, <code>1m</code>). Removing a model drops its limits too.
              </p>

              <div className="space-y-1.5">
                <label className="text-xs font-semibold text-neutral-700">Default Model (fallback)</label>
                <select
                  value={formData.defaultModel}
                  onChange={(e) => setFormData({ ...formData, defaultModel: e.target.value })}
                  className="select w-full bg-white border border-neutral-300 rounded-xl px-3.5 py-2 text-sm text-neutral-800 outline-none focus:border-neutral-500 focus:ring-1 focus:ring-neutral-500 cursor-pointer shadow-2xs"
                >
                  <option value="">Auto (first model in list)</option>
                  {currentSelectedModels.map((m) => (
                    <option key={m} value={m}>{m}</option>
                  ))}
                </select>
                <p className="text-[10px] text-neutral-500">Used when a request model is not in the Supported Models list. Leave empty to keep the current first-model behavior.</p>
              </div>

            </div>

            {/* Modal Footer */}
            <div className="flex justify-end space-x-2 pt-2 border-t border-neutral-200">
              <button
                type="button"
                onClick={() => { setIsEditing(null); resetModalState(); }}
                className="bg-white border border-neutral-300 text-neutral-700 hover:bg-neutral-100 px-5 py-2.5 rounded-xl text-xs font-semibold transition-colors cursor-pointer"
              >
                Cancel
              </button>
              <button
                type="submit"
                className="bg-neutral-900 text-white hover:bg-neutral-800 px-6 py-2.5 rounded-xl text-xs font-semibold transition-colors shadow-2xs cursor-pointer"
              >
                Save Provider
              </button>
            </div>
          </form>
        </div>
      </div>
    );
  };

  return (
    <div className="space-y-6">
      {/* Top action row */}
      <div className="flex justify-between items-center gap-3">
        <div className="min-w-0 pr-2">
          <h3 className="font-display font-semibold text-neutral-800 text-base truncate">Backend Providers</h3>
          <p className="text-xs text-neutral-500 truncate sm:whitespace-normal">Configure LLM providers and their available models</p>
        </div>
        <button
          onClick={handleCreateClick}
          className="inline-flex items-center space-x-1.5 text-xs font-semibold bg-neutral-900 text-white hover:bg-neutral-800 px-3.5 py-2 sm:px-4 sm:py-2.5 rounded-xl shadow-2xs transition-colors cursor-pointer shrink-0 whitespace-nowrap"
        >
          <Plus className="w-4 h-4 shrink-0" />
          <span className="hidden sm:inline">New Provider</span>
          <span className="sm:hidden">New</span>
        </button>
      </div>

      {/* Render Modal Dialog when editing or creating */}
      {renderEditModal()}

      {/* Compact, dense Grid of existing providers for PC (3 columns on lg, 4 on xl) */}
      <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4 gap-4 sm:gap-5">
        {providers.map((p) => {
          const isActive = p.enabled;
          const hasKey = p.apiKey && p.apiKey.length > 0;
          const cardKeyword = cardSearchKeywords[p.id] || "";
          const cardFilteredModels = (p.models || [])
            .map((m) => m.id)
            .filter((m) => m.toLowerCase().includes(cardKeyword.toLowerCase()));
          if (p.defaultModel && cardFilteredModels.includes(p.defaultModel)) {
            cardFilteredModels.sort((a, b) =>
              (a === p.defaultModel ? -1 : 0) - (b === p.defaultModel ? -1 : 0)
            );
          }

          return (
            <div
              key={p.id}
              className={`border rounded-2xl p-4 sm:p-4.5 shadow-xs transition-all flex flex-col justify-between relative ${
                isActive
                  ? "border-neutral-900 ring-1 ring-neutral-900 bg-neutral-50/60"
                  : "border-neutral-200/80 bg-white hover:border-neutral-300 hover:shadow-md"
              }`}
            >
              <div>
                {/* Top Row with Badge */}
                <div className="flex justify-between items-start mb-2.5 gap-2">
                  <div className="flex items-center space-x-2 min-w-0">
                    <span className={`w-2.5 h-2.5 rounded-full shrink-0 ${isActive ? "bg-emerald-500 animate-pulse" : "bg-neutral-300"}`}></span>
                    <h4 className="font-display font-bold text-neutral-900 text-sm truncate" title={p.name}>{p.name}</h4>
                    <span className="text-[10px] bg-neutral-100 text-neutral-600 font-extrabold px-1.5 py-0.5 rounded uppercase font-mono shrink-0">
                      {p.id}
                    </span>
                  </div>
                  {isActive && (
                    <span className="bg-emerald-50 text-emerald-700 text-[9px] font-extrabold uppercase tracking-wider px-2 py-0.5 rounded-full border border-emerald-200/60 shrink-0">
                      Active
                    </span>
                  )}
                </div>

                {/* Sub-details */}
                <div className="space-y-2.5 mb-3 text-xs">
                  <div className="flex items-center text-neutral-500 font-mono break-all bg-neutral-50 rounded-lg p-1.5 border border-neutral-150">
                    <Globe className="w-3.5 h-3.5 mr-1 text-neutral-400 shrink-0" />
                    <span className="text-[10px] select-all truncate" title={p.baseUrl}>{p.baseUrl}</span>
                    <span className="ml-1 shrink-0 px-1.5 py-0.5 rounded text-[9px] font-semibold uppercase bg-neutral-200 text-neutral-600">
                      {p.protocol || "auto"}
                    </span>
                  </div>

                  <div className="flex items-center justify-between gap-2 text-neutral-500 text-[11px]">
                    <span className="shrink-0">API Key:</span>
                    <div className="flex items-center space-x-1 min-w-0">
                      <span className="font-semibold font-mono text-neutral-700 min-w-0 break-all text-right">
                        {hasKey ? (
                          showApiKeyId === p.id ? (
                            p.apiKey
                          ) : (
                            "••••••••••••"
                          )
                        ) : (
                          <span className="text-red-500 font-semibold italic">Missing Key</span>
                        )}
                      </span>
                      {hasKey && (
                        <button
                          onClick={() => setShowApiKeyId(showApiKeyId === p.id ? null : p.id)}
                          className="text-neutral-400 hover:text-neutral-700 p-0.5 cursor-pointer shrink-0"
                          title={showApiKeyId === p.id ? "Hide key" : "Show key"}
                        >
                          {showApiKeyId === p.id ? <EyeOff className="w-3.5 h-3.5" /> : <Eye className="w-3.5 h-3.5" />}
                        </button>
                      )}
                    </div>
                  </div>

                  <div className="flex items-center justify-between text-neutral-500 text-[11px]">
                    <span>Concurrency:</span>
                    <span className="font-semibold font-mono text-neutral-700">
                      {p.concurrency && p.concurrency > 0 ? p.concurrency : "Unlimited"}
                    </span>
                  </div>

                  {/* Models Section with API Sync and Keyword Search */}
                  <div className="pt-1 border-t border-neutral-100">
                    <div className="flex items-center justify-between mb-1.5">
                      <span className="text-neutral-600 font-semibold text-[11px]">Models ({(p.models || []).length}):</span>
                      <button
                        onClick={() => handleQuickSyncCard(p)}
                        disabled={syncingCardId === p.id}
                        className="text-[10px] text-emerald-700 hover:text-emerald-800 font-semibold flex items-center space-x-1 bg-emerald-50 hover:bg-emerald-100 px-2 py-0.5 rounded-md transition-colors border border-emerald-200/50 cursor-pointer"
                        title="Fetch latest models from provider API"
                      >
                        <RefreshCw className={`w-2.5 h-2.5 ${syncingCardId === p.id ? "animate-spin" : ""}`} />
                        <span>{syncingCardId === p.id ? "Syncing..." : "Sync API"}</span>
                      </button>
                    </div>

                    {(p.models || []).length > 5 && (
                      <div className="relative mb-1.5">
                        <Search className="w-3 h-3 text-neutral-400 absolute left-2 top-1/2 -translate-y-1/2" />
                        <input
                          type="text"
                          placeholder="Filter models..."
                          value={cardKeyword}
                          onChange={(e) => setCardSearchKeywords({ ...cardSearchKeywords, [p.id]: e.target.value })}
                          className="w-full bg-neutral-50 border border-neutral-200 rounded-md pl-6 pr-6 py-0.5 text-[10px] text-neutral-700 outline-none focus:border-neutral-400 focus:bg-white transition-colors"
                        />
                        {cardKeyword && (
                          <button
                            onClick={() => setCardSearchKeywords({ ...cardSearchKeywords, [p.id]: "" })}
                            className="absolute right-1.5 top-1/2 -translate-y-1/2 text-neutral-400 hover:text-neutral-600"
                          >
                            <X className="w-3 h-3" />
                          </button>
                        )}
                      </div>
                    )}

                    <div className="flex flex-wrap gap-1 max-h-[2.6rem] overflow-y-auto pr-1">
                      {cardFilteredModels.length === 0 ? (
                        <span className="text-[10px] text-neutral-400 italic py-1">No models match "{cardKeyword}"</span>
                      ) : (
                        cardFilteredModels.map((model) => {
                          const isDefault = (p.defaultModel || (p.models || [])[0]?.id) === model;
                          return (
                            <span
                              key={model}
                              className={`text-[10px] font-mono px-1.5 py-0.5 rounded flex items-center space-x-1 ${
                                isDefault
                                  ? "bg-neutral-900 text-white font-semibold shadow-2xs"
                                  : "bg-neutral-100 text-neutral-700 hover:bg-neutral-200"
                              }`}
                              title={isDefault ? "Default substitution fallback model" : "Supported model"}
                            >
                              <span className="truncate max-w-[140px]">{model}</span>
                              {isDefault && <span className="text-amber-400">★</span>}
                            </span>
                          );
                        })
                      )}
                    </div>
                  </div>
                </div>
              </div>

              {/* Actions row */}
              <div className="border-t border-neutral-150 pt-3 flex justify-between items-center gap-2 mt-2">
                <div className="flex space-x-1.5">
                  <button
                    onClick={() => handleEditClick(p)}
                    className="p-1.5 hover:bg-neutral-100 text-neutral-500 hover:text-neutral-800 rounded-lg transition-colors inline-flex cursor-pointer"
                    title="Edit Provider"
                  >
                    <Edit2 className="w-3.5 h-3.5" />
                  </button>
                  {confirmDeleteId === p.id ? (
                    <div className="inline-flex items-center space-x-1">
                      <button
                        onClick={() => { onDelete(p.id); setConfirmDeleteId(null); }}
                        className="bg-red-600 hover:bg-red-500 text-white px-2 py-1 rounded text-[10px] font-semibold transition-colors cursor-pointer"
                      >
                        Confirm
                      </button>
                      <button
                        onClick={() => setConfirmDeleteId(null)}
                        className="bg-neutral-100 hover:bg-neutral-200 text-neutral-600 px-2 py-1 rounded text-[10px] font-medium transition-colors cursor-pointer"
                      >
                        Cancel
                      </button>
                    </div>
                  ) : (
                    <button
                      onClick={() => setConfirmDeleteId(p.id)}
                      className="p-1.5 hover:bg-red-50 text-neutral-400 hover:text-red-500 rounded-lg transition-colors inline-flex cursor-pointer"
                      title="Delete Provider"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  )}
                </div>

                {!isActive ? (
                  <button
                    onClick={() => onEnable(p.id)}
                    className="bg-white border border-neutral-300 text-neutral-800 hover:bg-neutral-50 text-[11px] font-semibold px-3 py-1.5 rounded-xl flex items-center space-x-1.5 transition-colors cursor-pointer shadow-2xs"
                  >
                    <Play className="w-3 h-3 text-neutral-800 fill-neutral-800" />
                    <span>Route Here</span>
                  </button>
                ) : (
                  <span className="inline-flex items-center space-x-1 text-[11px] text-emerald-700 font-bold bg-emerald-50 px-2.5 py-1 rounded-xl border border-emerald-200/60">
                    <CheckCircle2 className="w-3.5 h-3.5 text-emerald-500" />
                    <span>Active</span>
                  </span>
                )}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
}

