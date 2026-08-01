import type { TimeframeAnalysis } from '@/types';

/**
 * A per-timeframe trend badge.
 *
 * Direction is carried by an explicit arrow and label as well as colour, so the two
 * directions stay distinguishable without relying on colour alone.
 */
export function TrendBadge({ analysis }: { analysis: TimeframeAnalysis }) {
  const up = analysis.state === 'FORMING_UP';
  const since = analysis.cross?.candlesSinceCross;

  return (
    <span
      className={[
        'inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-xs font-medium',
        up
          ? 'bg-[color-mix(in_srgb,var(--color-up)_18%,transparent)] text-[var(--color-up)]'
          : 'bg-[color-mix(in_srgb,var(--color-down)_18%,transparent)] text-[var(--color-down)]',
      ].join(' ')}
      title={`${analysis.timeframe} ${up ? 'up' : 'down'} trend forming${
        since === undefined ? '' : `, cross ${since} candle${since === 1 ? '' : 's'} ago`
      }`}
    >
      <span aria-hidden="true">{up ? '▲' : '▼'}</span>
      <span>{analysis.timeframe}</span>
      <span className="opacity-70">{up ? 'up' : 'down'}</span>
      {since !== undefined && <span className="opacity-60 tabular">{since}c</span>}
    </span>
  );
}
