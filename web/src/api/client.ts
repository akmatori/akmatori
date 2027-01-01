import type {
  Skill,
  SystemStatusResponse,
  ToolType,
  ToolInstance,
  Incident,
  RequestDetail,
  Alert,
  EventFeedItem,
  Integration,
  CreateIntegrationRequest,
  UpdateIntegrationRequest,
  Channel,
  CreateChannelRequest,
  UpdateChannelRequest,
  ListChannelsFilter,
  LLMConfig,
  CodexAuthStatus,
  LLMSettingsListResponse,
  CreateLLMConfigRequest,
  UpdateLLMConfigRequest,
  TestLLMConfigRequest,
  LLMTestResult,
  ProxySettings,
  ProxySettingsUpdate,
  GeneralSettings,
  GeneralSettingsUpdate,
  RetentionSettings,
  RetentionSettingsUpdate,
  FormattingRule,
  FormattingRuleCreate,
  FormattingRuleUpdate,
  ContextFile,
  ValidateReferencesResponse,
  CreateIncidentRequest,
  CreateIncidentResponse,
  PaginatedResponse,
  ScriptsListResponse,
  ScriptInfo,
  AlertSourceType,
  AlertSourceInstance,
  CreateAlertSourceRequest,
  UpdateAlertSourceRequest,
  SSHKey,
  SSHKeyCreateRequest,
  SSHKeyUpdateRequest,
  Runbook,
  Memory,
  MemoryDetail,
  MemoryInput,
  CronJob,
  CreateCronJobRequest,
  UpdateCronJobRequest,
  Proposal,
  ProposalChatResponse,
} from '../types';

const API_BASE_URL = import.meta.env.VITE_API_BASE_URL || '';
const TOKEN_KEY = 'aiops_auth_token';

class ApiError extends Error {
  status: number;
  // Parsed JSON error body, when the response was JSON (e.g. the
  // requires_confirmation/firing_alert_count shape returned by
  // POST /api/incidents/{uuid}/close).
  body?: unknown;

  constructor(status: number, message: string, body?: unknown) {
    super(message);
    this.status = status;
    this.body = body;
    this.name = 'ApiError';
  }
}

// --- API availability tracking ---------------------------------------------
// A request that fails at the network level (status 0) or returns a gateway
// error (502/503/504) means the API itself is unreachable rather than the
// individual call being invalid. We surface that globally so the UI can show a
// single "API unavailable" banner instead of N scattered error toasts.
type AvailabilityListener = (available: boolean) => void;

let apiAvailable = true;
const availabilityListeners = new Set<AvailabilityListener>();

function setApiAvailable(available: boolean): void {
  if (available === apiAvailable) return;
  apiAvailable = available;
  for (const listener of availabilityListeners) listener(available);
}

function isUnavailableStatus(status: number): boolean {
  // 0 = network/fetch failure; 502/503/504 = reverse proxy can't reach the API.
  return status === 0 || status === 502 || status === 503 || status === 504;
}

export function subscribeApiAvailability(listener: AvailabilityListener): () => void {
  availabilityListeners.add(listener);
  // Emit current state immediately so late subscribers are in sync.
  listener(apiAvailable);
  return () => {
    availabilityListeners.delete(listener);
  };
}

function getAuthHeaders(): Record<string, string> {
  const token = localStorage.getItem(TOKEN_KEY);
  if (token) {
    return { Authorization: `Bearer ${token}` };
  }
  return {};
}

export async function fetchApi<T>(endpoint: string, options?: RequestInit): Promise<T> {
  let response: Response;

  try {
    response = await fetch(`${API_BASE_URL}${endpoint}`, {
      ...options,
      headers: {
        'Content-Type': 'application/json',
        ...getAuthHeaders(),
        ...options?.headers,
      },
    });
  } catch (error) {
    // Network errors (DNS, timeout, CORS, offline)
    setApiAvailable(false);
    const message = error instanceof Error ? error.message : 'Network error';
    throw new ApiError(0, `Connection failed: ${message}`);
  }

  // Handle 401 Unauthorized - redirect to login
  if (response.status === 401) {
    localStorage.removeItem(TOKEN_KEY);
    localStorage.removeItem('aiops_auth_user');
    window.location.href = '/login';
    throw new ApiError(401, 'Session expired. Please log in again.');
  }

  if (isUnavailableStatus(response.status)) {
    setApiAvailable(false);
    throw new ApiError(response.status, 'The Akmatori API is currently unavailable. Please try again in a moment.');
  }

  // The API answered (even with a 4xx) — it's reachable.
  setApiAvailable(true);

  if (!response.ok) {
    // Try JSON first (new standard format), fall back to text
    let message: string;
    let body: unknown;
    const text = await response.text();
    try {
      const json = JSON.parse(text);
      body = json;
      message = json.error || text || response.statusText;
    } catch {
      message = text || response.statusText;
    }
    throw new ApiError(response.status, message, body);
  }

  // Handle 204 No Content
  if (response.status === 204) {
    return undefined as T;
  }

  return response.json();
}

// Skills API (uses skill names in URLs, not IDs)
export const skillsApi = {
  list: () => fetchApi<Skill[]>('/api/skills'),

  get: (name: string) => fetchApi<Skill>(`/api/skills/${encodeURIComponent(name)}`),

  create: (skill: { name: string; description?: string; category?: string; prompt?: string }) =>
    fetchApi<Skill>('/api/skills', {
      method: 'POST',
      body: JSON.stringify(skill),
    }),

  update: (name: string, skill: Partial<Skill>) =>
    fetchApi<Skill>(`/api/skills/${encodeURIComponent(name)}`, {
      method: 'PUT',
      body: JSON.stringify(skill),
    }),

  delete: (name: string) =>
    fetchApi<void>(`/api/skills/${encodeURIComponent(name)}`, {
      method: 'DELETE',
    }),

  // Get skill prompt (SKILL.md body)
  getPrompt: (name: string) =>
    fetchApi<{ prompt: string }>(`/api/skills/${encodeURIComponent(name)}/prompt`),

  // Update skill prompt
  updatePrompt: (name: string, prompt: string) =>
    fetchApi<{ status: string }>(`/api/skills/${encodeURIComponent(name)}/prompt`, {
      method: 'PUT',
      body: JSON.stringify({ prompt }),
    }),

  // Sync skills from filesystem to database
  sync: () =>
    fetchApi<{ status: string; message: string }>('/api/skills/sync', {
      method: 'POST',
    }),
};

// Tool Types API
export const toolTypesApi = {
  list: () => fetchApi<ToolType[]>('/api/tool-types'),
};

// Tool Instances API
export const toolsApi = {
  list: () => fetchApi<ToolInstance[]>('/api/tools'),

  get: (id: number) => fetchApi<ToolInstance>(`/api/tools/${id}`),

  create: (tool: { tool_type_id: number; name: string; logical_name?: string; settings: Record<string, unknown>; connector_uuid?: string }) =>
    fetchApi<ToolInstance>('/api/tools', {
      method: 'POST',
      body: JSON.stringify(tool),
    }),

  // Partial update: omitted fields keep their stored value. Secret settings
  // come back masked from the API; sending the mask (or omitting the key)
  // keeps the stored secret. The SSH tool's ssh_keys are preserved server-side.
  update: (id: number, tool: { name?: string; logical_name?: string; settings?: Record<string, unknown>; enabled?: boolean }) =>
    fetchApi<ToolInstance>(`/api/tools/${id}`, {
      method: 'PUT',
      body: JSON.stringify(tool),
    }),

  delete: (id: number) =>
    fetchApi<void>(`/api/tools/${id}`, {
      method: 'DELETE',
    }),
};

// SSH Keys API (for SSH tool instances)
export const sshKeysApi = {
  list: (toolId: number) => fetchApi<SSHKey[]>(`/api/tools/${toolId}/ssh-keys`),

  create: (toolId: number, data: SSHKeyCreateRequest) =>
    fetchApi<SSHKey>(`/api/tools/${toolId}/ssh-keys`, {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (toolId: number, keyId: string, data: SSHKeyUpdateRequest) =>
    fetchApi<SSHKey>(`/api/tools/${toolId}/ssh-keys/${keyId}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (toolId: number, keyId: string) =>
    fetchApi<void>(`/api/tools/${toolId}/ssh-keys/${keyId}`, {
      method: 'DELETE',
    }),
};

// Incidents API
export const incidentsApi = {
  list: (from?: number, to?: number, page = 1, perPage = 50, trendWindow?: '1h' | '3h', status?: string) => {
    const params = new URLSearchParams();
    if (from !== undefined) params.set('from', String(from));
    if (to !== undefined) params.set('to', String(to));
    params.set('page', String(page));
    params.set('per_page', String(perPage));
    if (trendWindow) params.set('trend_window', trendWindow);
    if (status !== undefined) params.set('status', status);
    return fetchApi<PaginatedResponse<Incident>>(`/api/incidents?${params.toString()}`);
  },

  get: (uuid: string) => fetchApi<Incident>(`/api/incidents/${uuid}`),

  getAlerts: (uuid: string) => fetchApi<Alert[]>(`/api/incidents/${uuid}/alerts`),

  create: (request: CreateIncidentRequest) =>
    fetchApi<CreateIncidentResponse>('/api/incidents', {
      method: 'POST',
      body: JSON.stringify(request),
    }),

  sendFeedback: (uuid: string, text: string) =>
    fetchApi<Memory>(`/api/incidents/${uuid}/feedback`, {
      method: 'POST',
      body: JSON.stringify({ text }),
    }),

  // Manually close an incident. If it still has firing alerts and confirm is
  // false, the request rejects with an ApiError(409) whose `body` is
  // `{ requires_confirmation: true, firing_alert_count: number }` — callers
  // should surface that to the operator and retry with confirm=true.
  close: (uuid: string, confirm = false) =>
    fetchApi<{ status: string }>(`/api/incidents/${uuid}/close`, {
      method: 'POST',
      body: JSON.stringify({ confirm }),
    }),

  // Queue the post-incident memory pass again for a closed incident. 409
  // when it is not closed or the pass is already pending or running.
  extractMemory: (uuid: string) =>
    fetchApi<{ status: string }>(`/api/incidents/${uuid}/extract-memory`, { method: 'POST' }),
};

// Request work: agent runs that are not incidents, keyed by their scope.
export const requestsApi = {
  get: (uuid: string) => fetchApi<RequestDetail>(`/api/requests/${encodeURIComponent(uuid)}`),
};

// Self-improvement proposals API
export const proposalsApi = {
  list: (status?: string, kind?: string, page = 1, perPage = 50) => {
    const params = new URLSearchParams();
    if (status) params.set('status', status);
    if (kind) params.set('kind', kind);
    params.set('page', String(page));
    params.set('per_page', String(perPage));
    return fetchApi<PaginatedResponse<Proposal>>(`/api/proposals?${params.toString()}`);
  },

  get: (uuid: string) => fetchApi<Proposal>(`/api/proposals/${uuid}`),

  pendingCount: () => fetchApi<{ pending: number }>('/api/proposals/count'),

  // updatedAt is the updated_at of the proposal on screen: 409 when it changed
  // since, for example because an automatic attempt failed.
  approve: (uuid: string, updatedAt: string) =>
    fetchApi<Proposal>(`/api/proposals/${uuid}/approve`, {
      method: 'POST',
      body: JSON.stringify({ updated_at: updatedAt }),
    }),

  reject: (uuid: string, updatedAt: string) =>
    fetchApi<Proposal>(`/api/proposals/${uuid}/reject`, {
      method: 'POST',
      body: JSON.stringify({ updated_at: updatedAt }),
    }),

  getChat: (uuid: string) => fetchApi<ProposalChatResponse>(`/api/proposals/${uuid}/chat`),

  sendChat: (uuid: string, message: string) =>
    fetchApi<{ chat_incident_uuid: string; status: string }>(`/api/proposals/${uuid}/chat`, {
      method: 'POST',
      body: JSON.stringify({ message }),
    }),
};

// Runtime status for the top bar (worker connection)
export const systemApi = {
  status: () => fetchApi<SystemStatusResponse>('/api/system/status'),
};

// LLM Settings API
export const llmSettingsApi = {
  list: () => fetchApi<LLMSettingsListResponse>('/api/settings/llm'),

  get: (id: number) => fetchApi<LLMConfig>(`/api/settings/llm/${id}`),

  create: (data: CreateLLMConfigRequest) =>
    fetchApi<LLMConfig>('/api/settings/llm', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (id: number, data: UpdateLLMConfigRequest) =>
    fetchApi<LLMConfig>(`/api/settings/llm/${id}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (id: number) =>
    fetchApi<void>(`/api/settings/llm/${id}`, {
      method: 'DELETE',
    }),

  activate: (id: number) =>
    fetchApi<LLMConfig>(`/api/settings/llm/${id}/activate`, {
      method: 'PUT',
    }),

  test: (data: TestLLMConfigRequest) =>
    fetchApi<LLMTestResult>('/api/settings/llm/test', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  setFallback: (id: number) =>
    fetchApi<LLMConfig>(`/api/settings/llm/${id}/fallback`, {
      method: 'PUT',
    }),

  clearFallback: (id: number) =>
    fetchApi<LLMConfig>(`/api/settings/llm/${id}/fallback`, {
      method: 'DELETE',
    }),
};

export const codexAuthApi = {
  status: () => fetchApi<CodexAuthStatus>('/api/settings/llm/codex-auth'),
  start: () => fetchApi<CodexAuthStatus>('/api/settings/llm/codex-auth', { method: 'POST' }),
  cancel: () => fetchApi<CodexAuthStatus>('/api/settings/llm/codex-auth', { method: 'PATCH' }),
  disconnect: () => fetchApi<CodexAuthStatus>('/api/settings/llm/codex-auth', { method: 'DELETE' }),
};

// Proxy Settings API
export const proxySettingsApi = {
  get: () => fetchApi<ProxySettings>('/api/settings/proxy'),

  update: (settings: ProxySettingsUpdate) =>
    fetchApi<ProxySettings>('/api/settings/proxy', {
      method: 'PUT',
      body: JSON.stringify(settings),
    }),
};

// Retention Settings API
export const retentionSettingsApi = {
  get: () => fetchApi<RetentionSettings>('/api/settings/retention'),

  update: (settings: RetentionSettingsUpdate) =>
    fetchApi<RetentionSettings>('/api/settings/retention', {
      method: 'PUT',
      body: JSON.stringify(settings),
    }),
};

// Formatting Rules API (per-flow output formats)
export const formattingRulesApi = {
  list: () => fetchApi<FormattingRule[]>('/api/formatting-rules'),

  create: (rule: FormattingRuleCreate) =>
    fetchApi<FormattingRule>('/api/formatting-rules', {
      method: 'POST',
      body: JSON.stringify(rule),
    }),

  update: (uuid: string, rule: FormattingRuleUpdate) =>
    fetchApi<FormattingRule>(`/api/formatting-rules/${uuid}`, {
      method: 'PUT',
      body: JSON.stringify(rule),
    }),

  delete: (uuid: string) =>
    fetchApi<{ status: string }>(`/api/formatting-rules/${uuid}`, {
      method: 'DELETE',
    }),

  reorder: (uuids: string[]) =>
    fetchApi<FormattingRule[]>('/api/formatting-rules/reorder', {
      method: 'PUT',
      body: JSON.stringify({ uuids }),
    }),
};

// General Settings API
export const generalSettingsApi = {
  get: () => fetchApi<GeneralSettings>('/api/settings/general'),

  update: (settings: GeneralSettingsUpdate) =>
    fetchApi<GeneralSettings>('/api/settings/general', {
      method: 'PUT',
      body: JSON.stringify(settings),
    }),
};

// Context Files API
export const contextApi = {
  list: () => fetchApi<ContextFile[]>('/api/context'),

  get: (id: number) => fetchApi<ContextFile>(`/api/context/${id}`),

  upload: async (file: File, filename: string, description?: string): Promise<ContextFile> => {
    const formData = new FormData();
    formData.append('file', file);
    formData.append('filename', filename);
    if (description) {
      formData.append('description', description);
    }

    const response = await fetch(`${API_BASE_URL}/api/context`, {
      method: 'POST',
      body: formData,
      headers: {
        ...getAuthHeaders(),
        // Note: Don't set Content-Type header - browser will set it with boundary
      },
    });

    // Handle 401 Unauthorized - redirect to login
    if (response.status === 401) {
      localStorage.removeItem(TOKEN_KEY);
      localStorage.removeItem('aiops_auth_user');
      window.location.href = '/login';
      throw new ApiError(401, 'Session expired. Please log in again.');
    }

    if (!response.ok) {
      const text = await response.text();
      let message: string;
      try {
        const json = JSON.parse(text);
        message = json.error || text || response.statusText;
      } catch {
        message = text || response.statusText;
      }
      throw new ApiError(response.status, message);
    }

    return response.json();
  },

  delete: (id: number) =>
    fetchApi<void>(`/api/context/${id}`, {
      method: 'DELETE',
    }),

  // Runs the summary memory job again for one file.
  summarize: (id: number) =>
    fetchApi<ContextFile>(`/api/context/${id}/summarize`, {
      method: 'POST',
    }),

  getDownloadUrl: (id: number) => {
    const token = localStorage.getItem(TOKEN_KEY);
    const base = `${API_BASE_URL}/api/context/${id}/download`;
    return token ? `${base}?token=${encodeURIComponent(token)}` : base;
  },

  validate: (text: string) =>
    fetchApi<ValidateReferencesResponse>('/api/context/validate', {
      method: 'POST',
      body: JSON.stringify({ text }),
    }),
};

// Runbooks API
export const runbooksApi = {
  list: () => fetchApi<Runbook[]>('/api/runbooks'),

  get: (id: number) => fetchApi<Runbook>(`/api/runbooks/${id}`),

  create: (data: { title: string; content: string }) =>
    fetchApi<Runbook>('/api/runbooks', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (id: number, data: { title: string; content: string }) =>
    fetchApi<Runbook>(`/api/runbooks/${id}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (id: number) =>
    fetchApi<void>(`/api/runbooks/${id}`, {
      method: 'DELETE',
    }),
};

// Skill Scripts API (uses skill names, not IDs)
export const scriptsApi = {
  // List all scripts for a skill
  list: (skillName: string) =>
    fetchApi<ScriptsListResponse>(`/api/skills/${encodeURIComponent(skillName)}/scripts`),

  // Get script content
  get: (skillName: string, filename: string) =>
    fetchApi<ScriptInfo>(`/api/skills/${encodeURIComponent(skillName)}/scripts/${encodeURIComponent(filename)}`),

  // Update script content
  update: (skillName: string, filename: string, content: string) =>
    fetchApi<{ success: boolean; filename: string }>(`/api/skills/${encodeURIComponent(skillName)}/scripts/${encodeURIComponent(filename)}`, {
      method: 'PUT',
      body: JSON.stringify({ content }),
    }),

  // Delete single script
  delete: (skillName: string, filename: string) =>
    fetchApi<void>(`/api/skills/${encodeURIComponent(skillName)}/scripts/${encodeURIComponent(filename)}`, {
      method: 'DELETE',
    }),

  // Delete all scripts
  deleteAll: (skillName: string) =>
    fetchApi<{ message: string; skill_name: string }>(`/api/skills/${encodeURIComponent(skillName)}/scripts`, {
      method: 'DELETE',
    }),
};

// Integrations API
export const integrationsApi = {
  list: () => fetchApi<Integration[]>('/api/integrations'),

  get: (uuid: string) => fetchApi<Integration>(`/api/integrations/${uuid}`),

  create: (data: CreateIntegrationRequest) =>
    fetchApi<Integration>('/api/integrations', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (uuid: string, data: UpdateIntegrationRequest) =>
    fetchApi<Integration>(`/api/integrations/${uuid}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (uuid: string) =>
    fetchApi<void>(`/api/integrations/${uuid}`, {
      method: 'DELETE',
    }),

  // test asks the provider to verify the stored credentials (Telegram getMe,
  // Discord /users/@me, Slack auth.test).
  test: (uuid: string) =>
    fetchApi<{ ok: boolean; account?: string; error?: string }>(`/api/integrations/${uuid}/test`, {
      method: 'POST',
    }),
};

// Channels API
export const channelsApi = {
  list: (filter?: ListChannelsFilter) => {
    const params = new URLSearchParams();
    if (filter?.integration_uuid) params.set('integration_uuid', filter.integration_uuid);
    if (filter?.can_post !== undefined) params.set('can_post', String(filter.can_post));
    if (filter?.can_listen !== undefined) params.set('can_listen', String(filter.can_listen));
    const qs = params.toString();
    return fetchApi<Channel[]>(`/api/channels${qs ? `?${qs}` : ''}`);
  },

  get: (uuid: string) => fetchApi<Channel>(`/api/channels/${uuid}`),

  create: (data: CreateChannelRequest) =>
    fetchApi<Channel>('/api/channels', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (uuid: string, data: UpdateChannelRequest) =>
    fetchApi<Channel>(`/api/channels/${uuid}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (uuid: string) =>
    fetchApi<void>(`/api/channels/${uuid}`, {
      method: 'DELETE',
    }),
};

// Alert Source Types API
export const alertSourceTypesApi = {
  list: () => fetchApi<AlertSourceType[]>('/api/alert-source-types'),
};

// Alert Sources API (instances)
export const alertSourcesApi = {
  list: () => fetchApi<AlertSourceInstance[]>('/api/alert-sources'),

  get: (uuid: string) => fetchApi<AlertSourceInstance>(`/api/alert-sources/${uuid}`),

  create: (data: CreateAlertSourceRequest) =>
    fetchApi<AlertSourceInstance>('/api/alert-sources', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (uuid: string, data: UpdateAlertSourceRequest) =>
    fetchApi<AlertSourceInstance>(`/api/alert-sources/${uuid}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (uuid: string) =>
    fetchApi<void>(`/api/alert-sources/${uuid}`, {
      method: 'DELETE',
    }),

  getWebhookUrl: (uuid: string) => {
    const baseUrl = API_BASE_URL || window.location.origin;
    return `${baseUrl}/webhook/alert/${uuid}`;
  },
};

// Cron Jobs API
export const cronJobsApi = {
  list: () => fetchApi<CronJob[]>('/api/cron-jobs'),

  get: (uuid: string) => fetchApi<CronJob>(`/api/cron-jobs/${uuid}`),

  create: (data: CreateCronJobRequest) =>
    fetchApi<CronJob>('/api/cron-jobs', {
      method: 'POST',
      body: JSON.stringify(data),
    }),

  update: (uuid: string, data: UpdateCronJobRequest) =>
    fetchApi<CronJob>(`/api/cron-jobs/${uuid}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    }),

  delete: (uuid: string) =>
    fetchApi<void>(`/api/cron-jobs/${uuid}`, {
      method: 'DELETE',
    }),

  run: (uuid: string) =>
    fetchApi<{ status: string }>(`/api/cron-jobs/${uuid}/run`, {
      method: 'POST',
    }),
};

// Memories API
export const memoriesApi = {
  list: (params?: { scope?: string; type?: string; incidentUuid?: string; evidence?: string; usedInIncident?: string }) => {
    const qs = new URLSearchParams();
    if (params?.scope) qs.set('scope', params.scope);
    if (params?.type) qs.set('type', params.type);
    if (params?.incidentUuid) qs.set('incident_uuid', params.incidentUuid);
    if (params?.evidence) qs.set('evidence', params.evidence);
    if (params?.usedInIncident) qs.set('used_in_incident', params.usedInIncident);
    const query = qs.toString();
    return fetchApi<Memory[]>(`/api/memories${query ? '?' + query : ''}`);
  },

  get: (id: number) => fetchApi<MemoryDetail>(`/api/memories/${id}`),

  scopes: () => fetchApi<string[]>('/api/memories/scopes'),

  create: (memory: MemoryInput) =>
    fetchApi<Memory>('/api/memories', {
      method: 'POST',
      body: JSON.stringify({ ...memory, created_by: 'operator' }),
    }),

  update: (id: number, changes: Partial<MemoryInput>) =>
    fetchApi<Memory>(`/api/memories/${id}`, {
      method: 'PUT',
      body: JSON.stringify(changes),
    }),

  delete: (id: number) =>
    fetchApi<void>(`/api/memories/${id}`, {
      method: 'DELETE',
    }),

  // Free operator text → an operator memory; the server drafts the fields.
  fromText: (text: string, scope?: string) =>
    fetchApi<Memory>('/api/memories/from-text', {
      method: 'POST',
      body: JSON.stringify({ text, scope }),
    }),

  // The zip comes back as a Blob fetched with the auth header, so no token
  // goes into a URL.
  exportZip: async (): Promise<Blob> => {
    const response = await fetch(`${API_BASE_URL}/api/memories/export`, {
      headers: getAuthHeaders(),
    });
    if (!response.ok) {
      throw new ApiError(response.status, (await response.text()) || response.statusText);
    }
    return response.blob();
  },
};

// Events feed API
export const eventsApi = {
  list: (params: { from?: number; to?: number; page?: number; perPage?: number; kind?: string; source?: string; search?: string }) => {
    const qs = new URLSearchParams();
    if (params.from !== undefined) qs.set('from', String(params.from));
    if (params.to !== undefined) qs.set('to', String(params.to));
    qs.set('page', String(params.page ?? 1));
    qs.set('per_page', String(params.perPage ?? 50));
    if (params.kind) qs.set('kind', params.kind);
    if (params.source) qs.set('source', params.source);
    if (params.search) qs.set('search', params.search);
    return fetchApi<PaginatedResponse<EventFeedItem>>(`/api/events?${qs.toString()}`);
  },

  // Lightweight incident response projection for the Events page's inline expansion.
  incidentResponse: (uuid: string) =>
    fetchApi<{ uuid: string; title: string; status: string; response: string }>(
      `/api/incidents/${encodeURIComponent(uuid)}/response`,
    ),

  // The same projection for request work (request events).
  requestResponse: (uuid: string) =>
    fetchApi<{ uuid: string; title: string; status: string; response: string }>(
      `/api/requests/${encodeURIComponent(uuid)}/response`,
    ),

  // Fetch the raw payload / original message for a single event on demand.
  raw: (uuid: string) =>
    fetchApi<{ raw?: unknown; original_message?: string; labels?: Record<string, unknown> }>(
      `/api/events/raw?uuid=${encodeURIComponent(uuid)}`,
    ),
};

// Alerts API
export const alertsApi = {
  unlink: (uuid: string) =>
    fetchApi<{ incident_uuid: string }>(`/api/alerts/${encodeURIComponent(uuid)}/unlink`, {
      method: 'POST',
    }),

  // Reassign an alert to a different incident. An empty/omitted target spawns a
  // fresh investigation (equivalent to unlink); a target UUID links the alert to
  // that existing incident.
  move: (uuid: string, targetIncidentUUID?: string) =>
    fetchApi<{ incident_uuid: string }>(`/api/alerts/${encodeURIComponent(uuid)}/move`, {
      method: 'POST',
      body: JSON.stringify({ target_incident_uuid: targetIncidentUUID ?? '' }),
    }),

  // Manually mark a firing alert resolved.
  resolve: (uuid: string) =>
    fetchApi<{ status: string }>(`/api/alerts/${encodeURIComponent(uuid)}/resolve`, {
      method: 'POST',
    }),
};

export { ApiError };
