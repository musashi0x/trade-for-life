import { describe, expect, it } from 'vitest';
import type { TimeframeAnalysis } from '@/types';
import { buildLadder, confirmationTag, ladderSlotStyles } from './ladder';

function analysis(
  timeframe: TimeframeAnalysis['timeframe'],
  state: TimeframeAnalysis['state'],
): TimeframeAnalysis {
  return {
    timeframe,
    state,
    emaValues: [1, 2, 3, 4, 5],
    alignment: {
      direction: state.includes('UP') ? 'UP' : state.includes('DOWN') ? 'DOWN' : null,
      candlesSinceAlignment: 2,
      alignedSinceCloseTime: 1,
      saturated: false,
    },
    crossedOnLastCandle: false,
    emaDistance: 0.01,
    inTouchBand: false,
    lastClose: 10,
    lastCandleOpenTime: 1,
    insufficientHistory: false,
  };
}

describe('buildLadder', () => {
  it('keeps five fixed slots even when analyses are missing', () => {
    const slots = buildLadder(
      { '1h': analysis('1h', 'FORMING_UP') },
      '1h',
    );
    expect(slots).toHaveLength(5);
    expect(slots.map((s) => s.timeframe)).toEqual(['5m', '15m', '1h', '4h', '1d']);
    expect(slots[0]!.kind).toBe('missing');
    expect(slots[2]!.kind).toBe('forming_up');
    expect(slots[2]!.anchorOrAbove).toBe(true);
    expect(slots[0]!.anchorOrAbove).toBe(false);
  });

  it('marks short history distinctly from missing', () => {
    const short = analysis('5m', 'NEUTRAL');
    short.insufficientHistory = true;
    const slots = buildLadder({ '5m': short }, '1h');
    expect(slots[0]!.kind).toBe('short');
  });
});

describe('confirmationTag', () => {
  it('labels unconfirmed rows as NO ALERT', () => {
    expect(confirmationTag(null).label).toBe('NO ALERT');
  });

  it('formats multi-timeframe tags', () => {
    const tag = confirmationTag({
      direction: 'UP',
      timeframes: ['1h', '4h'],
      freshestCandlesSinceAlignment: 1,
    });
    expect(tag.label).toBe('▲ 1h+4h');
  });
});

describe('ladderSlotStyles', () => {
  it('uses greys for non-directional slots', () => {
    expect(ladderSlotStyles('missing').fg).toContain('faint');
    expect(ladderSlotStyles('neutral').fg).toContain('dim');
  });
});
