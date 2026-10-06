import type { PaperAccount, PaperFill, PaperOrder, PaperPosition } from '@trade-for-life/contracts';
import {
  decimalSign,
  formatFee,
  formatPrice,
  formatQuantity,
  formatQuote,
} from '@/lib/paper/decimal';

const TH =
  'px-3 py-2 text-left text-xs font-medium uppercase tracking-wide text-[var(--color-text-dim)]';
const TD = 'px-3 py-2 align-middle tabular-nums';
const NUM = 'text-right';

function Table({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="overflow-x-auto rounded-md border border-[var(--color-border-subtle)]">
      <table aria-label={label} className="w-full min-w-[34rem] border-collapse text-sm">
        {children}
      </table>
    </div>
  );
}

function Empty({ children }: { children: React.ReactNode }) {
  return (
    <p className="rounded-md border border-dashed border-[var(--color-border-subtle)] px-4 py-6 text-sm text-[var(--color-text-muted)]">
      {children}
    </p>
  );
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

export function OpenOrdersTable({
  orders,
  cancelingId,
  onCancel,
}: {
  orders: readonly PaperOrder[];
  cancelingId: string | null;
  onCancel: (id: string) => void;
}) {
  if (orders.length === 0) return <Empty>No open orders.</Empty>;
  return (
    <Table label="Open orders">
      <thead>
        <tr className="border-b border-[var(--color-border-subtle)]">
          <th className={TH}>Symbol</th>
          <th className={TH}>Side</th>
          <th className={TH}>Type</th>
          <th className={`${TH} ${NUM}`}>Price</th>
          <th className={`${TH} ${NUM}`}>Quantity</th>
          <th className={TH}>Placed</th>
          <th className={`${TH} ${NUM}`}>
            <span className="sr-only">Actions</span>
          </th>
        </tr>
      </thead>
      <tbody>
        {orders.map((o) => (
          <tr key={o.id} className="border-b border-[var(--color-hairline)] last:border-0">
            <td className={`${TD} font-medium text-[var(--color-text-primary)]`}>{o.symbol}</td>
            <td className={TD} style={{ color: sideColor(o.side) }}>
              {o.side}
            </td>
            <td className={TD}>{o.type}</td>
            <td className={`${TD} ${NUM}`}>{o.price === null ? 'Market' : formatPrice(o.price)}</td>
            <td className={`${TD} ${NUM}`}>{formatQuantity(o.quantity)}</td>
            <td className={`${TD} text-[var(--color-text-muted)]`}>
              {new Date(o.acceptedAt).toLocaleString()}
            </td>
            <td className={`${TD} ${NUM}`}>
              <button
                type="button"
                disabled={cancelingId === o.id}
                onClick={() => onCancel(o.id)}
                aria-label={`Cancel ${o.side} ${o.symbol} order`}
                className="rounded border border-[var(--color-border-subtle)] px-2 py-1 text-xs hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
              >
                {cancelingId === o.id ? 'Canceling…' : 'Cancel'}
              </button>
            </td>
          </tr>
        ))}
      </tbody>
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
      <Table label="Fill history">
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
      {hasMore && (
        <button
          type="button"
          onClick={onLoadMore}
          disabled={loadingMore}
          className="mt-3 rounded border border-[var(--color-border-subtle)] px-3 py-1.5 text-sm hover:bg-[var(--color-surface-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-accent)] disabled:opacity-50"
        >
          {loadingMore ? 'Loading…' : 'Load older fills'}
        </button>
      )}
    </>
  );
}
