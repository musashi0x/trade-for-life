import type { NextConfig } from 'next';

const nextConfig: NextConfig = {
  // Next 16 no longer runs ESLint during `next build`; `pnpm lint` is the gate.
  typescript: {
    ignoreBuildErrors: false,
  },
  // Workspace packages ship TypeScript source rather than a build artifact, so Next has to
  // compile them itself.
  transpilePackages: ['@trade-for-life/contracts', '@trade-for-life/fixtures'],
};

export default nextConfig;
