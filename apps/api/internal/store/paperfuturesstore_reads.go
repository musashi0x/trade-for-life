package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"

	"github.com/musashi0x/trade-for-life/apps/api/internal/paperfutures"
	"github.com/musashi0x/trade-for-life/apps/api/internal/store/dbgen"
)

// Cursor kinds for the futures lists; distinct from spot's so a spot cursor is refused here.
const (
	cursorKindFuturesOrders    = "fo"
	cursorKindFuturesFills     = "ff"
	cursorKindFuturesPositions = "fp"
	cursorKindFuturesIncome    = "fi"
)

// FuturesListFilter narrows a futures list. Zero values mean "no filter".
type FuturesListFilter struct {
	Symbol   string
	OpenOnly bool
	// IncomeType narrows ListIncome to one income type.
	IncomeType string
}

func cursorArgs(kind, cursor string) (pgtype.Timestamptz, pgtype.UUID, error) {
	if cursor == "" {
		return pgtype.Timestamptz{}, pgtype.UUID{}, nil
	}
	at, id, err := decodePaperCursor(kind, cursor)
	if err != nil {
		return pgtype.Timestamptz{}, pgtype.UUID{}, err
	}
	return pgTime(at), pgUUID(id), nil
}

func optionalText(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// ListOrders returns one page of the owner's current-epoch futures orders, newest first.
func (s *PaperFuturesStore) ListOrders(
	ctx context.Context, clerkUserID string, f FuturesListFilter, cursor string, limit int,
) ([]FuturesOrder, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)
	at, id, err := cursorArgs(cursorKindFuturesOrders, cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.queries.ListPaperFuturesOrders(ctx, dbgen.ListPaperFuturesOrdersParams{
		ClerkUserID: clerkUserID, OpenOnly: f.OpenOnly, Symbol: optionalText(f.Symbol),
		CursorAt: at, CursorID: id, RowLimit: int32(limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list futures orders: %w", err)
	}
	out := make([]FuturesOrder, 0, len(rows))
	for _, r := range rows {
		out = append(out, futuresOrderFromRow(r))
	}
	return pageOf(out, limit, cursorKindFuturesOrders, func(o FuturesOrder) (time.Time, uuid.UUID) { return o.AcceptedAt, o.ID })
}

// ListFills returns one page of the owner's current-epoch futures fills, newest first.
func (s *PaperFuturesStore) ListFills(
	ctx context.Context, clerkUserID string, f FuturesListFilter, cursor string, limit int,
) ([]FuturesFill, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)
	at, id, err := cursorArgs(cursorKindFuturesFills, cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.queries.ListPaperFuturesFills(ctx, dbgen.ListPaperFuturesFillsParams{
		ClerkUserID: clerkUserID, Symbol: optionalText(f.Symbol), CursorAt: at, CursorID: id, RowLimit: int32(limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list futures fills: %w", err)
	}
	out := make([]FuturesFill, 0, len(rows))
	for _, r := range rows {
		out = append(out, futuresFillFromRow(r))
	}
	return pageOf(out, limit, cursorKindFuturesFills, func(f FuturesFill) (time.Time, uuid.UUID) { return f.FilledAt, f.ID })
}

// ListPositions returns one page of the owner's current-epoch positions, open and closed,
// newest first.
func (s *PaperFuturesStore) ListPositions(
	ctx context.Context, clerkUserID string, cursor string, limit int,
) ([]FuturesPosition, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)
	at, id, err := cursorArgs(cursorKindFuturesPositions, cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.queries.ListPaperFuturesPositions(ctx, dbgen.ListPaperFuturesPositionsParams{
		ClerkUserID: clerkUserID, CursorAt: at, CursorID: id, RowLimit: int32(limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list futures positions: %w", err)
	}
	out := make([]FuturesPosition, 0, len(rows))
	for _, r := range rows {
		out = append(out, positionFromRow(r))
	}
	return pageOf(out, limit, cursorKindFuturesPositions, func(p FuturesPosition) (time.Time, uuid.UUID) { return p.OpenedAt, p.ID })
}

// ListIncome returns one page of the owner's current-epoch income history, newest first.
func (s *PaperFuturesStore) ListIncome(
	ctx context.Context, clerkUserID string, f FuturesListFilter, cursor string, limit int,
) ([]FuturesIncome, string, error) {
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)
	at, id, err := cursorArgs(cursorKindFuturesIncome, cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.queries.ListPaperFuturesIncome(ctx, dbgen.ListPaperFuturesIncomeParams{
		ClerkUserID: clerkUserID, IncomeType: optionalText(f.IncomeType), CursorAt: at, CursorID: id, RowLimit: int32(limit + 1),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list futures income: %w", err)
	}
	out := make([]FuturesIncome, 0, len(rows))
	for _, r := range rows {
		out = append(out, incomeFromRow(r))
	}
	return pageOf(out, limit, cursorKindFuturesIncome, func(i FuturesIncome) (time.Time, uuid.UUID) { return i.CreatedAt, i.ID })
}

// pageOf trims the look-ahead row and mints the next cursor from the last row kept.
func pageOf[T any](rows []T, limit int, kind string, key func(T) (time.Time, uuid.UUID)) ([]T, string, error) {
	if len(rows) <= limit {
		return rows, "", nil
	}
	rows = rows[:limit]
	at, id := key(rows[len(rows)-1])
	return rows, encodePaperCursor(kind, at, id), nil
}

// FuturesActivity is one futures feed entry with the rows it points at, as they are now.
type FuturesActivity struct {
	Seq       int64
	Type      string
	Market    string
	Order     *FuturesOrder
	Fill      *FuturesFill
	Position  *FuturesPosition
	Income    *FuturesIncome
	Transfer  *PaperTransfer
	CreatedAt time.Time
}

// ListActivity returns the owner's futures feed entries after the cursor: futures entries
// plus the TRANSFER and ACCOUNT_RESET entries both markets see. The cursor rules are spot's.
func (s *PaperFuturesStore) ListActivity(
	ctx context.Context, clerkUserID string, after int64, limit int,
) ([]FuturesActivity, int64, error) {
	if after < 0 {
		after = 0
	}
	limit = clampPage(limit, paperDefaultPageSize, paperMaxPageSize)

	var out []FuturesActivity
	err := s.paper.readTx(ctx, func(q *dbgen.Queries) error {
		rows, err := q.ListPaperActivityAfter(ctx, dbgen.ListPaperActivityAfterParams{
			ClerkUserID: clerkUserID, AfterSeq: after, Market: PaperMarketFutures, RowLimit: int32(limit),
		})
		if err != nil {
			return fmt.Errorf("list futures activity: %w", err)
		}

		var orderIDs, fillIDs, positionIDs, incomeIDs, transferIDs []pgtype.UUID
		for _, r := range rows {
			collect(&orderIDs, r.FuturesOrderID)
			collect(&fillIDs, r.FuturesFillID)
			collect(&positionIDs, r.FuturesPositionID)
			collect(&incomeIDs, r.FuturesIncomeID)
			collect(&transferIDs, r.TransferID)
		}

		orders := map[uuid.UUID]FuturesOrder{}
		if len(orderIDs) > 0 {
			got, err := q.ListPaperFuturesOrdersByIDs(ctx, dbgen.ListPaperFuturesOrdersByIDsParams{ClerkUserID: clerkUserID, Ids: orderIDs})
			if err != nil {
				return fmt.Errorf("list activity orders: %w", err)
			}
			for _, r := range got {
				orders[uuidOf(r.ID)] = futuresOrderFromRow(r)
			}
		}
		fills := map[uuid.UUID]FuturesFill{}
		if len(fillIDs) > 0 {
			got, err := q.ListPaperFuturesFillsByIDs(ctx, dbgen.ListPaperFuturesFillsByIDsParams{ClerkUserID: clerkUserID, Ids: fillIDs})
			if err != nil {
				return fmt.Errorf("list activity fills: %w", err)
			}
			for _, r := range got {
				fills[uuidOf(r.ID)] = futuresFillFromRow(r)
			}
		}
		positions := map[uuid.UUID]FuturesPosition{}
		if len(positionIDs) > 0 {
			got, err := q.ListPaperFuturesPositionsByIDs(ctx, dbgen.ListPaperFuturesPositionsByIDsParams{ClerkUserID: clerkUserID, Ids: positionIDs})
			if err != nil {
				return fmt.Errorf("list activity positions: %w", err)
			}
			for _, r := range got {
				positions[uuidOf(r.ID)] = positionFromRow(r)
			}
		}
		incomes := map[uuid.UUID]FuturesIncome{}
		if len(incomeIDs) > 0 {
			got, err := q.ListPaperFuturesIncomeByIDs(ctx, dbgen.ListPaperFuturesIncomeByIDsParams{ClerkUserID: clerkUserID, Ids: incomeIDs})
			if err != nil {
				return fmt.Errorf("list activity income: %w", err)
			}
			for _, r := range got {
				incomes[uuidOf(r.ID)] = incomeFromRow(r)
			}
		}
		transfers := map[uuid.UUID]PaperTransfer{}
		if len(transferIDs) > 0 {
			got, err := q.ListPaperTransfersByIDs(ctx, dbgen.ListPaperTransfersByIDsParams{ClerkUserID: clerkUserID, Ids: transferIDs})
			if err != nil {
				return fmt.Errorf("list activity transfers: %w", err)
			}
			for _, r := range got {
				transfers[uuidOf(r.ID)] = transferFromRow(r)
			}
		}

		out = make([]FuturesActivity, len(rows))
		for i, r := range rows {
			entry := FuturesActivity{Seq: r.Seq, Type: r.Type, Market: r.Market, CreatedAt: r.CreatedAt.Time}
			entry.Order = lookup(orders, r.FuturesOrderID)
			entry.Fill = lookup(fills, r.FuturesFillID)
			entry.Position = lookup(positions, r.FuturesPositionID)
			entry.Income = lookup(incomes, r.FuturesIncomeID)
			entry.Transfer = lookup(transfers, r.TransferID)
			out[i] = entry
		}
		return nil
	})
	if err != nil {
		return nil, after, err
	}
	next := after
	if len(out) > 0 {
		next = out[len(out)-1].Seq
	}
	return out, next, nil
}

func collect(ids *[]pgtype.UUID, id pgtype.UUID) {
	if id.Valid {
		*ids = append(*ids, id)
	}
}

func lookup[T any](rows map[uuid.UUID]T, id pgtype.UUID) *T {
	if !id.Valid {
		return nil
	}
	if v, ok := rows[uuidOf(id)]; ok {
		return &v
	}
	return nil
}

// FuturesEquityPoint is one hourly futures snapshot. PnL is equity minus net transfers, so a
// transfer between two points moves Equity but not PnL.
type FuturesEquityPoint struct {
	TakenAt      time.Time
	Equity       decimal.Decimal
	NetTransfers decimal.Decimal
	PnL          decimal.Decimal
}

// EquityRange returns the owner's current-epoch futures snapshots in [from, to], oldest first.
func (s *PaperFuturesStore) EquityRange(ctx context.Context, clerkUserID string, from, to time.Time) ([]FuturesEquityPoint, error) {
	rows, err := s.queries.ListPaperFuturesEquity(ctx, dbgen.ListPaperFuturesEquityParams{
		ClerkUserID: clerkUserID, FromTime: pgTime(from), ToTime: pgTime(to),
	})
	if err != nil {
		return nil, fmt.Errorf("list futures equity: %w", err)
	}
	out := make([]FuturesEquityPoint, len(rows))
	for i, r := range rows {
		out[i] = FuturesEquityPoint{
			TakenAt: r.TakenAt.Time, Equity: r.Equity, NetTransfers: r.NetTransfers,
			PnL: paperfutures.TotalPnL(r.Equity, r.NetTransfers),
		}
	}
	return out, nil
}

// FuturesWalletSnapshot is one wallet as the equity job values it, read in one snapshot so
// the balance, reservations, positions and net transfers describe one moment.
type FuturesWalletSnapshot struct {
	AccountID    uuid.UUID
	Epoch        int32
	Balance      decimal.Decimal
	NetTransfers decimal.Decimal
	Locked       decimal.Decimal
	Positions    []FuturesPosition
}

// ActiveWallets returns one page of wallets holding money, a position or an open order,
// ordered by account id. Pass the last AccountID as afterID for the next page.
func (s *PaperFuturesStore) ActiveWallets(ctx context.Context, afterID uuid.UUID, limit int) ([]FuturesWalletSnapshot, error) {
	limit = clampPage(limit, paperDefaultAccountPage, paperMaxAccountPage)
	var out []FuturesWalletSnapshot
	err := s.paper.readTx(ctx, func(q *dbgen.Queries) error {
		wallets, err := q.ListActivePaperFuturesAccounts(ctx, dbgen.ListActivePaperFuturesAccountsParams{
			AfterID: pgUUID(afterID), RowLimit: int32(limit),
		})
		if err != nil {
			return fmt.Errorf("list active futures wallets: %w", err)
		}
		if len(wallets) == 0 {
			out = []FuturesWalletSnapshot{}
			return nil
		}
		ids := make([]pgtype.UUID, len(wallets))
		index := make(map[uuid.UUID]int, len(wallets))
		out = make([]FuturesWalletSnapshot, len(wallets))
		for i, w := range wallets {
			ids[i] = w.AccountID
			index[uuidOf(w.AccountID)] = i
			out[i] = FuturesWalletSnapshot{
				AccountID: uuidOf(w.AccountID), Epoch: w.Epoch, Balance: w.Balance,
				NetTransfers: w.NetTransfers, Locked: decimal.Zero,
			}
		}
		positions, err := q.ListOpenPaperFuturesPositionsForAccounts(ctx, ids)
		if err != nil {
			return fmt.Errorf("list wallet positions: %w", err)
		}
		for _, p := range positions {
			if i, ok := index[uuidOf(p.AccountID)]; ok {
				out[i].Positions = append(out[i].Positions, positionFromRow(p))
			}
		}
		locks, err := q.SumOpenPaperFuturesOrderLocks(ctx, ids)
		if err != nil {
			return fmt.Errorf("sum wallet locks: %w", err)
		}
		for _, l := range locks {
			if i, ok := index[uuidOf(l.AccountID)]; ok {
				out[i].Locked = l.Locked
			}
		}
		return nil
	})
	return out, err
}

// InsertEquitySnapshot records one futures snapshot; a rerun of the same instant is ignored.
func (s *PaperFuturesStore) InsertEquitySnapshot(
	ctx context.Context, accountID uuid.UUID, epoch int32, takenAt time.Time, equity, netTransfers decimal.Decimal,
) error {
	if _, err := s.queries.InsertPaperFuturesEquitySnapshot(ctx, dbgen.InsertPaperFuturesEquitySnapshotParams{
		AccountID: pgUUID(accountID), Epoch: epoch, TakenAt: pgTime(takenAt), Equity: equity, NetTransfers: netTransfers,
	}); err != nil {
		return fmt.Errorf("insert futures equity snapshot: %w", err)
	}
	return nil
}

// Prune deletes futures snapshots older than the cutoff and old-epoch futures rows older than
// it, children first, returning how many rows went. Each statement only touches rows no reader
// can see, so they run independently and a partial run is finished by the next one.
func (s *PaperFuturesStore) Prune(ctx context.Context, olderThan time.Time) (int64, error) {
	cutoff := pgTime(olderThan)
	steps := []struct {
		name string
		run  func(context.Context, pgtype.Timestamptz) (int64, error)
	}{
		{"futures equity snapshots", s.queries.DeletePaperFuturesEquitySnapshotsBefore},
		{"futures income", s.queries.DeleteStalePaperFuturesIncome},
		{"futures fills", s.queries.DeleteStalePaperFuturesFills},
		{"futures orders", s.queries.DeleteStalePaperFuturesOrders},
		{"futures positions", s.queries.DeleteStalePaperFuturesPositions},
		{"transfers", s.queries.DeleteStalePaperTransfers},
	}
	var total int64
	for _, step := range steps {
		n, err := step.run(ctx, cutoff)
		if err != nil {
			return total, fmt.Errorf("prune %s: %w", step.name, err)
		}
		total += n
	}
	return total, nil
}

// FuturesOrderRef is what the worker's matcher keeps per open futures order. It is also the
// bus payload, so absent fields are zero values and the JSON stays flat.
type FuturesOrderRef struct {
	OrderID, AccountID uuid.UUID
	Symbol             string
	Side               paperfutures.Side
	Type               paperfutures.OrderType
	Price              decimal.Decimal
	StopPrice          decimal.Decimal
	WorkingType        paperfutures.WorkingType
	AcceptedPriceTime  int64
}

// Ref is the matcher's view of an open order.
func (o FuturesOrder) Ref() FuturesOrderRef {
	return FuturesOrderRef{
		OrderID: o.ID, AccountID: o.AccountID, Symbol: o.Symbol, Side: o.Side, Type: o.Type,
		Price: o.Price.Decimal, StopPrice: o.StopPrice.Decimal, WorkingType: o.WorkingType,
		AcceptedPriceTime: o.AcceptedPriceTime,
	}
}

// FuturesPositionRef is what the liquidation sweep keeps per open position.
type FuturesPositionRef struct {
	PositionID, AccountID uuid.UUID
	Symbol                string
	Side                  paperfutures.PositionSide
	Quantity              decimal.Decimal
	EntryPrice            decimal.Decimal
	IsolatedMargin        decimal.Decimal
	OpenedTime            int64
}

// Ref is the sweep's view of an open position.
func (p FuturesPosition) Ref() FuturesPositionRef {
	return FuturesPositionRef{
		PositionID: p.ID, AccountID: p.AccountID, Symbol: p.Symbol, Side: p.Side, Quantity: p.Quantity,
		EntryPrice: p.EntryPrice, IsolatedMargin: p.IsolatedMargin, OpenedTime: p.OpenedTime,
	}
}

// OpenOrderRefs returns every open futures order, for the matcher's full reload.
func (s *PaperFuturesStore) OpenOrderRefs(ctx context.Context) ([]FuturesOrderRef, error) {
	rows, err := s.queries.ListOpenPaperFuturesOrders(ctx)
	if err != nil {
		return nil, fmt.Errorf("list open futures orders: %w", err)
	}
	out := make([]FuturesOrderRef, len(rows))
	for i, r := range rows {
		out[i] = futuresOrderFromRow(r).Ref()
	}
	return out, nil
}

// OpenPositionRefs returns every open futures position, for the sweep's full reload.
func (s *PaperFuturesStore) OpenPositionRefs(ctx context.Context) ([]FuturesPositionRef, error) {
	rows, err := s.queries.ListOpenPaperFuturesPositions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list open futures positions: %w", err)
	}
	out := make([]FuturesPositionRef, len(rows))
	for i, r := range rows {
		out[i] = FuturesPositionRef{
			PositionID: uuidOf(r.ID), AccountID: uuidOf(r.AccountID), Symbol: r.Symbol,
			Side: paperfutures.PositionSide(r.Side), Quantity: r.Quantity, EntryPrice: r.EntryPrice,
			IsolatedMargin: r.IsolatedMargin, OpenedTime: r.OpenedTime,
		}
	}
	return out, nil
}

// SymbolsWithOpenPositions lists the symbols that currently carry an open position, for the
// funding catch-up.
func (s *PaperFuturesStore) SymbolsWithOpenPositions(ctx context.Context) ([]string, error) {
	refs, err := s.OpenPositionRefs(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]struct{}{}
	var out []string
	for _, r := range refs {
		if _, ok := seen[r.Symbol]; !ok {
			seen[r.Symbol] = struct{}{}
			out = append(out, r.Symbol)
		}
	}
	return out, nil
}
