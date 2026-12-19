# SmartDesk Backend

Go + PostgreSQL REST API for the SmartDesk mobile app (CRM ticketing helpdesk):
customers report issues, a Multinomial Naive Bayes model predicts the priority,
SLA deadlines and technician routing follow, and supervisors handle escalations
and low-confidence predictions. 

## Run

```powershell
Copy-Item .env.example .env        # then edit: POSTGRES_PASSWORD, JWT_SECRET (>=32 chars), DATABASE_URL
docker compose up -d postgres      # or point DATABASE_URL at any PostgreSQL 14+
# load .env into your shell, then:
go run ./cmd/api
```

Migrations run automatically on start. For local development set
`SEED_DEMO_DATA=true` and `SEED_DEMO_PASSWORD=<8+ chars>` to create the demo
accounts (all share that password): `ahmad.fauzi@smartdesk.test` (customer),
`budi.santoso@smartdesk.test` and `maya.sari@smartdesk.test` (technicians),
`hendra.pratama@smartdesk.test` (supervisor). Never enable it in production.

## API (`/v1`, JSON, `Authorization: Bearer <access_token>`)

| Method & path | Who | Notes |
|---|---|---|
| `POST /auth/register` | public | creates a **customer** only |
| `POST /auth/login`, `/auth/refresh`, `/auth/logout` | public | refresh tokens rotate; reuse revokes the session |
| `GET /me`, `POST /devices/push-token` | any | |
| `POST /tickets` | customer | requires `Idempotency-Key` header; classifies, sets SLA, routes, notifies |
| `GET /tickets` | role-scoped | `status`, `priority`, `limit`, `offset`; supervisor also `needs_review`, `unassigned` |
| `GET /tickets/{id}` | participants | prediction, SLA (with `remaining_seconds`), comments, attachments, timeline |
| `PATCH /tickets/{id}/status` | by transition | body needs `expected_version` (409 on conflict); technician note required to resolve/escalate |
| `POST /tickets/{id}/escalate` | technician, supervisor | body: `reason`, `expected_version` |
| `POST /tickets/{id}/assign` | supervisor | |
| `POST /tickets/{id}/priority-override` | supervisor | reason required; recomputes SLA; stored for retraining |
| `POST /tickets/{id}/comments` | participants | |
| `POST /tickets/{id}/attachments` | participants | multipart `file` (PNG/JPG, max 5 MB, checked by content); customer `report` max 5, staff `proof` max 3 |
| `GET /attachments/{id}/url` | participants | returns a short-lived signed URL served by `GET /files/{id}` |
| `POST /tickets/{id}/csat` | customer | once, only after `closed` |
| `GET /notifications`, `POST /notifications/{id}/read` | any | in-app inbox |
| `GET /dashboard` | customer, technician | counters |
| `GET /supervisor/summary`, `GET /team/load` | supervisor | |
| `GET /healthz` | public | |

Errors: `{"error":{"code":"...","message":"..."}}`. Every response carries
`X-Correlation-ID` (send your own to trace a request); it is also stored in the audit log.

Statuses: `open → assigned → in_progress ⇄ waiting_customer → resolved → closed`, plus `escalated`.
Allowed transitions and roles are in `internal/ticket/statemachine.go`.

## Design decisions

- **Classifier** (`internal/classifier`): Multinomial NB with Laplace smoothing, behind a
  `Classifier` interface so it can become a call to the Python ML service later. Confidence below
  `CONFIDENCE_THRESHOLD` (default 0.5) sets `needs_review` and alerts supervisors. Model version is
  stored with every prediction.
- **Bootstrap model**: with no `MODEL_PATH`, a model is trained from a ~35-row seed corpus. That is
  only enough to demo the flow. Train on a real dataset: `make train DATA=dataset.csv`
  (CSV columns `text,priority`), then set `MODEL_PATH=model.json`. The paper's targets
  (accuracy/macro-F1 ≥ 75 %, Urgent recall ≥ 80 %) can only be measured on real data; this repo does
  not yet include an evaluation command.
- **Worker**: an in-process loop (every `WORKER_INTERVAL`) routes unassigned tickets, warns at 80 %
  of the resolution window, auto-escalates breached tickets, and pushes queued notifications. Uses
  `FOR UPDATE SKIP LOCKED`, so several instances are safe. No Redis needed.
- **Push**: notifications are stored in the inbox in the same transaction as the event, then pushed
  by the worker through `notification.Pusher`. The default only logs; plug FCM/APNs in there and
  send minimal data (type + ticket id).
- **Storage**: local disk behind `attachment.Storage`; swap for S3/GCS without touching handlers.
- **Not included**: admin/master-data/model-activation endpoints (web portal per the paper), email
  delivery, rate limiting and TLS termination (put an API gateway such as Nginx in front).

## CI/CD: GitHub Actions + Portainer CE

`.github/workflows/ci.yml`:
- every push and PR: `gofmt` check, `go vet`, and all tests, including the integration test against
  a throwaway Postgres service container (never your homelab database);
- push to `main` only, after tests pass: builds the `Dockerfile` (golang:1.26-bookworm →
  alpine:3.23, non-root; same tags as your Portainer images) and pushes `ghcr.io/<owner>/<repo>` tagged `latest` and the short
  commit SHA. It uses the built-in `GITHUB_TOKEN`; no secrets to create.

`compose.portainer.yml` runs that image. Your database is external, so no Postgres service.

1. Portainer → Stacks → Add stack → **Repository**: repo URL, branch `main`, compose path
   `compose.portainer.yml`.
2. **Environment variables**: `IMAGE` (`ghcr.io/<owner>/<repo>:latest`), `DATABASE_URL`,
   `JWT_SECRET` (≥ 32 chars, `openssl rand -hex 32`). Optional: `API_PORT`, `MODEL_PATH`,
   `CONFIDENCE_THRESHOLD`, …
3. If the GHCR package is private, add a registry in Portainer with a `read:packages` token.
4. **GitOps updates → Polling**, interval `3m`, with **Re-pull image** on.

Caveat: Portainer's polling reacts to changes in the *git repository*. A code-only commit
does not change `compose.portainer.yml`, so confirm on the first real push that the container is
actually recreated with the new image. If it is not, pin the tag instead: set `IMAGE` to
`...:<short-sha>` (this also gives you rollback), or add Watchtower for the one container.

The database user needs `CREATE` on the schema because migrations run at startup.
Health: `GET /healthz`; the container healthcheck runs `api healthcheck`.
Uploads live in the named volume `uploads`; back it up.

## Tests

```powershell
go test ./...                       # unit tests
$env:TEST_DATABASE_URL = "postgres://USER:PASS@localhost:5432/postgres"
go test -count=1 -v ./internal/integration/...   # full flow, uses and drops its own schema
```
