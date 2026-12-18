# Study Guide: Production-Grade Payments Microservices in Go

> **Source:** YouTube course `AVy0hy4qSnQ` (~20 h, 24 episodes, two parts), a payments backend built from an empty folder in Go.
> **How this was made:** distilled from the video's auto-generated English subtitles (pulled with `yt-dlp`). Timestamps like `[04:25]` are approximate positions in the video (hh:mm).
> **Reading guide for an agent:** statements are from the course unless tagged **[elaboration]**, which means added explanation not stated in the video. Subtitles are auto-generated, so identifiers may be slightly garbled (e.g. "SQLC", "NATS" appear misspelled in the raw text). Code was typed live in the video and is *not* reproduced here, only the designs and decisions. Episode numbering comes from the narrator's recaps; a few of the later episode numbers in the raw subtitles are inconsistent, so use the timestamps.

---

## 0. How to use this document

1. Read §1–§3 for the mental model (what, why, invariants).
2. Read §4 for the end-to-end flow of one payment.
3. Read §5 (episode-by-episode) as the reference; each episode lists *decisions, mechanisms, tests, gotchas*.
4. Use §6 (patterns catalogue) as a quick lookup for "which pattern solves which failure".
5. Use §7–§9 for glossary, exercises, and how this maps to a learner's own repo (`daypay`).

---

## 1. System overview

**Goal:** a payments backend that moves money between wallets and *never loses a cent, never charges twice, and survives a crash mid-transfer*.

### 1.1 Services (ports as used in the course)

| Service | Port(s) | Owns | Role |
|---|---|---|---|
| **API Gateway** | 8080 | nothing (stateless) | Only public entry. Verifies JWT, rate-limits (Redis), routes: reverse proxy to auth, JSON→gRPC to wallet. |
| **Auth** | 8082 | users DB | Users, passwords (Argon2id), JWT access tokens, rotating refresh tokens. |
| **Wallet** | 8081 HTTP, 9081 gRPC | wallet DB | **The heart.** Double-entry ledger, wallets, deposits, transfers, holds (hold/capture/release), outbox. |
| **Transfer** | 8083 | transfer DB | Orchestrates multi-step transfers as a **saga** with a state machine. Asynchronous API. |
| **Notification** | 8084 | notification DB | Consumes events, sends email (Mailpit in dev), retries, dead-letter queue. |
| **Webhook** (part 2) | — | webhook DB | Outbound signed webhooks to merchants. |

### 1.2 Infrastructure

- **PostgreSQL** (one server locally, *one database per service*; in prod, one DB *and one DB user* per service).
- **Redis**: rate limiting (token bucket via Lua), idempotency fast-path, fraud velocity windows.
- **NATS JetStream**: durable event streams between services.
- **Observability:** OpenTelemetry → Jaeger (traces), Prometheus (metrics), Grafana (dashboards), structured `slog` logs carrying trace IDs.
- **Delivery:** Docker (multi-stage, distroless), GitHub Actions, k6 (load), Kubernetes (kind + Helm).

### 1.3 Stack choices and the deliberate omissions

- Go standard library: `net/http` router (method + wildcard routing), `context`, `log/slog`. **No web framework. No ORM.** *Reason: fewer hidden moving parts; learner sees every piece.*
- gRPC + Protobuf, managed with **Buf** (lint + breaking-change detection).
- Postgres via **pgx** with **SQLC** (write plain SQL → generated type-safe Go; broken queries fail at generate-time).
- Migrations: **golang-migrate** (plain SQL, up/down files).

### 1.4 Repo conventions

- Monorepo, **one Go module**; `cmd/` for mains, `internal/` for code (compiler-enforced privacy), shared code in `internal/platform/...`.
- **Branch per episode** (`EP01`…`EP24`) so learners can `git diff` their code against the reference.
- Each episode ends in a commit.

---

## 2. The five rules (the spine of the whole course)

Every episode traces back to at least one of these:

| # | Rule | Mechanism |
|---|---|---|
| 1 | **Money is an integer** | `int64` minor units + currency code. Never floats. (10¢+20¢ ≠ 40¢ in floating point.) |
| 2 | **Money is never created/destroyed, only moved** | Double-entry: each movement recorded twice; balances *derived* from append-only entries. |
| 3 | **Every request can arrive twice** | Idempotency keys on every money-moving request; idempotent consumers. |
| 4 | **Concurrent requests can't overspend** | `SELECT … FOR UPDATE`, lock rows in a fixed global order. |
| 5 | **A crash can happen between any two lines** | Sagas that resume; transactional outbox; at-least-once + idempotent handling. |

> One-line takeaway from the finale: *"Keep your money in integers, your requests idempotent, and your sagas resumable."*

Per-episode "ideas to keep" (the narrator's one-liners):

- Ep1: *Production grade isn't a feature you add at the end — it's the timeout, the deadline, the health check, decided on day one.*
- Ep9 (gRPC): *A request has one budget (deadline) and every hop spends from it.*
- Ep10 (gateway): *The gateway handles the request; the services handle the money.*
- Ep11 (outbox): *If it isn't in the same transaction, it can be lost.*
- Ep12 (saga): *You can't make a step happen exactly once, but you can make it safe to happen twice.*
- Ep13 (notifications): *Delivery is at-least-once; make handling a message twice harmless.*
- Ep14 (tracing): *Context has to travel with the work across every hop.*

---

## 3. Microservices: the honest tradeoffs (Ep1)

The course is explicit that microservices are oversold. Each benefit has a price:

| You get | You pay |
|---|---|
| Independent deploy/scale | Many more moving parts to run and watch |
| Each service owns its data (no cross-team schema breakage) | **No DB transaction spans services** → need outbox + sagas |
| A notifications crash doesn't take payments down | The network fails in new ways: timeouts, retries, duplicates |
| Clear boundaries | One request leaves logs in 5 places → **tracing is mandatory** |

- **Advice given:** a small team starting a product should start with a well-structured **monolith** and split when needed. This course splits *because that's where the hard, interesting patterns live* (sagas, outboxes, idempotent consumers, distributed tracing).
- **Split by business capability, not technical layer:** auth / wallet / transfers / notifications — *not* "database service" or "validation service".
- Each service owns exactly three things: **its API, its data, the events it publishes.** Others get info via API call or event, **never by reading its tables.**
- Why Go: single static binary; goroutines + `context` (deadlines/cancel when one request fans out to five services); stdlib built for servers; "boring on purpose"; verbose `if err != nil` is a *feature* for money code (every failure path visible).

---

## 4. End-to-end flow: "Alice sends Bob $15"

```
Client
  │  POST /v1/transfers  (Authorization: Bearer <JWT>, Idempotency-Key: <uuid>)
  ▼
API Gateway :8080
  │  verify JWT at the edge · token-bucket rate limit (Redis Lua) · body cap · timeouts
  │  translate JSON → gRPC, forward the *token itself* (not a trusted header)
  ▼
Transfer service :8083
  │  INSERT transfers … ON CONFLICT (user, idempotency_key) DO NOTHING  → retry-safe
  │  respond 202 Accepted + URL to poll
  │  (async) Orchestrator claims row: FOR UPDATE SKIP LOCKED + lease (next_attempt_at)
  │  fraud check (allow / review / deny)                     [part 2]
  │  state: pending
  │  ── gRPC ──► Wallet: HOLD  (debit Alice, credit "holds" system account)   → funds_held
  │  ── gRPC ──► Wallet: CAPTURE (debit holds acct, credit Bob)               → completed
  │      └ if capture refused: compensating → RELEASE hold back to Alice       → reversed
  │  every state change = compare-and-swap on `version`
  │  events written to OUTBOX in the same DB transaction as the state change
  ▼
Outbox relay (per service) ── publishes unpublished rows (SKIP LOCKED) ──► NATS JetStream
  │                             (event ID == NATS Msg-ID → dedup within 10-min window)
  ▼
Notification service: durable pull consumer, explicit acks, max-deliver
  │  INSERT event_id (PK) in same txn that "sends" → redelivery sends nothing
  │  transient failure → exp. backoff + jitter · permanent/poison → dead-letter queue (replayable)
  ▼
Email to Alice ("you sent $15") and Bob ("you received $15")   (Mailpit in dev)
```

**Trace view (opening demo):** one payment = one Jaeger trace, 66 spans across 6 services, including every DB query, *and including work after the HTTP response returned* (the outbox → NATS → notification hop) because trace context is stored in the outbox row and carried in NATS headers.

**Failure demo (opening):** a $100 transfer with insufficient funds → wallet refuses the hold → transfer fails cleanly → email says "nothing left your wallet".

---

## 5. Episode-by-episode reference

### Part 1 — Build it

#### Ep1 · Setup & architecture `[00:00–00:36]`
- Architecture, five rules, stack, 24-episode roadmap, microservices tradeoffs (§3).
- Monorepo, single Go module; Postgres/Redis/NATS JetStream in Docker Compose.
- Wallet skeleton: structured logs, router, server with **header timeout** and **graceful shutdown on Ctrl-C and SIGTERM within 10 s**; health check.
- Tip from the author: type the code yourself; when yours breaks and theirs doesn't, `git diff` against the episode branch.

#### Ep2 · The ledger (double-entry in Postgres) `[00:36–01:16]` ← *video link time `t=2968s` ≈ 49:28 lands here*
**Theory.** Double-entry is 500+ years old. Every movement is recorded twice (where it leaves, where it arrives). **Invariant: in every transaction, Σdebits = Σcredits** (a "trial balance"). Money entering from outside comes from a *system account* (e.g. `settlement`/bank), so even deposits are fully accounted. Supports >2-leg movements (fees = 3 legs; FX = 4). A plain `transfers(from,to,amount)` table can't model these.

**Money representation.** `BIGINT` minor units (cents) → Go `int64`. Always stored with a currency code; never add across currencies. Not all currencies have 2 decimals (JPY 0, KWD 3). Integers force explicit rounding decisions (e.g. $10 ÷ 3 → 333 + 1 leftover cent that *code must assign*). Postgres `numeric` is exact too but Go has no decimal type; integers stay simple/fast end-to-end.

**Database per service.** Init scripts in `/docker-entrypoint-initdb.d` (mounted read-only, e.g. `deploy/postgres/`) create `wallet`, `auth`, `transfer` DBs (notification gets its own later). Files run alphabetically (numeric prefix). Gotcha: **init scripts only run when the data dir is empty** → must remove the volume (`docker compose down -v`) to re-run. `up --wait` blocks until containers are healthy. In prod: one DB *user* per service with permissions on its own DB only.

**Migrations.** golang-migrate, `-ext sql -dir db/wallet/migrations -seq`, each with `up`/`down`. Wrapped in `BEGIN/COMMIT` because **Postgres has transactional DDL** (no half-migrated DB). Migrations are an **explicit step**, not run on app startup (avoids N replicas racing, and slow migrations blocking start). `-tags postgres` compiles only the Postgres driver. Sequential numbers vs timestamps: sequential collisions are a *useful* forcing function on small teams. Pin tool versions in CI.

**Schema (wallet DB):**
- `entry_direction` enum (`debit`,`credit`) — easy to add values, painful to remove; fine for a fixed pair.
- `accounts`: `id uuid default gen_random_uuid()`, `owner_id` (nullable — system accounts have no owner; **no FK** because users live in another DB), `name` non-empty, `currency` CHECK `^[A-Z]{3}$`, `normal_side`, `created_at timestamptz`. **`UNIQUE(id, currency)`** exists *so entries can FK on the pair*. Index on `owner_id`.
- `transactions` (the journal): `id`, `description`, `created_at`. Tiny on purpose; money lives in entries. (Name has nothing to do with DB transactions; some teams say "journal entries".)
- `entries`: `id bigint GENERATED ALWAYS AS IDENTITY`, `transaction_id` FK, `account_id`, `direction`, `amount bigint CHECK (amount > 0)`, `currency`, and **composite FK `(account_id, currency) → accounts(id, currency)`** so a EUR entry can't hit a USD wallet. Positive amount + direction (not signed amounts) → exactly one way to record each line; a negative amount is always a bug.
- **Indexes on FK columns** (Postgres does *not* auto-index FKs): by `transaction_id` and by `account_id`.
- Default to `NOT NULL`; allow null only where null means something.
- Currency regex only checks *shape*; a `currencies` table + FK is the stricter later upgrade.

**The rules live in the database** (app code has bugs; someone will run a manual prod fix — DB is the last line of defence):
1. **Balanced-transaction check = deferred constraint trigger** (`CONSTRAINT TRIGGER … DEFERRABLE INITIALLY DEFERRED`, PL/pgSQL). A CHECK can't do it (sees one row) and entries are inserted one at a time, so it must run **at commit**. Fires on `transactions` insert (catches empty journal rows) and on each `entries` insert (catches late additions). Checks: ≥1 entry; per-currency `SUM(debit) − SUM(credit) = 0` (grouped by currency; `SUM(bigint)` → numeric so no overflow). Raises SQLSTATE `check_violation` so Go can map it to a clean error. Cost: checked once per inserted row (fine for 2–4 legs; handle bulk loads differently). `SET CONSTRAINTS ALL IMMEDIATE` runs it early (tests).
2. **Append-only:** `BEFORE UPDATE OR DELETE` triggers on both tables raise an error that says *"post a reversing transaction"*. Real ledgers fix mistakes by adding a cancelling entry. Caveat: row triggers don't fire on `TRUNCATE`; admins can drop triggers → in prod also lock down privileges (Ep17).
3. **Derived balance:** a **view `account_balances`** = per account, normal-side entries positive / other side negative; `LEFT JOIN` + `COALESCE` so empty accounts show 0; cast back to `bigint`. **No stored balance column.**

**Tested live:** try to insert unbalanced / cross-currency / negative / UPDATE / DELETE → all rejected by Postgres.

#### Ep3 · SQLC, pgx, store, first integration tests `[01:16–02:03]`
- SQLC: SQL in `db/<svc>/queries/*.sql` → type-safe Go, checked against the migrations' schema (broken query fails at generate time).
- Shared `internal/platform` Postgres pool: sized, connections recycled **with jitter**, pinged at startup, **readiness endpoint** reports the truth to the load balancer.
- `store`: thin repository over generated queries; hides the DB handle; maps `sql.ErrNoRows` → domain error.
- A `WithTx`/`InTx` helper: commit on success, rollback on error **or panic** → a transaction and its entries post atomically.
- Integration tests hit real Postgres, **skip cleanly if none**, and prove the DB rejects unbalanced transactions.
- Shutdown order: **drain HTTP first, close the pool last.**

#### Ep4 · Config, logging, errors, middleware `[02:03–02:53]`
- `config` package: typed env values, defaults for everything except secrets, **reports all problems at once** before start.
- `slog`: text for humans / JSON for machines, level from config, service name + version on every line.
- **Request IDs**: accept from caller or generate, store in `context`, auto-added to every log line via a handler wrapper; propagate across services.
- Middleware chain: access log via a **status recorder**, **panic recovery → clean 500**.
- Errors have **kinds** (pair of kind+message); **one place** maps kinds → HTTP status and a uniform JSON body incl. request ID.
- Strict `decodeJSON`: size limit, **reject unknown fields**, actionable messages.

#### Ep5 · Wallet API `[02:53–03:39]`
- Five REST endpoints under `/v1` (create wallet, get, balance, deposit, list entries) using stdlib method+wildcard routing.
- **Service layer owns validation & business rules**, reports *every* invalid field at once, and knows nothing about HTTP.
- Deposit = balanced txn: debit a per-currency **settlement ("set-t-element"/bank) system account**, credit the wallet. System accounts are seeded by migration, so *what we hold == what we owe*.
- Money is integer minor units + currency in Go and JSON, with a **sanity cap**.
- **Keyset pagination** with opaque cursors, backed by an index matching the query order (not OFFSET).
- Handler tests: table-driven, through the full stack to real Postgres; assert rejected requests **never move money**.
- Creating a wallet needs no idempotency key: a `(owner, currency)` unique constraint turns a retry into a conflict.

#### Ep6 · Transfers & concurrency `[03:39–04:25]`
- `POST /v1/transfers`: one balanced txn, two entries (debit sender, credit receiver); settlement account doesn't move.
- New error kind **rule error → HTTP 422** with code `insufficient_funds`.
- **Demonstrated the double-spend race:** naive *check-then-act overdraws even inside a transaction*.
- **Fix:** `SELECT … FOR UPDATE` on both account rows.
- **Deadlock reproduced:** A→B and B→A each lock their own sender first, then wait on the other (Postgres error `40P01` after `deadlock_timeout` 1 s). **Fix: always lock the lower ID first** — sort the two UUIDs (`bytes.Compare`; swap if `from > to`). Works for cycles of any length. The ordering lives in **one place** next to the lock; *every* code path touching accounts (withdrawals, fees, refunds) must follow it. Lock order is independent of money direction.
- Tested isolation levels empirically: **Repeatable Read overdrew, Serializable aborted, Read Committed + row locks is correct** (and made explicit in code).
- **Retries** for serialization failures/deadlocks: whole transaction bounded, **full-jitter backoff**.
- Lock waits have no default timeout → propagate `context` deadline so waits are bounded.
- Proof: 4 wallets × $100, 200 concurrent random transfers → total still $400, no negative wallet, under `-race`, plus a live burst.

#### Ep7 · Idempotency keys `[04:25–05:13]`
**Problem:** client sends transfer, response is lost, client retries → Bob paid twice. **Solution:** `Idempotency-Key` header (client generates one UUID per *operation*, reuses it on every retry).
- Required on deposits & transfers; **not** on reads or wallet creation. Scoped **per caller**; remembered **24 h**.
- Behavior matrix:
  | Situation | Response |
  |---|---|
  | New key | run request, store status+body |
  | Same key, same request, finished | replay stored response byte-for-byte + `Idempotent-Replayed: true` |
  | Same key, **different** request | **422 `idempotency_key_reused`** (client bug; don't hide it) |
  | Same key, first still running | **409 `request_in_progress`** (client should back off) |
  | Request failed (e.g. validation) | store nothing, **release key**, client can fix and retry same key |
  | Missing key | 400 |
- **Critical design decision:** mark the key *completed inside the same DB transaction that moves the money* (together with the response). Otherwise: money commits → crash → key still "in progress" → retry runs again → **double charge**. One commit makes "key completed ⇔ money moved".
- Implementation shape: **not middleware** (middleware sees the response only after the txn committed). Instead a helper (e.g. `WithIdempotency(ctx, key, fn)`) owns the transaction, passes it to the work, completes the key, commits; the wallet joins via a small **tx-bound store**. Service code is unchanged.
- Table: scope(caller), key, request fingerprint, status, response, expiry. **Abandoned claims expire** and can be safely taken over.
- **Redis in front as a fast path; falls back to Postgres if Redis is down** (keep taking payments).
- Proof: 20 identical concurrent requests → exactly one transfer, under `-race` and live.

#### Ep8 · Auth service `[05:13–06:07]`
- Own service (:8082) and DB; reuses `platform` layer.
- Passwords: **Argon2id**, stored as **PHC strings**, **constant-time compare**; login never reveals whether an email exists.
- Access tokens: **JWT signed with Ed25519, 15-minute lifetime**; keys kept out of git; **the verifier (not the token) decides the algorithm** (defends alg-confusion).
- Refresh tokens: random, **stored only as hashes**, **single-use (rotation)**; **replaying an old one revokes the whole "family"**; logout does the same.
- Shared `authn` middleware: verify with the public key, put user ID in context.
- Proven: forged tokens refused; rotation & reuse tested on Postgres under `-race`; a **stolen refresh token detected live**.

#### Ep9 · gRPC between services `[06:07–06:59]`
- Contracts in Protobuf, **Buf** for lint, codegen (local plugins), and breaking-change detection.
- Wallet now has **two doors on the same service layer**: HTTP :8081 and gRPC :9081, both with graceful shutdown.
- One function maps domain errors → **gRPC status codes with field violations and machine-readable reasons** clients can branch on.
- **Interceptors**: request ID that crosses services, logging, panic recovery, access-token check.
- Client: **deadline on every call; retry only where a retry cannot move money twice.** Deadlines **propagate** hop to hop ("one budget, every hop spends from it"); a canceled deadline cancels the DB query (shown live).
- Tested with `bufconn` against a real server/client.
- Typed `getters` on proto messages return zero values on nil rather than panicking.

#### Ep10 · API Gateway `[06:59–07:53]`
- Wallets now belong to a user; caller identity from the token; **someone else's wallet = 404**, enforced *once* in the service layer.
- Gateway :8080: **reverse proxy to auth** (honest forwarding headers), **JSON→gRPC to wallet** with one place mapping errors back.
- **Public JSON shapes are a separate contract** from the internal proto (don't expose proto's camelCase/string-amount JSON mapping; don't leak internal models). Converters between the two.
- **Token verified at the edge *and again inside*** — the gateway forwards the **token itself**, never a trusted identity header. Handlers do **no validation** — the wallet is the single source of truth (invalid UUID → `invalid_argument` → 422 with field map).
- **Rate limiting: token bucket in Redis via one Lua script** (atomic across all gateway replicas), per user and per IP, **fails open** if Redis is down.
- CORS preflight from an allow-list, **body size caps, timeouts on every hop**.
- Tested on real Redis + live demo.

#### Ep11 · Events: NATS JetStream + transactional outbox `[07:53–08:43]`
- **Dual-write problem:** "commit, then publish" loses the event if the process dies between them (demonstrated). No ordering of two writes fixes it.
- **Outbox table in the same DB transaction as the money.** Columns: `id bigint identity` (publish order), `event_id` UNIQUE (becomes NATS Msg-ID), `subject`, `payload` **as `json` not `jsonb`** (keep exact bytes published), `created_at`, `published_at` (null until sent). **Partial index** on `published_at IS NULL` stays tiny forever.
- **Relay** wakes via Postgres **`LISTEN/NOTIFY`** (trigger on insert; delivered only on commit, once per txn; caveat: can bottleneck at very high write rates → poll instead) and publishes with **`FOR UPDATE SKIP LOCKED`**; sets `published_at`. **At-least-once publish + JetStream dedup (10-min duplicate window, Msg-ID = event ID) = stored once.** Crash after publish before commit → republish → stream still holds N, not 2N (tested).
- **Event envelope** (all services): `id` (UUIDv7, time-sortable; also consumer dedup key), `type` **versioned** (e.g. `wallet.created.v1`), `aggregate_id` (consumers needing per-aggregate order key on it), `occurred_at` (UTC), `data` (`json.RawMessage` so consumers decode envelope first, data after).
- **JSON, not Protobuf, for events** (wider audience: other teams, Python scripts, debugging in `psql`). Replace `buf breaking` with two rules: *only add fields within a version; a breaking change = new type version published alongside the old until nobody reads it.*
- Events are **facts in past tense**, carrying what consumers need.
- Stream created/updated at startup (via the `nats.go` jetstream pkg). Durable consumer resumes where it left off; NATS down for a while loses nothing.
- Dev note: tests write to the dev outbox; testcontainers (Ep15) later isolates this.

#### Ep12 · Transfer service: sagas `[08:43–09:41]`
**Why a separate service:** a transfer is now a *process* (accept → hold → risk → pay → notify), steps can fail independently or take time (even manual review), and someone must own "where is my transfer?". The wallet owns the money; transfer owns the process. Port :8083, own DB.

**Why not 2PC:** prepared participants hold locks waiting on the slowest; coordinator death = in-doubt participants; all must speak the protocol (NATS/HTTP/banks don't); all must be up at once. **Saga (1987):** a sequence of local transactions each committed independently, with compensations.

**Wallet side — holds.** `holds` table; a hold is a **real ledger txn** from the wallet to a per-currency **`holds` system account** ("money we owe someone before we know whom"). Operations: **hold, capture, release**, each idempotent.
- `hold`: take the same lock as a transfer; if hold ID exists → verify same request, return as-is (retry); else check balance under lock, post txn (debit wallet / credit holds acct), insert hold.
- `capture`: lock hold; if already captured same way → return; if *released* → **error** (capturing a released hold would create money). Posts holds-acct → receiver; checks receiver currency & not frozen; writes the "transfer completed" event to the outbox in the same txn.
- `release`: returns money to origin and **never checks anything — giving money back must always work, even into a frozen wallet** (the compensation rule).
- New **`frozen`** column: frozen wallets can't send or receive (used to force mid-saga failure; used again by fraud/review).
- Domain rule errors map to gRPC `FAILED_PRECONDITION` with a **reason**: that's how the transfer service tells *"no"* from *"not now"*.

**Transfer DB.**
- `transfers`: id (**== hold ID**), user, idempotency key `UNIQUE(user, key)`, from/to wallets (must differ), positive amount, currency, `state` as **text + CHECK constraint** (not enum — the list will change; enums can't remove/rename values), failure reason (CHECK ties it to failing states), `attempts`, `next_attempt_at`, **`version`** (optimistic concurrency), timestamps. Partial index on unfinished rows by due time.
- `transfer_steps`: one row per attempt of each step with outcome/detail (answers "what happened to my transfer?").
- Queries:
  - `create_transfer … ON CONFLICT (user,key) DO NOTHING` returning no row ⇒ it's a retry.
  - **`claim_transfers`**: inner SELECT of due, unfinished rows oldest-first with `FOR UPDATE SKIP LOCKED`; the UPDATE pushes `next_attempt_at` forward = a **lease**; dead worker ⇒ lease expires ⇒ reclaimed. Bumps `version`.
  - **`advance_transfer`**: change state & reset attempts **only `WHERE state = $old AND version = $v`** → **compare-and-swap in SQL**; no row returned ⇒ someone else wrote.
  - `retry_transfer` (reschedule with same version check), `insert_step`.

**State machine** (single `map[State][]State`; the CHECK constraint mirrors it; no other code decides what's allowed; table-tested including *forbidden* moves):
```
pending ─hold ok──► funds_held ─capture ok──► completed (final)
   │                     │
   └─hold refused──► failed (final)      └─capture refused──► compensating ─release──► reversed (final)
Transient error (timeout, service down) is NOT a transition: same step reruns later with backoff.
```
(Part 2 adds `in_review` for fraud.)

**API is asynchronous:** `202 Accepted` + URL to poll. Orchestrator drives the machine; every state change publishes events via the transfer outbox on a `transfer` stream.

**Proven:** frozen wallet mid-saga → clean reversal; **crash after the wallet places the hold but before the transfer service records it → restart → saga resumes → Alice charged exactly once** (hold ID == transfer ID makes the repeat a no-op).

#### Ep13 · Notification service `[09:41–10:30]` (narrator labels this ep "15" in one place)
- Port :8084, own DB, purely reactive: **a transfer never waits for an email.**
- Reads two streams via **durable pull consumers** with **explicit acks, `AckWait`, `MaxDeliver`**.
- **Idempotent consumer:** the event ID is a **primary key inserted in the same txn that sends**; redelivered event ⇒ PK conflict ⇒ sends nothing.
- Transient failures → **exponential backoff + jitter**; permanent failures don't retry; undeliverable → **dead-letter** record with reason, inspectable & **replayable**.
- Proven: Mailpit down; crash before ack; poison message; tests on real NATS + Postgres.

#### Ep14 · Observability `[10:30–11:22]`
- **OpenTelemetry** set up with one call per service: parent-based sampling, **W3C trace-context**, flush on shutdown, no-op if no endpoint configured.
- Spans: HTTP servers, the proxy, gRPC both sides, **every SQLC query named**.
- **Async hops:** trace context stored **in the outbox row** next to the work and **carried in NATS headers** → one transfer = one trace even across the queue.
- Logs carry trace ID (jump log ↔ trace). Metrics labeled by **route pattern, never raw path** (cardinality). Business metrics: finished transfers, saga retries, **outbox lag**, dead letters, **ledger discrepancies**.
- Jaeger/Prometheus/Grafana **provisioned from files in the repo**. Debug story: P99 spike on dashboard → search slow `balance` traces in Jaeger → one 300 ms query with its SQL visible.
- Service dependency graph in Jaeger is *derived from traces* — never out of date.

### Part 2 — Make it production-ready

#### Ep15 · Testing like a pro `[11:22–12:12]`
- Pyramid: unit (ms) → integration on real infra → system/load. **Prefer real DBs over mocks.**
- **testcontainers**: `TestMain` starts Postgres 17 (migrated), NATS, Redis once per package; removes them after. Three make targets: fast unit, full real-infra, race (for CI).
- **A table test found a real validation gap** (over-limit amounts now rejected at once with 422 rather than failing later in the saga).
- Every wallet test ends with a **whole-ledger invariant check** (balanced, no overdraft, holds sum correctly) while hundreds race.
- **Race detector caught a data race in a cache**; **fuzzer found accepted inputs nobody intended**.
- **k6** with an *open* arrival model + thresholds, watched live in Grafana.

#### Ep16 · Shipping: Docker, CI, health `[12:12–12:59]`
- `health` package: **liveness never checks dependencies**; **readiness checks only hard dependencies** and **drains before shutdown** (so rolling deploys don't drop requests on SIGTERM).
- Migrations compiled into each binary behind a `-migrate` flag; a `-health` flag because images have no `curl`.
- One **multi-stage Dockerfile for all services**, cache mounts, static stripped binaries stamped with version; **distroless, non-root, read-only**, nothing exploitable, no secrets.
- **GitHub Actions**: pinned action versions, least privilege; lint → test(race) → build images → short load test → full compose demo (migrations first, health-gated).

#### Ep17 · Outbound webhooks `[12:59–13:52]`
- Webhook service + DB; merchants register endpoints via the gateway; **secret shown exactly once**.
- **SSRF defense:** HTTPS-only in prod; internal addresses refused — **checked at dial time after DNS resolution**, every connection (defeats DNS rebinding).
- **Signature:** HMAC-SHA256 over `id + timestamp + body` (standard-webhooks style); receiver verifies **in constant time**, **rejects old timestamps**, processes each event once.
- Fan-out consumer (idempotent) → worker claims with `SKIP LOCKED` + lease; **retries ~a day with jitter**; **delivery log** merchants can read; one-call **replay**. The course also builds the *receiver*.

#### Ep18 · Multi-currency & FX `[13:52–14:44]`
- Exponent per currency (ISO 4217). **Rates as integers** parsed from strings; products in **`math/big`** (no overflow).
- **Rounding rule: what we pay out rounds down, what we charge rounds up**; tested.
- **Quotes stored server-side**, locked **30 s using the DB's clock**, **single-use even under 10 racing requests**.
- A conversion = **4 entries** (+2 for fee) so *each currency balances independently* (the ledger's own trigger refuses anything else). FX position accounts per currency; fees are revenue; **trial balance nets to zero per currency**.
- Rates behind an interface: stub in dev, cached market feed in prod.

#### Ep19 · Fraud & risk `[14:44–15:38]`
- Every transfer gets **allow / review / deny** (strongest wins) *before money moves*.
- **Velocity limits:** Redis **sliding window in a sorted set, updated by one Lua script** (so two transfers can't both read a stale count). **If Redis is down → route to review** (fail toward safety here, unlike the rate limiter).
- Small **rules engine**: signals gathered first, rules as values, thresholds from config, **all reasons kept**.
- New saga state **`in_review`**: money is **held** while a human decides; a **deadline defaults to "no"** if nobody acts. Every decision recorded (engine + reviewers, reasons, notes).

#### Ep20 · Scheduled jobs, reconciliation, reporting `[15:38–16:28]`
- Jobs run on every replica but **one run per slot**: computed schedule, deadline at next slot, history in `job_runs`.
- **Leader election with a Postgres advisory lock held on a dedicated connection (never from the pool);** immediate takeover when the leader's session ends.
- **Nightly reconciliation** verifies *every* ledger invariant in a single snapshot and **names the exact offending transaction**; error log per discrepancy; **a gauge read from the DB so all replicas agree**; Grafana panel turns red. (Caught a tampered deposit.)
- Statements as **streamed CSV** (paged), money formatted per currency, **defends against spreadsheet formula injection**; trial-balance report for finance must match.

#### Ep21 · Security hardening `[16:28–17:23]`
- **mTLS between services** with a dev CA in Go (key never written to disk), a name per service, **deny-by-default allow-lists**.
- **DB roles:** *owner* runs migrations; *app* role touches only its own data; **the ledger role can only INSERT/SELECT** (can't switch triggers off).
- Reviewer endpoints require a **role claim in the token that only an admin can grant**.
- **Audit log** (who/what/when/from where), insert-only. Secrets as **files** (never in images), rotatable keys, security headers, errors that don't leak network details. Supply chain: **`govulncheck` in CI daily**.

#### Ep22 · Performance `[17:23–18:12]`
- Load test that tells the truth: the real money path, **two years of history**, include saga latency not just the 202.
- **`pprof`** on live services behind mTLS (ops tools only). `b.Loop()` benchmarks, a buffer pool, `benchstat` to separate gain from noise.
- **`pg_stat_statements` → `EXPLAIN` → index.** Worked example: `ORDER BY id LIMIT 500` planner assumed even distribution but the month needed sat at the end → 103 ms. Fix: **covering index** `(account_id, created_at, id) INCLUDE (direction, amount)` — *equality first, then range, then order*; **`CREATE INDEX CONCURRENTLY`** (no `BEGIN`; if it fails halfway it leaves an invalid index and golang-migrate marks the version *dirty* → drop index, force version, rerun). Partial indexes for "only unpublished" tables. Keyset pagination in index order.
- Pool metrics (connection waits visible), **bulkheads** so reports can't starve payments. Report what moved *and what didn't*.

#### Ep23 · Kubernetes `[18:12–18:58]`
- **kind** cluster locally; secrets from files not in Git; Postgres/Redis/NATS inside it. **One Helm chart for six services** (template + loop). **Migrations before each new version.**
- Probes from Ep16 do real work; hardened pods; **PodDisruptionBudget**.
- Go-side readiness for k8s: **consumers wait for their streams**; **gRPC connections re-resolve/age out so new pods receive traffic**.
- **Rolling update under load with zero failed transfers**; a **bad deploy stalled safely and was rolled back**; deleted pod recovered; **HPA** scaled wallet on load; **NetworkPolicy** so only our services reach data stores.

#### Ep24 · Chaos & finale `[18:58–19:47]`
- Chaos engineering: **steady state → written hypothesis → real faults → small blast radius → a way to stop**. Rationale: *a defense you've never seen work is a hope, not a defense.*
- **"No money lost" defined as six checkable promises:**
  1. every request created exactly one transfer;
  2. no transfer stuck (all sagas ended: completed / failed / reversed);
  3. ledger agrees with every saga (completed ⇒ hold captured to receiver; reversed ⇒ returned to sender; failed ⇒ never held);
  4. every wallet balance == deposits − sent + received, **to the cent**;
  5. every event delivered (both outboxes empty, all consumers caught up);
  6. Ep20's reconciliation finds nothing.
- Harness in Go: a **careful client**, steady transfer stream (~20/s), scoreboard; faults via `docker kill` (crashes) and a **toxic proxy** (network).
- Experiments: kill wallet and transfer **mid-transfer** → sagas resume; **NATS down 30 s** → outbox held every event; **answers lost to timeouts** (504 around a transfer that *did* work) → retries replayed, never duplicated; **game day** with all faults. **Result: not a cent lost, made up, or moved twice.**
- "What a real company does next": managed Postgres w/ failover + PITR, clustered NATS across zones, a real PSP reconciled daily like Ep20 (card numbers never touch you → PCI scope), KYC/AML, data residency, multi-region, event sourcing question ("where does the ledger live?"), SLOs/alerts/runbooks/blameless postmortems.
- Suggested extensions: refunds, scheduled payouts, monthly statements; add faults to the game day; swap Kafka for NATS or Temporal for the hand-rolled saga; read *Designing Data-Intensive Applications*, *Release It!*, Google's *SRE* book.

---

## 6. Pattern catalogue (failure → mechanism)

| Failure / risk | Pattern | Where |
|---|---|---|
| Floating-point rounding loses cents | int64 minor units + currency | Ep2/5 |
| Money appears/vanishes | Double-entry + deferred balance trigger | Ep2 |
| History rewritten | Append-only triggers; reversing entries | Ep2 |
| Stale/mutable balances | Derived-balance view | Ep2 |
| Bad data via buggy app / manual fix | Constraints in the DB | Ep2 |
| Double-spend race | `SELECT FOR UPDATE` | Ep6 |
| Deadlock | Global lock order (lower ID first) | Ep6 |
| Serialization/deadlock aborts | Bounded retry with full jitter | Ep6 |
| Duplicate request | Idempotency key completed in the money txn | Ep7 |
| Redis outage | Fail open (rate limit), fall back to Postgres (idempotency), fail to review (fraud) | Ep7/10/19 |
| Token theft | Short JWT + rotating single-use refresh, family revoke | Ep8 |
| Slow/hung downstream | Deadline propagation; retry only idempotent calls | Ep9 |
| Duplicate work across replicas | `FOR UPDATE SKIP LOCKED` + lease | Ep11/12/17 |
| Lost event | Transactional outbox | Ep11 |
| Duplicate event | NATS Msg-ID dedup + idempotent consumer (event ID PK) | Ep11/13 |
| Multi-service atomicity | Saga + compensation (hold/capture/release) | Ep12 |
| Concurrent writers on a row | Optimistic version / CAS in SQL | Ep12 |
| Crash mid-step | Leases + idempotent steps (hold ID == transfer ID) | Ep12 |
| Poison messages | Dead-letter queue + replay | Ep13 |
| "Where did the request go?" | Trace context across HTTP/gRPC/outbox/NATS | Ep14 |
| SSRF in webhooks | Check IP at dial time post-DNS | Ep17 |
| Forged callbacks | HMAC + timestamp, constant-time verify | Ep17 |
| Rate drift / rounding in FX | Integer rates, `math/big`, quote locking | Ep18 |
| Silent ledger corruption | Nightly reconciliation w/ leader election | Ep20 |
| Service-to-service spoofing | mTLS + allow-lists | Ep21 |
| Tampering with the ledger by an app bug | Least-privilege DB roles (INSERT/SELECT only) | Ep21 |
| Slow queries | `pg_stat_statements`→`EXPLAIN`→covering/partial index, `CONCURRENTLY` | Ep22 |
| Dropped requests on deploy | Readiness drain + rolling update + PDB | Ep16/23 |
| Untested resilience | Chaos harness with six checkable promises | Ep24 |

---

## 7. Glossary

- **Debit/credit:** the two sides of an entry; *normal side* determines whether a side increases the balance. Wallets are credit-normal (liability to the platform).
- **Journal / transaction:** a row grouping ≥2 entries that must balance. (Not a DB transaction.)
- **System account:** an account with no owner (settlement/bank, holds, fees, FX position).
- **Hold / capture / release:** reserve funds / pay them out / give them back.
- **Saga:** sequence of local transactions with compensations. **Orchestrated** here (a central driver), not choreographed.
- **Compensation:** an undo step (release hold) — must always succeed.
- **Outbox:** table written in the business transaction; a relay publishes from it.
- **Dual-write problem:** two systems updated non-atomically.
- **At-least-once:** may deliver twice → handlers must be idempotent.
- **Lease:** a time-limited claim implemented by pushing `next_attempt_at` forward.
- **CAS:** compare-and-swap (`UPDATE … WHERE version = $v`).
- **Keyset pagination:** page by `(created_at, id) > cursor` rather than `OFFSET`.
- **SKIP LOCKED:** lets many workers pull disjoint rows from one queue table.
- **Trial balance:** per-currency net of all accounts must be zero.
- **Blast radius:** how much a chaos experiment can damage.
- **Distroless:** minimal runtime image with no shell/package manager.

---

## 8. Exercises (suggested, in course order)

1. Write the ledger migration; then try 6 ways to corrupt it (unbalanced, empty txn, negative amount, wrong-currency entry, UPDATE, DELETE) and confirm each is rejected.
2. Implement transfers *naively*, write the 200-concurrent-transfer test, watch it overdraw; add `FOR UPDATE`; watch the deadlock; add lock ordering.
3. Implement idempotency the wrong way (mark complete after commit), write a kill-between-commit-and-complete test, then fix it.
4. Implement "commit then publish", kill the process between, observe the lost event; build the outbox + relay.
5. Build the saga state machine as a map + CHECK constraint; write a table test for *forbidden* transitions.
6. Kill the transfer service after the hold and before recording it; prove exactly-once charge.
7. Add a new saga state and verify every layer (map, CHECK, orchestrator, tests) forces you to update it.
8. Write the six "no money lost" checks as a Go/SQL program and run them after random fault injection.
9. Extension: refunds as a new saga; scheduled payouts; monthly statements.

---

## 9. Mapping to the learner's `daypay` repo (Ep1–Ep3 stage)

Observed state when this guide was written (git log): `inital commit` → `Wallet migrations added with sql runner` → `sqlc migrations added`; uncommitted edits to `docker-compose.yaml`, `internal/platform/postgres.go`, `internal/wallet/ledger.go`, `justfile`. This corresponds to roughly **Ep1–Ep3**.

Suggested checklist against the course's design **[elaboration — not from the video]**:
- [ ] Wallet migration includes: enum, `accounts` with `UNIQUE(id,currency)`, `entries` composite FK, positive-amount CHECK, FK indexes.
- [ ] Deferred balance **constraint trigger** present on both tables.
- [ ] **Append-only** `BEFORE UPDATE/DELETE` triggers present.
- [ ] `account_balances` **view** (no stored balance).
- [ ] Each service has its own database via init script.
- [ ] `internal/platform/postgres.go`: pool sizing/recycle jitter, startup ping, readiness hook, tx helper that rolls back on error *and panic*.
- [ ] `ledger.go` posts an entire transaction + entries atomically; no float money.
- [ ] Next up in the course: config (Ep4) → wallet REST API with service-layer validation (Ep5) → transfers + locking (Ep6) → idempotency (Ep7).

---

## 10. Provenance and limits

- Built from auto-generated subtitles of a ~20 h video. **Episodes 2, 6, 7, 11, 12 were read in the most detail** (design passages); the remaining episodes are summarized primarily from the narrator's own end-of-episode recaps plus keyword-guided reading. Where a recap and a design passage disagreed in numbering, timestamps were used.
- Exact code, file names and line-level details were not captured; consult the course's repo branches `EP01`…`EP24` for those.
- Items tagged **[elaboration]** are explanatory additions, not claims by the course.
