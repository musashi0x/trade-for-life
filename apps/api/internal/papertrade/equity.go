package papertrade

import "github.com/shopspring/decimal"

// Equity values the whole account in USDT: free plus locked USDT, plus every other held
// asset marked at its last price. prices is keyed by symbol (asset+"USDT"), the same key
// the live price hash uses, so the caller can pass that hash through unchanged.
//
// stale is true when any held asset could not be marked at a fresh price, so the UI can
// say the number is approximate instead of silently showing a wrong one. Two cases
// differ on purpose:
//   - a price that exists but is older than staleAfterMs still marks the asset at that
//     last price, because a slightly old mark is a far better estimate than zero;
//   - a missing or non-positive price contributes nothing, because there is no number
//     to use.
//
// A price is stale when it is strictly older than staleAfterMs. Assets with a zero
// total are skipped, so an emptied balance row cannot flag the account stale.
func Equity(
	bal Balances,
	prices map[string]PriceSample,
	nowMs int64,
	staleAfterMs int64,
) (equity decimal.Decimal, stale bool) {
	equity = decimal.Zero
	for asset, b := range bal {
		total := b.Total()
		if asset == QuoteAsset {
			equity = equity.Add(total)
			continue
		}
		if total.IsZero() {
			continue
		}
		p, ok := prices[asset+QuoteAsset]
		if !ok || !p.Price.IsPositive() {
			stale = true
			continue
		}
		if nowMs-p.EventTime > staleAfterMs {
			stale = true
		}
		equity = equity.Add(total.Mul(p.Price))
	}
	return equity.Round(Scale), stale
}

// Unrealized is the open profit or loss on quantity held at avg cost, marked at
// markPrice: (mark - avg) * qty. Because AvgCost includes buy fees, a position marked
// at its own entry price shows the fee as a loss, which is what closing it would
// actually return before the sell fee.
func Unrealized(pos Position, quantity, markPrice decimal.Decimal) decimal.Decimal {
	return markPrice.Sub(pos.AvgCost).Mul(quantity).Round(Scale)
}

// TotalPnL is the account's profit or loss since its last reset: equity minus what the user
// put in, which is the starting balance plus every virtual top-up since (netDeposits) plus the
// signed net of transfers with the futures wallet (netTransfers, negative when more went out
// than came back). Taking both out is what keeps a deposit from reading as profit and a
// transfer to futures from reading as a loss. The API reports it and each equity point carries
// it, so the browser never derives PnL itself.
func TotalPnL(equity, startingBalance, netDeposits, netTransfers decimal.Decimal) decimal.Decimal {
	return equity.Sub(startingBalance).Sub(netDeposits).Sub(netTransfers)
}
