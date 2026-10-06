import { describe, it, expect } from 'vitest';
import type { NewsItem } from '@trade-for-life/contracts';
import { NEWS_PAGE_SIZE, NEWS_POLL_MS, appendOlderNews, mergeNewestNews, safeHref } from './feed';

function item(id: string, publishedAt = '2026-10-01T12:00:00Z', symbols: string[] = []): NewsItem {
  return {
    id,
    source: 'coindesk',
    sourceName: 'CoinDesk',
    title: `Headline ${id}`,
    url: `https://example.com/${id}`,
    category: 'news',
    symbols,
    publishedAt,
  };
}

const ids = (rows: NewsItem[]) => rows.map((r) => r.id);

describe('constants', () => {
  it('polls every minute and pages in fifties', () => {
    expect(NEWS_POLL_MS).toBe(60_000);
    expect(NEWS_PAGE_SIZE).toBe(50);
  });
});

describe('mergeNewestNews', () => {
  it('puts unseen items on top in publish order and reports them', () => {
    const shown = [item('2', '2026-10-01T10:00:00Z'), item('1', '2026-10-01T09:00:00Z')];
    const polled = [
      item('4', '2026-10-01T12:00:00Z'),
      item('3', '2026-10-01T11:00:00Z'),
      item('2', '2026-10-01T10:00:00Z'),
    ];
    const { merged, added } = mergeNewestNews(shown, polled);
    expect(ids(merged)).toEqual(['4', '3', '2', '1']);
    expect(added).toEqual(['4', '3']);
  });

  it('places a late older item in its slot rather than on top', () => {
    const shown = [
      item('30', '2026-10-01T12:00:00Z'),
      item('20', '2026-10-01T10:00:00Z'),
      item('10', '2026-10-01T08:00:00Z'),
    ];
    // Id 25 was stored late, but it was published between the first two.
    const { merged, added } = mergeNewestNews(shown, [item('25', '2026-10-01T11:00:00Z')]);
    expect(ids(merged)).toEqual(['30', '25', '20', '10']);
    expect(added).toEqual(['25']);
  });

  it('breaks a publish-time tie by id, newest id first, comparing ids as numbers', () => {
    const at = '2026-10-01T12:00:00Z';
    const { merged } = mergeNewestNews([item('9', at)], [item('10', at), item('100', at)]);
    expect(ids(merged)).toEqual(['100', '10', '9']);
  });

  it('orders non-numeric ids deterministically instead of throwing', () => {
    const at = '2026-10-01T12:00:00Z';
    const { merged } = mergeNewestNews([item('abc', at)], [item('abd', at)]);
    expect(ids(merged)).toEqual(['abd', 'abc']);
  });

  it('changes nothing when the poll holds only known items', () => {
    const shown = [item('2', '2026-10-01T10:00:00Z'), item('1', '2026-10-01T09:00:00Z')];
    const { merged, added } = mergeNewestNews(shown, [item('2', '2026-10-01T10:00:00Z')]);
    expect(ids(merged)).toEqual(['2', '1']);
    expect(added).toEqual([]);
  });

  it('keeps older items that fell off the polled page', () => {
    const shown = Array.from({ length: 3 }, (_, i) =>
      item(`old${i}`, `2026-09-0${i + 1}T00:00:00Z`),
    );
    const { merged } = mergeNewestNews(shown, [item('new', '2026-10-01T00:00:00Z')]);
    expect(merged).toHaveLength(4);
    expect(ids(merged)[0]).toBe('new');
  });

  it('counts an id repeated within one poll once', () => {
    const { merged, added } = mergeNewestNews([], [item('1'), item('1')]);
    expect(ids(merged)).toEqual(['1']);
    expect(added).toEqual(['1']);
  });

  it('sorts an unparsable publish time last', () => {
    const { merged } = mergeNewestNews(
      [item('1', 'not a date')],
      [item('2', '2020-01-01T00:00:00Z')],
    );
    expect(ids(merged)).toEqual(['2', '1']);
  });

  it('does not mutate its inputs', () => {
    const shown = [item('1', '2026-10-01T09:00:00Z')];
    const polled = [item('3', '2026-10-01T11:00:00Z'), item('2', '2026-10-01T10:00:00Z')];
    mergeNewestNews(shown, polled);
    expect(ids(shown)).toEqual(['1']);
    expect(ids(polled)).toEqual(['3', '2']);
  });
});

describe('appendOlderNews', () => {
  it('appends below and drops items already shown', () => {
    const merged = appendOlderNews([item('3'), item('2')], [item('2'), item('1')]);
    expect(ids(merged)).toEqual(['3', '2', '1']);
  });
});

describe('safeHref', () => {
  it('passes http and https URLs through unchanged', () => {
    expect(safeHref('https://example.com/a?b=1#c')).toBe('https://example.com/a?b=1#c');
    expect(safeHref('http://example.com/a')).toBe('http://example.com/a');
    expect(safeHref('HTTPS://EXAMPLE.COM/')).toBe('HTTPS://EXAMPLE.COM/');
  });

  it('rejects other schemes even though they parse', () => {
    expect(safeHref('javascript:alert(1)')).toBeNull();
    expect(safeHref('JaVaScRiPt:alert(1)')).toBeNull();
    expect(safeHref('java\nscript:alert(1)')).toBeNull();
    expect(safeHref('data:text/html,<script>alert(1)</script>')).toBeNull();
    expect(safeHref('file:///etc/passwd')).toBeNull();
    expect(safeHref('ftp://example.com/x')).toBeNull();
    expect(safeHref('mailto:a@example.com')).toBeNull();
  });

  it('rejects relative, protocol-relative and unparsable strings', () => {
    expect(safeHref('/relative/path')).toBeNull();
    expect(safeHref('example.com/no-scheme')).toBeNull();
    expect(safeHref('//example.com/x')).toBeNull();
    expect(safeHref('not a url')).toBeNull();
    expect(safeHref('')).toBeNull();
  });
});
