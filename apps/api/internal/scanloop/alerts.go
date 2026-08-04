package scanloop

import (
	"context"
	"log/slog"

	"github.com/musashi0x/trade-for-life/apps/api/internal/account"
	"github.com/musashi0x/trade-for-life/apps/api/internal/alerts"
	"github.com/musashi0x/trade-for-life/apps/api/internal/indicators"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
	"github.com/musashi0x/trade-for-life/apps/api/internal/scanner"
)

// AlertAccount is one account's alert configuration.
type AlertAccount struct {
	Owner     string
	Settings  account.Settings
	Watchlist []string
}

// Accounts supplies the per-account configuration alerts are evaluated against.
//
// The scan is shared and the evaluation is not: the same symbol update raises different
// alerts for two users with different settings and watchlists.
type Accounts interface {
	AlertAccounts(ctx context.Context) ([]AlertAccount, error)
}

// Deduper decides whether an alert has already been raised, and holds the startup grace
// period. Narrowed to what the loop calls so a test can drive both without Redis.
type Deduper interface {
	Decide(ctx context.Context, owner string, candidate alerts.Candidate, muted bool) alerts.Decision
	BeginSeeding()
	EndSeeding()
}

// AlertSink receives every decision that describes an event worth keeping.
//
// The loop's job ends at deciding. Writing the alerts table and fanning out over SSE
// implement this — the store that owns that table is not this package's to write, and a
// delivery path that blocked the sweep would slow every account's scan.
//
// The cycle identifier travels with the decision because it is what takes an alert in a
// user's history back to the logs of the cycle that raised it. It is empty for an alert a
// candle close raised, which belongs to no cycle anyone can look up.
type AlertSink interface {
	Alert(
		ctx context.Context,
		owner string,
		candidate alerts.Candidate,
		decision alerts.Decision,
		cycleID string,
	)
}

// nopAlertSink is the default, so the worker runs before persistence exists: alerts are
// still deduped and counted, they are simply not kept.
type nopAlertSink struct{}

func (nopAlertSink) Alert(
	context.Context, string, alerts.Candidate, alerts.Decision, string,
) {
}

// symbolState is one symbol's last evaluation, which is what the transition rules read on the
// next one. Every rule is transition-based, so without this the loop would re-raise a
// standing confirmation on every sweep.
type symbolState struct {
	analyses map[indicators.Timeframe]indicators.TimeframeAnalysis
	mtf      *indicators.MtfConfirmation
}

// accountView is one account reduced to what the evaluator reads, so the projection happens
// once per cycle rather than once per account per symbol.
type accountView struct {
	owner    string
	settings alerts.Settings
	muted    bool
	watched  map[string]struct{}
}

// accountSet is the snapshot one cycle evaluates against.
type accountSet struct {
	accounts []accountView
	// watchers indexes accounts by watched symbol. It is what makes the common cycle — no
	// confirmation transitioned anywhere — cost the watchers of a symbol rather than every
	// account.
	watchers map[string][]int
	all      []int
}

func newAccountSet(rows []AlertAccount) *accountSet {
	set := &accountSet{
		accounts: make([]accountView, 0, len(rows)),
		watchers: make(map[string][]int, len(rows)),
		all:      make([]int, 0, len(rows)),
	}

	for _, row := range rows {
		index := len(set.accounts)

		watched := make(map[string]struct{}, len(row.Watchlist))
		for _, symbol := range row.Watchlist {
			watched[symbol] = struct{}{}
			set.watchers[symbol] = append(set.watchers[symbol], index)
		}

		set.accounts = append(set.accounts, accountView{
			owner: row.Owner,
			settings: alerts.Settings{
				EnabledTimeframes:    row.Settings.EnabledTimeframes,
				CrossAlertTimeframes: row.Settings.CrossAlertTimeframes,
				TouchThreshold:       row.Settings.TouchThreshold,
				AlertsWatchlistOnly:  row.Settings.AlertsWatchlistOnly,
			},
			muted:   row.Settings.Muted,
			watched: watched,
		})
		set.all = append(set.all, index)
	}

	return set
}

// refreshAccounts reloads the per-account configuration.
//
// Once per cycle: settings and watchlists change at human speed, and reading them inside the
// sweep would put a query per symbol on the database. A candle-close recompute reuses the
// snapshot rather than reading, so nothing on that path touches Postgres.
func (l *Loop) refreshAccounts(ctx context.Context) error {
	rows, err := l.accounts.AlertAccounts(ctx)
	if err != nil {
		return err
	}
	l.accountSnapshot.Store(newAccountSet(rows))
	return nil
}

// swapState records the symbol's latest analysis and returns what it replaced.
//
// Read and write are one critical section because a sweep and a candle-close recompute can
// reach the same symbol at once; interleaving them would let both observe the same previous
// state and evaluate the same transition twice.
func (l *Loop) swapState(symbol string, current scanner.Analysis) symbolState {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()

	previous := l.states[symbol]
	l.states[symbol] = symbolState{analyses: current.Analyses, mtf: current.Mtf}
	return previous
}

// pruneStates drops previous state for symbols that left the scan set.
//
// The map would otherwise grow with every pair that ever passed the volume floor, and this
// process runs for weeks. Bounded to the scan set it holds a few hundred symbols of five
// analyses each.
func (l *Loop) pruneStates(symbols []string) {
	l.stateMu.Lock()
	defer l.stateMu.Unlock()

	if len(l.states) == 0 {
		return
	}

	keep := make(map[string]struct{}, len(symbols))
	for _, symbol := range symbols {
		keep[symbol] = struct{}{}
	}
	for symbol := range l.states {
		if _, wanted := keep[symbol]; !wanted {
			delete(l.states, symbol)
		}
	}
}

// evaluateAlerts raises one symbol's alerts for every account and reports how many were
// delivered.
//
// The confirmation is the system-wide one rather than each account's. Recomputing it per
// account would mean holding previous state per account and symbol instead of per symbol —
// tens of thousands of entries rather than a few hundred — and an account is alerted on the
// same confirmation its screener row shows, which is the agreement that matters more than
// honouring a non-default alignment count here.
func (l *Loop) evaluateAlerts(
	ctx context.Context, symbol string, current scanner.Analysis, cycleID string,
) int {
	if l.deduper == nil {
		return 0
	}

	// The state is swapped whatever the accounts turn out to be, so an account added midway
	// through a run inherits a warm history rather than reading every standing confirmation
	// as a fresh transition.
	previous := l.swapState(symbol, current)

	set := l.accountSnapshot.Load()
	if set == nil || len(set.accounts) == 0 {
		return 0
	}

	// When the shared confirmation did not transition, only an account watching the symbol
	// can raise anything: crossover and convergence alerts are watchlist-only, and MTF_TREND
	// is the one rule a non-watching account has. That is almost every symbol of almost every
	// cycle, which is what stops the sweep from costing accounts × symbols.
	scope := set.all
	transition := indicators.EvaluateTransition(previous.mtf, current.Mtf)
	if !indicators.IsAlertingTransition(transition) {
		scope = set.watchers[symbol]
	}

	delivered := 0
	for _, index := range scope {
		view := set.accounts[index]
		_, watched := view.watched[symbol]

		candidates := alerts.Evaluate(alerts.Context{
			Symbol:      symbol,
			Previous:    previous.analyses,
			Current:     current.Analyses,
			PreviousMtf: previous.mtf,
			CurrentMtf:  current.Mtf,
			IsWatched:   watched,
			Settings:    view.settings,
		})

		for _, candidate := range candidates {
			decision := l.deduper.Decide(ctx, view.owner, candidate, view.muted)
			if decision.Deliver {
				delivered++
			}
			if decision.ShouldPersist() {
				l.sink.Alert(ctx, view.owner, candidate, decision, cycleID)
			}

			// Debug, because hundreds of symbols across many accounts at info would bury
			// everything else; the cycle summary is the record of what a cycle raised.
			logging.FromContext(ctx).Debug("alert decided",
				slog.String("owner", view.owner),
				slog.String("symbol", symbol),
				slog.String("alert_type", string(candidate.Type)),
				slog.Bool("delivered", decision.Deliver),
				slog.String("reason", decision.Reason),
			)
		}
	}

	return delivered
}
