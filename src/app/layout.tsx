import type { Metadata } from 'next';
import './globals.css';

export const metadata: Metadata = {
  title: 'EMA Trend Scanner — Binance',
  description:
    'Screens the Binance USDT spot market for EMA trend formation across multiple timeframes.',
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en">
      <body className="min-h-screen antialiased">{children}</body>
    </html>
  );
}
