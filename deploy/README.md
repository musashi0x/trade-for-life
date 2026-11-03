# Deploying to a VPS

One host runs everything with Docker Compose: Postgres, Redis, the Go API, worker and
telegram-dispatcher, and the Next.js web app. `migrate` runs once per `up` before the worker
and API start. HTTPS comes from either this stack's own Caddy or a reverse proxy the host
already runs (step 3).

```
internet ─▶ Caddy :443 ─┬─ WEB_DOMAIN ─▶ tfl-web:3000
  (bundled or existing) └─ API_DOMAIN ─▶ tfl-api:8080 ─┬─ postgres
                                        worker ────────┴─ redis
```

Commands below call `docker` directly. If your user is not in the `docker` group, prefix
them with `sudo`, with variables after it: `sudo VERSION=... docker compose ...`.

## 1. Host

- Ubuntu 24.04 (or any Linux with Docker Engine 24+ and the compose plugin), amd64.
- At least 2 GB RAM for the running stack. Building the web image on the host needs about
  2 GB more; on a smaller box, build on your machine instead (step 8).
- Install Docker: `curl -fsSL https://get.docker.com | sh`
- Firewall: allow only SSH and web.

  ```bash
  sudo ufw allow OpenSSH && sudo ufw allow 80,443/tcp && sudo ufw allow 443/udp && sudo ufw enable
  ```

## 2. DNS and Clerk

- Point A (and AAAA if the VPS has IPv6) records for both `WEB_DOMAIN` and `API_DOMAIN` at
  the VPS before the first start, or the proxy cannot get certificates.
- Clerk: use a production instance, add `WEB_DOMAIN` as its domain and create the DNS
  records the Clerk dashboard asks for. `CLERK_AUTHORIZED_PARTIES` and `WEB_ORIGINS` are
  derived from `WEB_DOMAIN` in `compose.yml`.

## 3. Reverse proxy

**a) Nothing else uses ports 80/443.** Keep `COMPOSE_PROFILES=caddy` in `deploy/.env`. The
bundled Caddy publishes 80/443 and serves both domains from `deploy/Caddyfile`.

**b) The host already runs a reverse proxy in Docker.** In `deploy/.env`, remove `caddy` from
`COMPOSE_PROFILES` and name the proxy's network:

```
PROXY_NETWORK=proxy
PROXY_NETWORK_EXTERNAL=true
```

`tfl-web` and `tfl-api` then join that network under those names; Postgres and Redis do not.
For a Caddy proxy, add these blocks to its Caddyfile, replacing the domains with yours:

```
app.example.com {
	encode zstd gzip
	reverse_proxy tfl-web:3000
}

# No `encode` here: the SSE endpoint must not be compressed.
api.example.com {
	reverse_proxy tfl-api:8080
}
```

Then reload it, for example `docker exec caddy caddy reload --config /etc/caddy/Caddyfile`.
If the proxy container lists its domains as network aliases, add the two new ones there too
and recreate it. With nginx instead, also set `proxy_buffering off` for the API so the market
stream is not held back.

## 4. First deploy

The backup line in step 7 assumes `/opt/trade-for-life`; any path works.

```bash
sudo mkdir -p /opt/trade-for-life && sudo chown $USER /opt/trade-for-life
git clone <repo-url> /opt/trade-for-life && cd /opt/trade-for-life
cp deploy/.env.example deploy/.env   # then fill it in
VERSION=$(git rev-parse --short HEAD) docker compose -f deploy/compose.yml up -d --build
```

Check it:

```bash
docker compose -f deploy/compose.yml ps -a        # migrate: Exited (0); the rest Up
docker compose -f deploy/compose.yml logs -f api worker
curl -s https://api.example.com/readyz           # your API_DOMAIN
```

`telegram-dispatcher` is not listed until `COMPOSE_PROFILES` includes `telegram`; add it with
the bot token, as [docs/telegram.md](../docs/telegram.md#rollout) describes.

## 5. Updates

```bash
git pull
VERSION=$(git rev-parse --short HEAD) docker compose -f deploy/compose.yml up -d --build
```

Compose re-runs `migrate`, then recreates only the services whose image or config changed.
A change to any `NEXT_PUBLIC_*` value needs this rebuild too, since it is baked into the web
image.

Feature flags (`PAPER_TRADING_ENABLED`, `MARKET_STREAM_ENABLED`, …) go in `deploy/.env`, which
the API and worker share. A plain `up -d` after editing it recreates both at once; where a
feature's docs ask for the worker first, use the staged rollout below.

## 6. Staged rollouts (worker first)

Some changes must reach the worker before the API: code that changes a Redis or bus format
(paper trading, market stream in [AGENTS.md](../AGENTS.md)) and flag flips
([docs/paper-futures.md](../docs/paper-futures.md#rollout),
[docs/telegram.md](../docs/telegram.md#rollout)). A container reads `deploy/.env` only when it
is created, so the shared file still allows one service at a time:

```bash
dc() { docker compose -f deploy/compose.yml "$@"; }
VERSION=$(git rev-parse --short HEAD) dc build   # only when the code changed
dc run --rm migrate                              # migrations always go first
dc up -d --no-deps worker                        # check its logs and /readyz
dc up -d                                         # then the API, web and the rest
```

A flag flip is the same without the build and migrate steps: edit `deploy/.env`,
`dc up -d --no-deps worker`, check, then `dc up -d --no-deps api`. Roll back in reverse order:
API first, then worker.

## 7. Backups

Postgres lives in the `tfl_postgres-data` volume. A nightly dump, kept for 14 days, from
root's crontab so it works whether or not your user can run Docker:

```bash
sudo mkdir -p /var/backups/tfl && (sudo crontab -l 2>/dev/null; echo '0 3 * * * cd /opt/trade-for-life && docker compose -f deploy/compose.yml exec -T postgres pg_dump -U tfl -Fc tfl > /var/backups/tfl/tfl-$(date +\%F).dump && find /var/backups/tfl -name "tfl-*.dump" -mtime +14 -delete') | sudo crontab -
```

Restore into a fresh stack: `docker compose -f deploy/compose.yml exec -T postgres pg_restore -U tfl -d tfl --clean --if-exists < file.dump`

Copy the dumps off the host as well; a backup on the same disk does not survive losing it.

## 8. Small VPS: build on your machine

`next build` competes with everything else on a small host. Build both images locally for
the VPS's architecture instead (amd64; on Apple Silicon this runs under emulation and takes
a while). The web build arguments must match what the `web` service passes in
`compose.yml`; add `NEXT_PUBLIC_SERVER_SCAN` if you set it.

```bash
V=$(git rev-parse --short HEAD)
docker build --platform linux/amd64 -t tfl-api:latest --build-arg VERSION=$V apps/api
docker build --platform linux/amd64 -f apps/web/Dockerfile -t tfl-web:latest \
  --build-arg NEXT_PUBLIC_API_BASE_URL=https://api.example.com \
  --build-arg NEXT_PUBLIC_SITE_URL=https://app.example.com \
  --build-arg NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY=pk_live_... \
  --build-arg NEXT_PUBLIC_BUILD_ID=$V .
```

Ship them and start without building. The file goes through `/tmp` because a `sudo` that
asks for a password cannot read a piped image:

```bash
docker save tfl-api:latest tfl-web:latest | gzip > /tmp/tfl-images.tar.gz
scp /tmp/tfl-images.tar.gz user@vps:/tmp/
ssh -t user@vps 'gunzip -c /tmp/tfl-images.tar.gz | sudo docker load && rm /tmp/tfl-images.tar.gz'
ssh -t user@vps 'cd /opt/trade-for-life && git pull && sudo docker compose -f deploy/compose.yml up -d --no-build'
```
