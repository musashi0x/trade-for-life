package paperfutures_test

import (
	"errors"
	"testing"

	"github.com/shopspring/decimal"

	pf "github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
)

// wide is a bracket table loose enough that leverage never binds, so a test about fills is
// not a test about brackets by accident.
func wide() pf.Brackets {
	return pf.Brackets{Tiers: []pf.Tier{
		{NotionalFloor: d("0"), NotionalCap: d("1000000000"), MaintMarginRate: d("0.004"), MaintAmount: d("0"), MaxLeverage: 125},
	}}
}

func fill(t *testing.T, in pf.FillInput) pf.FillPlan {
	t.Helper()
	plan, err := pf.PlanFill(in)
	if err != nil {
		t.Fatalf("PlanFill: %v", err)
	}
	return plan
}

// The spec's walk-through: open a 10× long, close it at a profit, ignoring fees.
func TestOpenAndCloseLong(t *testing.T) {
	open := fill(t, pf.FillInput{
		Side: pf.SideBuy, Quantity: d("0.1"), Price: d("60000"), Leverage: 10,
		Brackets: wide(), Balance: d("1000"),
	})
	if !open.OpenedNew || len(open.Legs) != 1 || open.Legs[0].Kind != pf.LegOpen {
		t.Fatalf("open plan = %+v", open)
	}
	pos := open.Position
	if pos.Side != pf.Long || !pos.Quantity.Equal(d("0.1")) || !pos.EntryPrice.Equal(d("60000")) ||
		!pos.IsolatedMargin.Equal(d("600")) || !open.Balance.Equal(d("400")) {
		t.Fatalf("after open: position %+v, balance %s", pos, open.Balance)
	}

	closed := fill(t, pf.FillInput{
		Position: pos, Side: pf.SideSell, Quantity: d("0.1"), Price: d("61000"),
		Leverage: 10, Brackets: wide(), Balance: open.Balance,
	})
	if !closed.ClosedExisting || closed.Position.Open() {
		t.Fatalf("close did not close: %+v", closed)
	}
	if !closed.RealizedPnL.Equal(d("100")) || !closed.Balance.Equal(d("1100")) {
		t.Errorf("realized %s, balance %s; want 100 and 1100", closed.RealizedPnL, closed.Balance)
	}
	if !closed.Legs[0].PositionAmtAfter.IsZero() {
		t.Errorf("close leg leaves %s, want 0", closed.Legs[0].PositionAmtAfter)
	}
}

func TestFlipWritesTwoLegs(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("0.1"), EntryPrice: d("60000"), IsolatedMargin: d("600"), Leverage: 10}
	plan := fill(t, pf.FillInput{
		Position: long, Side: pf.SideSell, Quantity: d("0.3"), Price: d("60000"),
		Leverage: 10, Brackets: wide(), Balance: d("1000"),
	})
	if len(plan.Legs) != 2 || plan.Legs[0].Kind != pf.LegClose || plan.Legs[1].Kind != pf.LegOpen {
		t.Fatalf("legs = %+v, want close then open", plan.Legs)
	}
	if !plan.ClosedExisting || !plan.OpenedNew {
		t.Error("a flip must close the old position row and open a new one")
	}
	if !plan.Legs[0].Quantity.Equal(d("0.1")) || !plan.Legs[0].PositionAmtAfter.IsZero() ||
		!plan.Legs[1].Quantity.Equal(d("0.2")) || !plan.Legs[1].PositionAmtAfter.Equal(d("0.2")) {
		t.Errorf("legs = %+v", plan.Legs)
	}
	p := plan.Position
	if p.Side != pf.Short || !p.Quantity.Equal(d("0.2")) || !p.IsolatedMargin.Equal(d("1200")) {
		t.Errorf("position = %+v, want SHORT 0.2 with 1200 margin", p)
	}
	// 1000 + 600 released − 1200 new margin.
	if !plan.Balance.Equal(d("400")) {
		t.Errorf("balance = %s, want 400", plan.Balance)
	}
}

func TestInsufficientMarginRefusesTheWholeFill(t *testing.T) {
	_, err := pf.PlanFill(pf.FillInput{
		Side: pf.SideBuy, Quantity: d("0.1"), Price: d("60000"), Leverage: 10,
		Brackets: wide(), Balance: d("100"),
	})
	if !errors.Is(err, pf.ErrInsufficientMargin) {
		t.Fatalf("PlanFill = %v, want ErrInsufficientMargin", err)
	}
}

func TestFundingHintNamesTheTransfer(t *testing.T) {
	tests := []struct {
		name       string
		need, free string
		want       string
	}{
		{"empty wallet", "1377", "0", "; the futures wallet is empty, so transfer USDT from spot first"},
		{"short wallet", "1377", "1000", "; transfer at least 377 USDT from spot to cover it"},
		{"shortfall rounds up to the cent", "100.001", "50", "; transfer at least 50.01 USDT from spot to cover it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pf.FundingHint(d(tt.need), d(tt.free)); got != tt.want {
				t.Errorf("FundingHint(%s, %s) = %q, want %q", tt.need, tt.free, got, tt.want)
			}
		})
	}
}

func TestOrderLockFundsTheFill(t *testing.T) {
	// A resting order's lock is released back first, so an order whose lock covers it fills
	// even when the free balance alone would not.
	fees := pf.FeeSchedule{Maker: d("0.0002"), Taker: d("0.0005")}
	lock := pf.OrderLock(d("0.1"), d("60000"), 10, fees)
	if !lock.Equal(d("603")) { // 600 margin + 6000 × 0.0005
		t.Fatalf("lock = %s, want 603", lock)
	}
	plan := fill(t, pf.FillInput{
		Side: pf.SideBuy, Quantity: d("0.1"), Price: d("60000"), FeeRate: fees.Maker,
		Leverage: 10, Brackets: wide(), Balance: d("0"), Lock: lock,
	})
	// Filled as maker: 600 margin + 1.2 fee, and the unused 1.8 of the lock comes back.
	if !plan.Balance.Equal(d("1.8")) || !plan.Fee.Equal(d("1.2")) {
		t.Errorf("balance %s, fee %s; want 1.8 and 1.2", plan.Balance, plan.Fee)
	}
}

func TestReduceOnlyIsClampedToThePosition(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("0.1"), EntryPrice: d("60000"), IsolatedMargin: d("600"), Leverage: 10}
	plan := fill(t, pf.FillInput{
		Position: long, Side: pf.SideSell, Quantity: d("0.2"), Price: d("60000"),
		Leverage: 10, ReduceOnly: true, Brackets: wide(), Balance: d("0"),
	})
	if len(plan.Legs) != 1 || !plan.Legs[0].Quantity.Equal(d("0.1")) || plan.Position.Open() {
		t.Fatalf("reduce-only plan = %+v, want one 0.1 close and no position", plan)
	}

	if pf.ReduceOnlyAllowed(long, pf.SideBuy) || !pf.ReduceOnlyAllowed(long, pf.SideSell) ||
		pf.ReduceOnlyAllowed(pf.Position{}, pf.SideSell) {
		t.Error("ReduceOnlyAllowed disagrees with one-way mode")
	}
}

func TestPartialCloseReleasesMarginProRataAndIncreaseAveragesEntry(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("0.3"), EntryPrice: d("100"), IsolatedMargin: d("3"), Leverage: 10}
	half := fill(t, pf.FillInput{
		Position: long, Side: pf.SideSell, Quantity: d("0.1"), Price: d("100"),
		Leverage: 10, Brackets: wide(), Balance: d("0"),
	})
	if !half.Position.IsolatedMargin.Equal(d("2")) || !half.Balance.Equal(d("1")) {
		t.Errorf("after closing a third: margin %s, balance %s; want 2 and 1", half.Position.IsolatedMargin, half.Balance)
	}

	more := fill(t, pf.FillInput{
		Position: half.Position, Side: pf.SideBuy, Quantity: d("0.1"), Price: d("130"),
		Leverage: 50, Brackets: wide(), Balance: d("10"),
	})
	// (0.2 × 100 + 0.1 × 130) / 0.3 = 110; the position keeps its own 10×.
	if !more.Position.EntryPrice.Equal(d("110")) || more.Position.Leverage != 10 || more.Legs[0].Kind != pf.LegIncrease {
		t.Errorf("after increase: %+v", more.Position)
	}
}

func TestLongEntryAverageRoundsAgainstTheUser(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("1"), IsolatedMargin: d("1"), Leverage: 1}
	plan := fill(t, pf.FillInput{Position: long, Side: pf.SideBuy, Quantity: d("2"), Price: d("2"), Leverage: 1, Brackets: wide(), Balance: d("10")})
	// 5/3 rounded up at 18 places.
	if got := plan.Position.EntryPrice.String(); got != "1.666666666666666667" {
		t.Errorf("long entry = %s, want rounded up", got)
	}
	short := pf.Position{Side: pf.Short, Quantity: d("1"), EntryPrice: d("1"), IsolatedMargin: d("1"), Leverage: 1}
	plan = fill(t, pf.FillInput{Position: short, Side: pf.SideSell, Quantity: d("2"), Price: d("2"), Leverage: 1, Brackets: wide(), Balance: d("10")})
	if got := plan.Position.EntryPrice.String(); got != "1.666666666666666666" {
		t.Errorf("short entry = %s, want rounded down", got)
	}
}

func TestLeverageBracketsBindNotional(t *testing.T) {
	b := pf.Brackets{Tiers: btcTiers()} // 150× below 300k, 100× to 800k, 75× to 3M
	_, err := pf.PlanFill(pf.FillInput{
		Side: pf.SideBuy, Quantity: d("6"), Price: d("60000"), Leverage: 125,
		Brackets: b, Balance: d("1000000"),
	})
	if !errors.Is(err, pf.ErrLeverageNotAllowed) {
		t.Fatalf("360k at 125x = %v, want ErrLeverageNotAllowed", err)
	}
	if _, err := pf.PlanFill(pf.FillInput{
		Side: pf.SideBuy, Quantity: d("6"), Price: d("60000"), Leverage: 100,
		Brackets: b, Balance: d("1000000"),
	}); err != nil {
		t.Fatalf("360k at 100x = %v, want allowed", err)
	}
	_, err = pf.PlanFill(pf.FillInput{
		Side: pf.SideBuy, Quantity: d("60"), Price: d("60000"), Leverage: 1,
		Brackets: b, Balance: d("100000000"),
	})
	if !errors.Is(err, pf.ErrLeverageNotAllowed) {
		t.Fatalf("3.6M past the last tier = %v, want ErrLeverageNotAllowed", err)
	}
}

func TestCloseBeyondBankruptcyLosesOnlyTheMargin(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("10"), Leverage: 10}
	plan := fill(t, pf.FillInput{
		Position: long, Side: pf.SideSell, Quantity: d("1"), Price: d("80"), FeeRate: d("0.0005"),
		Leverage: 10, Brackets: wide(), Balance: d("50"),
	})
	// True PnL is −20, but only the 10 of margin backs it; the fee of 0.04 is still owed and
	// the free balance pays it.
	if !plan.RealizedPnL.Equal(d("-10")) || !plan.Forgiven.Equal(d("10")) {
		t.Errorf("realized %s, forgiven %s; want −10 and 10", plan.RealizedPnL, plan.Forgiven)
	}
	if !plan.Balance.Equal(d("49.96")) {
		t.Errorf("balance = %s, want 49.96", plan.Balance)
	}
}

func TestLiquidationConditionIsInclusiveAndMatchesTheDisplayedPrice(t *testing.T) {
	b := wide()
	long := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("10"), Leverage: 10}
	// margin + (P − 100) = P × 0.004  ⇒  P = 90 / 0.996
	liq := pf.LiquidationPrice(long, b)
	if want := d("90").DivRound(d("0.996"), 18); !liq.Equal(want) {
		t.Fatalf("liquidation price = %s, want %s", liq, want)
	}
	if !pf.ShouldLiquidate(long, liq.RoundFloor(8), b) {
		t.Error("a mark at the liquidation price must liquidate")
	}
	if pf.ShouldLiquidate(long, liq.Add(d("0.0001")), b) {
		t.Error("a mark above the liquidation price must not liquidate")
	}

	// Exactly equal: margin 10 + (P − 100) = 0.004P at P where both sides match. Use a
	// position whose numbers make equality exact: 1 @ 100 with margin 0.4 at mark 100 has
	// equity 0.4 and maintenance 0.4.
	edge := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("0.4"), Leverage: 125}
	if !pf.ShouldLiquidate(edge, d("100"), b) {
		t.Error("equity equal to maintenance must liquidate")
	}

	short := pf.Position{Side: pf.Short, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("10"), Leverage: 10}
	sliq := pf.LiquidationPrice(short, b)
	if sliq.LessThanOrEqual(d("100")) || !pf.ShouldLiquidate(short, sliq.RoundCeil(8), b) ||
		pf.ShouldLiquidate(short, sliq.Sub(d("0.0001")), b) {
		t.Errorf("short liquidation price %s is inconsistent with the condition", sliq)
	}

	full := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("100"), Leverage: 1}
	if !pf.LiquidationPrice(full, b).IsZero() {
		t.Error("a fully collateralised long has no liquidation price")
	}
}

func TestLiquidationPriceAcrossTiers(t *testing.T) {
	b := pf.Brackets{Tiers: btcTiers()}
	// A 100× long of 5 BTC at 60k (notional 300k, tier 2). Its liquidation price sits in tier 1,
	// which the solver must find rather than reporting the tier-2 root.
	pos := pf.Position{Side: pf.Long, Quantity: d("5"), EntryPrice: d("60000"), IsolatedMargin: d("3000"), Leverage: 100}
	liq := pf.LiquidationPrice(pos, b)
	if !liq.IsPositive() || !pf.ShouldLiquidate(pos, liq.RoundFloor(2), b) || pf.ShouldLiquidate(pos, liq.Add(d("1")), b) {
		t.Fatalf("liquidation price %s is inconsistent with the condition", liq)
	}
	if pos.Quantity.Mul(liq).GreaterThanOrEqual(d("300000")) {
		t.Errorf("liquidation notional %s should be in the first tier", pos.Quantity.Mul(liq))
	}
}

func TestEmptyBracketsFallBackInsteadOfPanicking(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("1"), Leverage: 100}
	if !pf.ShouldLiquidate(long, d("99"), pf.Brackets{}) {
		t.Error("a 100x long at −1% must liquidate under the fallback table")
	}
}

func TestBankruptcyAndLiquidationPlan(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("2"), EntryPrice: d("100"), IsolatedMargin: d("20"), Leverage: 10}
	plan := pf.PlanLiquidation(long)
	if !plan.Price.Equal(d("90")) || !plan.RealizedPnL.Equal(d("-20")) {
		t.Errorf("liquidation = %+v, want price 90 and PnL −20", plan)
	}
	short := pf.Position{Side: pf.Short, Quantity: d("2"), EntryPrice: d("100"), IsolatedMargin: d("20"), Leverage: 10}
	if !pf.BankruptcyPrice(short).Equal(d("110")) {
		t.Errorf("short bankruptcy = %s, want 110", pf.BankruptcyPrice(short))
	}
}

func TestFunding(t *testing.T) {
	// The spec's example: a long of 1 at mark 60000 and rate 0.0001 pays 6.
	pay := pf.FundingPayment(pf.Long, d("1"), d("60000"), d("0.0001"))
	if !pay.Equal(d("-6")) {
		t.Fatalf("long payment = %s, want −6", pay)
	}
	if got := pf.FundingPayment(pf.Short, d("1"), d("60000"), d("0.0001")); !got.Equal(d("6")) {
		t.Errorf("short receipt = %s, want 6", got)
	}
	if got := pf.FundingPayment(pf.Long, d("1"), d("60000"), d("-0.0001")); !got.Equal(d("6")) {
		t.Errorf("long receipt on a negative rate = %s, want 6", got)
	}

	r := pf.ApplyFunding(true, d("600"), d("100"), pay)
	if !r.Margin.Equal(d("594")) || !r.Balance.Equal(d("100")) || !r.Forgiven.IsZero() {
		t.Errorf("charge from margin = %+v", r)
	}
	r = pf.ApplyFunding(true, d("4"), d("1"), pay)
	if !r.Margin.IsZero() || !r.Balance.IsZero() || !r.Forgiven.Equal(d("1")) || !r.Applied.Equal(d("-5")) {
		t.Errorf("charge past margin and balance = %+v", r)
	}
	r = pf.ApplyFunding(false, d("0"), d("10"), d("6"))
	if !r.Balance.Equal(d("16")) {
		t.Errorf("receipt on a closed position = %+v, want it in the balance", r)
	}
}

func TestStopConditions(t *testing.T) {
	tests := []struct {
		typ   pf.OrderType
		side  pf.Side
		price string
		want  bool
	}{
		{pf.TypeStopMarket, pf.SideSell, "100", true}, // touch triggers
		{pf.TypeStopMarket, pf.SideSell, "100.1", false},
		{pf.TypeStopMarket, pf.SideBuy, "100", true},
		{pf.TypeStopMarket, pf.SideBuy, "99.9", false},
		{pf.TypeTakeProfitMarket, pf.SideSell, "100", true},
		{pf.TypeTakeProfitMarket, pf.SideSell, "99.9", false},
		{pf.TypeTakeProfitMarket, pf.SideBuy, "99.9", true},
		{pf.TypeLimit, pf.SideBuy, "1", false},
	}
	for _, tt := range tests {
		if got := pf.StopConditionMet(tt.typ, tt.side, d("100"), d(tt.price)); got != tt.want {
			t.Errorf("%s %s at %s = %v, want %v", tt.typ, tt.side, tt.price, got, tt.want)
		}
	}
	s := pf.PriceSample{Price: d("99"), EventTime: 10}
	if pf.StopTriggers(pf.TypeStopMarket, pf.SideSell, d("100"), 10, s) {
		t.Error("a sample no newer than acceptance must not trigger")
	}
	if pf.LimitTriggers(pf.SideBuy, d("99"), 5, s) || !pf.LimitTriggers(pf.SideBuy, d("99.5"), 5, s) {
		t.Error("a limit needs a strict trade-through")
	}
}

func TestTakerPrices(t *testing.T) {
	fees := pf.FeeSchedule{SlippageBps: 5}
	if got := pf.TakerPrice(pf.SideBuy, d("60000"), d("0.1"), fees); !got.Equal(d("60030")) {
		t.Errorf("buy = %s, want 60030", got)
	}
	if got := pf.TakerPrice(pf.SideSell, d("60000.07"), d("0.1"), fees); !got.Equal(d("59970")) {
		t.Errorf("sell = %s, want 59970 (floored to tick)", got)
	}
	if got := pf.LimitTakerPrice(pf.SideBuy, d("60010"), d("60000"), d("0.1"), fees); !got.Equal(d("60010")) {
		t.Errorf("capped buy = %s, want the 60010 limit", got)
	}
}

func filters() pf.Filters {
	return pf.Filters{
		Tradable: true, TickSize: d("0.1"), MinPrice: d("1"), MaxPrice: d("1000000"),
		StepSize: d("0.001"), MinQty: d("0.001"), MaxQty: d("1000"),
		MarketStepSize: d("0.01"), MarketMinQty: d("0.01"), MarketMaxQty: d("120"),
		MinNotional: d("50"),
	}
}

func TestValidateOrder(t *testing.T) {
	tests := []struct {
		name string
		req  pf.OrderRequest
		want error
	}{
		{"limit ok", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeLimit, Quantity: d("0.001"), Price: d("60000")}, nil},
		{"limit below notional", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeLimit, Quantity: d("0.001"), Price: d("100")}, pf.ErrMinNotional},
		{"reduce-only is exempt from notional", pf.OrderRequest{Side: pf.SideSell, Type: pf.TypeLimit, Quantity: d("0.001"), Price: d("100"), ReduceOnly: true}, nil},
		{"market uses the market lot", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeMarket, Quantity: d("0.001")}, pf.ErrInvalidQuantity},
		{"market above the market max", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeMarket, Quantity: d("121")}, pf.ErrInvalidQuantity},
		{"off tick", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeLimit, Quantity: d("1"), Price: d("60000.05")}, pf.ErrInvalidPrice},
		{"stop off tick", pf.OrderRequest{Side: pf.SideSell, Type: pf.TypeStopMarket, Quantity: d("1"), StopPrice: d("1.01")}, pf.ErrInvalidStopPrice},
		{"stop below notional at stop", pf.OrderRequest{Side: pf.SideSell, Type: pf.TypeStopMarket, Quantity: d("0.01"), StopPrice: d("100")}, pf.ErrMinNotional},
		{"close position takes no quantity", pf.OrderRequest{Side: pf.SideSell, Type: pf.TypeStopMarket, ClosePosition: true, Quantity: d("1"), StopPrice: d("100")}, pf.ErrInvalidOrder},
		{"close position ok", pf.OrderRequest{Side: pf.SideSell, Type: pf.TypeStopMarket, ClosePosition: true, StopPrice: d("100")}, nil},
		{"close position on a limit", pf.OrderRequest{Side: pf.SideSell, Type: pf.TypeLimit, ClosePosition: true, Price: d("100")}, pf.ErrInvalidOrder},
		{"working type on a limit", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeLimit, Quantity: d("1"), Price: d("100"), WorkingType: pf.MarkPrice}, pf.ErrInvalidOrder},
		{"unknown type", pf.OrderRequest{Side: pf.SideBuy, Type: "STOP", Quantity: d("1")}, pf.ErrInvalidOrder},
		{"zero quantity", pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeMarket}, pf.ErrInvalidQuantity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := pf.ValidateOrder(tt.req, filters())
			if tt.want == nil {
				if err != nil {
					t.Fatalf("ValidateOrder = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("ValidateOrder = %v, want %v", err, tt.want)
			}
		})
	}

	untradable := filters()
	untradable.Tradable = false
	if err := pf.ValidateOrder(pf.OrderRequest{Side: pf.SideBuy, Type: pf.TypeMarket, Quantity: d("1")}, untradable); !errors.Is(err, pf.ErrSymbolUnavailable) {
		t.Errorf("untradable symbol = %v, want ErrSymbolUnavailable", err)
	}
}

func TestMarginAdjustmentAndTransferChecks(t *testing.T) {
	b := wide()
	long := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("20"), Leverage: 10}
	if err := pf.CheckReduceMargin(long, d("10"), d("100"), b); err != nil {
		t.Errorf("removing down to the initial margin = %v, want allowed", err)
	}
	if err := pf.CheckReduceMargin(long, d("10.01"), d("100"), b); !errors.Is(err, pf.ErrMarginReduceLimit) {
		t.Errorf("removing below the initial margin = %v, want ErrMarginReduceLimit", err)
	}
	if err := pf.CheckAddMargin(d("5"), d("4")); !errors.Is(err, pf.ErrInsufficientMargin) {
		t.Errorf("adding more than is free = %v", err)
	}
	if err := pf.CheckTransfer(d("500"), d("100")); !errors.Is(err, pf.ErrTransferInsufficient) {
		t.Errorf("transfer beyond free = %v", err)
	}
	if err := pf.CheckTransfer(d("0"), d("100")); !errors.Is(err, pf.ErrInvalidOrder) {
		t.Errorf("zero transfer = %v", err)
	}
}

func TestEquityAndPnL(t *testing.T) {
	long := pf.Position{Side: pf.Long, Quantity: d("1"), EntryPrice: d("100"), IsolatedMargin: d("10"), Leverage: 10}
	// Underwater past its margin, the position is worth zero, never negative.
	equity := pf.Equity(d("50"), d("5"), []pf.Position{long, long}, []decimal.Decimal{d("110"), d("80")})
	if !equity.Equal(d("75")) { // 50 + 5 + 20 + 0
		t.Errorf("equity = %s, want 75", equity)
	}
	if got := pf.TotalPnL(equity, d("100")); !got.Equal(d("-25")) {
		t.Errorf("total PnL = %s, want −25", got)
	}
	if got := pf.ROE(long, d("110")); !got.Equal(d("1")) {
		t.Errorf("ROE = %s, want 1 (100%%)", got)
	}
}
