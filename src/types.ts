// Model is one model a provider serves plus its own metadata. Limits are
// optional (unknown until fetched or looked up); protocol is empty until the
// proxy probes or the user pins it.
export interface Model {
  id: string;
  contextLength?: number;
  maxOutputTokens?: number;
  protocol?: "chat" | "responses" | "claude";
}

export interface Provider {
  id: string;
  name: string;
  baseUrl: string;
  apiKey: string;
  enabled: boolean;
  models: Model[];
  concurrency?: number;
  chatEndpoint?: string;
  responsesEndpoint?: string;
  messagesEndpoint?: string;
  defaultModel?: string;
  // protocol is the provider-wide default; Model.protocol overrides it.
  protocol?: "chat" | "responses" | "claude";
}

export interface VirtualKey {
  key: string;
  name: string;
  groupId?: string;
  providerIds: string[];
  createdAt: string;
}

export interface GroupEntry {
  providerId: string;
  models: string[];
}

export interface ProviderGroup {
  id: string;
  name: string;
  entries: GroupEntry[];
  createdAt: string;
}

export interface GroupHealthEntry {
  providerId: string;
  model: string;
  available: boolean;
  failCount: number;
  cooldownMs: number;
  remainingMs: number;
}

export interface GroupTestEntry {
  providerId: string;
  model: string;
  ok: boolean;
  status: number;
  durationMs: number;
  error?: string;
}

// One "hello" probe result for a model in the provider editor.
export interface HelloTestEntry {
  model: string;
  ok: boolean;
  status: number;
  durationMs: number;
  reply?: string;
  error?: string;
}

export interface SystemLog {
  id?: number;
  timestamp: string;
  level: "info" | "warn" | "error";
  category?: "system" | "proxy";
  message: string;
  requestId?: string;
}

export interface LogStatus {
  totalSize: number;
  maxLogSizeMB: number;
  totalLogs: number;
}

export interface RequestLog {
  id: string;
  timestamp: string;
  keyName: string;
  keyId: string;
  model: string;
  upstreamModel?: string;
  provider: string;
  path: string;
  method: string;
  promptTokens: number;
  completionTokens: number;
  cachedTokens: number;
  totalTokens: number;
  status: number;
  durationMs: number;
  firstTokenMs?: number;
  tokensPerSec?: number;
  stream: boolean;
  error?: string;
  requestId?: string;
  hasDetail?: boolean;
}

export interface RequestLogStats {
  count: number;
  promptTokens: number;
  completionTokens: number;
  cachedTokens: number;
  totalTokens: number;
  avgFirstTokenMs?: number;
  avgTokensPerSec?: number;
  timedCount?: number;
}

export interface RedactionValue {
  name?: string;
  value?: string;
  env?: string;
}

export interface RedactionPattern {
  name: string;
  pattern?: string;
  /** 1-based capture group to replace; 0 or omitted replaces the whole match. */
  group?: number;
}

export interface RedactionSettings {
  mode: "off" | "shadow" | "enforce";
  values?: RedactionValue[];
  includeProviderKeys?: boolean;
  builtinPatterns?: boolean;
  entropyDetection?: boolean;
  entropyMinLength?: number;
  entropyMinChars?: number;
  patterns?: RedactionPattern[];
  allowlist?: string[];
  injectHint?: boolean;
  restoreResponses?: boolean;
}

export interface Settings {
  enableVirtualKey: boolean;
  enableAdminAuth: boolean;
  logDetail: "off" | "basic" | "error" | "all";
  logBody: boolean;
  maxLogSizeMB: number;
  maxRequestLogs?: number;
  activeLogFile?: number;
  maxRequestBodyMB?: number;
  allowedIps?: string[];
  trustProxy?: boolean;
  proxyFlagHeader?: string;
  proxyFlagValue?: string;
  redaction?: RedactionSettings;
}

export interface Message {
  role: "user" | "assistant" | "system";
  content: string;
}
