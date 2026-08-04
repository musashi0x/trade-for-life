import { afterEach, describe, expect, it, vi } from 'vitest';
import { deliverAlert, notificationPayload } from './delivery';
import type { Alert } from '@/types';

const alert: Alert = {
  id: 'a1',
  type: 'MTF_TREND',
  symbol: 'BTCUSDT',
  timeframes: ['1h', '4h'],
  direction: 'UP',
  candleOpenTime: 1_000,
  emaDistance: 0.002,
  price: 100,
  firedAt: 2_000,
  suppressed: false,
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('deliverAlert', () => {
  it('always delivers in-app', () => {
    const showInApp = vi.fn();
    const result = deliverAlert(alert, { showInApp }, 'denied');

    expect(showInApp).toHaveBeenCalledWith(alert);
    expect(result).toEqual({ inApp: true, notification: false });
  });

  it('posts a notification when permission is granted', () => {
    const postNotification = vi.fn();
    const result = deliverAlert(alert, { showInApp: vi.fn(), postNotification }, 'granted');

    expect(postNotification).toHaveBeenCalledWith(alert);
    expect(result.notification).toBe(true);
  });

  it('skips the notification when permission is denied', () => {
    const postNotification = vi.fn();
    deliverAlert(alert, { showInApp: vi.fn(), postNotification }, 'denied');

    expect(postNotification).not.toHaveBeenCalled();
  });

  it('skips the notification when the API is unsupported', () => {
    const postNotification = vi.fn();
    deliverAlert(alert, { showInApp: vi.fn(), postNotification }, 'unsupported');

    expect(postNotification).not.toHaveBeenCalled();
  });

  it('still delivers in-app when the notification throws', () => {
    const showInApp = vi.fn();
    const result = deliverAlert(
      alert,
      {
        showInApp,
        postNotification: () => {
          throw new Error('notification blocked');
        },
      },
      'granted',
    );

    expect(showInApp).toHaveBeenCalled();
    expect(result.inApp).toBe(true);
    expect(result.notification).toBe(false);
    expect(result.notificationError).toBe('notification blocked');
  });

  it('reports in-app failure without throwing', () => {
    const result = deliverAlert(
      alert,
      {
        showInApp: () => {
          throw new Error('render failed');
        },
      },
      'denied',
    );

    expect(result.inApp).toBe(false);
  });

  it('never touches an audio API', () => {
    const AudioContext = vi.fn();
    const Audio = vi.fn();
    vi.stubGlobal('AudioContext', AudioContext);
    vi.stubGlobal('webkitAudioContext', AudioContext);
    vi.stubGlobal('Audio', Audio);

    deliverAlert(alert, { showInApp: vi.fn(), postNotification: vi.fn() }, 'granted');

    expect(AudioContext).not.toHaveBeenCalled();
    expect(Audio).not.toHaveBeenCalled();
  });
});

describe('notificationPayload', () => {
  it('titles the notification with the symbol and names every covered timeframe', () => {
    const { title, options } = notificationPayload(alert);

    expect(title).toBe('BTCUSDT');
    expect(options.body).toBe('BTCUSDT up trend confirmed on 1h + 4h');
  });

  it('tags a multi-timeframe alert on the shared scope so repeats collapse', () => {
    expect(notificationPayload(alert).options.tag).toBe('BTCUSDT-*-MTF_TREND');
  });

  it('tags a single-timeframe alert on its own timeframe', () => {
    const cross: Alert = {
      ...alert,
      type: 'EMA_CROSS',
      timeframe: '4h',
      timeframes: ['4h'],
      withStructure: true,
    };

    expect(notificationPayload(cross).options.tag).toBe('BTCUSDT-4h-EMA_CROSS');
  });

  it('requests a silent notification, since this app has no audio channel', () => {
    expect(notificationPayload(alert).options.silent).toBe(true);
  });
});
