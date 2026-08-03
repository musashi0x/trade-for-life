import { ImageResponse } from 'next/og';

/** App icon / favicon (browser tab). */
export const runtime = 'edge';
export const size = { width: 32, height: 32 };
export const contentType = 'image/png';

export default function Icon() {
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
          borderRadius: 6,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'flex-end', gap: 2, height: 18 }}>
          <div style={{ width: 3, height: 7, borderRadius: 1, background: '#ea3943' }} />
          <div style={{ width: 3, height: 10, borderRadius: 1, background: '#ea3943' }} />
          <div style={{ width: 3, height: 13, borderRadius: 1, background: '#f0b90b' }} />
          <div style={{ width: 3, height: 16, borderRadius: 1, background: '#16c784' }} />
          <div style={{ width: 3, height: 18, borderRadius: 1, background: '#16c784' }} />
        </div>
      </div>
    ),
    { ...size },
  );
}
