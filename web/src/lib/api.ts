// Single typed client for the TidyDAV backend. All UI calls go through here.

export interface HealthResponse {
  status: string;
  version: string;
}

export type AccessMode = 'public' | 'auth' | 'both';

export interface SessionUser {
  id: string;
  email: string | null;
  kind: 'oidc' | 'password' | 'secret';
  isAdmin: boolean;
  avatarUrl: string;
}

export interface SessionResponse {
  authenticated: boolean;
  user: SessionUser | null;
  accessMode: AccessMode;
  oidcEnabled: boolean;
  oidcDisplayName: string;
  oidcOnly: boolean;
  registrationEnabled: boolean;
  mailEnabled: boolean;
  accentColor?: string;
  backgroundAnimation: boolean;
}

/** Error thrown for non-2xx API responses, carrying the HTTP status. */
export class ApiError extends Error {
  readonly status: number;

  constructor(status: number, message: string) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

/** Build a query string (incl. leading `?`) from params, skipping empty values. */
export function buildQuery(
  params: Record<string, string | number | boolean | undefined | null>
): string {
  const usp = new URLSearchParams();
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === '') continue;
    usp.set(key, String(value));
  }
  const query = usp.toString();
  return query ? `?${query}` : '';
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(path, {
    ...init,
    credentials: 'same-origin',
    // Merged last: spreading `init` after this would drop the defaults.
    headers: { Accept: 'application/json', ...(init?.headers ?? {}) }
  });

  if (!res.ok) {
    // HTTP/2 has no status text, and plain-text 404s carry no JSON body, so
    // fall back to something the user can act on.
    let message = res.statusText || `HTTP ${res.status}`;
    try {
      const body = (await res.json()) as { error?: string };
      if (body && typeof body.error === 'string') message = body.error;
    } catch {
      // Non-JSON error body — fall back to the status text.
    }
    throw new ApiError(res.status, message);
  }

  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

// ── Feeds ────────────────────────────────────────────────────────────────────

export interface FeedSource {
  url: string;
  username?: string;
  password?: string; // write-only
  hasPassword?: boolean; // read-only
  clearPassword?: boolean; // write-only: drop the stored password
  lastFetchedAt?: string; // read-only: last successful upstream fetch
}

export type RuleType = 'filter' | 'dedup' | 'rename' | 'strip' | 'timezone' | 'expire' | 'alarm';

export interface RuleConfig {
  type: RuleType;
  enabled?: boolean; // omitted = enabled
  matchMode?: 'substring' | 'regex';
  pattern?: string;
  filterMode?: 'blacklist' | 'whitelist';
  fields?: string[];
  field?: string;
  replacement?: string;
  keyFields?: string[];
  target?: string;
  defaultTz?: string;
  days?: number;
  minutesBefore?: number;
  alarmText?: string;
}

export interface NotificationsInput {
  webhookUrl?: string;
  ntfyServer?: string;
  ntfyTopic?: string;
  gotifyServer?: string;
  gotifyToken?: string; // write-only
  triggers?: string[];
  /** Warn after this many hours without a successful source fetch; 0 = off. */
  sourceStaleHours?: number;
}

export interface NotificationsResponse {
  webhookUrl: string;
  ntfyServer: string;
  ntfyTopic: string;
  gotifyServer: string;
  gotifyTokenSet: boolean;
  triggers: string[] | null; // the API omits an empty list
  sourceStaleHours: number;
}

export interface Feed {
  id: string;
  name: string;
  secret: string;
  icsUrl: string;
  sources: FeedSource[];
  rules: RuleConfig[];
  ttlSeconds: number;
  basicAuthUser: string;
  basicAuthEnabled: boolean;
  notifications: NotificationsResponse;
  lastServedAt: string;
  serveCount: number;
  createdAt: string;
  updatedAt: string;
}

export interface NotifyTestInput {
  channel: 'webhook' | 'ntfy' | 'gotify';
  id?: string; // saved feed: reuse its stored Gotify token
  webhookUrl?: string;
  ntfyServer?: string;
  ntfyTopic?: string;
  gotifyServer?: string;
  gotifyToken?: string;
}

export interface FeedInput {
  name: string;
  sources: FeedSource[];
  rules: RuleConfig[];
  ttlSeconds: number;
  basicAuthUser: string;
  basicAuthPassword?: string;
  notifications?: NotificationsInput;
}

export interface EventSummary {
  uid: string;
  summary: string;
  start: string;
  location: string;
  description: string;
}

export interface PreviewResult {
  original: EventSummary[];
  transformed: EventSummary[];
}

export interface SourceCheckResult {
  ok: boolean;
  events: number;
  error?: string;
}

export interface AuditEntry {
  id: number;
  userEmail: string;
  action: string;
  target: string;
  detail: string;
  createdAt: string;
}

export type SyncKind = 'caldav' | 'carddav';
export type SyncDirection = 'a-to-b' | 'b-to-a' | 'bidirectional';
export type SyncConflict = 'newest-wins' | 'source-wins';

export interface SyncJob {
  id: string;
  name: string;
  kind: SyncKind;
  direction: SyncDirection;
  conflict: SyncConflict;
  aUrl: string;
  aUsername: string;
  aPasswordSet: boolean;
  bUrl: string;
  bUsername: string;
  bPasswordSet: boolean;
  intervalSeconds: number;
  enabled: boolean;
  windowStart: string;
  windowEnd: string;
  lastRunAt: string;
  lastStatus: string;
  createdAt: string;
  updatedAt: string;
}

export interface SyncJobInput {
  name: string;
  kind: SyncKind;
  direction: SyncDirection;
  conflict: SyncConflict;
  aUrl: string;
  aUsername?: string;
  aPassword?: string;
  bUrl: string;
  bUsername?: string;
  bPassword?: string;
  intervalSeconds: number;
  enabled: boolean;
  windowStart?: string;
  windowEnd?: string;
}

export interface SyncPreviewEntry {
  uid: string;
  title: string;
  when: string;
}

export interface SyncPreviewResult {
  a: SyncPreviewEntry[];
  b: SyncPreviewEntry[];
  merged: SyncPreviewEntry[];
}

export interface SyncPreviewInput {
  kind: SyncKind;
  direction: SyncDirection;
  conflict?: SyncConflict;
  aUrl: string;
  aUsername?: string;
  aPassword?: string;
  bUrl: string;
  bUsername?: string;
  bPassword?: string;
  windowStart?: string;
  windowEnd?: string;
  weekStart?: string;
}

function jsonBody(method: string, body: unknown): RequestInit {
  return {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body)
  };
}

export const api = {
  health: () => request<HealthResponse>('/health'),
  session: () => request<SessionResponse>('/api/session'),
  login: (email: string, password: string) =>
    request<SessionResponse>('/auth/login', jsonBody('POST', { email, password })),
  register: (email: string, password: string) =>
    request<SessionResponse>('/auth/register', jsonBody('POST', { email, password })),
  /** Creates an anonymous user, signs it in and returns its access key (shown once). */
  createAccessKey: () => request<{ secret: string }>('/auth/secret', { method: 'POST' }),
  loginWithAccessKey: (secret: string) =>
    request<SessionResponse>('/auth/secret/login', jsonBody('POST', { secret })),
  logout: () => request<void>('/auth/logout', { method: 'POST' }),
  requestPasswordReset: (email: string) =>
    request<void>('/auth/reset/request', jsonBody('POST', { email })),
  confirmPasswordReset: (token: string, password: string) =>
    request<void>('/auth/reset/confirm', jsonBody('POST', { token, password })),

  feeds: {
    list: () => request<Feed[]>('/api/feeds'),
    get: (id: string) => request<Feed>(`/api/feeds/${id}`),
    create: (input: FeedInput) => request<Feed>('/api/feeds', jsonBody('POST', input)),
    update: (id: string, input: FeedInput) =>
      request<Feed>(`/api/feeds/${id}`, jsonBody('PUT', input)),
    remove: (id: string) => request<void>(`/api/feeds/${id}`, { method: 'DELETE' }),
    /** Replaces the calendar's secret-id; the response carries the new icsUrl. */
    rotateSecret: (id: string) =>
      request<Feed>(`/api/feeds/${id}/rotate-secret`, { method: 'POST' }),
    preview: (input: FeedInput, id?: string) =>
      request<PreviewResult>('/api/feeds/preview', jsonBody('POST', id ? { ...input, id } : input)),
    previewSaved: (id: string) => request<PreviewResult>(`/api/feeds/${id}/preview`),
    checkSource: (input: { url: string; username?: string; password?: string; id?: string }) =>
      request<SourceCheckResult>('/api/feeds/source-check', jsonBody('POST', input))
  },

  notifyTest: (input: NotifyTestInput) =>
    request<void>('/api/notify/test', jsonBody('POST', input)),

  audit: {
    list: () => request<AuditEntry[]>('/api/audit')
  },

  sync: {
    list: () => request<SyncJob[]>('/api/sync'),
    get: (id: string) => request<SyncJob>(`/api/sync/${id}`),
    create: (input: SyncJobInput) => request<SyncJob>('/api/sync', jsonBody('POST', input)),
    update: (id: string, input: SyncJobInput) =>
      request<SyncJob>(`/api/sync/${id}`, jsonBody('PUT', input)),
    remove: (id: string) => request<void>(`/api/sync/${id}`, { method: 'DELETE' }),
    run: (id: string) => request<SyncJob>(`/api/sync/${id}/run`, { method: 'POST' }),
    resetState: (id: string) => request<SyncJob>(`/api/sync/${id}/reset`, { method: 'POST' }),
    preview: (input: SyncPreviewInput, id?: string) =>
      request<SyncPreviewResult>(
        '/api/sync/preview',
        jsonBody('POST', id ? { ...input, id } : input)
      ),
    previewSaved: (id: string, week?: string) =>
      request<SyncPreviewResult>(`/api/sync/${id}/preview${buildQuery({ week })}`)
  }
};
