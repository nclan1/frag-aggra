# fragaggra

A quiet listing browser for two Reddit fragrance markets:

- **Full size** — `r/fragranceswap`, including partial bottles.
- **Decants** — `r/decantswap`, for smaller quantities.

The subreddit determines the portal, not the number of milliliters. This is a source-based split, not an item-type classifier: an off-topic post will still appear under its source community. Historical decants in `r/fragranceswap` cannot be reliably distinguished using the old database alone.

## How it works

The Go scraper polls both communities for `[WTS]` posts every five minutes. Jobs carry the source subreddit through RabbitMQ to the existing OpenAI structured-output parser. The worker saves each post and its offers in one PostgreSQL transaction. Reddit search and backfill use the same pipeline. Duplicate deliveries cannot create duplicate offers, and failed writes are not acknowledged as successful.

One database and a shared pool of workers serve both portals; separate databases would duplicate the same schema and parser. Posts retain their subreddit, original title, and body. The API applies the portal filter before search, sorting, counts, and pagination. The plain HTML/CSS/JavaScript frontend supports system, light, and dark themes without a frontend build step.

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

On an **empty data directory only**, PostgreSQL automatically applies all three `.up.sql` migrations mounted by Compose. It does not run migrations against an already initialized data directory.

Export the values from `.env` into your shell before running the API locally. Run these in separate terminals:

```sh
go run ./cmd/api
go run ./cmd/worker
go run ./cmd/scraper
```

The local API also serves the frontend at port 8080. You can browse an empty database without Reddit, RabbitMQ, or OpenAI configured; Reddit search reports unavailable until its integrations are connected.

For the existing HTTPS deployment, `docker compose up -d --build` runs the services behind Nginx. `frontend/nginx.conf` still targets `fragaggra.chanrithya.com` and expects its Let's Encrypt certificates; use the Go API directly for local development instead of starting that frontend service.

### Concurrent parser workers

Run as many instances of `cmd/worker` as needed against the **same PostgreSQL database and RabbitMQ queue**. Each worker holds at most one unacknowledged job and parses one post at a time. With Docker Compose, for example, start three workers:

```sh
docker compose up -d --build --scale worker=3 worker
```

Change `3` to your desired worker count. For host-side development, run `go run ./cmd/worker` in each of that many terminals. Stop all old worker processes before switching to this version: older workers do not participate in the per-post lock. Scaling workers itself requires no migration; apply the feature migrations below before upgrading services.

A PostgreSQL transaction-scoped advisory lock keyed by Reddit post ID covers the existence check, parsing, and save. Duplicate queued jobs wait for the owner, then skip OpenAI if the post was saved; different posts can parse concurrently. Each active claim uses one database connection. The five-minute job timeout covers waiting for the lock, parsing, and saving. Shutdown cancels the current job and releases its claim; unsuccessful jobs are requeued. RabbitMQ also requeues unacknowledged jobs when a worker disconnects.

Delivery remains at-least-once, not exactly-once: a crash or connection loss can require another OpenAI request if the result was not committed. Saved offers remain idempotent. Start with a small worker count and stay within your OpenAI request/token rate limits; more workers increase concurrent API usage. Scaling workers does not multiply scraper instances.

### Alternative: upgrade the existing database without deleting rows

Stop ingestion and back up first. Against a database that already has migration 1, apply migration 2 **once**:

```sh
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -1 -f migrations/000002_add_post_source.up.sql
```

Old posts receive a null subreddit and remain stored, but are excluded from both portals. They are not automatically called bottles, and existing Reddit IDs remain marked processed. Choose a fresh database if you want to ingest those posts anew. Do not apply migration 1 to an existing database. On a new non-Docker database, apply migrations 1, 2, and 3 in order, with the same `psql` flags.

### Seller flair snapshots

Polling, Reddit search, and backfill preserve the seller's `author_flair_text` and extract labeled `Sales`, `Buys`, and `Legacy` counts (for example, `Legacy:101/Buys:2/Sales:37`). Counts are stored once per source post and returned for each of its listings. Legacy is a separate historical transaction count, not extra sales. This uses Reddit metadata, not OpenAI or claims in the post body, and adds no per-seller requests.

For a database that already has migrations 1 and 2, stop ingestion and the API, back up, and apply migration 3 **once**, before starting the updated services:

```sh
psql "$DATABASE_URL" -v ON_ERROR_STOP=1 -1 -f migrations/000003_add_seller_flair.up.sql
```

The UI displays counts beneath each seller as a **flair snapshot**, not a live safety score. Missing or unrecognized counts remain null; a real zero remains zero. Communities using other flair formats show history unavailable. Existing posts and old queued jobs have no snapshot, and requeuing an already-saved post does not refresh its flair. No historical refresh or database migration is run automatically. Confirm current reputation on Reddit before buying.

To fill missing history on existing posts after migration 3, run:

```sh
go run ./cmd/backfill-flair
```

This loads `.env` and requires only PostgreSQL and Reddit credentials, not RabbitMQ or OpenAI. It takes a snapshot of candidate IDs from both communities, fetches metadata in batches of up to 100 with a two-second request cadence, and updates only flair fields on matching existing posts. It never creates posts, changes parsed offers, or overwrites collected history. A seller's identity and community must still match; unavailable/deleted posts are skipped. Counts reflect Reddit at backfill time, not when the old listing was first posted. The summary separates recognized counts, unrecognized/missing counts, and skipped posts. Failures exit nonzero and preserve completed updates; rerunning retries missing history. Posts with no flair remain eligible for a future attempt.

### Queue transition and backfill

Old queued jobs do not contain a subreddit. The new worker rejects them rather than guessing a portal. To retain them, drain the old queue with the old worker **before** switching; otherwise the posts must be fetched again. No automatic queue purge or database reset is performed.

The scraper begins with new posts from both sources. To fill recent history, run each backfill explicitly (this queues parser requests and incurs OpenAI usage):

```sh
go run ./cmd/backfill -category bottle
go run ./cmd/backfill -category decant
```

By default, each run queues up to 1,000 `[WTS]` posts from the last 14 days. Customize either limit independently:

```sh
# Up to 50 sale posts per community, no age cutoff.
go run ./cmd/backfill -category bottle -max-posts 50 -max-age 0
go run ./cmd/backfill -category decant -max-posts 50 -max-age 0

# Up to 200 sale posts from the last 7 days.
go run ./cmd/backfill -category decant -max-posts 200 -max-age 168h
```

- `-max-posts` must be positive and counts successfully queued sale posts, not all inspected Reddit posts or individual fragrance offers. Each command has its own limit.
- `-max-age` accepts Go durations (`24h`, `168h`, `336h`), not `7d`. It defaults to `336h` (14 days); `0` disables the age cutoff. Negative values are rejected.
- Posts are visited newest-first. The run stops at whichever comes first: the post cap, the age cutoff, or the end of Reddit's available listing history. A large cap or no age cutoff cannot bypass Reddit's listing limits.
- Rerunning can queue the same posts again. Database writes remain idempotent, but the post cap is not a guarantee of that many **new** database rows or a cap on parser tokens/cost.
- A successful backfill means jobs were queued, not that the worker has finished parsing. Fetch or publish failures stop the command with a nonzero exit status and report the number queued so far.

`REDDIT_FETCH_LIMIT` is the request page size (1–100) and the per-community polling limit, not the total backfill count. `POLL_INTERVAL_SECONDS` controls continuous polling cadence, not backfill limits. Use `go run ./cmd/backfill -h` to view options without importing anything.

## API

- `GET /api/v1/health`
- `GET /api/v1/listings?category=bottle` (default) or `category=decant`
  - `q`, `min_price`, `max_price`, `sort=newest|price_asc|price_desc|name_asc`, `page`, `limit` (maximum 100).
  - Returns `{data: [...], meta: {page, limit, total_count}}`. Every offer includes `subreddit` and `category`. Counts apply the same filters as the results. Unpriced spreadsheet offers sort last and are excluded by price bounds.
  - Seller snapshots are exposed as `seller_flair` (raw text), `seller_sales`, `seller_buys`, and `seller_legacy` (nullable integers).
- `POST /api/v1/search` with `{ "keyword": "oud wood", "category": "decant", "limit": 25 }`
  - Searches only the selected community and queues sale posts for parsing; it does not return parsed listings synchronously.

## Verification

```sh
go test ./...
go vet ./...
TEST_DATABASE_URL='postgresql://postgres:password@localhost:5432/fragrance_database?sslmode=disable' go test -race ./...
TEST_RABBITMQ_URL='amqp://frag:password@localhost:5672/' go test -race ./internal/pubsub
```

The PostgreSQL integration test creates and removes its own isolated schema, without clearing existing tables. It checks migration compatibility, portal isolation (including a low-volume partial bottle), numeric price filtering and sorting, pagination counts, concurrent duplicate delivery, exclusive per-post claims, independent claims for different posts, claim release after failures, raw-post retention, and invalid-job rejection. Without `TEST_DATABASE_URL`, the integration test is skipped. The RabbitMQ test uses a temporary queue to check one-job prefetch, distribution between consumers, and redelivery after disconnect; it is skipped without `TEST_RABBITMQ_URL`. Live Reddit and paid OpenAI requests are not part of the automated tests.

## Layout

- `cmd/api`, `cmd/scraper`, `cmd/worker`, `cmd/backfill`, `cmd/backfill-flair`: service entry points.
- `internal/models`, `internal/parser`, `internal/scraper`, `internal/database`, `internal/pubsub`: shared pipeline.
- `migrations`: ordered SQL migrations; `.down.sql` files are destructive rollbacks, not reset scripts.
- `frontend/index.html`: both portals and their shared theme and filters.
