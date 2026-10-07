package paperapi

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/prices"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store"
)

// The futures wire shapes are the PaperFutures* types in packages/contracts. Money is decimal
// strings; every derived figure (uPnL, liquidation price, equity, PnL) is computed here so the
// browser does no money math.

type futuresPositionDTO struct {
	Simulated        bool       `json:"simulated"`
	ID               string     `json:"id"`
	Symbol           string     `json:"symbol"`
	Side             string     `json:"side"`
	Quantity         string     `json:"quantity"`
	EntryPrice       string     `json:"entryPrice"`
	MarkPrice        *string    `json:"markPrice"`
	LiquidationPrice *string    `json:"liquidationPrice"`
	BankruptcyPrice  string     `json:"bankruptcyPrice"`
	Leverage         int        `json:"leverage"`
	IsolatedMargin   string     `json:"isolatedMargin"`
	Notional         *string    `json:"notional"`
	UnrealizedPnl    *string    `json:"unrealizedPnl"`
	Roe              *string    `json:"roe"`
	RealizedPnl      string     `json:"realizedPnl"`
	OpenedAt         time.Time  `json:"openedAt"`
	ClosedAt         *time.Time `json:"closedAt"`
	CloseReason      *string    `json:"closeReason"`
}

type futuresAccountDTO struct {
	Simulated bool  `json:"simulated"`
	Epoch     int32 `json:"epoch"`
	// AvailableBalance is free; WalletBalance adds isolated margin and order reservations;
	// Equity adds unrealized PnL at mark (each isolated position floored at zero).
	AvailableBalance string               `json:"availableBalance"`
	WalletBalance    string               `json:"walletBalance"`
	PositionMargin   string               `json:"positionMargin"`
	OrderMargin      string               `json:"orderMargin"`
	UnrealizedPnl    string               `json:"unrealizedPnl"`
	Equity           string               `json:"equity"`
	EquityStale      bool                 `json:"equityStale"`
	NetTransfers     string               `json:"netTransfers"`
	TotalPnl         string               `json:"totalPnl"`
	SpotAvailable    string               `json:"spotAvailable"`
	Positions        []futuresPositionDTO `json:"positions"`
	OpenOrderCount   int                  `json:"openOrderCount"`
	Leverage         map[string]int       `json:"leverage"`
	DefaultLeverage  int                  `json:"defaultLeverage"`
}

type futuresOrderDTO struct {
	Simulated     bool      `json:"simulated"`
	ID            string    `json:"id"`
	ClientOrderID string    `json:"clientOrderId"`
	Symbol        string    `json:"symbol"`
	Side          string    `json:"side"`
	Type          string    `json:"type"`
	Quantity      *string   `json:"quantity"`
	Price         *string   `json:"price"`
	StopPrice     *string   `json:"stopPrice"`
	WorkingType   string    `json:"workingType"`
	ReduceOnly    bool      `json:"reduceOnly"`
	ClosePosition bool      `json:"closePosition"`
	Leverage      int       `json:"leverage"`
	Status        string    `json:"status"`
	CancelReason  *string   `json:"cancelReason"`
	ExpiryReason  *string   `json:"expiryReason"`
	LockedAmount  string    `json:"lockedAmount"`
	AcceptedAt    time.Time `json:"acceptedAt"`
	WorkingTime   *int64    `json:"workingTime"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

type futuresFillDTO struct {
	Simulated        bool      `json:"simulated"`
	ID               string    `json:"id"`
	OrderID          *string   `json:"orderId"`
	PositionID       string    `json:"positionId"`
	Symbol           string    `json:"symbol"`
	Side             string    `json:"side"`
	Price            string    `json:"price"`
	Quantity         string    `json:"quantity"`
	Fee              string    `json:"fee"`
	FeeRate          string    `json:"feeRate"`
	Liquidity        string    `json:"liquidity"`
	IsLiquidation    bool      `json:"isLiquidation"`
	RealizedPnl      string    `json:"realizedPnl"`
	PositionAmtAfter string    `json:"positionAmtAfter"`
	ReferencePrice   string    `json:"referencePrice"`
	ReferenceTime    int64     `json:"referenceTime"`
	FilledAt         time.Time `json:"filledAt"`
}

type futuresIncomeDTO struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	Symbol      *string   `json:"symbol"`
	Amount      string    `json:"amount"`
	PositionID  *string   `json:"positionId"`
	FundingTime *int64    `json:"fundingTime"`
	FundingRate *string   `json:"fundingRate"`
	MarkPrice   *string   `json:"markPrice"`
	CreatedAt   time.Time `json:"createdAt"`
}

type transferDTO struct {
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Amount    string    `json:"amount"`
	ClientRef string    `json:"clientRef"`
	CreatedAt time.Time `json:"createdAt"`
}

type transferResponse struct {
	Simulated      bool        `json:"simulated"`
	Transfer       transferDTO `json:"transfer"`
	SpotAvailable  string      `json:"spotAvailable"`
	FuturesBalance string      `json:"futuresBalance"`
}

type futuresPlaceResponse struct {
	Order    futuresOrderDTO     `json:"order"`
	Fills    []futuresFillDTO    `json:"fills"`
	Position *futuresPositionDTO `json:"position"`
}

type futuresActivityDTO struct {
	Seq       int64               `json:"seq"`
	Type      string              `json:"type"`
	Market    string              `json:"market"`
	Order     *futuresOrderDTO    `json:"order"`
	Fill      *futuresFillDTO     `json:"fill"`
	Position  *futuresPositionDTO `json:"position"`
	Income    *futuresIncomeDTO   `json:"income"`
	Transfer  *transferDTO        `json:"transfer"`
	CreatedAt time.Time           `json:"createdAt"`
}

type futuresTierDTO struct {
	NotionalFloor   string `json:"notionalFloor"`
	NotionalCap     string `json:"notionalCap"`
	MaintMarginRate string `json:"maintMarginRate"`
	MaintAmount     string `json:"maintAmount"`
	MaxLeverage     int    `json:"maxLeverage"`
}

type futuresRulesDTO struct {
	Symbol            string           `json:"symbol"`
	TickSize          string           `json:"tickSize"`
	MinPrice          string           `json:"minPrice"`
	MaxPrice          string           `json:"maxPrice"`
	StepSize          string           `json:"stepSize"`
	MinQty            string           `json:"minQty"`
	MaxQty            string           `json:"maxQty"`
	MarketStepSize    string           `json:"marketStepSize"`
	MarketMinQty      string           `json:"marketMinQty"`
	MarketMaxQty      string           `json:"marketMaxQty"`
	MinNotional       string           `json:"minNotional"`
	MakerFee          string           `json:"makerFee"`
	TakerFee          string           `json:"takerFee"`
	MaxLeverage       int              `json:"maxLeverage"`
	Brackets          []futuresTierDTO `json:"brackets"`
	BracketSource     string           `json:"bracketSource"`
	BracketsUpdatedAt *time.Time       `json:"bracketsUpdatedAt"`
}

type futuresEquityPointDTO struct {
	TakenAt      time.Time `json:"takenAt"`
	Equity       string    `json:"equity"`
	NetTransfers string    `json:"netTransfers"`
	Pnl          string    `json:"pnl"`
}

type premiumIndexDTO struct {
	Symbol          string  `json:"symbol"`
	MarkPrice       string  `json:"markPrice"`
	IndexPrice      *string `json:"indexPrice"`
	LastFundingRate *string `json:"lastFundingRate"`
	NextFundingTime *int64  `json:"nextFundingTime"`
	Time            int64   `json:"time"`
	LastPrice       *string `json:"lastPrice"`
	LastPriceTime   *int64  `json:"lastPriceTime"`
}

func uuidStr(id uuid.UUID) string { return id.String() }

func optUUIDStr(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func decPtr(d decimal.Decimal) *string {
	s := d.String()
	return &s
}

// toFuturesPositionDTO marks a position. A mark that is missing or stale leaves every
// mark-derived field null rather than valuing the position at an old price.
func toFuturesPositionDTO(p store.FuturesPosition, mark *decimal.Decimal, b paperfutures.Brackets) futuresPositionDTO {
	eng := p.Engine()
	out := futuresPositionDTO{
		Simulated: true, ID: uuidStr(p.ID), Symbol: p.Symbol, Side: string(p.Side),
		Quantity: decStr(p.Quantity), EntryPrice: decStr(p.EntryPrice),
		BankruptcyPrice: decStr(paperfutures.BankruptcyPrice(eng)), Leverage: p.Leverage,
		IsolatedMargin: decStr(p.IsolatedMargin), RealizedPnl: decStr(p.RealizedPnL),
		OpenedAt: p.OpenedAt.UTC(), ClosedAt: p.ClosedAt, CloseReason: p.CloseReason,
	}
	if p.ClosedAt == nil {
		if liq := paperfutures.LiquidationPrice(eng, b); liq.IsPositive() {
			out.LiquidationPrice = decPtr(liq)
		}
		if mark != nil {
			out.MarkPrice = decPtr(*mark)
			out.Notional = decPtr(p.Quantity.Mul(*mark))
			out.UnrealizedPnl = decPtr(paperfutures.Unrealized(eng, *mark).Round(paperfutures.Scale))
			out.Roe = decPtr(paperfutures.ROE(eng, *mark))
		}
	}
	return out
}

func toFuturesOrderDTO(o store.FuturesOrder) futuresOrderDTO {
	return futuresOrderDTO{
		Simulated: true, ID: uuidStr(o.ID), ClientOrderID: o.ClientOrderID, Symbol: o.Symbol,
		Side: string(o.Side), Type: string(o.Type), Quantity: nullDecStr(o.Quantity),
		Price: nullDecStr(o.Price), StopPrice: nullDecStr(o.StopPrice), WorkingType: string(o.WorkingType),
		ReduceOnly: o.ReduceOnly, ClosePosition: o.ClosePosition, Leverage: o.Leverage,
		Status: o.Status, CancelReason: o.CancelReason, ExpiryReason: o.ExpiryReason,
		LockedAmount: decStr(o.LockedAmount), AcceptedAt: o.AcceptedAt.UTC(),
		WorkingTime: o.WorkingTime, UpdatedAt: o.UpdatedAt.UTC(),
	}
}

func toFuturesFillDTO(f store.FuturesFill) futuresFillDTO {
	return futuresFillDTO{
		Simulated: true, ID: uuidStr(f.ID), OrderID: optUUIDStr(f.OrderID), PositionID: uuidStr(f.PositionID),
		Symbol: f.Symbol, Side: string(f.Side), Price: decStr(f.Price), Quantity: decStr(f.Quantity),
		Fee: decStr(f.Fee), FeeRate: decStr(f.FeeRate), Liquidity: f.Liquidity, IsLiquidation: f.IsLiquidation,
		RealizedPnl: decStr(f.RealizedPnL), PositionAmtAfter: decStr(f.PositionAmtAfter),
		ReferencePrice: decStr(f.ReferencePrice), ReferenceTime: f.ReferenceTime, FilledAt: f.FilledAt.UTC(),
	}
}

func toFuturesIncomeDTO(i store.FuturesIncome) futuresIncomeDTO {
	return futuresIncomeDTO{
		ID: uuidStr(i.ID), Type: i.Type, Symbol: i.Symbol, Amount: decStr(i.Amount),
		PositionID: optUUIDStr(i.PositionID), FundingTime: i.FundingTime,
		FundingRate: nullDecStr(i.FundingRate), MarkPrice: nullDecStr(i.MarkPrice), CreatedAt: i.CreatedAt.UTC(),
	}
}

func toTransferDTO(t store.PaperTransfer) transferDTO {
	return transferDTO{ID: uuidStr(t.ID), Type: t.Direction, Amount: decStr(t.Amount), ClientRef: t.ClientRef, CreatedAt: t.CreatedAt.UTC()}
}

func toFuturesRulesDTO(r store.FuturesSymbolRules, fees paperfutures.FeeSchedule) futuresRulesDTO {
	f := r.Filters
	out := futuresRulesDTO{
		Symbol: r.Symbol, TickSize: decStr(f.TickSize), MinPrice: decStr(f.MinPrice), MaxPrice: decStr(f.MaxPrice),
		StepSize: decStr(f.StepSize), MinQty: decStr(f.MinQty), MaxQty: decStr(f.MaxQty),
		MarketStepSize: decStr(f.MarketStepSize), MarketMinQty: decStr(f.MarketMinQty), MarketMaxQty: decStr(f.MarketMaxQty),
		MinNotional: decStr(f.MinNotional), MakerFee: decStr(fees.Maker), TakerFee: decStr(fees.Taker),
		MaxLeverage: r.Brackets.MaxLeverage(), BracketSource: string(r.Brackets.Source),
	}
	for _, t := range r.Brackets.Tiers {
		out.Brackets = append(out.Brackets, futuresTierDTO{
			NotionalFloor: decStr(t.NotionalFloor), NotionalCap: decStr(t.NotionalCap),
			MaintMarginRate: decStr(t.MaintMarginRate), MaintAmount: decStr(t.MaintAmount), MaxLeverage: t.MaxLeverage,
		})
	}
	if !r.Brackets.UpdatedAt.IsZero() {
		at := r.Brackets.UpdatedAt.UTC()
		out.BracketsUpdatedAt = &at
	}
	return out
}

func toPremiumIndexDTO(symbol string, mark prices.Mark, last *prices.Sample) premiumIndexDTO {
	out := premiumIndexDTO{
		Symbol: symbol, MarkPrice: decStr(mark.MarkPrice), IndexPrice: nullDecStr(mark.IndexPrice),
		LastFundingRate: nullDecStr(mark.FundingRate), Time: mark.EventTime,
	}
	if mark.NextFundingTime > 0 {
		next := mark.NextFundingTime
		out.NextFundingTime = &next
	}
	if last != nil {
		out.LastPrice = decPtr(last.Price)
		at := last.EventTime
		out.LastPriceTime = &at
	}
	return out
}
