// Package marketstream carries live market data for viewed symbols from the worker to
// browsers: the Redis keys and payloads both sides agree on, the per-replica hub that fans
// Redis pub/sub out to SSE clients, and the SSE endpoint itself.
//
// The path is worker focus stream → Redis → API hub → SSE. The worker is the only process
// holding a Binance connection; an API replica only ever reads Redis. Interest flows the
// other way, through a ZSET the API refreshes and the worker polls, so a symbol is subscribed
// upstream only while someone is viewing it.
package marketstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
)

// Keys names everything one market's stream shares between the worker and the API: the
// interest ZSET, the heartbeat, the pub/sub channels, the snapshot keys, the 24h ticker hash
// and the readiness name. Spot and futures each have one, so the two streams never read or
// write each other's data even where a symbol (BTCUSDT) exists on both markets.
type Keys struct {
	// Market labels the stream in logs ("spot" or "futures").
	Market string
	// InterestKey is a ZSET of SYMBOL → expiry (epoch ms). API replicas raise a symbol's
	// expiry while serving it; the worker focuses the unexpired, eligible, newest members.
	// A ZSET rather than pub/sub because a lost message would leave a viewed symbol dark,
	// while a score simply expires and heals.
	InterestKey string
	// LastKey holds the epoch-ms time of the worker's last publish, or of its last idle
	// heartbeat when nothing is focused. Readiness reads it.
	LastKey string

	ChannelPrefix   string
	DepthKeyPrefix  string
	TradesKeyPrefix string
	KlineKeyPrefix  string

	// TickerHashKey is the 24h window hash the hub reads, in prices' ticker encoding.
	TickerHashKey string
	// DegradationName names the focus stream on the readiness response.
	DegradationName string
}

// SpotKeys is the spot stream's namespace, unchanged since the stream shipped.
var SpotKeys = Keys{
	Market:          "spot",
	InterestKey:     "tfl:md:interest",
	LastKey:         "tfl:md:last",
	ChannelPrefix:   "tfl.md.",
	DepthKeyPrefix:  "tfl:md:depth:",
	TradesKeyPrefix: "tfl:md:trades:",
	KlineKeyPrefix:  "tfl:md:kline:",
	TickerHashKey:   prices.TickerHashKey,
	DegradationName: "market_stream",
}

// FuturesKeys is the USDⓈ-M perpetuals stream's namespace.
var FuturesKeys = Keys{
	Market:          "futures",
	InterestKey:     "tfl:fmd:interest",
	LastKey:         "tfl:fmd:last",
	ChannelPrefix:   "tfl.fmd.",
	DepthKeyPrefix:  "tfl:fmd:depth:",
	TradesKeyPrefix: "tfl:fmd:trades:",
	KlineKeyPrefix:  "tfl:fmd:kline:",
	TickerHashKey:   prices.FuturesTickerHashKey,
	DegradationName: "futures_market_stream",
}

// orSpot returns k, or SpotKeys when k is the zero value.
func (k Keys) orSpot() Keys {
	if k.InterestKey == "" {
		return SpotKeys
	}
	return k
}

// Channel is the pub/sub channel carrying one symbol's live events.
func (k Keys) Channel(symbol string) string { return k.ChannelPrefix + symbol }

// SymbolFromChannel recovers the symbol from a Channel name.
func (k Keys) SymbolFromChannel(channel string) (string, bool) {
	prefix := k.ChannelPrefix
	if len(channel) <= len(prefix) || channel[:len(prefix)] != prefix {
		return "", false
	}
	return channel[len(prefix):], true
}

// DepthKey holds the newest book snapshot (a Depth) for one symbol.
func (k Keys) DepthKey(symbol string) string { return k.DepthKeyPrefix + symbol }

// TradesKey is a list of the newest trades (each a Trade), newest at the head.
func (k Keys) TradesKey(symbol string) string { return k.TradesKeyPrefix + symbol }

// KlineKey holds the newest frame (a Kline) of one symbol's interval.
func (k Keys) KlineKey(symbol, interval string) string {
	return k.KlineKeyPrefix + symbol + ":" + interval
}

// Spot names, kept as package-level helpers for the spot stream's callers.
const (
	// InterestKey is SpotKeys.InterestKey.
	InterestKey = "tfl:md:interest"
	// LastKey is SpotKeys.LastKey.
	LastKey = "tfl:md:last"
)

// Snapshot retention and interest timing.
const (
	// DepthTTL keeps a book snapshot only while it is fresh: a book older than this is not
	// worth showing a new viewer as current.
	DepthTTL = 5 * time.Second
	// TradesTTL and KlineTTL outlive a short worker restart, so a reconnecting viewer still
	// gets recent trades and the forming candle.
	TradesTTL = 2 * time.Minute
	KlineTTL  = 2 * time.Minute
	// MaxTrades is how many trades the snapshot list keeps and one batch carries.
	MaxTrades = 50

	// InterestTTL is how long a symbol stays focused after its last viewer leaves. It keeps
	// a page reload from unsubscribing and resubscribing upstream.
	InterestTTL = 45 * time.Second
	// InterestHeartbeat is how often a replica refreshes the symbols it serves; a third of
	// the TTL so two missed beats still do not drop a viewed symbol.
	InterestHeartbeat = 15 * time.Second

	// StaleAfter is how long a symbol may go without data before viewers are told it is
	// stale, and how old LastKey may be before readiness reports the stream degraded.
	StaleAfter = 10 * time.Second
)

// DegradationName is SpotKeys.DegradationName.
const DegradationName = "market_stream"

// Channel is SpotKeys.Channel.
func Channel(symbol string) string { return SpotKeys.Channel(symbol) }

// SymbolFromChannel is SpotKeys.SymbolFromChannel.
func SymbolFromChannel(channel string) (string, bool) { return SpotKeys.SymbolFromChannel(channel) }

// DepthKey is SpotKeys.DepthKey.
func DepthKey(symbol string) string { return SpotKeys.DepthKey(symbol) }

// TradesKey is SpotKeys.TradesKey.
func TradesKey(symbol string) string { return SpotKeys.TradesKey(symbol) }

// KlineKey is SpotKeys.KlineKey.
func KlineKey(symbol, interval string) string { return SpotKeys.KlineKey(symbol, interval) }

// Event kinds. They are the envelope's kind on Redis and the SSE event name on the wire.
const (
	KindTicker = "ticker"
	KindDepth  = "depth"
	KindTrades = "trades"
	KindKline  = "kline"
	KindStatus = "status"
)

// Envelope is what the worker publishes on a symbol's channel. Data is the event exactly as
// the SSE client receives it, so the hub forwards it without decoding.
type Envelope struct {
	Kind string `json:"kind"`
	// Interval is set on kline events, so a hub can route by interval without decoding Data.
	Interval string          `json:"interval,omitempty"`
	Data     json.RawMessage `json:"data"`
}

// The event payloads. Prices and quantities are Binance's decimal strings, never floats:
// a book price clicked into the order form must be the exact tick Binance printed.

// Depth is the top of the book.
type Depth struct {
	Symbol       string      `json:"symbol"`
	LastUpdateID int64       `json:"lastUpdateId"`
	Bids         [][2]string `json:"bids"`
	Asks         [][2]string `json:"asks"`
	// Time is when the worker received the snapshot, in epoch ms. Binance's partial book
	// stream carries no event time of its own.
	Time int64 `json:"time"`
}

// Trade is one aggregate trade.
type Trade struct {
	ID       int64  `json:"id"`
	Price    string `json:"price"`
	Quantity string `json:"quantity"`
	Time     int64  `json:"time"`
	// BuyerMaker true means the taker sold: the trade prints as a sell.
	BuyerMaker bool `json:"buyerMaker"`
}

// Trades is a batch of trades, newest first. A snapshot batch replaces what the client
// holds; a live batch is prepended. The two can overlap at the boundary, so clients
// deduplicate on ID.
type Trades struct {
	Symbol   string  `json:"symbol"`
	Snapshot bool    `json:"snapshot"`
	Trades   []Trade `json:"trades"`
}

// Kline is one candle frame, forming (Closed false) or final.
type Kline struct {
	Symbol      string `json:"symbol"`
	Interval    string `json:"interval"`
	OpenTime    int64  `json:"openTime"`
	CloseTime   int64  `json:"closeTime"`
	Open        string `json:"open"`
	High        string `json:"high"`
	Low         string `json:"low"`
	Close       string `json:"close"`
	Volume      string `json:"volume"`
	QuoteVolume string `json:"quoteVolume,omitempty"`
	Closed      bool   `json:"closed"`
	EventTime   int64  `json:"eventTime"`
}

// Ticker is the rolling 24-hour window with its derived change.
type Ticker struct {
	Symbol        string `json:"symbol"`
	Open          string `json:"open"`
	High          string `json:"high"`
	Low           string `json:"low"`
	Last          string `json:"last"`
	Volume        string `json:"volume"`
	QuoteVolume   string `json:"quoteVolume"`
	Change        string `json:"change"`
	ChangePercent string `json:"changePercent"`
	// EventTime is Binance's time of the last update; a quiet pair's figures age with it.
	EventTime int64 `json:"eventTime"`
}

// Stream states carried by a Status event.
const (
	StateLive  = "live"
	StateStale = "stale"
)

// Status says whether a symbol's book, trades, and candles are flowing.
type Status struct {
	Symbol string `json:"symbol"`
	State  string `json:"state"`
	// LastUpdate is when this replica last received data for the symbol, in epoch ms, or
	// null when it has received none.
	LastUpdate *int64 `json:"lastUpdate"`
}

// FocusDegraded is SpotKeys.FocusDegraded.
func FocusDegraded(ctx context.Context, client *redis.Client, now time.Time, staleAfter time.Duration) bool {
	return SpotKeys.FocusDegraded(ctx, client, now, staleAfter)
}

// LastPublish is SpotKeys.LastPublish.
func LastPublish(ctx context.Context, client *redis.Client) (time.Time, error) {
	return SpotKeys.LastPublish(ctx, client)
}

// FocusDegraded reports whether the worker's focus stream has not published or heartbeated
// within staleAfter. Any read failure counts as degraded: freshness that cannot be confirmed
// is not fresh. It compares the worker's clock to this one, so skew shifts the threshold.
func (k Keys) FocusDegraded(ctx context.Context, client *redis.Client, now time.Time, staleAfter time.Duration) bool {
	last, err := k.LastPublish(ctx, client)
	if err != nil || last.IsZero() {
		return true
	}
	return now.Sub(last) > staleAfter
}

// LastPublish reads LastKey. The zero time means nothing has been recorded.
func (k Keys) LastPublish(ctx context.Context, client *redis.Client) (time.Time, error) {
	raw, err := client.Get(ctx, k.LastKey).Result()
	if errors.Is(err, redis.Nil) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read %s focus stream heartbeat: %w", k.Market, err)
	}
	ms, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse %s focus stream heartbeat: %w", k.Market, err)
	}
	return time.UnixMilli(ms), nil
}
