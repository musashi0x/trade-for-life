import { describe, expect, it } from 'vitest';
import type {
  PaperFuturesOrder,
  PaperFuturesPosition,
  SignalBotConfig,
} from '@trade-for-life/contracts';
import { botPositions, botRisk, openPnl, withBotDefaults } from './bot';

const base = {
  marginUsdt: '100',
  leverage: '3',
  maxPositions: '5',
  stopLossPct: '2',
  takeProfitPct: '4',
};

describe('botRisk', () => {
  it('sizes one position and the worst case for the defaults', () => {
    expect(botRisk(base)).toEqual({
      notional: '300',
      maxMargin: '500',
      lossAtStop: '6',
      profitAtTarget: '12',
      rewardRisk: '2',
      liquidationPct: '30.8333',
      stopInsideLiquidation: true,
    });
  });

  it('flags a stop-loss at or past liquidation, as the server refuses it', () => {
    expect(botRisk({ ...base, leverage: '20', stopLossPct: '2.5' })).toMatchObject({
      liquidationPct: '2.5',
      stopInsideLiquidation: false,
    });
    expect(botRisk({ ...base, leverage: '20', stopLossPct: '2.4' }).stopInsideLiquidation).toBe(
      true,
    );
  });

  it('leaves out what incomplete input cannot answer', () => {
    const r = botRisk({ ...base, leverage: '2.5', stopLossPct: '' });
    expect(r.notional).toBeNull();
    expect(r.liquidationPct).toBeNull();
    expect(r.lossAtStop).toBeNull();
    expect(r.rewardRisk).toBeNull();
    expect(r.stopInsideLiquidation).toBeNull();
    expect(r.maxMargin).toBe('500');
  });
});

describe('botPositions', () => {
  const pos = (id: string, symbol: string, pnl: string) =>
    ({ id, symbol, unrealizedPnl: pnl }) as PaperFuturesPosition;
  const order = (symbol: string, clientOrderId: string, type: string, stopPrice: string) =>
    ({ symbol, clientOrderId, type, stopPrice }) as PaperFuturesOrder;

  it('keeps positions with a bot exit and reads their trigger prices', () => {
    const positions = [
      pos('a', 'ETHUSDT', '5'),
      pos('b', 'BTCUSDT', '-2'),
      pos('c', 'SOLUSDT', '1'),
    ];
    const orders = [
      order('ETHUSDT', 'bot-abc-sl', 'STOP_MARKET', '1960'),
      order('ETHUSDT', 'bot-abc-tp', 'TAKE_PROFIT_MARKET', '2080'),
      order('BTCUSDT', 'web-1', 'STOP_MARKET', '60000'),
      order('SOLUSDT', 'bot-def-tp', 'TAKE_PROFIT_MARKET', '150'),
    ];
    const got = botPositions(positions, orders);
    expect(got.map((b) => [b.position.id, b.stopPrice, b.takeProfitPrice])).toEqual([
      ['a', '1960', '2080'],
      ['c', null, '150'],
    ]);
    expect(openPnl(got.map((b) => b.position))).toEqual({ count: 2, pnl: '6' });
  });
});

describe('withBotDefaults', () => {
  it('fills the options an older API leaves out, and keeps the ones it sends', () => {
    const old = { enabled: true, timeframe: '4h' } as SignalBotConfig;
    expect(withBotDefaults(old)).toMatchObject({
      direction: 'BOTH',
      symbolScope: 'WATCHLIST',
      onOpposite: 'REVERSE',
      entryBollinger: false,
      minVolumeRatio: '0',
      trailingStop: 'OFF',
    });
    expect(
      withBotDefaults({
        ...old,
        direction: 'SHORT',
        symbolScope: 'ALL',
        onOpposite: 'IGNORE',
        entryBollinger: true,
        minVolumeRatio: '1.5',
        trailingStop: 'EMA7',
      }),
    ).toMatchObject({
      direction: 'SHORT',
      symbolScope: 'ALL',
      onOpposite: 'IGNORE',
      entryBollinger: true,
      minVolumeRatio: '1.5',
      trailingStop: 'EMA7',
    });
  });
});
