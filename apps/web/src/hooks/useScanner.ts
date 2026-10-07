'use client';

import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react';
import type {
  Alert,
  Candle,
  PersistedState,
  ScanProgress,
  ScanResult,
  ScannerSettings,
  Timeframe,
} from '@/types';
import { MarketDataClient, type ApiClientState } from '@/lib/api/marketData';
import { KlineCache } from '@/lib/binance/klineCache';
import { KlineStream, type ConnectionStatus } from '@/lib/binance/klineStream';
import { ScanEngine, type SymbolUpdate } from '@/lib/scanner/scanEngine';
import { AlertDeduper, evaluateAlerts } from '@/lib/alerts/alertEngine';
import {
  deliverAlert,
  notificationPayload,
  notificationPermission,
  type NotificationPermissionState,
} from '@/lib/alerts/delivery';
import { permissionStore } from '@/lib/alerts/permissionStore';
import { accountStore, type StorageMode } from '@/lib/storage/accountStore';
import type { ExpiryMap } from '@/lib/watchlist/expiry';
import { useAccountSync } from './useAccountSync';
import { useServerScan } from './useServerScan';
import { useSessionToken } from './useSessionToken';
import { ScanClient, matchesServerScan, type ScanFreshness } from '@/lib/api/scanClient';
import { addSymbol, removeSymbol } from '@/lib/storage/watchlist';

const MAX_FEED_ENTRIES = 200;

/**
 * How often the backend's upstream status is polled.
 *
 * The scan cycle is a minute, and the status only changes when Binance rate-limits the
 * backend or Redis goes away — both conditions a user should see within a cycle, neither
 * worth a request every few seconds.
 */
const STATUS_POLL_MS = 30_000;

export interface ScannerBanner {
  kind: 'info' | 'warn' | 'error';
  message: string;
}

export interface UseScannerValue {
  /**
   * Forming screener rows (the middle-column default list). Symbols that are not forming
   * a trend are omitted — use `resolveResult` / `knownResults` for those.
   */
  results: ScanResult[];
  /**
   * Last-known row for every symbol classified this session, forming or not. Powers the
   * watchlist tab and focus pane when a pair leaves the forming list.
   */
  knownResults: ScanResult[];
  /** Look up one symbol's last-known row (forming or not). */
  resolveResult: (symbol: string) => ScanResult | null;
  /** Closed candles for one symbol and timeframe, cache-first. Powers the focus chart. */
  loadCandles: (symbol: string, timeframe: Timeframe) => Promise<Candle[]>;
  /** Cached candles only, never a fetch. Powers the list's row sparklines. */
  peekCandles: (symbol: string, timeframe: Timeframe) => Candle[] | null;
  progress: ScanProgress;
  universeSize: number;
  /** Client-side request state plus the backend's own view of upstream health. */
  api: ApiClientState | null;
  /** Where the watchlist and settings are being read from and written to. */
  storage: {
    mode: StorageMode;
    loading: boolean;
    accountEmpty: boolean;
    /** The watchlist went empty while its rows were expiring, rather than being emptied by hand. */
    emptiedByExpiry: boolean;
  };
  /** Freshness of the backend's shared scan results, or null when it is not being read. */
  serverScan: ScanFreshness | null;
  connection: ConnectionStatus;
  watchlist: string[];
  /**
   * When each watched symbol will be swept, for the rows that expire at all. Empty when
   * retention is off on the server or the watchlist is local to this browser.
   */
  watchlistExpiries: ExpiryMap;
  settings: ScannerSettings;
  alerts: Alert[];
  banner: ScannerBanner | null;
  notificationPermission: NotificationPermissionState;
  errors: string[];

  start: () => void;
  pause: () => void;
  resume: () => void;
  toggleWatch: (symbol: string) => void;
  /** Resets a watched symbol's retention clock, which is how a user keeps it. */
  keepWatch: (symbol: string) => void;
  updateSettings: (patch: Partial<ScannerSettings>) => void;
  enableNotifications: () => Promise<void>;
  clearAlerts: () => void;
  dismissBanner: () => void;
  importState: (state: PersistedState) => void;
  exportState: () => PersistedState;
}

let alertCounter = 0;
function nextAlertId(): string {
  alertCounter += 1;
  return `alert-${alertCounter}`;
}

export function useScanner(): UseScannerValue {
  // Keeps the store pointed at the right backend for the current session.
  useAccountSync();

  // The watchlist is external state — localStorage when anonymous, the backend when signed
  // in — so it is read through useSyncExternalStore rather than a load-then-setState
  // effect. That also gives a stable server snapshot for hydration.
  const store = useSyncExternalStore(
    accountStore.subscribe,
    accountStore.getSnapshot,
    accountStore.getServerSnapshot,
  );
  const persisted: PersistedState = store.state;

  const [results, setResults] = useState<ScanResult[]>([]);
  const [knownResults, setKnownResults] = useState<ScanResult[]>([]);
  const [progress, setProgress] = useState<ScanProgress>({
    phase: 'idle',
    processed: 0,
    total: 0,
    errored: 0,
    excludedNotForming: 0,
    excludedInsufficientHistory: 0,
    lastCompletedAt: null,
  });
  const [universeSize, setUniverseSize] = useState(0);
  const [api, setApi] = useState<ApiClientState | null>(null);
  const [connection, setConnection] = useState<ConnectionStatus>('idle');
  const [alerts, setAlerts] = useState<Alert[]>([]);
  const [localBanner, setLocalBanner] = useState<ScannerBanner | null>(null);
  const [errors, setErrors] = useState<string[]>([]);

  const permission: NotificationPermissionState = useSyncExternalStore(
    permissionStore.subscribe,
    permissionStore.getSnapshot,
    permissionStore.getServerSnapshot,
  );

  // A storage problem reported by the store outranks a transient local message.
  const banner: ScannerBanner | null = useMemo(
    () => (store.problem ? { kind: 'warn', message: store.problem } : localBanner),
    [store.problem, localBanner],
  );

  // Reads only the freshness of the server's results. Once the first sweep completes the
  // screener on screen is this browser's own computation; the server's rows stand in only
  // before then, and only when both sides classify with the same settings.
  const serverScan = useServerScan(persisted.settings.enabledTimeframes);

  const storage = useMemo(
    () => ({
      mode: store.mode,
      loading: store.loading,
      accountEmpty: store.accountEmpty,
      emptiedByExpiry: store.emptiedByExpiry,
    }),
    [store.mode, store.loading, store.accountEmpty, store.emptiedByExpiry],
  );

  const engineRef = useRef<ScanEngine | null>(null);
  const streamRef = useRef<KlineStream | null>(null);
  const deduperRef = useRef<AlertDeduper>(new AlertDeduper());
  const clientRef = useRef<MarketDataClient | null>(null);
  const cacheRef = useRef<KlineCache | null>(null);

  const getSessionToken = useSessionToken();
  const tokenRef = useRef(getSessionToken);
  useEffect(() => {
    tokenRef.current = getSessionToken;
  }, [getSessionToken]);

  /**
   * True while the screen shows the server's rows in place of this browser's own.
   *
   * A cold sweep shows nothing until every series is fetched — tens of seconds under the
   * per-address rate limit — while the worker already holds the same answer. Its rows fill
   * the screen until the first sweep completes; partial engine output never replaces them,
   * so the list does not shrink to a handful of rows and grow back.
   */
  const seededRef = useRef(false);
  const firstCycleDoneRef = useRef(false);

  /** Pull forming + known catalogs from the engine in one place so every path stays aligned. */
  const publishEngineState = useCallback((engine: ScanEngine) => {
    if (seededRef.current) return;
    setResults(engine.getResults());
    setKnownResults(engine.getKnownResults());
  }, []);

  const resolveResult = useCallback((symbol: string): ScanResult | null => {
    const upper = symbol.trim().toUpperCase();
    // Prefer the live engine when mounted; fall back to the last published catalog.
    const live = engineRef.current?.getKnownResult(upper);
    if (live) return live;
    return knownResults.find((r) => r.symbol === upper) ?? null;
  }, [knownResults]);

  const pushAlert = useCallback((alert: Alert) => {
    setAlerts((current) => [alert, ...current].slice(0, MAX_FEED_ENTRIES));
  }, []);

  const raiseAlerts = useCallback(
    (update: SymbolUpdate) => {
      const { settings, symbols } = accountStore.getSnapshot().state;
      const watched = symbols.includes(update.symbol);

      for (const candidate of evaluateAlerts({
        symbol: update.symbol,
        previous: update.previous,
        current: update.current,
        previousMtf: update.previousMtf,
        currentMtf: update.currentMtf,
        isWatched: watched,
        settings,
      })) {
        const decision = deduperRef.current.decide(candidate, settings);
        if (!decision.deliver && decision.reason === 'duplicate') continue;

        const alert: Alert = {
          ...candidate,
          id: nextAlertId(),
          firedAt: Date.now(),
          suppressed: !decision.deliver,
          suppressedReason: decision.deliver ? undefined : decision.reason,
        };

        pushAlert(alert);
        if (!decision.deliver) continue;

        deliverAlert(
          alert,
          {
            showInApp: () => {
              /* The feed entry above is the in-app channel. */
            },
            postNotification: (a) => {
              const { title, options } = notificationPayload(a);
              new Notification(title, options);
            },
          },
          settings.notificationsEnabled ? notificationPermission() : 'denied',
        );
      }
    },
    [pushAlert],
  );

  // Build the engine and stream once; they are long-lived and driven by refs.
  useEffect(() => {
    // Read through a ref so a token rotation does not tear down and rebuild the engine, the
    // stream, and the cache — the client asks for the current token per request instead.
    const client = new MarketDataClient({ getToken: () => tokenRef.current() });
    clientRef.current = client;
    const cache = new KlineCache();
    cacheRef.current = cache;

    const engine = new ScanEngine({
      client,
      cache,
      callbacks: {
        // Streaming rows during the sweep: forming list only. Rebuilding the full known
        // catalog per symbol would be O(n²) on a cold start; the catalog is refreshed at
        // cycle end and on every candle-close (watchlist path).
        onResult: () => {
          if (!seededRef.current) setResults(engine.getResults());
        },
        // The sweep, not just the stream, must feed the alert engine: only watchlist
        // symbols are streamed, so main-screen confirmations arrive on this path.
        onSymbolUpdate: raiseAlerts,
        onProgress: setProgress,
        onCycleComplete: () => {
          firstCycleDoneRef.current = true;
          seededRef.current = false;
          publishEngineState(engine);
        },
        onUniverseChange: (universe) => setUniverseSize(universe.length),
        onError: (message) => setErrors((current) => [message, ...current].slice(0, 50)),
      },
    });
    engineRef.current = engine;

    const stream = new KlineStream({
      onCandleClose: ({ symbol, timeframe, candle }) => {
        // `applyClosedCandle` commits through the same path as the sweep, which fires
        // `onSymbolUpdate` for us; nothing extra to raise here.
        engine.applyClosedCandle(symbol, timeframe, candle);
        publishEngineState(engine);
      },
      onStatusChange: setConnection,
      onReconnected: () => {
        // The REST sweep backfills whatever closed while the socket was down.
        engine.resyncIfStale();
      },
    });
    streamRef.current = stream;

    const unsubscribe = client.queue.subscribe(setApi);

    // The backend's degraded and rate-limited state is not visible from a successful
    // response, so it is polled rather than inferred. A failure here is swallowed: the
    // status endpoint being unavailable is itself only worth reporting once the scan
    // starts failing, which surfaces on its own path.
    const readStatus = () => {
      void client.fetchStatus().catch(() => {});
    };
    readStatus();
    const statusTimer = setInterval(readStatus, STATUS_POLL_MS);

    return () => {
      clearInterval(statusTimer);
      unsubscribe();
      stream.close();
      engine.stop();
      engineRef.current = null;
      streamRef.current = null;
      clientRef.current = null;
      cacheRef.current = null;
    };
  }, [raiseAlerts, publishEngineState]);

  /**
   * Candles for one symbol and timeframe, for the focus pane's chart.
   *
   * Served from the scan's own cache whenever it is fresh, which in steady state it is —
   * the sweep has already paid for these candles, and drawing a chart is not a reason to
   * spend the shared upstream budget a second time.
   */
  const loadCandles = useCallback(
    async (symbol: string, timeframe: Timeframe): Promise<Candle[]> => {
      const upper = symbol.trim().toUpperCase();
      const cache = cacheRef.current;
      const cached = cache?.get(upper, timeframe);
      if (cached && cache && !cache.isStale(upper, timeframe)) return cached;

      const client = clientRef.current;
      if (!client) return cached ?? [];

      const candles = await client.fetchKlines(upper, timeframe);
      cache?.set(upper, timeframe, candles);
      return candles;
    },
    [],
  );

  /**
   * Cached candles only, for the list's row sparklines.
   *
   * Deliberately never fetches: a list of several hundred rows asking for its own series
   * would spend the upstream budget on decoration. A row the sweep has not reached yet
   * gets no chart, which is honest — there is nothing known to draw.
   */
  const peekCandles = useCallback(
    (symbol: string, timeframe: Timeframe): Candle[] | null =>
      cacheRef.current?.get(symbol.trim().toUpperCase(), timeframe) ?? null,
    [],
  );

  // Keep stream subscriptions aligned with the watchlist and enabled timeframes.
  useEffect(() => {
    streamRef.current?.setSubscriptions(persisted.symbols, persisted.settings.enabledTimeframes);
  }, [persisted.symbols, persisted.settings.enabledTimeframes]);

  useEffect(() => {
    engineRef.current?.updateSettings(persisted.settings);
  }, [persisted.settings]);

  // Show the server's rows while the first sweep runs. A failed read changes nothing: the
  // screen waits for the browser's own sweep exactly as it did before.
  useEffect(() => {
    if (!matchesServerScan(accountStore.getSnapshot().state.settings)) return;

    let cancelled = false;
    const client = new ScanClient({ getToken: () => tokenRef.current() });
    void client
      .scan()
      .then((response) => {
        const latest = accountStore.getSnapshot().state.settings;
        if (cancelled || firstCycleDoneRef.current || !matchesServerScan(latest)) return;
        seededRef.current = true;
        setResults(response.results.filter((row) => row.formingTimeframes.length > 0));
        setKnownResults(response.results);
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, []);

  // Settings that no longer match the worker's make its rows a different answer: hand the
  // screen back to the engine, even mid-sweep.
  useEffect(() => {
    if (!seededRef.current || matchesServerScan(persisted.settings)) return;
    seededRef.current = false;
    const engine = engineRef.current;
    if (engine) publishEngineState(engine);
  }, [persisted.settings, publishEngineState]);

  // A throttled background tab misses interval ticks; refocus forces a resync.
  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === 'visible') engineRef.current?.resyncIfStale();
    };
    document.addEventListener('visibilitychange', onVisible);
    window.addEventListener('focus', onVisible);
    return () => {
      document.removeEventListener('visibilitychange', onVisible);
      window.removeEventListener('focus', onVisible);
    };
  }, []);

  const start = useCallback(() => {
    engineRef.current?.start(accountStore.getSnapshot().state.settings);
  }, []);

  const pause = useCallback(() => engineRef.current?.pause(), []);
  const resume = useCallback(() => engineRef.current?.resume(), []);

  const updateSettings = useCallback((patch: Partial<ScannerSettings>) => {
    accountStore.update((current) => ({
      ...current,
      settings: { ...current.settings, ...patch },
    }));
  }, []);

  const enableNotifications = useCallback(async () => {
    const result = await permissionStore.request();
    updateSettings({ notificationsEnabled: result === 'granted' });

    if (result === 'denied') {
      setLocalBanner({
        kind: 'warn',
        message:
          'Notifications are blocked. Alerts will only be visible while this tab is open — there is no sound channel.',
      });
    }
  }, [updateSettings]);

  // Re-adding a watched symbol is the request that moves its retention clock. It is a
  // separate action from toggleWatch, which on a watched symbol would remove it.
  const keepWatch = useCallback((symbol: string) => {
    void accountStore.keepSymbol(symbol.trim().toUpperCase());
  }, []);

  const toggleWatch = useCallback(
    (symbol: string) => {
      const normalized = symbol.trim().toUpperCase();
      const current = accountStore.getSnapshot().state;
      const watched = current.symbols.includes(normalized);

      const outcome = watched
        ? removeSymbol(current.symbols, normalized)
        : addSymbol(current.symbols, normalized);

      if (!outcome.ok) {
        setLocalBanner({ kind: 'warn', message: outcome.message });
        return;
      }

      if (watched) deduperRef.current.forget(normalized);

      // Ask for notification permission on the first watch, never on page load.
      const isFirstWatch = !watched && current.symbols.length === 0;

      accountStore.update((state) => ({ ...state, symbols: outcome.symbols }));

      if (isFirstWatch && notificationPermission() === 'default') {
        void enableNotifications();
      }
    },
    [enableNotifications],
  );

  const clearAlerts = useCallback(() => setAlerts([]), []);

  const dismissBanner = useCallback(() => {
    accountStore.clearProblem();
    setLocalBanner(null);
  }, []);

  const importState = useCallback((state: PersistedState) => {
    accountStore.update(() => state);
    setLocalBanner({ kind: 'info', message: 'Watchlist imported.' });
  }, []);

  const exportState = useCallback(() => accountStore.getSnapshot().state, []);

  return useMemo(
    () => ({
      results,
      knownResults,
      resolveResult,
      loadCandles,
      peekCandles,
      progress,
      universeSize,
      api,
      storage,
      serverScan,
      connection,
      watchlist: persisted.symbols,
      watchlistExpiries: store.expiries,
      settings: persisted.settings,
      alerts,
      banner,
      notificationPermission: permission,
      errors,
      start,
      pause,
      resume,
      toggleWatch,
      keepWatch,
      updateSettings,
      enableNotifications,
      clearAlerts,
      dismissBanner,
      importState,
      exportState,
    }),
    [
      results,
      knownResults,
      resolveResult,
      loadCandles,
      peekCandles,
      progress,
      universeSize,
      api,
      storage,
      serverScan,
      connection,
      persisted.symbols,
      store.expiries,
      persisted.settings,
      alerts,
      banner,
      permission,
      errors,
      start,
      pause,
      resume,
      toggleWatch,
      keepWatch,
      updateSettings,
      enableNotifications,
      clearAlerts,
      dismissBanner,
      importState,
      exportState,
    ],
  );
}
