import { describe, expect, it } from 'vitest';
import {
  countText,
  emptyMessage,
  filterApplied,
  isPostgresFilter,
  parseFilter,
  parsePage,
  pnlText,
} from './overview';

describe('admin overview helpers', () => {
  it('parses only known filters', () => {
    expect(parseFilter('bot_on')).toBe('bot_on');
    expect(parseFilter('banned')).toBe('banned');
    expect(parseFilter('all')).toBeNull();
    expect(parseFilter('rich')).toBeNull();
    expect(parseFilter(null)).toBeNull();
  });

  it('parses pages from 1', () => {
    expect(parsePage('3')).toBe(3);
    expect(parsePage('0')).toBe(1);
    expect(parsePage('2.5')).toBe(1);
    expect(parsePage(null)).toBe(1);
  });

  it('treats banned as the one Clerk filter', () => {
    expect(isPostgresFilter('banned')).toBe(false);
    expect(isPostgresFilter(null)).toBe(false);
    expect(isPostgresFilter('telegram')).toBe(true);
  });

  it('labels a list filtered only when the API echoes the filter', () => {
    expect(filterApplied('bot_on', 'bot_on')).toBe(true);
    expect(filterApplied('bot_on', undefined)).toBe(false);
    expect(filterApplied('bot_on', null)).toBe(false);
    expect(filterApplied(null, null)).toBe(false);
  });

  it('signs PnL and blanks missing values', () => {
    expect(pnlText('-12.5')).toBe('-12.50 USDT');
    expect(pnlText('9')).toBe('+9.00 USDT');
    expect(pnlText('0')).toBe('0.00 USDT');
    expect(pnlText(null)).toBe('—');
    expect(countText(null)).toBe('—');
    expect(countText(1234)).toBe('1,234');
  });

  it('says why a list is empty', () => {
    expect(emptyMessage('telegram', '')).toBe('No user has Telegram linked.');
    expect(emptyMessage(null, 'alice')).toBe('No users match "alice".');
    expect(emptyMessage(null, '')).toBe('No users match.');
  });
});
