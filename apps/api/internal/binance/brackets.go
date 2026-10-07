package binance

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/shopspring/decimal"
)

// BracketsURL is the public endpoint Binance's own website reads its leverage-and-margin
// table from. It needs no key, unlike GET /fapi/v1/leverageBracket, which is signed and is
// never called. It is unofficial, so every caller must fail soft: keep the last good
// brackets and report, never stop trading over it.
const BracketsURL = "https://www.binance.com/bapi/futures/v1/friendly/future/common/brackets"

// bracketsMaxBytes bounds the response. The full table was 1.7MB on 2026-10-07.
const bracketsMaxBytes = 16 << 20

// BracketTier is one notional tier as Binance publishes it, decoded exactly.
type BracketTier struct {
	NotionalFloor decimal.Decimal
	NotionalCap   decimal.Decimal
	// MaintMarginRate is the maintenance-margin ratio for a position whose notional is in
	// this tier; MaintAmount is the "cum" amount that makes the tiered maintenance margin
	// continuous across tier boundaries.
	MaintMarginRate decimal.Decimal
	MaintAmount     decimal.Decimal
	// MaxLeverage is maxOpenPosLeverage: the highest leverage a position in this tier may use.
	MaxLeverage int
}

// SymbolBrackets is one symbol's tiers, lowest notional first.
type SymbolBrackets struct {
	Symbol string
	Tiers  []BracketTier
}

// rawBracketTier keeps every number as json.Number. The website sends JSON floats (0.004,
// 300000), and decoding those into float64 would round a maintenance rate before it is ever
// compared; json.Number keeps the literal, which decimal parses exactly.
type rawBracketTier struct {
	BracketSeq                   json.Number `json:"bracketSeq"`
	BracketNotionalFloor         json.Number `json:"bracketNotionalFloor"`
	BracketNotionalCap           json.Number `json:"bracketNotionalCap"`
	BracketMaintenanceMarginRate json.Number `json:"bracketMaintenanceMarginRate"`
	CumFastMaintenanceAmount     json.Number `json:"cumFastMaintenanceAmount"`
	MaxOpenPosLeverage           json.Number `json:"maxOpenPosLeverage"`
}

// rawSymbolBrackets keeps the tiers raw so each symbol decodes on its own: a json.Number field
// that meets a string fails its decode, and that failure must cost one symbol, not the table.
type rawSymbolBrackets struct {
	Symbol       string          `json:"symbol"`
	RiskBrackets json.RawMessage `json:"riskBrackets"`
}

type rawBracketsResponse struct {
	Code string `json:"code"`
	Data *struct {
		Brackets []rawSymbolBrackets `json:"brackets"`
	} `json:"data"`
}

// ParseBrackets decodes the website's brackets payload. It fails when the envelope is not the
// expected shape, which is what a changed or retired endpoint looks like. A symbol whose tiers
// will not decode is skipped, and skipped reports how many: one malformed symbol must not cost
// every other symbol its refresh. Tiers are returned as published; whether they are internally
// consistent is the domain's call (paperfutures.ValidateTiers), not the transport's.
func ParseBrackets(payload []byte) (out []SymbolBrackets, skipped int, err error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var response rawBracketsResponse
	if err := decoder.Decode(&response); err != nil {
		return nil, 0, fmt.Errorf("decode brackets: %w", err)
	}
	if response.Code != "000000" || response.Data == nil {
		return nil, 0, fmt.Errorf("brackets response has code %q and no data", response.Code)
	}

	out = make([]SymbolBrackets, 0, len(response.Data.Brackets))
	for _, symbol := range response.Data.Brackets {
		tiers, ok := parseBracketTiers(symbol.RiskBrackets)
		if !ok || symbol.Symbol == "" || !IsSafeSymbol(symbol.Symbol) {
			skipped++
			continue
		}
		out = append(out, SymbolBrackets{Symbol: symbol.Symbol, Tiers: tiers})
	}
	return out, skipped, nil
}

func parseBracketTiers(payload json.RawMessage) ([]BracketTier, bool) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var raw []rawBracketTier
	if err := decoder.Decode(&raw); err != nil || len(raw) == 0 {
		return nil, false
	}
	tiers := make([]BracketTier, 0, len(raw))
	for _, tier := range raw {
		floor, err1 := decimal.NewFromString(tier.BracketNotionalFloor.String())
		capValue, err2 := decimal.NewFromString(tier.BracketNotionalCap.String())
		rate, err3 := decimal.NewFromString(tier.BracketMaintenanceMarginRate.String())
		cum, err4 := decimal.NewFromString(tier.CumFastMaintenanceAmount.String())
		leverage, err5 := tier.MaxOpenPosLeverage.Int64()
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
			return nil, false
		}
		if leverage < 1 || leverage > 1000 {
			return nil, false
		}
		tiers = append(tiers, BracketTier{
			NotionalFloor:   floor,
			NotionalCap:     capValue,
			MaintMarginRate: rate,
			MaintAmount:     cum,
			MaxLeverage:     int(leverage),
		})
	}
	return tiers, true
}

// FetchBrackets reads the website's brackets table. It is deliberately outside the weight
// budgets: the host is www.binance.com, not an API host, and the worker calls it once a day.
func FetchBrackets(ctx context.Context, client *http.Client, endpoint string) ([]SymbolBrackets, int, error) {
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	if endpoint == "" {
		endpoint = BracketsURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, bracketsMaxBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("read brackets: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, 0, &HTTPError{Status: resp.StatusCode, Body: string(body[:min(len(body), 512)])}
	}
	return ParseBrackets(body)
}
