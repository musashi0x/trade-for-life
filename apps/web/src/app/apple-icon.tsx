import { ImageResponse } from 'next/og';

/** Apple touch icon (home screen). */
export const runtime = 'edge';
export const size = { width: 180, height: 180 };
export const contentType = 'image/png';

export default function AppleIcon() {
  return new ImageResponse(
    (
      <div
        style={{
          width: '100%',
          height: '100%',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'center',
          background: '#0b0e13',
          borderRadius: 36,
        }}
      >
        <div
          style={{
            width: 120,
            height: 120,
            borderRadius: 28,
            background: '#141922',
            border: '2px solid #232b38',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'center',
          }}
        >
          <div style={{ display: 'flex', alignItems: 'flex-end', gap: 6, height: 64 }}>
            <div style={{ width: 12, height: 28, borderRadius: 3, background: '#ea3943' }} />
            <div style={{ width: 12, height: 38, borderRadius: 3, background: '#ea3943' }} />
            <div style={{ width: 12, height: 48, borderRadius: 3, background: '#f0b90b' }} />
            <div style={{ width: 12, height: 56, borderRadius: 3, background: '#16c784' }} />
            <div style={{ width: 12, height: 64, borderRadius: 3, background: '#16c784' }} />
          </div>
        </div>
      </div>
    ),
    { ...size },
  );
}
