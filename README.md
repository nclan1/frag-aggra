# fragaggra

A quiet listing browser for two Reddit fragrance markets:

- **Full size** — `r/fragranceswap`, including partial bottles.
- **Decants** — `r/decantswap`, for smaller quantities.

The subreddit determines the portal, not the number of milliliters. This is a source-based split, not an item-type classifier: an off-topic post will still appear under its source community. Historical decants in `r/fragranceswap` cannot be reliably distinguished using the old database alone.

## How it works

The Go scraper polls both communities for `[WTS]` posts every five minutes. Jobs carry the source subreddit through RabbitMQ to the existing OpenAI structured-output parser. The worker saves each post and its offers in one PostgreSQL transaction. Reddit search and backfill use the same pipeline. Duplicate deliveries cannot create duplicate offers, and failed writes are not acknowledged as successful.

One database and one worker serve both portals; separate databases would duplicate the same schema and parser. Posts retain their subreddit, original title, and body. The API applies the portal filter before search, sorting, counts, and pagination. The plain HTML/CSS/JavaScript frontend supports system, light, and dark themes without a frontend build step.

## Setup

Requires Go 1.23+, PostgreSQL 15 (or Docker Compose), RabbitMQ, Reddit script-app credentials, and an OpenAI API key. The parser still uses `gpt-5-nano-2025-08-07` and its existing extraction rules.

Copy `.env.example` to `.env` and replace the placeholders. For host-side commands, `DATABASE_URL` and `RABBITMQ_URL` must match the database and queue credentials. Docker Compose constructs its own internal connection URLs.

### Recommended: start fresh without deleting the old database

Before switching an existing installation, stop its scraper and worker and back up the database. In `.env`, select an unused data directory and database name:

```dotenv
POSTGRES_DB=fragrance_database_v2
POSTGRES_DATA_DIR=./pgdata-v2
DATABASE_URL=postgresql://postgres:your_secure_password@localhost:5432/fragrance_database_v2?sslmode=disable
```

Do not reuse a populated `pgdata-v2` directory if you want an empty database. The old `./pgdata` directory stays intact. Switching directories is not itself a backup; keep a separate database dump before making operational changes.

```sh
docker compose up -d db rabbitmq
```

On an **empty data directory only**, PostgreSQL automatically applies both `.up.sql` migrations mounted by Compose. It does not run migrations against an already initialized data directory.

Export the values from `.env` into your shell before running the API locally. Run these in separate terminals:

```sh
go run ./cmd/api
go run ./cmd/worker
go run ./cmd/scraper
```

The local API also serves the frontend at port 8080. You can browse an empty database without Reddit, RabbitMQ, or OpenAI configured; Reddit search reports unavailable until its integrations are connected.

For the existing HTTPS deployment, `docker compose up -d --build` runs the services behind Nginx. `frontend/nginx.conf` still targets `fragaggra.chanrithya.com` and expects its Let's Encrypt certificates; use the Go API directly for local development instead of starting that frontend service.

### Alternative: upgrade the existing database without deleting rows

Stop ingestion and back up first. Against a database that already has migration 1, apply migration 2 **once**:

```sh
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -1 -f migrations/000002_add_post_source.up.sql
```

Old posts receive a null subreddit and remain stored, but are excluded from both portals. They are not automatically called bottles, and existing Reddit IDs remain marked processed. Choose a fresh database if you want to ingest those posts anew. Do not apply migration 1 to an existing database. On a new non-Docker database, apply migration 1 and then migration 2, in order, with the same `psql` flags.

### Queue transition and backfill

Old queued jobs do not contain a subreddit. The new worker rejects them rather than guessing a portal. To retain them, drain the old queue with the old worker **before** switching; otherwise the posts must be fetched again. No automatic queue purge or database reset is performed.

The scraper begins with new posts from both sources. To fill recent history, run each backfill explicitly (this queues parser requests and incurs OpenAI usage):

```sh
go run ./cmd/backfill -category bottle
go run ./cmd/backfill -category decant
```

Each run visits up to 1,000 sale posts from the last 14 days, subject to Reddit's listing limits. `REDDIT_FETCH_LIMIT` is the page size and the per-community polling limit, not a combined limit. `POLL_INTERVAL_SECONDS` controls polling cadence.

## API

- `GET /api/v1/health`
- `GET /api/v1/listings?category=bottle` (default) or `category=decant`
  - `q`, `min_price`, `max_price`, `sort=newest|price_asc|price_desc|name_asc`, `page`, `limit` (maximum 100).
  - Returns `{data: [...], meta: {page, limit, total_count}}`. Every offer includes `subreddit` and `category`. Counts apply the same filters as the results. Unpriced spreadsheet offers sort last and are excluded by price bounds.
- `POST /api/v1/search` with `{ "keyword": "oud wood", "category": "decant", "limit": 25 }`
  - Searches only the selected community and queues sale posts for parsing; it does not return parsed listings synchronously.

## Verification

```sh
go test ./...
go vet ./...
TEST_DATABASE_URL='postgresql://postgres:password@localhost:5432/fragrance_database?sslmode=disable' go test -race ./...
```

The PostgreSQL integration test creates and removes its own isolated schema, without clearing existing tables. It checks migration compatibility, portal isolation (including a low-volume partial bottle), numeric price filtering and sorting, pagination counts, concurrent duplicate delivery, raw-post retention, and invalid-job rejection. Without `TEST_DATABASE_URL`, the integration test is skipped. Live Reddit and paid OpenAI requests are not part of the automated tests.

## Layout

- `cmd/api`, `cmd/scraper`, `cmd/worker`, `cmd/backfill`: service entry points.
- `internal/models`, `internal/parser`, `internal/scraper`, `internal/database`, `internal/pubsub`: shared pipeline.
- `migrations`: ordered SQL migrations; `.down.sql` files are destructive rollbacks, not reset scripts.
- `frontend/index.html`: both portals and their shared theme and filters.
