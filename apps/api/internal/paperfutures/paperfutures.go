// Package paperfutures is the pure engine behind simulated Binance USDⓈ-M perpetuals:
// isolated margin, one-way position mode, funded from the spot paper account.
//
// Like papertrade it does no I/O. Every mutation of a futures wallet happens inside one
// Postgres transaction that holds the spot account row and then the futures wallet row FOR
// UPDATE, and both the API and the worker run that transaction; keeping the arithmetic here
// means they cannot drift on how a fill, a liquidation or a funding payment moves money.
//
// Amounts are decimals rounded to papertrade.Scale, always in the direction worse for the
// user. One rule is inverted on purpose: for liquidation the harmful error is a miss (a free
// bailout), so the liquidation condition is inclusive and is evaluated on every mark sample.
package paperfutures
