package paperapi

import (
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/papertrade"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// This file is the one place store types become wire JSON. The shapes are the binding
// contract in packages/contracts (the Paper* types): field names, decimal STRINGS for every
// money, quantity and price field, and `simulated: true` on every account, order and fill.
// Money is rendered with decimal.String(), which is exact and trims trailing zeros, so no
// value ever passes through a float on its way to the browser.

type balanceDTO struct {
	Asset  string `json:"asset"`
	Free   string `json:"free"`
	Locked string `json:"locked"`
}

type positionDTO struct {
	Asset       string `json:"asset"`
	Symbol      string `json:"symbol"`
	Quantity    string `json:"quantity"`
	AvgCost     string `json:"avgCost"`
	RealizedPnl string `json:"realizedPnl"`
	// MarkPrice and UnrealizedPnl are null together, exactly when no usable price exists.
	MarkPrice     *string `json:"markPrice"`
	UnrealizedPnl *string `json:"unrealizedPnl"`
	PriceStale    bool    `json:"priceStale"`
}

type accountDTO struct {
	Simulated       bool          `json:"simulated"`
	Epoch           int32         `json:"epoch"`
	StartingBalance string        `json:"startingBalance"`
	Balances        []balanceDTO  `json:"balances"`
	Positions       []positionDTO `json:"positions"`
	Equity          string        `json:"equity"`
	EquityStale     bool          `json:"equityStale"`
	// NetDeposits is the virtual USDT topped up this epoch and NetTransfers the signed net of
	// transfers with the futures wallet; TotalPnl is equity minus the starting balance minus
	// both, computed here so the browser does no money math.
	NetDeposits  string `json:"netDeposits"`
	NetTransfers string `json:"netTransfers"`
	TotalPnl     string `json:"totalPnl"`
	// TopupMax is the most one deposit may add; DepositRemaining is the room left under the
	// account cap this epoch (cap minus starting balance minus netDeposits, never below zero).
	// A client offers the smaller of the two as "you can add up to".
	TopupMax         string    `json:"topupMax"`
	DepositRemaining string    `json:"depositRemaining"`
	OpenOrderCount   int       `json:"openOrderCount"`
	CreatedAt        time.Time `json:"createdAt"`
}

type orderDTO struct {
	Simulated     bool      `json:"simulated"`
	ID            string    `json:"id"`
	ClientOrderID string    `json:"clientOrderId"`
	Symbol        string    `json:"symbol"`
	Side          string    `json:"side"`
	Type          string    `json:"type"`
	Price         *string   `json:"price"`
	Quantity      string    `json:"quantity"`
	QuoteQuantity *string   `json:"quoteQuantity"`
	Status        string    `json:"status"`
	CancelReason  *string   `json:"cancelReason"`
	AcceptedAt    time.Time `json:"acceptedAt"`
	UpdatedAt     time.Time `json:"updatedAt"`

	// Stop and trailing fields; null on the types that do not carry them. Times are Binance
	// event milliseconds, as on Binance.
	StopPrice       *string `json:"stopPrice"`
	TrailingDelta   *int32  `json:"trailingDelta"`
	TrailingTime    *int64  `json:"trailingTime"`
	TrailingExtreme *string `json:"trailingExtreme"`
	// IsWorking and WorkingTime follow Binance: a stop order is not working (and has no working
	// time) until it triggers, and then carries the triggering sample's event time; every other
	// type works from acceptance, so it carries its acceptance time in milliseconds.
	IsWorking   bool    `json:"isWorking"`
	WorkingTime *int64  `json:"workingTime"`
	OrderListID *string `json:"orderListId"`
	// ExpiryReason is set on an EXPIRED order (the losing OCO leg: "OCO_TRIGGER"); cancelReason
	// stays for CANCELED orders only.
	ExpiryReason *string `json:"expiryReason"`
}

type fillDTO struct {
	Simulated      bool      `json:"simulated"`
	ID             string    `json:"id"`
	OrderID        string    `json:"orderId"`
	Symbol         string    `json:"symbol"`
	Side           string    `json:"side"`
	Price          string    `json:"price"`
	Quantity       string    `json:"quantity"`
	QuoteAmount    string    `json:"quoteAmount"`
	Fee            string    `json:"fee"`
	FeeRate        string    `json:"feeRate"`
	Liquidity      string    `json:"liquidity"`
	ReferencePrice string    `json:"referencePrice"`
	FilledAt       time.Time `json:"filledAt"`
}

type activityEntryDTO struct {
	Seq       int64       `json:"seq"`
	Type      string      `json:"type"`
	Order     *orderDTO   `json:"order"`
	Fill      *fillDTO    `json:"fill"`
	Deposit   *depositDTO `json:"deposit"`
	CreatedAt time.Time   `json:"createdAt"`
	// OrderListID groups the events of an OCO list's legs; null for anything else.
	OrderListID *string `json:"orderListId"`
}

// depositDTO is POST /account/deposit and the `deposit` of an ACCOUNT_DEPOSIT activity entry
// (PaperDeposit).
type depositDTO struct {
	Simulated bool      `json:"simulated"`
	ID        string    `json:"id"`
	ClientRef string    `json:"clientRef"`
	Amount    string    `json:"amount"`
	CreatedAt time.Time `json:"createdAt"`
	// OrderListID groups the events of an OCO list's legs; null for anything else.
	OrderListID *string `json:"orderListId"`
}

type equityPointDTO struct {
	TakenAt      time.Time `json:"takenAt"`
	Equity       string    `json:"equity"`
	NetDeposits  string    `json:"netDeposits"`
	NetTransfers string    `json:"netTransfers"`
	Pnl          string    `json:"pnl"`
}

// symbolRulesDTO is GET /rules/:symbol (PaperSymbolRules): the filters the server validates
// orders against, and the fee rates it charges, so the web can snap inputs and show the
// minimum before submit. These are real Binance rules, so the DTO carries no `simulated`.
type symbolRulesDTO struct {
	Symbol     string `json:"symbol"`
	BaseAsset  string `json:"baseAsset"`
	QuoteAsset string `json:"quoteAsset"`
	TickSize   string `json:"tickSize"`
	StepSize   string `json:"stepSize"`
	MinQty     string `json:"minQty"`
	// MaxQty is null when the symbol publishes no maximum, rather than a "0" a client could
	// mistake for a real cap.
	MaxQty      *string `json:"maxQty"`
	MinNotional string  `json:"minNotional"`
	// Trailing-delta bounds in basis points: the symbol's TRAILING_DELTA filter, or the
	// 10-2000 fallback when it publishes none.
	MinTrailingAboveDelta int32 `json:"minTrailingAboveDelta"`
	MaxTrailingAboveDelta int32 `json:"maxTrailingAboveDelta"`
	MinTrailingBelowDelta int32 `json:"minTrailingBelowDelta"`
	MaxTrailingBelowDelta int32 `json:"maxTrailingBelowDelta"`
	// The symbol's Binance permissions; an unknown (NULL) flag is reported as false.
	AllowTrailingStop bool   `json:"allowTrailingStop"`
	OcoAllowed        bool   `json:"ocoAllowed"`
	MakerFee          string `json:"makerFee"`
	TakerFee          string `json:"takerFee"`
}

// placeOrderResponse is POST /orders. Fill is an explicit null (never omitted) while a limit
// order rests, matching `fill: PaperFill | null`.
type placeOrderResponse struct {
	Order orderDTO `json:"order"`
	Fill  *fillDTO `json:"fill"`
}

type ordersResponse struct {
	Orders     []orderDTO `json:"orders"`
	NextCursor *string    `json:"nextCursor"`
}

type fillsResponse struct {
	Fills      []fillDTO `json:"fills"`
	NextCursor *string   `json:"nextCursor"`
}

type activityResponse struct {
	Entries    []activityEntryDTO `json:"entries"`
	NextCursor int64              `json:"nextCursor"`
}

type equityResponse struct {
	Points []equityPointDTO `json:"points"`
}

func decStr(d decimal.Decimal) string { return d.String() }

// nullDecStr renders a nullable decimal column as a JSON string or null.
func nullDecStr(d decimal.NullDecimal) *string {
	if !d.Valid {
		return nil
	}
	s := d.Decimal.String()
	return &s
}

// cursorPtr turns the store's "" (no further page) into a JSON null.
func cursorPtr(cursor string) *string {
	if cursor == "" {
		return nil
	}
	return &cursor
}

func toOrderDTO(o store.PaperOrder) orderDTO {
	dto := orderDTO{
		Simulated:       true,
		ID:              o.ID.String(),
		ClientOrderID:   o.ClientOrderID,
		Symbol:          o.Symbol,
		Side:            string(o.Side),
		Type:            string(o.Type),
		Price:           nullDecStr(o.Price),
		Quantity:        decStr(o.Quantity),
		QuoteQuantity:   nullDecStr(o.QuoteQuantity),
		Status:          string(o.Status),
		CancelReason:    o.CancelReason,
		AcceptedAt:      o.AcceptedAt.UTC(),
		UpdatedAt:       o.UpdatedAt.UTC(),
		StopPrice:       nullDecStr(o.StopPrice),
		TrailingDelta:   o.TrailingDelta,
		TrailingTime:    o.TrailingTime,
		TrailingExtreme: nullDecStr(o.TrailingExtreme),
		OrderListID:     uuidStrPtr(o.OrderListID),
	}
	if o.Status == papertrade.StatusExpired {
		dto.CancelReason, dto.ExpiryReason = nil, o.CancelReason
	}
	if o.Type.IsStop() {
		dto.IsWorking, dto.WorkingTime = o.WorkingTime != nil, o.WorkingTime
	} else {
		accepted := o.AcceptedAt.UnixMilli()
		dto.IsWorking, dto.WorkingTime = true, &accepted
	}
	return dto
}

// uuidStrPtr renders an optional id as a JSON string or null.
func uuidStrPtr(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func toEquityPointDTO(p store.EquityPoint) equityPointDTO {
	return equityPointDTO{
		TakenAt:      p.TakenAt.UTC(),
		Equity:       decStr(p.Equity),
		NetDeposits:  decStr(p.NetDeposits),
		NetTransfers: decStr(p.NetTransfers),
		Pnl:          decStr(p.PnL),
	}
}

// toSymbolRulesDTO renders a tradable symbol's rules. filters is what filtersFor accepted,
// so every required rule is present; only MaxQty may be absent (zero).
func toSymbolRulesDTO(
	row dbgen.GetTradableSymbolRow, filters papertrade.Filters, trailing papertrade.TrailingDeltaBounds, cfg Config,
) symbolRulesDTO {
	var maxQty *string
	if filters.MaxQty.IsPositive() {
		s := decStr(filters.MaxQty)
		maxQty = &s
	}
	return symbolRulesDTO{
		Symbol:                row.Symbol,
		BaseAsset:             row.BaseAsset,
		QuoteAsset:            row.QuoteAsset,
		TickSize:              decStr(filters.TickSize),
		StepSize:              decStr(filters.StepSize),
		MinQty:                decStr(filters.MinQty),
		MaxQty:                maxQty,
		MinNotional:           decStr(filters.MinNotional),
		MinTrailingAboveDelta: trailing.MinAbove,
		MaxTrailingAboveDelta: trailing.MaxAbove,
		MinTrailingBelowDelta: trailing.MinBelow,
		MaxTrailingBelowDelta: trailing.MaxBelow,
		AllowTrailingStop:     row.AllowTrailingStop != nil && *row.AllowTrailingStop,
		OcoAllowed:            row.OcoAllowed != nil && *row.OcoAllowed,
		MakerFee:              decStr(cfg.MakerFee),
		TakerFee:              decStr(cfg.TakerFee),
	}
}

func toFillDTO(f store.PaperFill) fillDTO {
	return fillDTO{
		Simulated:      true,
		ID:             f.ID.String(),
		OrderID:        f.OrderID.String(),
		Symbol:         f.Symbol,
		Side:           string(f.Side),
		Price:          decStr(f.Price),
		Quantity:       decStr(f.Quantity),
		QuoteAmount:    decStr(f.QuoteAmount),
		Fee:            decStr(f.Fee),
		FeeRate:        decStr(f.FeeRate),
		Liquidity:      string(f.Liquidity),
		ReferencePrice: decStr(f.ReferencePrice),
		FilledAt:       f.FilledAt.UTC(),
	}
}

func toFillDTOPtr(f *store.PaperFill) *fillDTO {
	if f == nil {
		return nil
	}
	dto := toFillDTO(*f)
	return &dto
}

func toActivityDTO(a store.PaperActivity) activityEntryDTO {
	entry := activityEntryDTO{Seq: a.Seq, Type: a.Type, CreatedAt: a.CreatedAt.UTC(), OrderListID: uuidStrPtr(a.OrderListID)}
	if a.Order != nil {
		o := toOrderDTO(*a.Order)
		entry.Order = &o
	}
	entry.Fill = toFillDTOPtr(a.Fill)
	if a.Deposit != nil {
		d := toDepositDTO(*a.Deposit)
		entry.Deposit = &d
	}
	return entry
}

func toDepositDTO(d store.PaperDeposit) depositDTO {
	return depositDTO{
		Simulated: true,
		ID:        d.ID.String(),
		ClientRef: d.ClientRef,
		Amount:    decStr(d.Amount),
		CreatedAt: d.CreatedAt.UTC(),
	}
}

// setDepositAllowance fills the top-up fields the account view carries beside the equity.
func (d *accountDTO) setDepositAllowance(acct store.PaperAccount, limits papertrade.DepositLimits) {
	d.TopupMax = decStr(limits.TopupMax)
	d.DepositRemaining = decStr(limits.Remaining(acct.StartingBalance, acct.NetDeposits))
}

// heldAssets lists every non-USDT asset with a nonzero total, sorted so output and the Redis
// call are deterministic. It defines both which positions are shown and which prices are read.
func heldAssets(bal papertrade.Balances) []string {
	var assets []string
	for asset, b := range bal {
		if asset != papertrade.QuoteAsset && b.Total().IsPositive() {
			assets = append(assets, asset)
		}
	}
	slices.Sort(assets)
	return assets
}

// heldSymbols is heldAssets as the price hash's keys.
func heldSymbols(bal papertrade.Balances) []string {
	assets := heldAssets(bal)
	for i, a := range assets {
		assets[i] = a + papertrade.QuoteAsset
	}
	return assets
}

// toAccountDTO marks the account to the given price samples.
//
// Balances: USDT is always listed (first); other assets only while they have a nonzero total,
// so a fully sold position does not leave a row of zeros. Positions follow the same rule and
// carry quantity = free + locked, as the store keeps one source of truth for holdings.
//
// A position with no usable price has null markPrice/unrealizedPnl and priceStale true: the
// number cannot be trusted, and the flag matches how Equity treats a missing price.
func toAccountDTO(
	state store.PaperAccountState, px map[string]prices.Sample, now time.Time, staleAfter time.Duration,
) accountDTO {
	nowMs := now.UnixMilli()
	staleMs := staleAfter.Milliseconds()

	samples := make(map[string]papertrade.PriceSample, len(px))
	for symbol, s := range px {
		samples[symbol] = papertrade.PriceSample(s)
	}
	equity, equityStale := papertrade.Equity(state.Balances, samples, nowMs, staleMs)

	usdt := state.Balances.Get(papertrade.QuoteAsset)
	balances := []balanceDTO{{Asset: papertrade.QuoteAsset, Free: decStr(usdt.Free), Locked: decStr(usdt.Locked)}}
	positions := []positionDTO{}

	for _, asset := range heldAssets(state.Balances) {
		b := state.Balances[asset]
		qty := b.Total()
		pos := state.Positions[asset]
		symbol := asset + papertrade.QuoteAsset

		p := positionDTO{
			Asset:       asset,
			Symbol:      symbol,
			Quantity:    decStr(qty),
			AvgCost:     decStr(pos.AvgCost),
			RealizedPnl: decStr(pos.RealizedPnL),
			PriceStale:  true,
		}
		if s, ok := samples[symbol]; ok && s.Price.IsPositive() {
			mark := decStr(s.Price)
			pnl := decStr(papertrade.Unrealized(pos, qty, s.Price))
			p.MarkPrice, p.UnrealizedPnl = &mark, &pnl
			p.PriceStale = nowMs-s.EventTime > staleMs
		}
		positions = append(positions, p)

		balances = append(balances, balanceDTO{Asset: asset, Free: decStr(b.Free), Locked: decStr(b.Locked)})
	}

	return accountDTO{
		Simulated:       true,
		Epoch:           state.Account.Epoch,
		StartingBalance: decStr(state.Account.StartingBalance),
		Balances:        balances,
		Positions:       positions,
		Equity:          decStr(equity),
		EquityStale:     equityStale,
		NetDeposits:     decStr(state.Account.NetDeposits),
		NetTransfers:    decStr(state.Account.NetTransfers),
		TotalPnl: decStr(papertrade.TotalPnL(
			equity, state.Account.StartingBalance, state.Account.NetDeposits, state.Account.NetTransfers)),
		OpenOrderCount: state.OpenOrderCount,
		CreatedAt:      state.Account.CreatedAt.UTC(),
	}
}

// normalizeSymbol canonicalises a client-supplied symbol.
func normalizeSymbol(s string) string { return strings.ToUpper(strings.TrimSpace(s)) }
