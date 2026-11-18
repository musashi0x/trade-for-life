package signalbot

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

func d(s string) decimal.Decimal { return decimal.RequireFromString(s) }

func TestDecide(t *testing.T) {
	def := DefaultConfig()
	with := func(direction, opposite string) Config {
		c := DefaultConfig()
		c.Direction, c.OnOpposite = direction, opposite
		return c
	}
	long, short := SymbolState{BotSide: paperfutures.Long}, SymbolState{BotSide: paperfutures.Short}
	tests := []struct {
		name       string
		direction  string
		filtered   bool
		st         SymbolState
		cfg        Config
		want       Action
		wantReason string
	}{
		{"flat opens", DirectionUp, false, SymbolState{}, def, ActionOpen, ""},
		{"flat opens short", DirectionDown, false, SymbolState{}, def, ActionOpen, ""},
		{"long holds on up", DirectionUp, false, long, def, ActionHold, ReasonSameDirection},
		{"short holds on down", DirectionDown, false, short, def, ActionHold, ReasonSameDirection},
		{"long reverses on down", DirectionDown, false, long, def, ActionReverse, ""},
		{"short reverses on up", DirectionUp, false, short, def, ActionReverse, ""},
		{"manual skips", DirectionUp, false, SymbolState{Manual: true}, def, ActionSkip, ReasonManualExposure},
		{"manual beats a bot position", DirectionDown, false, SymbolState{BotSide: paperfutures.Long, Manual: true}, def, ActionSkip, ReasonManualExposure},

		{"long-only opens long", DirectionUp, false, SymbolState{}, with(TradeLong, OppositeReverse), ActionOpen, ""},
		{"long-only skips a short", DirectionDown, false, SymbolState{}, with(TradeLong, OppositeReverse), ActionSkip, ReasonDirectionFiltered},
		{"short-only skips a long", DirectionUp, false, SymbolState{}, with(TradeShort, OppositeReverse), ActionSkip, ReasonDirectionFiltered},
		{"long-only closes instead of reversing", DirectionDown, false, long, with(TradeLong, OppositeReverse), ActionClose, ""},
		{"short-only reverses a long into a short", DirectionDown, false, long, with(TradeShort, OppositeReverse), ActionReverse, ""},
		{"close mode closes", DirectionUp, false, short, with(TradeBoth, OppositeClose), ActionClose, ""},
		{"ignore mode holds", DirectionDown, false, long, with(TradeBoth, OppositeIgnore), ActionHold, ReasonOppositeIgnored},
		{"ignore mode still holds same side", DirectionUp, false, long, with(TradeBoth, OppositeIgnore), ActionHold, ReasonSameDirection},
		{"manual beats the filter", DirectionDown, false, SymbolState{Manual: true}, with(TradeLong, OppositeClose), ActionSkip, ReasonManualExposure},

		{"filtered entry skips", DirectionUp, true, SymbolState{}, def, ActionSkip, ReasonEntryFiltered},
		{"direction filter reported first", DirectionDown, true, SymbolState{}, with(TradeLong, OppositeReverse), ActionSkip, ReasonDirectionFiltered},
		{"filtered reverse only closes", DirectionDown, true, long, def, ActionClose, ""},
		{"filtered same side holds", DirectionUp, true, long, def, ActionHold, ReasonSameDirection},
		{"filtered opposite still ignored", DirectionDown, true, long, with(TradeBoth, OppositeIgnore), ActionHold, ReasonOppositeIgnored},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := Decide(tt.direction, tt.filtered, tt.st, tt.cfg)
			if got != tt.want || reason != tt.wantReason {
				t.Errorf("Decide = %v %q, want %v %q", got, reason, tt.want, tt.wantReason)
			}
		})
	}
}

func TestValidateConfig(t *testing.T) {
	if err := ValidateConfig(DefaultConfig()); err != nil {
		t.Fatalf("defaults rejected: %v", err)
	}
	tests := []struct {
		name     string
		mutate   func(*Config)
		wantText string
	}{
		{"bad timeframe", func(c *Config) { c.Timeframe = "30m" }, "timeframe"},
		{"volume ratio below 1", func(c *Config) { c.MinVolumeRatio = d("0.5") }, "minVolumeRatio"},
		{"volume ratio above 10", func(c *Config) { c.MinVolumeRatio = d("11") }, "minVolumeRatio"},
		{"bad trailing stop", func(c *Config) { c.TrailingStop = "SWING" }, "trailingStop"},
		{"margin too low", func(c *Config) { c.MarginUSDT = d("5") }, "marginUsdt"},
		{"leverage too high", func(c *Config) { c.Leverage = 21 }, "leverage"},
		{"no positions", func(c *Config) { c.MaxPositions = 0 }, "maxPositions"},
		{"stop too small", func(c *Config) { c.StopLossPct = d("0.05") }, "stopLossPct"},
		{"take-profit too large", func(c *Config) { c.TakeProfitPct = d("501") }, "takeProfitPct"},
		{"stop beyond liquidation", func(c *Config) { c.Leverage, c.StopLossPct = 20, d("5") }, "below 2.5 at 20x"},
		{"stop at the limit", func(c *Config) { c.Leverage, c.StopLossPct = 20, d("2.5") }, "stopLossPct"},
		{"bad direction", func(c *Config) { c.Direction = "UP" }, "direction"},
		{"bad scope", func(c *Config) { c.SymbolScope = "" }, "symbolScope"},
		{"bad opposite", func(c *Config) { c.OnOpposite = "FLIP" }, "onOpposite"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := DefaultConfig()
			tt.mutate(&c)
			err := ValidateConfig(c)
			if !errors.Is(err, papertrade.ErrInvalidBotConfig) || !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("ValidateConfig = %v, want %s naming %q", err, papertrade.ErrInvalidBotConfig.Code, tt.wantText)
			}
		})
	}
}

func TestLiquidationLimitPct(t *testing.T) {
	if got := LiquidationLimitPct(3, d("0.4")); !got.Round(4).Equal(d("32.9333")) {
		t.Errorf("LiquidationLimitPct(3, 0.4) = %s, want about 32.93", got)
	}
	if got := LiquidationLimitPct(20, d("2.5")); !got.Equal(d("2.5")) {
		t.Errorf("LiquidationLimitPct(20, 2.5) = %s, want 2.5", got)
	}
}

var ethFilters = paperfutures.Filters{
	Tradable: true, TickSize: d("0.01"), MarketStepSize: d("0.001"), MarketMinQty: d("0.001"),
	MarketMaxQty: d("10000"), MinNotional: d("20"),
}

func TestQuantity(t *testing.T) {
	tests := []struct {
		name   string
		margin string
		lev    int
		last   string
		want   string
		wantOK bool
	}{
		{"spec example", "100", 3, "2000", "0.15", true},
		{"floors to step", "100", 3, "2999", "0.1", true},
		{"below min notional", "5", 3, "2000", "0", false},
		{"capped at max", "100000", 20, "0.01", "10000", true},
		{"no price", "100", 3, "0", "0", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Quantity(d(tt.margin), tt.lev, d(tt.last), ethFilters)
			if ok != tt.wantOK || !got.Equal(d(tt.want)) {
				t.Errorf("Quantity = %s %v, want %s %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestExitPrices(t *testing.T) {
	stop, tp := ExitPrices(paperfutures.Long, d("2000"), d("2"), d("4"), d("0.01"))
	if !stop.Equal(d("1960")) || !tp.Equal(d("2080")) {
		t.Errorf("long exits = %s / %s, want 1960 / 2080", stop, tp)
	}
	stop, tp = ExitPrices(paperfutures.Short, d("2000"), d("2"), d("4"), d("0.01"))
	if !stop.Equal(d("2040")) || !tp.Equal(d("1920")) {
		t.Errorf("short exits = %s / %s, want 2040 / 1920", stop, tp)
	}
	stop, _ = ExitPrices(paperfutures.Long, d("1.2345"), d("2"), d("4"), d("0.001"))
	if !stop.Equal(d("1.21")) {
		t.Errorf("long stop on a fine tick = %s, want 1.21 (1.20981 rounded)", stop)
	}
}

func TestOrderID(t *testing.T) {
	pattern := regexp.MustCompile(`^[A-Za-z0-9._:/-]{1,64}$`) // paperapi's clientOrderIDPattern
	ids := map[string]bool{}
	for _, event := range []string{"sha256:" + strings.Repeat("ab", 32), strings.Repeat("cd", 32), "short"} {
		for _, leg := range []string{LegEntry, LegStopLoss, LegTakeProfit, LegClose, LegFlatten} {
			id := OrderID(event, leg)
			if !pattern.MatchString(id) || !IsBotOrder(id) {
				t.Errorf("OrderID(%q, %q) = %q is not a valid bot clientOrderId", event, leg, id)
			}
			if ids[id] {
				t.Errorf("OrderID(%q, %q) = %q repeats", event, leg, id)
			}
			ids[id] = true
		}
	}
	if got := OrderID("sha256:"+strings.Repeat("ab", 32), LegEntry); got != "bot-"+strings.Repeat("ab", 16)+"-e" {
		t.Errorf("OrderID strips the scheme and keeps 32 hex: got %q", got)
	}
	if IsBotOrder("my-order") {
		t.Error("a user id counted as a bot order")
	}
}

func TestDirectionMapping(t *testing.T) {
	if PositionSide(DirectionUp) != paperfutures.Long || EntrySide(DirectionUp) != paperfutures.SideBuy {
		t.Error("UP must open a long with a BUY")
	}
	if PositionSide(DirectionDown) != paperfutures.Short || EntrySide(DirectionDown) != paperfutures.SideSell {
		t.Error("DOWN must open a short with a SELL")
	}
}

func TestEntryFilter(t *testing.T) {
	sig := func(direction, price, details string) store.MarketSignal {
		return store.MarketSignal{Direction: direction, Price: d(price), Details: json.RawMessage(details)}
	}
	ctx := `{"bbMiddle":"100","volumeRatio":1.5}`
	bb, vol, both := DefaultConfig(), DefaultConfig(), DefaultConfig()
	bb.EntryBollinger = true
	vol.MinVolumeRatio = d("1.2")
	both.EntryBollinger, both.MinVolumeRatio = true, d("2")
	tests := []struct {
		name string
		sig  store.MarketSignal
		cfg  Config
		want string // substring of the message; "" passes
	}{
		{"no filter passes anything", sig(DirectionUp, "90", `{}`), DefaultConfig(), ""},
		{"long above middle", sig(DirectionUp, "101", ctx), bb, ""},
		{"long at middle", sig(DirectionUp, "100", ctx), bb, ""},
		{"long below middle", sig(DirectionUp, "99", ctx), bb, "below the Bollinger"},
		{"short below middle", sig(DirectionDown, "99", ctx), bb, ""},
		{"short above middle", sig(DirectionDown, "101", ctx), bb, "above the Bollinger"},
		{"no band recorded", sig(DirectionUp, "101", `{}`), bb, "no Bollinger"},
		{"volume above ratio", sig(DirectionUp, "1", ctx), vol, ""},
		{"volume at ratio fails", sig(DirectionUp, "1", `{"volumeRatio":1.2}`), vol, "not above 1.2"},
		{"no volume recorded", sig(DirectionUp, "1", `{"bbMiddle":"1"}`), vol, "no volume"},
		{"both: band passes, volume fails", sig(DirectionUp, "101", ctx), both, "not above 2"},
		{"unreadable details", sig(DirectionUp, "1", `[`), bb, "unreadable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EntryFilter(tt.sig, tt.cfg)
			if (tt.want == "") != (got == "") || !strings.Contains(got, tt.want) {
				t.Errorf("EntryFilter = %q, want %q", got, tt.want)
			}
		})
	}
}
