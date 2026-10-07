import type { PaperAccount, PaperFill, PaperOrder, PaperPosition } from '@trade-for-life/contracts';
import {
  decimalSign,
  formatFee,
  formatPrice,
  formatQuantity,
  formatQuote,
} from '@/lib/paper/decimal';
import { ORDER_TYPE_LABEL, expiryText } from '@/lib/trade/display';
import { groupOpenOrders, triggerText } from '@/lib/trade/orderGroups';

// Dense, like the rest of the trading workspace these tables live in: the bottom dock shows a
// screenful of rows without scrolling, and the header row is the table's only label.
const TH = 'px-3 py-1.5 text-left text-[11px] font-normal text-[var(--color-text-dim)]';
const TD = 'px-3 py-1.5 align-middle tabular-nums';
const NUM = 'text-right';

function Table({
  label,
  wide,
  children,
}: {
  label: string;
  /** For the order tables, whose trigger and status text needs room before it wraps. */
  wide?: boolean;
  children: React.ReactNode;
}) {
  return (
    // `relative` so the `sr-only` header text (absolutely positioned) is contained by this
    // scroller; otherwise it widens the document and a phone lays the page out zoomed out.
    <div className="relative overflow-x-auto">
      <table
        aria-label={label}
        className={`w-full border-collapse text-[12px] ${wide ? 'min-w-[54rem]' : 'min-w-[34rem]'}`}
      >
        {children}
      </table>
    </div>
  );
}

function Empty({ children }: { children: React.ReactNode }) {
  return <p className="px-3 py-8 text-center text-[12px] text-[var(--color-text-dim)]">{children}</p>;
}

/** Colours a signed decimal string: green above zero, red below, neutral at zero or null. */
function pnlColor(value: string | null): string {
  const sign = decimalSign(value);
  return sign > 0
    ? 'var(--color-up)'
    : sign < 0
      ? 'var(--color-down)'
      : 'var(--color-text-secondary)';
}

export function BalancesTable({ balances }: { balances: PaperAccount['balances'] }) {
  if (balances.length === 0) return <Empty>No balances.</Empty>;
  return (
    <Table label="Balances">
      <thead>
        <tr className="border-b border-[var(--color-border-subtle)]">
          <th className={TH}>Asset</th>
          <th className={`${TH} ${NUM}`}>Free</th>
          <th className={`${TH} ${NUM}`}>Locked</th>
        </tr>
      </thead>
      <tbody>
        {balances.map((b) => (
          <tr key={b.asset} className="border-b border-[var(--color-hairline)] last:border-0">
            <td className={`${TD} font-medium text-[var(--color-text-primary)]`}>{b.asset}</td>
            <td className={`${TD} ${NUM}`}>{formatQuantity(b.free)}</td>
            <td className={`${TD} ${NUM} text-[var(--color-text-muted)]`}>
              {formatQuantity(b.locked)}
            </td>
          </tr>
        ))}
      </tbody>
    </Table>
  );
}

export function PositionsTable({ positions }: { positions: readonly PaperPosition[] }) {
  if (positions.length === 0) return <Empty>No open positions.</Empty>;
  return (
    <Table label="Positions">
      <thead>
        <tr className="border-b border-[var(--color-border-subtle)]">
          <th className={TH}>Symbol</th>
          <th className={`${TH} ${NUM}`}>Quantity</th>
          <th className={`${TH} ${NUM}`}>Avg cost</th>
          <th className={`${TH} ${NUM}`}>Mark</th>
          <th className={`${TH} ${NUM}`}>Unrealized PnL</th>
          <th className={`${TH} ${NUM}`}>Realized PnL</th>
        </tr>
      </thead>
      <tbody>
        {positions.map((p) => (
          <tr key={p.symbol} className="border-b border-[var(--color-hairline)] last:border-0">
            <td className={`${TD} font-medium text-[var(--color-text-primary)]`}>{p.symbol}</td>
            <td className={`${TD} ${NUM}`}>{formatQuantity(p.quantity)}</td>
            <td className={`${TD} ${NUM}`}>{formatPrice(p.avgCost)}</td>
            <td className={`${TD} ${NUM}`}>
              {p.markPrice === null ? (
                <span className="text-[var(--color-text-dim)]">No price</span>
              ) : (
                <>
                  {formatPrice(p.markPrice)}
                  {p.priceStale && (
                    <span
                      title="The last price sample for this symbol is older than the staleness limit."
                      className="ml-1.5 rounded border border-[var(--color-warn-border)] bg-[var(--color-warn-bg)] px-1 text-[0.6875rem] text-[var(--color-warn)]"
                    >
                      stale
                    </span>
                  )}
                </>
              )}
            </td>
            <td className={`${TD} ${NUM}`} style={{ color: pnlColor(p.unrealizedPnl) }}>
              {p.unrealizedPnl === null ? '—' : formatQuote(p.unrealizedPnl, true)}
            </td>
            <td className={`${TD} ${NUM}`} style={{ color: pnlColor(p.realizedPnl) }}>
              {formatQuote(p.realizedPnl, true)}
            </td>
          </tr>
        ))}
      </tbody>
    </Table>
  );
}

function sideColor(side: PaperOrder['side']): string {
  return side === 'BUY' ? 'var(--color-up)' : 'var(--color-down)';
}

const CANCEL_BUTTON =
  'rounded border border-[var(--color-border-subtle)] px-2 py-0.5 text-[11px] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50';

/** One open order's cells after the Placed column, shared by standalone rows and OCO legs. */
function OpenOrderCells({ o, leg }: { o: PaperOrder; leg?: boolean }) {
  return (
    <>
      <td className={`${TD} font-medium text-[var(--color-text-primary)]`}>
        {leg ? <span className="pl-3 text-[var(--color-text-dim)]">└ </span> : null}
        {o.symbol}
      </td>
      <td className={TD}>{ORDER_TYPE_LABEL[o.type]}</td>
      <td className={TD} style={{ color: sideColor(o.side) }}>
        {o.side}
      </td>
      <td className={`${TD} ${NUM}`}>{o.price === null ? 'Market' : formatPrice(o.price)}</td>
      <td className={`${TD} ${NUM}`}>{formatQuantity(o.quantity)}</td>
      <td className={`${TD} text-[var(--color-text-secondary)]`}>{triggerText(o) ?? '—'}</td>
      <td className={TD}>
        {o.isWorking ? (
          <span className="text-[var(--color-text-secondary)]">Working</span>
        ) : (
          <span className="text-[var(--color-warn)]">Waiting for trigger</span>
        )}
      </td>
    </>
  );
}

/**
 * Open orders, with the two legs of an OCO list grouped under one row and one cancel action
 * (cancelling either leg cancels the list on the server anyway). Stop orders show their trigger
 * condition, trailing distance, and whether they are working yet.
 */
export function OpenOrdersTable({
  orders,
  cancelingId,
  onCancel,
  onCancelList,
}: {
  orders: readonly PaperOrder[];
  /** The order or list id whose cancel is in flight. */
  cancelingId: string | null;
  onCancel: (id: string) => void;
  onCancelList: (listId: string) => void;
}) {
  if (orders.length === 0) return <Empty>No open orders.</Empty>;
  const items = groupOpenOrders(orders);
  return (
    <Table label="Open orders" wide>
      <thead>
        <tr className="border-b border-[var(--color-border-subtle)]">
          <th className={TH}>Placed</th>
          <th className={TH}>Symbol</th>
          <th className={TH}>Type</th>
          <th className={TH}>Side</th>
          <th className={`${TH} ${NUM}`}>Price</th>
          <th className={`${TH} ${NUM}`}>Quantity</th>
          <th className={TH}>Trigger</th>
          <th className={TH}>Status</th>
          <th className={`${TH} ${NUM}`}>
            <span className="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      {items.map((item) =>
        item.kind === 'order' ? (
          <tbody key={item.order.id}>
            <tr className="border-b border-[var(--color-hairline)]">
              <td className={`${TD} text-[var(--color-text-muted)]`}>
                {new Date(item.order.acceptedAt).toLocaleString()}
              </td>
              <OpenOrderCells o={item.order} />
              <td className={`${TD} ${NUM}`}>
                <button
                  type="button"
                  disabled={cancelingId === item.order.id}
                  onClick={() => onCancel(item.order.id)}
                  aria-label={`Cancel ${item.order.side} ${item.order.symbol} order`}
                  className={CANCEL_BUTTON}
                >
                  {cancelingId === item.order.id ? 'Canceling…' : 'Cancel'}
                </button>
              </td>
            </tr>
          </tbody>
        ) : (
          <tbody key={item.listId} aria-label="OCO list" className="border-b border-[var(--color-hairline)]">
            <tr>
              <td className={`${TD} text-[var(--color-text-muted)]`}>
                {item.legs[0] ? new Date(item.legs[0].acceptedAt).toLocaleString() : ''}
              </td>
              <td colSpan={7} className={TD}>
                <span className="rounded border border-[var(--color-border-strong)] px-1.5 py-px text-[10px] font-semibold text-[var(--color-text-secondary)]">
                  OCO
                </span>
                <span className="ml-2 text-[var(--color-text-dim)]">
                  One cancels the other: when either leg executes, the other expires.
                </span>
              </td>
              <td className={`${TD} ${NUM}`}>
                <button
                  type="button"
                  disabled={cancelingId === item.listId}
                  onClick={() => onCancelList(item.listId)}
                  aria-label={`Cancel ${item.legs[0]?.side ?? ''} ${item.legs[0]?.symbol ?? ''} OCO list`}
                  className={CANCEL_BUTTON}
                >
                  {cancelingId === item.listId ? 'Canceling…' : 'Cancel OCO'}
                </button>
              </td>
            </tr>
            {item.legs.map((o) => (
              <tr key={o.id}>
                <td className={TD} />
                <OpenOrderCells o={o} leg />
                <td className={TD} />
              </tr>
            ))}
          </tbody>
        ),
      )}
    </Table>
  );
}

export function FillsTable({
  fills,
  hasMore,
  loadingMore,
  onLoadMore,
}: {
  fills: readonly PaperFill[];
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
}) {
  if (fills.length === 0) return <Empty>No fills yet.</Empty>;
  return (
    <>
      <Table label="Trade history">
        <thead>
          <tr className="border-b border-[var(--color-border-subtle)]">
            <th className={TH}>Time</th>
            <th className={TH}>Symbol</th>
            <th className={TH}>Side</th>
            <th className={`${TH} ${NUM}`}>Price</th>
            <th className={`${TH} ${NUM}`}>Quantity</th>
            <th className={`${TH} ${NUM}`}>Value</th>
            <th className={`${TH} ${NUM}`}>Fee</th>
            <th className={TH}>Role</th>
          </tr>
        </thead>
        <tbody>
          {fills.map((f) => (
            <tr key={f.id} className="border-b border-[var(--color-hairline)] last:border-0">
              <td className={`${TD} text-[var(--color-text-muted)]`}>
                {new Date(f.filledAt).toLocaleString()}
              </td>
              <td className={`${TD} font-medium text-[var(--color-text-primary)]`}>{f.symbol}</td>
              <td className={TD} style={{ color: sideColor(f.side) }}>
                {f.side}
              </td>
              <td className={`${TD} ${NUM}`}>{formatPrice(f.price)}</td>
              <td className={`${TD} ${NUM}`}>{formatQuantity(f.quantity)}</td>
              <td className={`${TD} ${NUM}`}>{formatQuote(f.quoteAmount)}</td>
              <td className={`${TD} ${NUM}`}>{formatFee(f.fee)}</td>
              <td className={`${TD} text-[var(--color-text-muted)]`}>
                {f.liquidity === 'MAKER' ? 'Maker' : 'Taker'}
              </td>
            </tr>
          ))}
        </tbody>
      </Table>
      {hasMore && <LoadMore onClick={onLoadMore} loading={loadingMore} label="Load older fills" />}
    </>
  );
}

const CANCEL_REASONS: Record<string, string> = {
  USER: 'Canceled',
  ACCOUNT_RESET: 'Canceled by reset',
  SYMBOL_UNAVAILABLE: 'Canceled, pair delisted',
};

/** An order's status as the history shows it, with the reason when it was canceled or expired. */
function statusText(o: PaperOrder): string {
  switch (o.status) {
    case 'NEW':
      return o.isWorking ? 'Open' : 'Waiting for trigger';
    case 'FILLED':
      return 'Filled';
    case 'EXPIRED':
      return expiryText(o.expiryReason);
    case 'CANCELED':
      return (o.cancelReason && CANCEL_REASONS[o.cancelReason]) || 'Canceled';
  }
}

/** Every order of this epoch, newest first, across all statuses; paged by cursor. */
export function OrderHistoryTable({
  orders,
  hasMore,
  loadingMore,
  onLoadMore,
}: {
  orders: readonly PaperOrder[];
  hasMore: boolean;
  loadingMore: boolean;
  onLoadMore: () => void;
}) {
  if (orders.length === 0) return <Empty>No orders yet.</Empty>;
  return (
    <>
      <Table label="Order history" wide>
        <thead>
          <tr className="border-b border-[var(--color-border-subtle)]">
            <th className={TH}>Placed</th>
            <th className={TH}>Symbol</th>
            <th className={TH}>Type</th>
            <th className={TH}>Side</th>
            <th className={`${TH} ${NUM}`}>Price</th>
            <th className={`${TH} ${NUM}`}>Quantity</th>
            <th className={TH}>Trigger</th>
            <th className={TH}>Status</th>
          </tr>
        </thead>
        <tbody>
          {orders.map((o) => (
            <tr key={o.id} className="border-b border-[var(--color-hairline)] last:border-0">
              <td className={`${TD} text-[var(--color-text-muted)]`}>
                {new Date(o.acceptedAt).toLocaleString()}
              </td>
              <td className={`${TD} font-medium text-[var(--color-text-primary)]`}>{o.symbol}</td>
              <td className={TD}>
                {ORDER_TYPE_LABEL[o.type]}
                {o.orderListId && (
                  <span className="ml-1.5 text-[10px] text-[var(--color-text-dim)]">OCO</span>
                )}
              </td>
              <td className={TD} style={{ color: sideColor(o.side) }}>
                {o.side}
              </td>
              <td className={`${TD} ${NUM}`}>{o.price === null ? 'Market' : formatPrice(o.price)}</td>
              <td className={`${TD} ${NUM}`}>{formatQuantity(o.quantity)}</td>
              <td className={`${TD} text-[var(--color-text-muted)]`}>{triggerText(o) ?? '—'}</td>
              <td className={`${TD} text-[var(--color-text-secondary)]`}>{statusText(o)}</td>
            </tr>
          ))}
        </tbody>
      </Table>
      {hasMore && <LoadMore onClick={onLoadMore} loading={loadingMore} label="Load older orders" />}
    </>
  );
}

function LoadMore({ onClick, loading, label }: { onClick: () => void; loading: boolean; label: string }) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={loading}
      className="mx-3 my-2 rounded border border-[var(--color-border-subtle)] px-3 py-1 text-[12px] hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
    >
      {loading ? 'Loading…' : label}
    </button>
  );
}
