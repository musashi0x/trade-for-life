import type { NextConfig } from 'next';

const nextConfig: NextConfig = {
  // Next 16 no longer runs ESLint during `next build`; `npm run lint` is the gate.
  typescript: {
    ignoreBuildErrors: false,
  },
};

export default nextConfig;
