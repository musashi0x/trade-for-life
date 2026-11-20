import type {
  AdminAuditResponse,
  AdminBanResponse,
  AdminOverview,
  AdminUser,
  AdminUserFilter,
  AdminUserListResponse,
} from '@trade-for-life/contracts';
import { ApiError, API_BASE_URL, type TokenSource } from './marketData';

export interface AdminClientOptions {
  getToken: TokenSource;
  baseUrl?: string;
  fetchImpl?: typeof fetch;
}

/**
 * Talks to `/v1/admin`. The API decides who is an admin from the verified session alone and
 * answers 404 to everyone else; this client only turns that 404 into "not an admin".
 */
export class AdminClient {
  private readonly getToken: TokenSource;
  private readonly baseUrl: string;
  private readonly fetchImpl: typeof fetch;

  constructor(options: AdminClientOptions) {
    this.getToken = options.getToken;
    this.baseUrl = (options.baseUrl ?? API_BASE_URL).replace(/\/$/, '');
    this.fetchImpl = options.fetchImpl ?? globalThis.fetch.bind(globalThis);
  }

  private async request<T>(path: string, init: RequestInit = {}): Promise<T> {
    const token = await this.getToken();
    if (!token) throw new Error('not signed in');
    const headers = new Headers(init.headers);
    headers.set('authorization', `Bearer ${token}`);
    headers.set('accept', 'application/json');
    if (init.body !== undefined) headers.set('content-type', 'application/json');

    const response = await this.fetchImpl(`${this.baseUrl}/v1/admin${path}`, { ...init, headers });
    if (response.ok) return (await response.json()) as T;
    throw await toApiError(response);
  }

  /** True when the caller is an admin; false on the API's 404 for everyone else. */
  async isAdmin(): Promise<boolean> {
    try {
      await this.request<{ id: string }>('/me');
      return true;
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) return false;
      throw error;
    }
  }

  listUsers(
    params: {
      offset?: number;
      limit?: number;
      query?: string;
      filter?: AdminUserFilter | null;
    } = {},
  ): Promise<AdminUserListResponse> {
    const q = new URLSearchParams();
    if (params.offset) q.set('offset', String(params.offset));
    if (params.limit) q.set('limit', String(params.limit));
    if (params.query) q.set('query', params.query);
    if (params.filter) q.set('filter', params.filter);
    const suffix = q.size > 0 ? `?${q}` : '';
    return this.request(`/users${suffix}`);
  }

  getOverview(): Promise<AdminOverview> {
    return this.request('/overview');
  }

  getUser(userId: string): Promise<AdminUser> {
    return this.request(`/users/${encodeURIComponent(userId)}`);
  }

  ban(userId: string): Promise<AdminBanResponse> {
    return this.request(`/users/${encodeURIComponent(userId)}/ban`, { method: 'POST' });
  }

  unban(userId: string): Promise<{ user: AdminUser }> {
    return this.request(`/users/${encodeURIComponent(userId)}/unban`, { method: 'POST' });
  }

  listAudit(
    params: { target?: string; before?: number | null; limit?: number } = {},
  ): Promise<AdminAuditResponse> {
    const q = new URLSearchParams();
    if (params.target) q.set('target', params.target);
    if (params.before) q.set('before', String(params.before));
    if (params.limit) q.set('limit', String(params.limit));
    const suffix = q.size > 0 ? `?${q}` : '';
    return this.request(`/audit${suffix}`);
  }
}

/**
 * A fetch that sends a user client's `/v1/...` requests to `/v1/admin/users/:userId/...`
 * instead, so the existing account, paper, futures and Telegram clients (and the forms built
 * on them) work on another user's data. The API serves only its explicit admin route table;
 * anything else is a 404.
 */
export function adminScopedFetch(
  userId: string,
  fetchImpl: typeof fetch = globalThis.fetch.bind(globalThis),
): typeof fetch {
  const prefix = `/v1/admin/users/${encodeURIComponent(userId)}/`;
  return (input, init) => {
    const raw = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    const url = new URL(raw, 'http://relative.invalid');
    if (!url.pathname.startsWith('/v1/') || url.pathname.startsWith('/v1/admin/')) {
      return Promise.reject(new Error(`admin-scoped fetch refused ${url.pathname}`));
    }
    url.pathname = prefix + url.pathname.slice('/v1/'.length);
    const target =
      url.origin === 'http://relative.invalid' ? `${url.pathname}${url.search}` : url.href;
    return fetchImpl(target, init);
  };
}

async function toApiError(response: Response): Promise<ApiError> {
  try {
    const body = (await response.json()) as {
      error?: { code?: string; message?: string; details?: Record<string, unknown> };
    };
    return new ApiError(
      body.error?.message ?? response.statusText,
      response.status,
      body.error?.code ?? '',
      body.error?.details,
    );
  } catch {
    return new ApiError(response.statusText || 'request failed', response.status, '');
  }
}
