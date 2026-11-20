/** A single closed candlestick. All numeric fields are parsed from Binance's string payloads. */
export interface Candle {
  openTime: number;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
  closeTime: number;
}

/** The timeframes this scanner supports. */
export type Timeframe = '5m' | '15m' | '1h' | '4h' | '1d';

/** A tradable pair that survived the universe filters. */
export interface SymbolInfo {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  /** 24h quote volume in USDT, used for the volume floor and for sorting. */
  quoteVolume24h: number;
  lastPrice: number;
  priceChangePercent24h: number;
}

/**
 * Trend classification for one symbol on one timeframe.
 * `FORMING_*` means the EMA ribbon became aligned recently enough to still count as a
 * forming trend; `ESTABLISHED_*` means the same alignment but held for longer.
 */
export type TrendState =
  | 'FORMING_UP'
  | 'FORMING_DOWN'
  | 'ESTABLISHED_UP'
  | 'ESTABLISHED_DOWN'
  | 'NEUTRAL';

export type TrendDirection = 'UP' | 'DOWN';

/**
 * Where the trigger EMA crossed the signal EMA — the two shortest configured periods — if
 * it did so within the available history. Crossovers no longer drive classification; they
 * feed the watchlist crossover alert.
 */
export interface CrossInfo {
  /** Index into the candle series at which the cross completed. */
  index: number;
  direction: TrendDirection;
  /** Closed candles elapsed between the cross and the newest closed candle. */
  candlesSinceCross: number;
  /** Close time of the candle on which the cross completed. */
  crossCloseTime: number;
}

/**
 * Ordering of the whole EMA ribbon on the newest closed candle, and how long that
 * ordering has held. This is what defines a trend.
 */
export interface RibbonAlignment {
  /** `UP` when every EMA exceeds the next-longer one, `DOWN` for the mirror, else `null`. */
  direction: TrendDirection | null;
  /** Closed candles for which `direction` has held continuously, minus one. */
  candlesSinceAlignment: number;
  /** Close time of the candle on which the current alignment began. */
  alignedSinceCloseTime: number | null;
  /** True when the alignment ran past the searchable window, so the count is a lower bound. */
  saturated: boolean;
}

/** The result of classifying one symbol on one timeframe. */
export interface TimeframeAnalysis {
  timeframe: Timeframe;
  state: TrendState;
  /** EMA values on the newest closed candle, index-aligned with the configured periods. */
  emaValues: number[];
  alignment: RibbonAlignment;
  /** Undefined when no trigger-pair cross exists anywhere in the available history. */
  cross?: CrossInfo;
  /** True when the trigger pair crossed on the newest closed candle. */
  crossedOnLastCandle: boolean;
  /** `abs(trigger - signal) / signal` on the newest closed candle. */
  emaDistance: number;
  /** True when the trigger and signal EMAs sit inside the configured touch band. */
  inTouchBand: boolean;
  lastClose: number;
  lastCandleOpenTime: number;
  /** True when the series was too short to classify; `state` is then `NEUTRAL`. */
  insufficientHistory: boolean;
}

/** A symbol's multi-timeframe agreement, or `null` when it has none. */
export interface MtfConfirmation {
  direction: TrendDirection;
  /** The confirming timeframes, ordered shortest interval first. */
  timeframes: Timeframe[];
  /** Smallest `candlesSinceAlignment` among the confirming timeframes. */
  freshestCandlesSinceAlignment: number;
}

/** One row of the screener: a symbol plus its per-timeframe analyses. */
export interface ScanResult {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  lastPrice: number;
  priceChangePercent24h: number;
  quoteVolume24h: number;
  /** Keyed by timeframe; only enabled timeframes are present. */
  analyses: Partial<Record<Timeframe, TimeframeAnalysis>>;
  /** Timeframes currently in a `FORMING_*` state, freshest alignment first. */
  formingTimeframes: Timeframe[];
  /** `candlesSinceAlignment` of the freshest forming timeframe; the default sort key. */
  freshestCandlesSinceAlignment: number | null;
  /** Non-null only while the symbol satisfies multi-timeframe confirmation. */
  mtf: MtfConfirmation | null;
  updatedAt: number;
}

export type AlertType = 'MTF_TREND' | 'EMA_CROSS' | 'EMA_TOUCH';

export interface Alert {
  id: string;
  type: AlertType;
  symbol: string;
  /** Set for single-timeframe alerts only; `MTF_TREND` leaves it undefined. */
  timeframe?: Timeframe;
  /** Every timeframe this alert covers. Always populated, shortest interval first. */
  timeframes: Timeframe[];
  direction: TrendDirection;
  /**
   * Open time of the candle that triggered this alert; part of the dedup key. For an
   * alert covering several timeframes this is the latest such open time.
   */
  candleOpenTime: number;
  emaDistance: number;
  price: number;
  /**
   * `EMA_CROSS` only: whether the crossover agrees with the ordering of the two longest
   * ribbon EMAs. Affects presentation and filtering, never delivery.
   */
  withStructure?: boolean;
  firedAt: number;
  /** True when the alert was recorded but not delivered (cooldown or mute). */
  suppressed: boolean;
  suppressedReason?: 'cooldown' | 'muted';
}

/** Everything the user can tune. Persisted alongside the watchlist. */
export interface ScannerSettings {
  /** Ordered, strictly ascending EMA periods. Index 0 is the trigger line, index 1 the signal. */
  emaPeriods: number[];
  /** An alignment this many closed candles old or newer still counts as `FORMING_*`. */
  formationWindow: number;
  /** Relative trigger-to-signal EMA distance at or below which they count as touching. */
  touchThreshold: number;
  enabledTimeframes: Timeframe[];
  /** Aligned timeframes required before a symbol counts as multi-timeframe confirmed. */
  minAlignedTimeframes: number;
  /**
   * The confirming set must include at least one timeframe at or above this one, which is
   * what stops two correlated intraday frames from counting as agreement.
   */
  anchorTimeframe: Timeframe;
  /** Timeframes on which watchlist crossover alerts may fire. */
  crossAlertTimeframes: Timeframe[];
  minQuoteVolume24h: number;
  /** When true, multi-timeframe trend alerts fire only for watchlist symbols. */
  alertsWatchlistOnly: boolean;
  alertCooldownMs: number;
  muted: boolean;
  notificationsEnabled: boolean;
}

/** The shape persisted to localStorage. */
export interface PersistedState {
  version: number;
  symbols: string[];
  settings: ScannerSettings;
}

/**
 * Backend API payloads.
 *
 * These mirror the Go response structs in `apps/api/internal/marketdata`. They are the
 * contract that makes a rename on either side a type error rather than a runtime surprise,
 * so a field added here must be added there in the same change.
 */

/** `GET /v1/universe` — the shared symbol universe from the stored snapshot. */
export interface UniverseResponse {
  symbols: SymbolInfo[];
  count: number;
  /** When the ingestion worker last refreshed the snapshot. Absent before the first refresh. */
  updatedAt?: string;
}

/** `GET /v1/klines?symbol=&timeframe=` — a closed-candle series. */
export interface KlinesResponse {
  symbol: string;
  timeframe: Timeframe;
  candles: Candle[];
  /** Whether the series came from the shared cache rather than from Binance. */
  cached: boolean;
}

/** One series inside a `GET /v1/klines/batch` response. */
export interface KlinesBatchSeries {
  symbol: string;
  candles: Candle[];
  /** Whether the series came from the shared cache rather than from Binance. */
  cached: boolean;
}

/**
 * A symbol the batch could not serve. Reuses the API's error codes (`not_found`,
 * `unavailable`), and `details.retry_after_seconds` when the backend knows how long to wait.
 */
export interface KlinesBatchItemError {
  symbol: string;
  code: string;
  message: string;
  details?: Record<string, unknown>;
}

/**
 * `GET /v1/klines/batch?timeframe=&symbol=&symbol=…` — closed-candle series for up to 50
 * symbols of one timeframe. Every distinct requested symbol appears exactly once, in either
 * `series` or `errors`, so one bad symbol never fails the rest of the batch.
 */
export interface KlinesBatchResponse {
  timeframe: Timeframe;
  series: KlinesBatchSeries[];
  errors: KlinesBatchItemError[];
}

/** The shared Binance request-weight window. */
export interface WeightBudgetState {
  usedWeight: number;
  ceiling: number;
  /** Epoch milliseconds until which outbound requests are paused, or 0. */
  backoffUntil: number;
  inFlight: number;
  /** True while the budget is running on a per-process fallback because Redis is unreachable. */
  degraded: boolean;
}

/** Names the backend uses for a subsystem running in a reduced mode. */
export type DegradedSubsystem = 'weight_budget' | 'kline_cache';

/** `GET /v1/status` — upstream health, for the degraded-data notice. */
export interface UpstreamStatusResponse {
  budget: WeightBudgetState;
  /** True while a backoff from an upstream 429 or 418 is in force. */
  rateLimited: boolean;
  cacheDegraded: boolean;
  degraded?: DegradedSubsystem[];
  serverAt: string;
}

/** One screener row as the backend serves it, with the freshness needed to qualify it. */
export interface ScanRow extends ScanResult {
  /** Enabled timeframes whose newest consumed candle is too far behind to read as current. */
  staleTimeframes: Timeframe[];
  /** True when every requested timeframe is stale, so the row is not being updated at all. */
  stale: boolean;
  computedAt: string;
  /** The scan cycle that produced the row, which retrieves that cycle's log lines. */
  cycleId?: string;
}

/** `GET /v1/scan` — the shared screener, filtered to the requested timeframes. */
export interface ScanResponse {
  results: ScanRow[];
  count: number;
  /** Echoes the filter that was applied, so a filtered response is distinguishable. */
  timeframes: Timeframe[];
  serverAt: string;
}

/**
 * `POST /v1/client-errors` — one browser error report.
 *
 * This is an allowlist, not a starting point. The server decodes into exactly these fields
 * and drops everything else, so a field added here without being added on the Go side is
 * silently discarded — and a field added to neither is the design working: no session token,
 * no stored state, no request or response body may ever travel on this endpoint.
 */
export interface ClientErrorReport {
  message: string;
  stack?: string;
  /** The build the browser was running, so a report resolves to a deploy. */
  build?: string;
  /**
   * The page path. Deliberately not the full URL: a query string carries whatever the app
   * happened to put there, which is not something a report may decide to send.
   */
  path?: string;
  /** `X-Request-Id` of the API call that failed, when the error came from one. */
  requestId?: string;
  /** Occurrences coalesced into this report. Absent means one. */
  count?: number;
}

/** `POST /v1/client-errors` — acknowledgement. The reporter never reads it. */
export interface ClientErrorAccepted {
  recorded: boolean;
}

/** The error envelope every failing endpoint returns. */
export interface ApiErrorResponse {
  error: {
    /** Stable machine-readable identifier; branch on this, not on the message. */
    code: string;
    message: string;
    details?: Record<string, unknown>;
  };
}

export type ScanPhase = 'idle' | 'scanning' | 'paused';

export interface ScanProgress {
  phase: ScanPhase;
  processed: number;
  total: number;
  errored: number;
  /** Scanned but left out of the results because no enabled timeframe was forming. */
  excludedNotForming: number;
  /** Scanned but left out because every enabled timeframe lacked enough history. */
  excludedInsufficientHistory: number;
  lastCompletedAt: number | null;
}

/**
 * Telegram delivery channel.
 *
 * Defined in the contracts package because the same shapes are produced by the Go API
 * (server-side event payload, bot link responses) and consumed by the Next.js web app
 * (settings page, watchlist direction selector). A field added here must be added on the
 * Go side in the same change.
 */

/** Per-symbol direction preference for watchlist Telegram alerts. */
export type WatchlistDirection = 'UP_ONLY' | 'DOWN_ONLY' | 'BOTH';

/** Source of a Telegram alert. The user-facing message does not distinguish the two. */
export type TelegramAlertKind = 'GENERAL_CROSSOVER' | 'WATCHLIST_CROSSOVER';

/**
 * The cross+confirm event published by the worker onto `tfl.alerts.cross`. The Go API
 * constructs this; the dispatcher consumes it. The event_id is the idempotency key
 * the dispatcher's per-user SETNX uses to dedupe across retries.
 */
export interface CrossoverConfirmedEvent {
  /** sha256(symbol + ":" + timeframe + ":" + confirm_candle_open_time). */
  eventId: string;
  symbol: string;
  /** Telegram alerts are only emitted for these three timeframes. */
  timeframe: '1h' | '4h' | '1d';
  direction: TrendDirection;
  /** Close of the confirmation candle; this is the price in the Telegram message. */
  confirmClose: number;
  /** Open time of the confirmation candle (RFC 3339). */
  confirmCandleOpenTime: string;
  /** Open time of the candle where the cross first appeared (RFC 3339). */
  crossCandleOpenTime: string;
  ema7AtConfirm: number;
  ema25AtConfirm: number;
  detectedAt: string;
  /** True when the detector replayed a confirm that was not the latest closed candle. */
  catchUp?: boolean;
}

/** `GET /v1/telegram/status` — the user's link state and preferences. */
export interface TelegramLinkStatus {
  linked: boolean;
  /** Last 4 digits of the chat_id, e.g. `...4521`, or null when unlinked. */
  chatIdMasked: string | null;
  linkedAt: string | null;
  revokedAt: string | null;
  optOutCount: number;
  watchlistDirectedCount: number;
}

/** `POST /v1/telegram/link` — the response containing the deep link to open in Telegram. */
export interface TelegramLinkResponse {
  linkToken: string;
  botUsername: string;
  deepLink: string;
  /** Seconds until the link token expires (always 600 in this change). */
  expiresInSec: number;
}

/** A symbol the user has silenced for general Telegram crossovers. */
export interface OptOutEntry {
  symbol: string;
  createdAt: string;
}

/** `PUT /v1/telegram/opt-out` — replaces the user's opt-out list. */
export interface UpdateOptOutRequest {
  symbols: string[];
}

/** `PUT /v1/telegram/watchlist-directions` — sets one symbol's direction. */
export interface UpdateWatchlistDirectionRequest {
  symbol: string;
  direction: WatchlistDirection;
}

/** A single row of the watchlist, including the Telegram direction switch. */
export interface WatchlistRow {
  symbol: string;
  /** Telegram direction preference; `BOTH` is the default for a newly added row. */
  telegramDirection: WatchlistDirection;
  /** When the symbol was added. Re-adding a watched symbol moves this forward. */
  createdAt: string;
  /**
   * When the retention sweep will delete this row, or null when rows never expire.
   *
   * Computed by the server from its own window rather than by the client, so a countdown
   * cannot disagree with the sweep that will actually run.
   */
  expiresAt: string | null;
}

/** `GET /v1/watchlist` — the user's current watchlist. */
export interface WatchlistResponse {
  rows: WatchlistRow[];
  count: number;
}

/**
 * The rendered message the dispatcher sends to Telegram. Held as a type so the formatter
 * and the test suite share one definition; the dispatcher writes this through the Telegram
 * Bot API as plain text (no Markdown, no HTML) per the message format requirement.
 */
export interface TelegramAlertMessage {
  kind: TelegramAlertKind;
  symbol: string;
  price: number;
  /** Symbol's 24h change at the time the alert was raised, as a signed percent. */
  priceChangePercent24h: number;
  direction: TrendDirection;
  timeframe: '1h' | '4h' | '1d';
  /** Close of the confirmation candle. */
  confirmClose: number;
  /** The fully rendered Vietnamese text. */
  text: string;
}

/**
 * Paper trading (`/v1/paper/*`, Clerk bearer token).
 *
 * Every order, fill and account is simulated: the API matches against live price samples and
 * never touches a Binance order endpoint. Money, quantity and price fields are decimal
 * STRINGS so no precision is lost between Go's decimal type and the browser. The web
 * formats them for display and never does money math with them.
 */

/** A base-10 decimal serialised as a string, for example `"10000.00"`. */
export type DecimalString = string;

export type PaperSide = 'BUY' | 'SELL';
/**
 * `LIMIT_MAKER` is post-only: refused if it would take liquidity on arrival. The two stop
 * types wait for a trigger (`stopPrice` and/or `trailingDelta`) before working as a limit.
 */
export type PaperOrderType =
  'MARKET' | 'LIMIT' | 'LIMIT_MAKER' | 'STOP_LOSS_LIMIT' | 'TAKE_PROFIT_LIMIT';
/**
 * A stop order stays `NEW` before and after it triggers (see `PaperOrder.isWorking`), as on
 * Binance. `EXPIRED` is the losing leg of an OCO list.
 */
export type PaperOrderStatus = 'NEW' | 'FILLED' | 'CANCELED' | 'EXPIRED';
/** Whether a fill added liquidity (limit) or took it (market). */
export type PaperLiquidity = 'MAKER' | 'TAKER';

/** One asset's balance. `locked` is held by open limit orders. */
export interface PaperBalance {
  asset: string;
  free: DecimalString;
  locked: DecimalString;
}

/** An open holding in a non-quote asset, with PnL marked to the latest price sample. */
export interface PaperPosition {
  asset: string;
  symbol: string;
  quantity: DecimalString;
  avgCost: DecimalString;
  realizedPnl: DecimalString;
  /** Null when no usable price sample exists for the symbol. */
  markPrice: DecimalString | null;
  /** Null exactly when `markPrice` is null. */
  unrealizedPnl: DecimalString | null;
  /** True when the mark is older than the server's staleness limit. */
  priceStale: boolean;
}

/** `GET /v1/paper/account`, `POST /v1/paper/account/reset`. */
export interface PaperAccount {
  simulated: true;
  /** Reset counter; increments on every reset. */
  epoch: number;
  startingBalance: DecimalString;
  balances: PaperBalance[];
  positions: PaperPosition[];
  equity: DecimalString;
  /** True when at least one holding was valued with a stale price. */
  equityStale: boolean;
  /** Virtual USDT topped up since the last reset. A reset zeroes it. */
  netDeposits: DecimalString;
  /**
   * Signed net of transfers with the futures wallet since the last reset: negative when more
   * went to futures than came back. A reset zeroes it.
   */
  netTransfers: DecimalString;
  /**
   * `equity - startingBalance - netDeposits - netTransfers`, computed by the server so neither a
   * top-up nor a transfer reads as profit or loss. Valued with the same marks as `equity`, so it
   * is approximate when `equityStale`.
   */
  totalPnl: DecimalString;
  /** The most one top-up may add (`PAPER_TOPUP_MAX`). */
  topupMax: DecimalString;
  /**
   * Room left under the account cap this epoch: the cap minus `startingBalance` minus
   * `netDeposits`, never below zero. It is not limited by `topupMax`; the next deposit may add
   * the smaller of the two. A reset restores it.
   */
  depositRemaining: DecimalString;
  openOrderCount: number;
  createdAt: string;
}

export interface PaperOrder {
  simulated: true;
  id: string;
  clientOrderId: string;
  symbol: string;
  side: PaperSide;
  type: PaperOrderType;
  /** Limit price; null for `MARKET`. */
  price: DecimalString | null;
  /** Base-asset quantity; the executed quantity for a quote-amount market order. */
  quantity: DecimalString;
  /** Quote amount a market buy was placed with; null otherwise. */
  quoteQuantity: DecimalString | null;
  status: PaperOrderStatus;
  /** Why a `CANCELED` order was canceled, for example a user cancel or an account reset. */
  cancelReason: string | null;
  acceptedAt: string;
  updatedAt: string;
  /** Trigger price of a stop type (or, with `trailingDelta`, its activation price); else null. */
  stopPrice: DecimalString | null;
  /** Trailing distance in basis points (100 = 1%); null unless the order trails. */
  trailingDelta: number | null;
  /** Binance event ms at which trailing started tracking; null until then. */
  trailingTime: number | null;
  /**
   * The tracked high (SELL) or low (BUY) of a trailing order as last checkpointed by the
   * server; it may lag the live value by a few seconds. Null until tracking starts.
   */
  trailingExtreme: DecimalString | null;
  /**
   * False only for a stop order that has not triggered yet. Every other order works from
   * acceptance.
   */
  isWorking: boolean;
  /**
   * Epoch ms the order started working: the triggering price sample's event time for a stop
   * order (null until it triggers), the acceptance time for every other type.
   */
  workingTime: number | null;
  /** The OCO list this order is a leg of; null for a standalone order. */
  orderListId: string | null;
  /** Why an `EXPIRED` order expired (`OCO_TRIGGER`); null for every other status. */
  expiryReason: string | null;
}

export interface PaperFill {
  simulated: true;
  id: string;
  orderId: string;
  symbol: string;
  side: PaperSide;
  price: DecimalString;
  quantity: DecimalString;
  quoteAmount: DecimalString;
  /** Charged in USDT. */
  fee: DecimalString;
  feeRate: DecimalString;
  liquidity: PaperLiquidity;
  /** The price sample the fill was derived from, before slippage. */
  referencePrice: DecimalString;
  filledAt: string;
}

export type PaperActivityType =
  | 'ORDER_CREATED'
  | 'ORDER_TRIGGERED'
  | 'ORDER_FILLED'
  | 'ORDER_EXPIRED'
  | 'ORDER_CANCELED'
  | 'ACCOUNT_RESET'
  | 'ACCOUNT_DEPOSIT'
  /** A transfer with the futures wallet; it appears on both the spot and the futures feed. */
  | 'TRANSFER';

/**
 * One virtual USDT top-up: the body of `POST /v1/paper/account/deposit` and the `deposit` of an
 * `ACCOUNT_DEPOSIT` activity entry.
 */
export interface PaperDeposit {
  simulated: true;
  id: string;
  /** The idempotency key the deposit was made with (generated by the server when omitted). */
  clientRef: string;
  amount: DecimalString;
  createdAt: string;
}

/** One entry of the per-account activity feed. `seq` increases monotonically per account. */
export interface PaperActivityEntry {
  seq: number;
  type: PaperActivityType;
  /** Null for the entries that are not about an order (`ACCOUNT_RESET`, `ACCOUNT_DEPOSIT`). */
  order: PaperOrder | null;
  /** Set only for `ORDER_FILLED`. */
  fill: PaperFill | null;
  /** Set only for `ACCOUNT_DEPOSIT`. */
  deposit: PaperDeposit | null;
  createdAt: string;
  /** The OCO list the entry's order belongs to; null otherwise. */
  orderListId: string | null;
}

export interface PaperEquityPoint {
  takenAt: string;
  equity: DecimalString;
  /** The account's `netDeposits` at the moment of the snapshot. */
  netDeposits: DecimalString;
  /** The account's `netTransfers` at the moment of the snapshot. */
  netTransfers: DecimalString;
  /**
   * `equity - startingBalance - netDeposits - netTransfers`: what to plot, since deposits and
   * transfers move `equity`.
   */
  pnl: DecimalString;
}

/**
 * `GET /v1/paper/rules/:symbol` (cacheable for an hour).
 *
 * The rules the server validates an order against, for display-time help only: snapping
 * inputs to the grid, sizing the slider, showing the minimum order value. The server stays
 * authoritative and re-validates every order. An untradable symbol is a `400`
 * `PAPER_SYMBOL_UNAVAILABLE`.
 */
export interface PaperSymbolRules {
  symbol: string;
  baseAsset: string;
  quoteAsset: string;
  /** Price grid (`PRICE_FILTER.tickSize`); applies to `price` and `stopPrice`. */
  tickSize: DecimalString;
  /** Quantity grid (`LOT_SIZE.stepSize`). */
  stepSize: DecimalString;
  minQty: DecimalString;
  /** Null when the symbol publishes no maximum quantity. */
  maxQty: DecimalString | null;
  /** Minimum order value in USDT, measured at the limit price for limit-style orders. */
  minNotional: DecimalString;
  /**
   * `trailingDelta` bounds in basis points: the symbol's `TRAILING_DELTA` filter, or 10–2000
   * when it publishes none. "Above" bounds apply when the stop sits above the market, "below"
   * bounds when it sits below.
   */
  minTrailingAboveDelta: number;
  maxTrailingAboveDelta: number;
  minTrailingBelowDelta: number;
  maxTrailingBelowDelta: number;
  /** Binance's per-symbol permissions; false when exchangeInfo did not say. */
  allowTrailingStop: boolean;
  ocoAllowed: boolean;
  /** The server's fee rates as fractions (`"0.001"` is 0.1%). */
  makerFee: DecimalString;
  takerFee: DecimalString;
}

/**
 * `POST /v1/paper/orders` body.
 *
 * Provide `quantity` or, for a market buy, `quoteQuantity`. `price` is required for every type
 * but `MARKET`. The stop types need `stopPrice`, `trailingDelta`, or both, and no other type
 * may carry either. Resending the same `clientOrderId` returns the existing order instead of
 * placing another.
 */
export interface PlacePaperOrderRequest {
  symbol: string;
  side: PaperSide;
  type: PaperOrderType;
  quantity?: DecimalString;
  quoteQuantity?: DecimalString;
  price?: DecimalString;
  stopPrice?: DecimalString;
  /** Basis points, an integer within the symbol's trailing bounds. */
  trailingDelta?: number;
  clientOrderId?: string;
}

/**
 * `POST /v1/paper/account/deposit` body: add virtual USDT to the free balance.
 *
 * Capped per request (`PaperAccount.topupMax`) and per epoch (`PaperAccount.depositRemaining`);
 * a breach is a `400` `PAPER_DEPOSIT_LIMIT` whose message names the figures. A deposit never
 * counts as profit: it raises `equity` and `netDeposits` together, so `totalPnl` is unchanged.
 * Resending the same `clientRef` with the same amount returns the original deposit (200, not
 * 201) without crediting again; reusing it with another amount, or after a reset, is a `400`
 * `PAPER_INVALID_ORDER`.
 */
export interface PaperDepositRequest {
  amount: DecimalString;
  clientRef?: string;
}

/**
 * `POST /v1/paper/orderList/oco` body: Binance's legacy OCO shape. `price` is the `LIMIT_MAKER`
 * leg; `stopPrice` and `stopLimitPrice` are the `STOP_LOSS_LIMIT` leg's trigger and limit. Both
 * legs share `side` and `quantity`. The prices must straddle the market strictly: for a `SELL`
 * `price > market > stopPrice`, for a `BUY` `price < market < stopPrice`, else `400`
 * `PAPER_INVALID_OCO_PRICES`. Resending the same `listClientOrderId` returns the existing list.
 */
export interface PlacePaperOcoRequest {
  symbol: string;
  side: PaperSide;
  quantity: DecimalString;
  price: DecimalString;
  stopPrice: DecimalString;
  stopLimitPrice: DecimalString;
  listClientOrderId?: string;
}

/** Binance's two views of a list's state, derived from one stored status. */
export type PaperListStatusType = 'EXEC_STARTED' | 'ALL_DONE';
export type PaperListOrderStatus = 'EXECUTING' | 'ALL_DONE';

/**
 * An OCO list: `POST /v1/paper/orderList/oco` (201, or 200 for a replay) and
 * `DELETE /v1/paper/orderList/:id`. When one leg fills, or the stop leg triggers, the other
 * leg ends `EXPIRED`; cancelling either leg (or the list) cancels both. The list reserves its
 * funds once for both legs, so the legs' own balances show nothing locked.
 */
export interface PaperOrderList {
  simulated: true;
  orderListId: string;
  listClientOrderId: string;
  contingencyType: 'OCO';
  listStatusType: PaperListStatusType;
  listOrderStatus: PaperListOrderStatus;
  symbol: string;
  /** The `STOP_LOSS_LIMIT` leg first, then the `LIMIT_MAKER` leg. */
  orders: PaperOrder[];
  createdAt: string;
  updatedAt: string;
}

/** `POST /v1/paper/orders` (201). `fill` is null while a limit order rests. */
export interface PlacePaperOrderResponse {
  order: PaperOrder;
  fill: PaperFill | null;
}

/** `GET /v1/paper/orders?status=open|all&cursor=`. */
export interface PaperOrdersResponse {
  orders: PaperOrder[];
  nextCursor: string | null;
}

/** `GET /v1/paper/fills?cursor=`. */
export interface PaperFillsResponse {
  fills: PaperFill[];
  nextCursor: string | null;
}

/**
 * `GET /v1/paper/activity?after=<seq>&limit=`. Entries ascend by `seq`. `nextCursor` is the
 * last returned `seq`, or the `after` the caller sent when there are no entries.
 */
export interface PaperActivityResponse {
  entries: PaperActivityEntry[];
  nextCursor: number;
}

/** `GET /v1/paper/equity?from=<ISO>&to=<ISO>`. */
export interface PaperEquityResponse {
  points: PaperEquityPoint[];
}

/** `ApiErrorResponse.error.code` values the paper endpoints can return. */
export type PaperErrorCode =
  | 'PAPER_SYMBOL_UNAVAILABLE'
  | 'PAPER_INVALID_PRICE'
  | 'PAPER_INVALID_QUANTITY'
  | 'PAPER_MIN_NOTIONAL'
  | 'PAPER_INSUFFICIENT_BALANCE'
  | 'PAPER_PRICE_UNAVAILABLE'
  | 'PAPER_TOO_MANY_OPEN_ORDERS'
  | 'PAPER_ORDER_NOT_OPEN'
  | 'PAPER_INVALID_ORDER'
  | 'PAPER_WOULD_TRIGGER_IMMEDIATELY'
  | 'PAPER_WOULD_MATCH_IMMEDIATELY'
  | 'PAPER_INVALID_STOP_PRICE'
  | 'PAPER_INVALID_TRAILING_DELTA'
  | 'PAPER_INVALID_OCO_PRICES'
  | 'PAPER_DEPOSIT_LIMIT'
  | 'PAPER_INVALID_BOT_CONFIG'
  | 'PAPER_BACKTEST_BUSY'
  | 'PAPER_FUTURES_SYMBOL_UNAVAILABLE'
  | 'PAPER_FUTURES_INSUFFICIENT_MARGIN'
  | 'PAPER_FUTURES_REDUCE_ONLY_REJECTED'
  | 'PAPER_FUTURES_LEVERAGE_NOT_ALLOWED'
  | 'PAPER_FUTURES_LEVERAGE_LOCKED'
  | 'PAPER_FUTURES_MARGIN_REDUCE_LIMIT'
  | 'PAPER_TRANSFER_INSUFFICIENT';

/**
 * Paper futures: simulated Binance USDⓈ-M perpetuals, isolated margin, one-way mode
 * (`/v1/paper/futures/*`, Clerk-gated, and the public `GET /v1/futures/premiumIndex`).
 *
 * The futures wallet starts empty and is funded by transfers from the spot paper account.
 * Every money field is a decimal string, and every derived figure (unrealized PnL, liquidation
 * price, equity, PnL) is computed by the server, so the browser does no money math.
 */

export type PaperFuturesSide = 'BUY' | 'SELL';
export type PaperPositionSide = 'LONG' | 'SHORT';
export type PaperFuturesOrderType = 'MARKET' | 'LIMIT' | 'STOP_MARKET' | 'TAKE_PROFIT_MARKET';
/** Which price a stop's condition reads: the last trade (Binance's default) or the mark. */
export type PaperWorkingType = 'CONTRACT_PRICE' | 'MARK_PRICE';
export type PaperFuturesOrderStatus = 'NEW' | 'FILLED' | 'CANCELED' | 'EXPIRED';
export type PaperTransferType = 'SPOT_TO_FUTURES' | 'FUTURES_TO_SPOT';
export type PaperFuturesIncomeType =
  | 'TRANSFER'
  | 'REALIZED_PNL'
  | 'COMMISSION'
  | 'FUNDING_FEE'
  | 'LIQUIDATION';
export type PaperFuturesCloseReason = 'CLOSED' | 'LIQUIDATED' | 'RESET' | 'DELISTED';
export type PaperFuturesActivityType =
  | 'ORDER_CREATED'
  | 'ORDER_FILLED'
  | 'ORDER_EXPIRED'
  | 'ORDER_CANCELED'
  | 'POSITION_LIQUIDATED'
  | 'FUNDING_FEE'
  | 'TRANSFER'
  | 'ACCOUNT_RESET';

/** An isolated position. Mark-derived fields are null while the mark is missing or stale. */
export interface PaperFuturesPosition {
  simulated: true;
  id: string;
  symbol: string;
  side: PaperPositionSide;
  quantity: DecimalString;
  entryPrice: DecimalString;
  markPrice: DecimalString | null;
  /** Display only; liquidation is decided by the margin condition at each mark. Null: never. */
  liquidationPrice: DecimalString | null;
  bankruptcyPrice: DecimalString;
  leverage: number;
  isolatedMargin: DecimalString;
  notional: DecimalString | null;
  unrealizedPnl: DecimalString | null;
  /** Unrealized PnL over the opening margin, as a fraction (0.25 is 25%). */
  roe: DecimalString | null;
  realizedPnl: DecimalString;
  openedAt: string;
  closedAt: string | null;
  closeReason: PaperFuturesCloseReason | null;
}

/** `GET /v1/paper/futures/account`. */
export interface PaperFuturesAccount {
  simulated: true;
  epoch: number;
  /** Free: what new margin and transfers out can use. */
  availableBalance: DecimalString;
  /** Free plus isolated margin plus open-order reservations. */
  walletBalance: DecimalString;
  positionMargin: DecimalString;
  orderMargin: DecimalString;
  unrealizedPnl: DecimalString;
  /** Wallet plus unrealized PnL, each isolated position floored at zero. */
  equity: DecimalString;
  equityStale: boolean;
  netTransfers: DecimalString;
  /** `equity - netTransfers`. */
  totalPnl: DecimalString;
  /** The spot account's free USDT, for the transfer dialog. */
  spotAvailable: DecimalString;
  positions: PaperFuturesPosition[];
  openOrderCount: number;
  /** Leverage the user has set, by symbol; anything absent uses `defaultLeverage`. */
  leverage: Record<string, number>;
  defaultLeverage: number;
}

export interface PaperFuturesOrder {
  simulated: true;
  id: string;
  clientOrderId: string;
  symbol: string;
  side: PaperFuturesSide;
  type: PaperFuturesOrderType;
  /** Null only for a closePosition stop. */
  quantity: DecimalString | null;
  price: DecimalString | null;
  stopPrice: DecimalString | null;
  workingType: PaperWorkingType;
  reduceOnly: boolean;
  closePosition: boolean;
  leverage: number;
  status: PaperFuturesOrderStatus;
  cancelReason: string | null;
  /** Why an order ended without a fill: REDUCE_ONLY, NO_POSITION, INSUFFICIENT_MARGIN, ... */
  expiryReason: string | null;
  lockedAmount: DecimalString;
  acceptedAt: string;
  /** Binance event time (ms) of the sample that triggered a stop. */
  workingTime: number | null;
  updatedAt: string;
}

/** One fill leg; a flip writes a close leg and an open leg. */
export interface PaperFuturesFill {
  simulated: true;
  id: string;
  /** Null for a liquidation. */
  orderId: string | null;
  positionId: string;
  symbol: string;
  side: PaperFuturesSide;
  price: DecimalString;
  quantity: DecimalString;
  fee: DecimalString;
  feeRate: DecimalString;
  liquidity: 'MAKER' | 'TAKER';
  isLiquidation: boolean;
  realizedPnl: DecimalString;
  positionAmtAfter: DecimalString;
  referencePrice: DecimalString;
  referenceTime: number;
  filledAt: string;
}

export interface PaperFuturesIncome {
  id: string;
  type: PaperFuturesIncomeType;
  symbol: string | null;
  /** Signed: what the wallet gained (positive) or lost (negative). */
  amount: DecimalString;
  positionId: string | null;
  fundingTime: number | null;
  fundingRate: DecimalString | null;
  markPrice: DecimalString | null;
  createdAt: string;
}

export interface PaperTransfer {
  id: string;
  type: PaperTransferType;
  amount: DecimalString;
  clientRef: string;
  createdAt: string;
}

/** `POST /v1/paper/futures/transfer`. 201 when new, 200 for a `clientRef` replay. */
export interface PaperTransferRequest {
  type: PaperTransferType;
  amount: DecimalString;
  clientRef?: string;
}

export interface PaperTransferResponse {
  simulated: true;
  transfer: PaperTransfer;
  spotAvailable: DecimalString;
  futuresBalance: DecimalString;
}

/** `POST /v1/paper/futures/orders`. */
export interface PaperFuturesOrderRequest {
  symbol: string;
  side: PaperFuturesSide;
  type: PaperFuturesOrderType;
  quantity?: DecimalString;
  price?: DecimalString;
  stopPrice?: DecimalString;
  workingType?: PaperWorkingType;
  reduceOnly?: boolean;
  closePosition?: boolean;
  clientOrderId?: string;
}

export interface PaperFuturesPlaceResponse {
  order: PaperFuturesOrder;
  fills: PaperFuturesFill[];
  position: PaperFuturesPosition | null;
}

/** `POST /v1/paper/futures/leverage`. */
export interface PaperFuturesLeverageRequest {
  symbol: string;
  leverage: number;
}

/** `POST /v1/paper/futures/positionMargin`. */
export interface PaperFuturesMarginRequest {
  symbol: string;
  amount: DecimalString;
  type: 'ADD' | 'REDUCE';
}

export interface PaperFuturesActivityEntry {
  seq: number;
  type: PaperFuturesActivityType;
  market: 'SPOT' | 'FUTURES';
  order: PaperFuturesOrder | null;
  fill: PaperFuturesFill | null;
  position: PaperFuturesPosition | null;
  income: PaperFuturesIncome | null;
  transfer: PaperTransfer | null;
  createdAt: string;
}

/** `GET /v1/paper/futures/activity?after=<seq>`: futures entries plus TRANSFER and ACCOUNT_RESET. */
export interface PaperFuturesActivityResponse {
  entries: PaperFuturesActivityEntry[];
  nextCursor: number;
}

export interface PaperFuturesTier {
  notionalFloor: DecimalString;
  notionalCap: DecimalString;
  maintMarginRate: DecimalString;
  maintAmount: DecimalString;
  maxLeverage: number;
}

/** `GET /v1/paper/futures/rules/:symbol`. */
export interface PaperFuturesRules {
  symbol: string;
  tickSize: DecimalString;
  minPrice: DecimalString;
  maxPrice: DecimalString;
  stepSize: DecimalString;
  minQty: DecimalString;
  maxQty: DecimalString;
  marketStepSize: DecimalString;
  marketMinQty: DecimalString;
  marketMaxQty: DecimalString;
  minNotional: DecimalString;
  makerFee: DecimalString;
  takerFee: DecimalString;
  maxLeverage: number;
  brackets: PaperFuturesTier[];
  /** LIVE (daily refresh), SNAPSHOT (committed table) or FALLBACK (conservative default). */
  bracketSource: 'LIVE' | 'SNAPSHOT' | 'FALLBACK';
  bracketsUpdatedAt: string | null;
}

export interface PaperFuturesEquityPoint {
  takenAt: string;
  equity: DecimalString;
  netTransfers: DecimalString;
  /** `equity - netTransfers`. */
  pnl: DecimalString;
}

/** `GET /v1/futures/premiumIndex?symbol=` (public). */
export interface FuturesPremiumIndex {
  symbol: string;
  markPrice: DecimalString;
  indexPrice: DecimalString | null;
  lastFundingRate: DecimalString | null;
  /** Epoch ms of the next funding settlement. */
  nextFundingTime: number | null;
  /** Binance event time (ms) of the mark. */
  time: number;
  lastPrice: DecimalString | null;
  lastPriceTime: number | null;
}

/**
 * Market signals (`GET /v1/signals`, public market data).
 *
 * A signal is a fact about the market recorded once by the worker and served to everyone,
 * newest first. Prices are decimal strings like every money field in the API.
 */

export type SignalKind =
  | 'CROSSOVER_CONFIRMED'
  | 'RVOL_SPIKE'
  | 'DONCHIAN_BREAKOUT'
  | 'SQUEEZE_BREAKOUT';
export type SignalDirection = 'UP' | 'DOWN';
/**
 * The timeframes the crossover producer evaluates; the only ones the filter accepts. 5m and 15m
 * are recorded for the feed and the bot but never sent to Telegram.
 */
export type SignalTimeframe = '5m' | '15m' | '1h' | '4h' | '1d';

export interface MarketSignal {
  /** The producer's idempotency key; stable across polls, so it is the merge key. */
  eventId: string;
  kind: SignalKind;
  symbol: string;
  timeframe: SignalTimeframe;
  direction: SignalDirection;
  /** Close of the evaluated candle (the confirm candle for a crossover). */
  price: DecimalString;
  /** EMA7 at the confirm candle. Null for every kind but a crossover. */
  emaFast: DecimalString | null;
  /** EMA25 at the confirm candle. Null for every kind but a crossover. */
  emaSlow: DecimalString | null;
  /** Open time of the evaluated candle, RFC 3339. */
  candleOpenTime: string;
  /** Open time of the cross candle, RFC 3339. Null for every kind but a crossover. */
  crossOpenTime: string | null;
  detectedAt: string;
  /**
   * The kind's own measurements. Typed loosely on purpose: a newer API can serve a kind this
   * build has never seen, and a reader checks the keys it needs. The shapes per kind are
   * `CrossoverDetails` (possibly empty), `RvolSpikeDetails`, `DonchianBreakoutDetails` and
   * `SqueezeBreakoutDetails`.
   */
  details: SignalDetails;
  /** True when the worker replayed this confirm after a gap rather than seeing it live. */
  catchUp: boolean;
}

export type SignalDetails = Record<string, unknown>;

/**
 * `details` of `CROSSOVER_CONFIRMED`: the signal bot's entry context at the confirm candle.
 * Absent on rows recorded before it existed or on too short a series.
 */
export interface CrossoverDetails {
  /** Mean close of the 20 candles ending at the confirm candle (Bollinger middle band). */
  bbMiddle?: DecimalString;
  /** The confirm candle's volume over the mean volume of the 20 candles before it. */
  volumeRatio?: number;
}

/** `details` of `RVOL_SPIKE`: the candle's volume against the prior 20 candles' mean. */
export interface RvolSpikeDetails {
  rvol: number;
  avgVolume: number;
  volume: number;
}

/** `details` of `DONCHIAN_BREAKOUT`: a close beyond the prior 20 candles' high or low. */
export interface DonchianBreakoutDetails {
  /** The broken high (direction UP) or low (DOWN). */
  level: DecimalString;
  period: number;
  rvol: number;
  /** True when `rvol` was at least 1.5. Volume never decides whether the signal is emitted. */
  volumeConfirmed: boolean;
}

/** `details` of `SQUEEZE_BREAKOUT`: a close outside the bands after a narrow squeeze. */
export interface SqueezeBreakoutDetails {
  /** Band width, `(upper - lower) / middle`, at the candle before the break. */
  bandwidth: number;
  /** Fraction (0..1) of the 120 widths up to that candle that are no wider than it. */
  bandwidthPercentile: number;
  /** The band that was broken: `upperBand` for UP, `lowerBand` for DOWN. */
  upperBand?: DecimalString;
  lowerBand?: DecimalString;
  rvol: number;
}

export interface SignalsResponse {
  signals: MarketSignal[];
  /** Pass back as `before` for the next older page; null on the last page. */
  nextBefore: string | null;
}

/**
 * News (`GET /v1/news`, public market data).
 *
 * Headlines the worker collects from public sources, tagged with the USDT pairs they name.
 * Only the headline, link, time, source and category are stored; the article lives at `url`.
 */

export type NewsSource = 'binance' | 'decrypt' | 'bitcoinmagazine' | 'coindesk' | 'cointelegraph';
/** `listing` and `delisting` come from Binance announcements; everything else is `news`. */
export type NewsCategory = 'news' | 'listing' | 'delisting';

export interface NewsItem {
  /** Stable server id; the merge key across polls. */
  id: string;
  source: NewsSource;
  /** Display name of the source, for example "Bitcoin Magazine". */
  sourceName: string;
  title: string;
  /** Link to the original article. Always http(s); clients still check before linking. */
  url: string;
  category: NewsCategory;
  /** USDT pairs the headline names, for example `["BTCUSDT"]`. May be empty. */
  symbols: string[];
  /** RFC 3339. */
  publishedAt: string;
}

export interface NewsResponse {
  items: NewsItem[];
  /** Pass back as `before` for the next older page; null on the last page. */
  nextBefore: string | null;
}

// ---------------------------------------------------------------------------------------------
// Live market stream — `GET /v1/market/stream?symbol=&interval=` (server-sent events)
//
// The stream opens with a snapshot (`ticker`, `depth`, `trades`, `kline` for the requested
// interval, in that order, each only when the server holds one, then `status` when known) and
// continues with live events. The SSE event name is the `type` below; the `data` line is the
// JSON payload. Prices, quantities and volumes are Binance's decimal strings, passed through
// verbatim so a book price clicked into the order form is the exact tick Binance printed.
// A `: ping` comment arrives at least every 15 seconds.
// ---------------------------------------------------------------------------------------------

/** One order-book level: `[price, quantity]`. */
export type MarketBookLevel = [price: DecimalString, quantity: DecimalString];

/** `ticker`: Binance's rolling 24-hour window, with the change derived from open and last. */
export interface MarketTicker24h {
  symbol: string;
  open: DecimalString;
  high: DecimalString;
  low: DecimalString;
  last: DecimalString;
  /** Base-asset volume. */
  volume: DecimalString;
  /** Quote-asset (USDT) volume. */
  quoteVolume: DecimalString;
  /** `last - open`. */
  change: DecimalString;
  /** `(last - open) / open × 100`, two decimal places; `"0.00"` when open is zero. */
  changePercent: DecimalString;
  /**
   * Binance's time of the last update, epoch ms. A quiet pair only updates when it trades, so
   * this is how old the figures are.
   */
  eventTime: number;
}

/** `GET /v1/market/tickers`: the busiest pairs by 24h quote volume, busiest first. */
export interface MarketTickersResponse {
  tickers: MarketTicker24h[];
}

/** `depth`: the top 20 levels each side, a full snapshot per event (≤ 5 per second). */
export interface MarketDepth {
  symbol: string;
  /** Increases with every book change; keep the highest seen and ignore older events. */
  lastUpdateId: number;
  /** Best (highest) bid first. */
  bids: MarketBookLevel[];
  /** Best (lowest) ask first. */
  asks: MarketBookLevel[];
  /** When the server received the snapshot, epoch ms (Binance sends no time on this stream). */
  time: number;
}

/** One aggregate trade. */
export interface MarketTrade {
  /** Binance's aggregate trade id, increasing per symbol. */
  id: number;
  price: DecimalString;
  quantity: DecimalString;
  /** Trade time, epoch ms. */
  time: number;
  /** True when the buyer's order was resting: the taker sold, so the trade prints as a sell. */
  buyerMaker: boolean;
}

/**
 * `trades`: a batch, newest first (≤ 50). A `snapshot` batch replaces the list; a live batch is
 * prepended. Batches can overlap where the snapshot meets the live stream, so deduplicate on
 * `id`.
 */
export interface MarketTrades {
  symbol: string;
  snapshot: boolean;
  trades: MarketTrade[];
}

/** `kline`: one candle frame for the stream's interval, still forming until `closed`. */
export interface MarketKlineFrame {
  symbol: string;
  interval: Timeframe;
  openTime: number;
  closeTime: number;
  open: DecimalString;
  high: DecimalString;
  low: DecimalString;
  close: DecimalString;
  volume: DecimalString;
  quoteVolume?: DecimalString;
  closed: boolean;
  /** Binance's event time, epoch ms. */
  eventTime: number;
}

/** Whether the book, trades and candle are flowing for the symbol. */
export type MarketStreamState = 'live' | 'stale';

/**
 * `status`: sent when the state changes. `stale` follows 10 seconds without data; `live`
 * follows the first data after that. No status yet means the stream is still connecting.
 */
export interface MarketStreamStatus {
  symbol: string;
  state: MarketStreamState;
  /** When the server last received data for the symbol, epoch ms; null when it never has. */
  lastUpdate: number | null;
}

/** Every event the stream carries, discriminated by the SSE event name. */
export type MarketStreamEvent =
  | { type: 'ticker'; data: MarketTicker24h }
  | { type: 'depth'; data: MarketDepth }
  | { type: 'trades'; data: MarketTrades }
  | { type: 'kline'; data: MarketKlineFrame }
  | { type: 'status'; data: MarketStreamStatus };

export type MarketStreamEventType = MarketStreamEvent['type'];

// ---- Signal bot (`/v1/paper/bot`) ------------------------------------------------------

/**
 * One user's signal bot: trades confirmed EMA7×EMA25 crossovers in the paper futures wallet,
 * long on UP and short on DOWN, with a stop-loss and take-profit that close the position.
 * Money and percentages are decimal strings; percentages are percent (`"2"` is 2%).
 */
export interface SignalBotConfig {
  enabled: boolean;
  timeframe: SignalTimeframe;
  marginUsdt: string;
  leverage: number;
  maxPositions: number;
  stopLossPct: string;
  takeProfitPct: string;
  /** Which signal directions open a position. */
  direction: SignalBotDirection;
  /** Watchlist symbols only, or every USDT perpetual. A backtest always replays every symbol. */
  symbolScope: SignalBotSymbolScope;
  /**
   * A signal against the bot's open position: close it and open the other side, only close it,
   * or keep it. A reverse into a direction the filter excludes only closes.
   */
  onOpposite: SignalBotOnOpposite;
  /** Open only when the confirm close is on the trade's side of the Bollinger middle band (20). */
  entryBollinger: boolean;
  /**
   * Open only when the confirm candle's volume is above this multiple of the 20-candle mean.
   * `"0"` is off; otherwise 1–10.
   */
  minVolumeRatio: string;
  /** `EMA7` moves the stop to EMA7 at each candle close, only toward the price. */
  trailingStop: SignalBotTrailingStop;
  /** Null until the first save: the server answers with its defaults. */
  updatedAt: string | null;
}

export type SignalBotDirection = 'BOTH' | 'LONG' | 'SHORT';
export type SignalBotSymbolScope = 'WATCHLIST' | 'ALL';
export type SignalBotOnOpposite = 'REVERSE' | 'CLOSE' | 'IGNORE';
export type SignalBotTrailingStop = 'OFF' | 'EMA7';

export type SignalBotConfigRequest = Omit<SignalBotConfig, 'updatedAt'>;

/** `CLOSED`: an opposite signal that closed the bot's position and opened nothing. */
export type SignalBotDecisionStatus = 'OPENED' | 'REVERSED' | 'CLOSED' | 'SKIPPED' | 'FAILED';

export type SignalBotDecisionReason =
  | 'STALE_SIGNAL'
  | 'SAME_DIRECTION'
  | 'MANUAL_EXPOSURE'
  | 'NOT_PERPETUAL'
  | 'MAX_POSITIONS'
  | 'PRICE_UNAVAILABLE'
  | 'STOP_BEYOND_LIQUIDATION'
  | 'BELOW_MIN_NOTIONAL'
  | 'WALLET_UNFUNDED'
  | 'EXIT_WOULD_TRIGGER'
  | 'REJECTED'
  | 'DIRECTION_FILTERED'
  | 'OPPOSITE_IGNORED'
  | 'ENTRY_FILTERED';

/** What the bot did with one signal. Prices are the perpetual's, not the spot close. */
export interface SignalBotDecision {
  id: string;
  /** The signal's `eventId`, as `GET /v1/signals` serves it. Absent from an API older than this field. */
  eventId: string;
  symbol: string;
  timeframe: string;
  direction: 'UP' | 'DOWN';
  status: SignalBotDecisionStatus;
  reason: SignalBotDecisionReason | null;
  message: string | null;
  positionId: string | null;
  entryPrice: string | null;
  stopPrice: string | null;
  takeProfitPrice: string | null;
  createdAt: string;
}

export interface SignalBotDecisionsResponse {
  decisions: SignalBotDecision[];
  nextBefore: string | null;
}

/**
 * How a bot position closed. `MANUAL` is any close by an order that is not the bot's;
 * `SIGNAL_CLOSE` an opposite signal that opened nothing in its place.
 */
export type SignalBotCloseKind =
  | 'STOP_LOSS'
  | 'TAKE_PROFIT'
  | 'REVERSED'
  | 'SIGNAL_CLOSE'
  | 'MANUAL'
  | 'LIQUIDATED'
  | 'DELISTED'
  /** A candle closed beyond the EMA7 trailing stop, or the trailed stop itself filled. */
  | 'TRAILING_STOP';

/** One closed bot position. `netPnl` is realized PnL minus fees, without funding. */
export interface SignalBotTrade {
  symbol: string;
  timeframe: string;
  direction: 'UP' | 'DOWN';
  leverage: number;
  entryPrice: DecimalString;
  exitPrice: DecimalString;
  closeKind: SignalBotCloseKind;
  netPnl: DecimalString;
  fees: DecimalString;
  openedAt: string;
  closedAt: string;
}

/** `GET /v1/paper/bot/trades`: the newest 50 closed trades, and a summary over every stored one. */
export interface SignalBotTradesResponse {
  summary: { trades: number; wins: number; netPnl: DecimalString; fees: DecimalString };
  trades: SignalBotTrade[];
}

/**
 * `POST /v1/paper/bot/backtest`: a bot configuration replayed over the stored crossovers of its
 * timeframe in [from, to), every symbol. `from`/`to` are ISO times; the range is at most 90 days.
 */
export type SignalBotBacktestRequest = Omit<SignalBotConfigRequest, 'enabled'> & {
  startingBalance: DecimalString;
  from: string;
  to: string;
};

/** Why a backtest did not open on a signal; a subset of the live bot's reasons. */
export type SignalBotBacktestSkipReason = Exclude<
  SignalBotDecisionReason,
  'STALE_SIGNAL' | 'MANUAL_EXPOSURE' | 'EXIT_WOULD_TRIGGER'
>;

/** `OPEN` is a position still held at the end, marked at the last candle's close. */
export type SignalBotBacktestCloseKind = 'STOP_LOSS' | 'TAKE_PROFIT' | 'REVERSAL' | 'SIGNAL_CLOSE' | 'OPEN';

/** One simulated position. `netPnl` is price PnL minus fees, without funding. */
export interface SignalBotBacktestTrade {
  symbol: string;
  direction: 'UP' | 'DOWN';
  leverage: number;
  quantity: DecimalString;
  entryTime: string;
  entryPrice: DecimalString;
  /** Null while `closeKind` is `OPEN`. */
  exitTime: string | null;
  exitPrice: DecimalString;
  closeKind: SignalBotBacktestCloseKind;
  fees: DecimalString;
  netPnl: DecimalString;
}

/**
 * A finished backtest. The summary's trade counts and win rate (percent) cover closed trades;
 * open ones are in `openPositions`, `unrealizedPnl` and `endingEquity`. At most 1000 trades are
 * listed, the newest last.
 */
export interface SignalBotBacktestResult {
  summary: {
    signals: number;
    trades: number;
    wins: number;
    losses: number;
    winRate: DecimalString;
    netPnl: DecimalString;
    fees: DecimalString;
    grossProfit: DecimalString;
    grossLoss: DecimalString;
    maxDrawdown: DecimalString;
    returnPct: DecimalString;
    endingEquity: DecimalString;
    openPositions: number;
    unrealizedPnl: DecimalString;
  };
  skips: Partial<Record<SignalBotBacktestSkipReason, number>>;
  trades: SignalBotBacktestTrade[];
  /** `oldestSignal` is when stored history of this timeframe starts; null when there is none. */
  range: { from: string; to: string; oldestSignal: string | null };
}

// ---------------------------------------------------------------------------------------------
// Admin dashboard (`/v1/admin`). Mounted only when the API has ADMIN_USER_IDS; a non-admin gets
// 404. Per-user views under `/v1/admin/users/:userId/...` return the same shapes as the user's
// own endpoints.
// ---------------------------------------------------------------------------------------------

export type AdminErrorCode =
  | 'ADMIN_USER_NOT_FOUND'
  | 'ADMIN_CANNOT_BAN_ADMIN'
  | 'ADMIN_UPSTREAM_FAILED'
  | 'ADMIN_NO_PAPER_ACCOUNT';

/** A user's Clerk profile. */
export interface AdminProfile {
  id: string;
  email: string;
  name: string;
  imageUrl?: string;
  createdAt: string;
  lastSignInAt: string | null;
  banned: boolean;
}

/** `GET /v1/admin/users/:userId`. */
export interface AdminUser extends AdminProfile {
  isAdmin: boolean;
}

/** One row of `GET /v1/admin/users`: the profile plus what is stored for the user. */
export interface AdminUserRow extends AdminUser {
  hasSettings: boolean;
  watchlistCount: number;
  hasPaperAccount: boolean;
  futuresBalance: DecimalString | null;
  openFuturesPositions: number;
  botEnabled: boolean;
  botTimeframe: string | null;
  telegramLinked: boolean;
  /** Open positions a bot decision names. */
  openBotPositions: number;
  /** Closed bot trades within SIGNALS_RETENTION, as in `GET /v1/paper/bot/trades`. */
  botTradeCount: number;
  /** Realized PnL minus fees over those trades; null when there are none. */
  botNetPnl: DecimalString | null;
  /** Set when a Postgres filter matched a user Clerk no longer has; only `id` and stored data are filled. */
  clerkMissing?: boolean;
}

/**
 * `filter` of `GET /v1/admin/users`. `banned` is Clerk's and combines with search; the others
 * are Postgres filters, paged by first activity, and refuse a search with 400.
 */
export type AdminUserFilter = 'bot_on' | 'bot_open' | 'telegram' | 'banned';

export interface AdminUserListResponse {
  users: AdminUserRow[];
  totalCount: number;
  /** The filter the API applied; null when none. An API older than filters omits it. */
  filter?: AdminUserFilter | null;
}

/** `GET /v1/admin/overview`. `users` and `banned` come from Clerk and are null when it failed. */
export interface AdminOverview {
  users: number | null;
  banned: number | null;
  withSettings: number;
  botsEnabled: number;
  openBotPositions: number;
  telegramLinked: number;
  botTrades: number;
  botNetPnl: DecimalString;
}

/** `POST /v1/admin/users/:userId/ban`. `botStopped` is true when the ban turned a running bot off. */
export interface AdminBanResponse {
  user: AdminUser;
  botStopped: boolean;
}

/** One admin write, recorded before it ran. `request` is the JSON body, null when there was none. */
export interface AdminAuditEntry {
  id: number;
  actor: string;
  target: string;
  action: string;
  method: string;
  path: string;
  request: unknown;
  createdAt: string;
}

export interface AdminAuditResponse {
  entries: AdminAuditEntry[];
  /** Pass as `before` for the next page; null on the last page. */
  nextBefore: number | null;
}
