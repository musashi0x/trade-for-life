import type { Metadata, Viewport } from 'next';
import { ClerkProvider } from '@clerk/nextjs';
import { ErrorBoundary } from '@/components/ErrorBoundary';
import './globals.css';

const siteName = 'EMA Trend Scanner';
const description =
  'Screens the Binance USDT spot market for multi-EMA ribbon trend formation across multiple timeframes.';

/**
 * Prefer setting NEXT_PUBLIC_SITE_URL in production (e.g. https://your-domain.com)
 * so Open Graph absolute URLs resolve correctly on social crawlers.
 */
const siteUrl =
  process.env.NEXT_PUBLIC_SITE_URL ??
  (process.env.VERCEL_URL ? `https://${process.env.VERCEL_URL}` : 'http://localhost:3000');

export const metadata: Metadata = {
  metadataBase: new URL(siteUrl),
  title: {
    default: `${siteName} — Binance`,
    template: `%s · ${siteName}`,
  },
  description,
  applicationName: siteName,
  keywords: [
    'EMA',
    'trend scanner',
    'Binance',
    'USDT',
    'crypto screener',
    'multi-timeframe',
    'EMA ribbon',
  ],
  authors: [{ name: 'Trade for Life' }],
  creator: 'Trade for Life',
  openGraph: {
    type: 'website',
    locale: 'en_US',
    siteName,
    title: `${siteName} — Binance`,
    description,
  },
  twitter: {
    card: 'summary_large_image',
    title: `${siteName} — Binance`,
    description,
  },
  robots: {
    index: true,
    follow: true,
  },
  category: 'finance',
};

export const viewport: Viewport = {
  themeColor: [
    { media: '(prefers-color-scheme: dark)', color: '#0b0e13' },
    { media: '(prefers-color-scheme: light)', color: '#0b0e13' },
  ],
  colorScheme: 'dark',
  width: 'device-width',
  initialScale: 1,
};

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <ClerkProvider>
      <html lang="en">
        <body className="min-h-screen antialiased">
          {/*
            Inside the provider rather than around it: a boundary above ClerkProvider would
            have no session when it rendered its fallback, and the fallback is shown at the
            exact moment the app is least able to re-establish one.
          */}
          <ErrorBoundary>{children}</ErrorBoundary>
        </body>
      </html>
    </ClerkProvider>
  );
}
