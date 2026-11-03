# Deploying to a VPS

One host runs everything with Docker Compose: Postgres, Redis, the Go API, worker and
telegram-dispatcher, the Next.js web app, and Caddy for HTTPS. `migrate` runs once per
`up` before the worker and API start.

```
internet ─▶ Caddy :443 ─┬─ WEB_DOMAIN ─▶ web:3000
                        └─ API_DOMAIN ─▶ api:8080 ─┬─ postgres
                                    worker ────────┴─ redis
```

## 1. Host

- Ubuntu 24.04 (or any Linux with Docker Engine 24+ and the compose plugin).
- 2 GB RAM minimum, 4 GB comfortable. `next build` alone wants about 2 GB; on a 2 GB box add
  swap first:

  ```bash
  sudo fallocate -l 4G /swapfile && sudo chmod 600 /swapfile && sudo mkswap /swapfile && sudo swapon /swapfile && echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab
  ```

- Install Docker: `curl -fsSL https://get.docker.com | sh`
- Firewall: allow only SSH and web.

  ```bash
  sudo ufw allow OpenSSH && sudo ufw allow 80,443/tcp && sudo ufw allow 443/udp && sudo ufw enable
  ```

## 2. DNS and Clerk

- Point A (and AAAA if the VPS has IPv6) records for both `WEB_DOMAIN` and `API_DOMAIN` at
  the VPS before the first start, or Caddy cannot get certificates.
- Clerk: use a production instance, add `WEB_DOMAIN` as its domain and create the DNS
  records the Clerk dashboard asks for. `CLERK_AUTHORIZED_PARTIES` and `WEB_ORIGINS` are
  derived from `WEB_DOMAIN` in `compose.yml`.

## 3. First deploy

```bash
git clone <repo-url> trade-for-life && cd trade-for-life
cp deploy/.env.example deploy/.env   # then fill it in
VERSION=$(git rev-parse --short HEAD) docker compose -f deploy/compose.yml up -d --build
```

Check it:

```bash
docker compose -f deploy/compose.yml ps -a        # migrate: Exited (0); the rest Up
docker compose -f deploy/compose.yml logs -f api worker
curl -s https://api.example.com/readyz           # your API_DOMAIN
```

`telegram-dispatcher` is not listed until you add `COMPOSE_PROFILES=telegram` to
`deploy/.env`; turn it on with the bot token, as [docs/telegram.md](../docs/telegram.md#rollout)
describes.

## 4. Updates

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

## 5. Staged rollouts (worker first)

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

## 6. Backups

Postgres lives in the `tfl_postgres-data` volume. A nightly dump, kept for 14 days:

```bash
mkdir -p ~/backups && (crontab -l 2>/dev/null; echo '0 3 * * * cd ~/trade-for-life && docker compose -f deploy/compose.yml exec -T postgres pg_dump -U tfl -Fc tfl > ~/backups/tfl-$(date +\%F).dump && find ~/backups -name "tfl-*.dump" -mtime +14 -delete') | crontab -
```

Restore into a fresh stack: `docker compose -f deploy/compose.yml exec -T postgres pg_restore -U tfl -d tfl --clean --if-exists < file.dump`

Copy the dumps off the host as well; a backup on the same disk does not survive losing it.

## Small VPS: build elsewhere

If the host cannot build, build on your machine and ship the images. On Apple Silicon the
platform flag matters, since most VPSes are amd64:

```bash
DOCKER_DEFAULT_PLATFORM=linux/amd64 VERSION=$(git rev-parse --short HEAD) docker compose -f deploy/compose.yml build
docker save tfl-api:latest tfl-web:latest | gzip | ssh user@vps 'gunzip | docker load'
ssh user@vps 'cd trade-for-life && git pull && docker compose -f deploy/compose.yml up -d --no-build'
```

The local build needs a `deploy/.env` with the same domains and Clerk publishable key, since
those are baked into the web image.
