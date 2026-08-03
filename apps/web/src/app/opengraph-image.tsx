import { ImageResponse } from 'next/og';

/**
 * Social preview card (Open Graph / link unfurls).
 * Built with ImageResponse so title text is exact — not model-generated.
 */
export const runtime = 'edge';
export const alt = 'EMA Trend Scanner — multi-timeframe EMA ribbon screening for Binance USDT spot';
export const size = { width: 1200, height: 630 };
export const contentType = 'image/png';

const colors = {
  surface: '#0b0e13',
  raised: '#141922',
  border: '#232b38',
  text: '#e6eaf2',
  muted: '#8b95a7',
  up: '#16c784',
  down: '#ea3943',
  accent: '#4c8dff',
  warn: '#f0b90b',
};

export default function OpenGraphImage() {
  return new ImageResponse(
    (
      <div
        style={{
          width: '100%',
          height: '100%',
          display: 'flex',
          flexDirection: 'column',
          justifyContent: 'space-between',
          background: `linear-gradient(145deg, ${colors.surface} 0%, #0f1520 48%, #0a1220 100%)`,
          color: colors.text,
          padding: 64,
          fontFamily:
            'ui-sans-serif, system-ui, -apple-system, Segoe UI, Roboto, Helvetica, Arial, sans-serif',
        }}
      >
        {/* top bar */}
        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 16 }}>
            <div
              style={{
                width: 56,
                height: 56,
                borderRadius: 14,
                background: colors.raised,
                border: `1px solid ${colors.border}`,
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'center',
              }}
            >
              {/* ribbon mark */}
              <div style={{ display: 'flex', alignItems: 'flex-end', gap: 4, height: 28 }}>
                <div style={{ width: 6, height: 12, borderRadius: 2, background: colors.down }} />
                <div style={{ width: 6, height: 16, borderRadius: 2, background: colors.down }} />
                <div style={{ width: 6, height: 20, borderRadius: 2, background: colors.warn }} />
                <div style={{ width: 6, height: 24, borderRadius: 2, background: colors.up }} />
                <div style={{ width: 6, height: 28, borderRadius: 2, background: colors.up }} />
              </div>
            </div>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
              <div style={{ fontSize: 22, color: colors.muted, letterSpacing: 1 }}>TRADE FOR LIFE</div>
              <div style={{ fontSize: 18, color: colors.accent }}>Binance USDT spot</div>
            </div>
          </div>
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              gap: 10,
              padding: '10px 18px',
              borderRadius: 999,
              background: 'rgba(76, 141, 255, 0.12)',
              border: `1px solid rgba(76, 141, 255, 0.35)`,
              color: colors.accent,
              fontSize: 20,
            }}
          >
            Multi-timeframe
          </div>
        </div>

        {/* hero copy */}
        <div style={{ display: 'flex', flexDirection: 'column', gap: 20, maxWidth: 980 }}>
          <div
            style={{
              fontSize: 72,
              fontWeight: 700,
              lineHeight: 1.05,
              letterSpacing: -1.5,
            }}
          >
            EMA Trend Scanner
          </div>
          <div style={{ fontSize: 30, color: colors.muted, lineHeight: 1.35, maxWidth: 900 }}>
            Screen the market for multi-EMA ribbon alignment across 5m · 15m · 1h · 4h · 1d
          </div>
        </div>

        {/* bottom chips */}
        <div style={{ display: 'flex', gap: 14, alignItems: 'center' }}>
          <Chip label="FORMING_UP" color={colors.up} bg="rgba(22, 199, 132, 0.14)" />
          <Chip label="ESTABLISHED_UP" color={colors.up} bg="rgba(22, 199, 132, 0.14)" />
          <Chip label="NEUTRAL" color={colors.muted} bg="rgba(139, 149, 167, 0.12)" />
          <Chip label="FORMING_DOWN" color={colors.down} bg="rgba(234, 57, 67, 0.14)" />
        </div>
      </div>
    ),
    { ...size },
  );
}

function Chip({ label, color, bg }: { label: string; color: string; bg: string }) {
  return (
    <div
      style={{
        display: 'flex',
        alignItems: 'center',
        padding: '10px 16px',
        borderRadius: 10,
        background: bg,
        color,
        fontSize: 20,
        fontWeight: 600,
        letterSpacing: 0.4,
      }}
    >
      {label}
    </div>
  );
}
