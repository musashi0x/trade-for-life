// Command futuresbrackets regenerates the committed leverage-bracket snapshot that paper
// futures falls back to before the worker's first daily refresh has stored any brackets.
//
//	go run ./cmd/futuresbrackets [path]
//
// The default path is internal/paperfutures/snapshot.json, relative to apps/api. It reads two
// public endpoints and nothing else: futures exchangeInfo, to keep only the symbols paper
// futures lists, and the website brackets table. Every symbol's tiers are validated exactly as
// the worker validates a refresh; one that fails is left out and reported, and the resolver
// gives that symbol the fallback table instead.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"syscall"
	"time"

	"github.com/musashi0x/trade-for-life/apps/api/internal/binance"
	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
)

const defaultPath = "internal/paperfutures/snapshot.json"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "futuresbrackets: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	path := defaultPath
	if len(os.Args) > 1 {
		path = os.Args[1]
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()

	raw, err := binance.NewFuturesClient(binance.ClientOptions{}).FetchExchangeInfo(ctx)
	if err != nil {
		return fmt.Errorf("fetch futures exchangeInfo: %w", err)
	}
	listed := map[string]struct{}{}
	for _, symbol := range binance.BuildFuturesUniverse(raw) {
		listed[symbol.Symbol] = struct{}{}
	}

	fetched, skipped, err := binance.FetchBrackets(ctx, nil, "")
	if err != nil {
		return fmt.Errorf("fetch brackets: %w", err)
	}

	symbols := map[string][]paperfutures.Tier{}
	var rejected []string
	for _, entry := range fetched {
		if _, ok := listed[entry.Symbol]; !ok {
			continue
		}
		tiers := paperfutures.TiersFromBinance(entry.Tiers)
		if err := paperfutures.ValidateTiers(tiers); err != nil {
			rejected = append(rejected, fmt.Sprintf("%s (%v)", entry.Symbol, err))
			continue
		}
		symbols[entry.Symbol] = tiers
	}

	var missing []string
	for symbol := range listed {
		if _, ok := symbols[symbol]; !ok {
			missing = append(missing, symbol)
		}
	}
	sort.Strings(missing)
	sort.Strings(rejected)

	payload, err := paperfutures.EncodeSnapshot(time.Now(), binance.BracketsURL, symbols)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(payload, '\n'), 0o644); err != nil {
		return err
	}

	fmt.Printf("wrote %s: %d symbols (%d listed, %d unparseable in the table, %d rejected, %d missing)\n",
		path, len(symbols), len(listed), skipped, len(rejected), len(missing))
	for _, r := range rejected {
		fmt.Println("  rejected:", r)
	}
	for _, m := range missing {
		fmt.Println("  missing, falls back:", m)
	}
	return nil
}
