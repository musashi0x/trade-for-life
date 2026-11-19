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
  2 GB more; on a smaller box, let CI build (step 8) or build on your machine (step 9).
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

**Admin dashboard.** API only, no worker step; migration `00016` runs as usual. With
`ADMIN_USER_IDS` unset the default admin (`config.DefaultAdminUserIDs`) applies; set it in
`deploy/.env` to other Clerk user ids (`user_…`) to replace that, or to an empty value to turn
`/v1/admin` off, then `dc up -d --no-deps api`. Check that `GET /v1/admin/me` answers 200 for an
admin and 404 for another account. The audit table can stay when it is off.

## 7. Backups

Postgres lives in the `tfl_postgres-data` volume. A nightly dump, kept for 14 days, from
root's crontab so it works whether or not your user can run Docker:

```bash
sudo mkdir -p /var/backups/tfl && (sudo crontab -l 2>/dev/null; echo '0 3 * * * cd /opt/trade-for-life && docker compose -f deploy/compose.yml exec -T postgres pg_dump -U tfl -Fc tfl > /var/backups/tfl/tfl-$(date +\%F).dump && find /var/backups/tfl -name "tfl-*.dump" -mtime +14 -delete') | sudo crontab -
```

Restore into a fresh stack: `docker compose -f deploy/compose.yml exec -T postgres pg_restore -U tfl -d tfl --clean --if-exists < file.dump`

Copy the dumps off the host as well; a backup on the same disk does not survive losing it.

## 8. CI/CD

`.github/workflows/deploy.yml` deploys `main` after the CI workflow passes on it. The runner
builds both images, joins your tailnet as an ephemeral node tagged `tag:ci`, copies the images
and `deploy/compose.yml` to the VPS over SSH as a `deploy` user, runs `docker compose up -d`,
and waits for `/readyz` to report the new commit. To deploy a branch or roll back, open
Actions → Deploy → Run workflow and give it a ref (an older commit SHA rolls back; migrations
are not undone). The VPS keeps the five newest images of each kind.

Once CI owns the server copy of `deploy/compose.yml`, stop running `git pull` there; edit only
`deploy/.env` by hand.

One-time setup:

1. **Deploy user on the VPS**, in the `docker` group (that is root-equivalent, which is why CI
   gets its own user and key), owning the deploy folder. `.env` holds secrets, so make it
   private to that user:

   ```bash
   sudo useradd -m -s /bin/bash -G docker deploy   # skip if it exists
   sudo chown -R deploy:deploy /opt/trade-for-life/deploy && sudo chmod 600 /opt/trade-for-life/deploy/.env
   ```

2. **SSH key for CI**, made on your machine and authorized for that user only:

   ```bash
   ssh-keygen -t ed25519 -N '' -C github-actions-deploy -f ./tfl-deploy-key
   ```

   Append `tfl-deploy-key.pub` to `/home/deploy/.ssh/authorized_keys` on the VPS (mode 600,
   owned by `deploy`). Record the host key CI should trust, using the same address you will
   put in `DEPLOY_HOST`:

   ```bash
   ssh-keyscan -t ed25519 <vps-tailscale-ip> > ./tfl-known-hosts
   ```

3. **Tailscale**: in the access controls, add `tag:ci` under `tagOwners` and make sure the
   policy lets `tag:ci` reach the VPS on port 22. Then create an OAuth client
   (Settings → OAuth clients) with write access to auth keys, tagged `tag:ci`.

4. **GitHub** (repo Settings → Secrets and variables → Actions):

   | Kind | Name | Value |
   | ---- | ---- | ----- |
   | Secret | `TS_OAUTH_CLIENT_ID`, `TS_OAUTH_SECRET` | the Tailscale OAuth client |
   | Secret | `DEPLOY_SSH_KEY` | contents of `tfl-deploy-key` (the private key) |
   | Secret | `DEPLOY_KNOWN_HOSTS` | contents of `tfl-known-hosts` |
   | Variable | `DEPLOY_HOST` | the VPS Tailscale IP or MagicDNS name |
   | Variable | `WEB_DOMAIN`, `API_DOMAIN` | same as in `deploy/.env` |
   | Variable | `CLERK_PUBLISHABLE_KEY` | `pk_live_…` (public, so a variable) |
   | Variable (optional) | `DEPLOY_USER`, `DEPLOY_DIR`, `NEXT_PUBLIC_SERVER_SCAN` | defaults `deploy`, `/opt/trade-for-life`, empty |

   Then delete the two key files from your machine. The job runs in the `production`
   environment, so adding a required reviewer there turns every deploy into a one-click
   approval.

Changes that must reach the worker before the API (step 6) still need the staged rollout by
hand, ideally with the Deploy workflow's approval gate holding the automatic run.

## 9. Small VPS: build on your machine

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

## 10. Logs and metrics (Grafana Cloud)

The `alloy` service (profile `grafana`, config `deploy/config.alloy`) ships two things to a
Grafana Cloud free stack:

- **Logs** of every container in the `tfl` project, read through the Docker socket, labelled
  `service` (compose service name) and `level`. The Go services log JSON, so any field is a
  query away: `{service="api"} | json | status >= 500`.
- **Metrics** scraped every 60 s from the api and worker `/metrics` listeners (`METRICS_ADDR`,
  port 9100 on the internal network, never proxied): Go runtime and process metrics plus
  `http_requests_total` and `http_request_duration_seconds` labelled by route template.

Setup:

1. Create a free stack at grafana.com. Under **Connections**, open the Loki and the Prometheus
   data source details and note each push URL and user ID (they differ). Create one
   access-policy token with `logs:write` and `metrics:write`.
2. Put the five `GRAFANA_CLOUD_*` values in `deploy/.env` and add `grafana` to
   `COMPOSE_PROFILES` (for example `telegram,grafana`).
3. `docker compose -f deploy/compose.yml up -d`. CI copies `config.alloy` with the compose file.
4. Check `docker compose -f deploy/compose.yml logs alloy` for push errors, then in Grafana
   **Explore**: `{app="tfl"}` for logs, `up{job="tfl"}` for metrics.

Dashboard: `deploy/grafana/tfl-overview.json` (health, request rate, 5xx ratio, p95 latency by
route, memory, goroutines, error logs). In Grafana Cloud, **Dashboards → New → Import**, upload
it, and pick your stack's Prometheus and Loki data sources. Local Grafana loads it on start.

Useful queries:

```
# 5xx ratio per route
sum by (route) (rate(http_requests_total{status=~"5.."}[5m])) / sum by (route) (rate(http_requests_total[5m]))
# p99 latency per route
histogram_quantile(0.99, sum by (le, route) (rate(http_request_duration_seconds_bucket[5m])))
# error lines across the stack
sum by (service) (count_over_time({app="tfl", level="ERROR"}[5m]))
```

Free-tier limits worth knowing: 10k active series at one sample per minute (this stack stays
well under that because routes are labelled by template; keep the 60 s scrape), 50 GB of logs a month, 14 days of retention. Alloy
mounts the Docker socket, which is root on the host; keep its image pinned.

### Local Grafana

The root `docker-compose.yml` has Grafana, Loki and Prometheus behind the `observability`
profile, so the pipeline can be tried without a Grafana Cloud account:

```bash
docker compose --profile observability up -d
```

Grafana is at http://localhost:3300 with no login. Prometheus there scrapes `go run` binaries
started with `METRICS_ADDR=:9100` (api) and `METRICS_ADDR=:9101` (worker). For logs too, run
this stack on your machine with the `grafana` profile and point its five variables at it:
`GRAFANA_CLOUD_LOKI_URL=http://host.docker.internal:3100/loki/api/v1/push`,
`GRAFANA_CLOUD_PROM_URL=http://host.docker.internal:9090/api/v1/write`, and any non-empty
value for the two users and the token.
