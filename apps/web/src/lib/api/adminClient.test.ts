import { describe, it, expect, vi } from 'vitest';
import { AdminClient, adminScopedFetch } from './adminClient';
import { ApiError } from './marketData';

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });
}

const notFound = () => jsonResponse(404, { error: { code: 'not_found', message: 'Not Found' } });

describe('AdminClient', () => {
  it('isAdmin is true on 200 and false on the API 404', async () => {
    const ok = new AdminClient({
      getToken: async () => 't',
      baseUrl: 'https://api.test',
      fetchImpl: vi.fn().mockResolvedValue(jsonResponse(200, { id: 'user_a' })),
    });
    await expect(ok.isAdmin()).resolves.toBe(true);
    const no = new AdminClient({
      getToken: async () => 't',
      baseUrl: 'https://api.test',
      fetchImpl: vi.fn().mockResolvedValue(notFound()),
    });
    await expect(no.isAdmin()).resolves.toBe(false);
  });

  it('isAdmin rethrows anything other than 404', async () => {
    const client = new AdminClient({
      getToken: async () => 't',
      baseUrl: 'https://api.test',
      fetchImpl: vi
        .fn()
        .mockResolvedValue(
          jsonResponse(500, { error: { code: 'internal_error', message: 'boom' } }),
        ),
    });
    await expect(client.isAdmin()).rejects.toBeInstanceOf(ApiError);
  });

  it('sends the bearer token and builds list and ban paths', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(jsonResponse(200, { users: [], totalCount: 0 }));
    const client = new AdminClient({
      getToken: async () => 'tok',
      baseUrl: 'https://api.test/',
      fetchImpl,
    });
    await client.listUsers({ offset: 50, limit: 25, query: 'a@b.c' });
    const [url, init] = fetchImpl.mock.calls[0]!;
    expect(url).toBe('https://api.test/v1/admin/users?offset=50&limit=25&query=a%40b.c');
    expect(new Headers(init.headers).get('authorization')).toBe('Bearer tok');

    fetchImpl.mockResolvedValue(jsonResponse(200, { user: { id: 'user_x' }, botStopped: true }));
    await client.ban('user_x');
    expect(fetchImpl.mock.calls[1]![0]).toBe('https://api.test/v1/admin/users/user_x/ban');
    expect(fetchImpl.mock.calls[1]![1].method).toBe('POST');
  });

  it('surfaces the error code', async () => {
    const client = new AdminClient({
      getToken: async () => 't',
      baseUrl: 'https://api.test',
      fetchImpl: vi
        .fn()
        .mockResolvedValue(
          jsonResponse(400, { error: { code: 'ADMIN_CANNOT_BAN_ADMIN', message: 'no' } }),
        ),
    });
    await expect(client.ban('user_admin')).rejects.toMatchObject({
      status: 400,
      code: 'ADMIN_CANNOT_BAN_ADMIN',
    });
  });
});

describe('adminScopedFetch', () => {
  it('rewrites a user path to the admin path, keeping the query', async () => {
    const inner = vi.fn().mockResolvedValue(jsonResponse(200, {}));
    const scoped = adminScopedFetch('user_x', inner);
    await scoped('https://api.test/v1/paper/bot/decisions?limit=20', { method: 'GET' });
    expect(inner).toHaveBeenCalledWith(
      'https://api.test/v1/admin/users/user_x/paper/bot/decisions?limit=20',
      { method: 'GET' },
    );
  });

  it('handles a relative base URL', async () => {
    const inner = vi.fn().mockResolvedValue(jsonResponse(200, {}));
    await adminScopedFetch('user_x', inner)('/v1/settings');
    expect(inner.mock.calls[0]![0]).toBe('/v1/admin/users/user_x/settings');
  });

  it('refuses paths outside /v1 and admin paths', async () => {
    const inner = vi.fn();
    const scoped = adminScopedFetch('user_x', inner);
    await expect(scoped('https://api.test/livez')).rejects.toThrow();
    await expect(scoped('https://api.test/v1/admin/users')).rejects.toThrow();
    expect(inner).not.toHaveBeenCalled();
  });
});
