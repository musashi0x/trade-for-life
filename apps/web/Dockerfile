# Build context is the repo root: the web app imports the workspace packages as TypeScript
# source (transpilePackages), so they have to be in the image.
#
#   docker build -f apps/web/Dockerfile .
FROM node:22-alpine AS build

RUN corepack enable
WORKDIR /repo

# Manifests first so a source-only change reuses the installed dependencies. Every workspace
# package.json is needed, apps/api's shim included, or --frozen-lockfile refuses the lockfile.
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
COPY apps/web/package.json apps/web/
COPY apps/api/package.json apps/api/
COPY packages/contracts/package.json packages/contracts/
COPY packages/fixtures/package.json packages/fixtures/
RUN pnpm install --frozen-lockfile

COPY apps/web apps/web
COPY packages packages

# NEXT_PUBLIC_* values are inlined into the client bundle at build time, so they are build
# arguments; changing one means rebuilding the image. The URL defaults match the code's own
# fallbacks, because an empty string would reach `new URL()` instead of the fallback.
ARG NEXT_PUBLIC_API_BASE_URL=http://localhost:8080
ARG NEXT_PUBLIC_SITE_URL=http://localhost:3000
ARG NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY
ARG NEXT_PUBLIC_SERVER_SCAN
ARG NEXT_PUBLIC_BUILD_ID=dev
ENV NEXT_PUBLIC_API_BASE_URL=$NEXT_PUBLIC_API_BASE_URL \
    NEXT_PUBLIC_SITE_URL=$NEXT_PUBLIC_SITE_URL \
    NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY=$NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY \
    NEXT_PUBLIC_SERVER_SCAN=$NEXT_PUBLIC_SERVER_SCAN \
    NEXT_PUBLIC_BUILD_ID=$NEXT_PUBLIC_BUILD_ID \
    NEXT_PUBLIC_CLERK_SIGN_IN_URL=/sign-in \
    NEXT_PUBLIC_CLERK_SIGN_UP_URL=/sign-up \
    NEXT_PUBLIC_CLERK_SIGN_IN_FALLBACK_REDIRECT_URL=/ \
    NEXT_PUBLIC_CLERK_SIGN_UP_FALLBACK_REDIRECT_URL=/ \
    NEXT_TELEMETRY_DISABLED=1

RUN pnpm --filter @trade-for-life/web build

FROM node:22-alpine

WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 HOSTNAME=0.0.0.0 PORT=3000

# The standalone bundle mirrors the monorepo layout, so the server sits at apps/web/server.js
# and expects its static assets beside it.
COPY --from=build --chown=node:node /repo/apps/web/.next/standalone ./
COPY --from=build --chown=node:node /repo/apps/web/.next/static ./apps/web/.next/static

USER node
EXPOSE 3000

CMD ["node", "apps/web/server.js"]
