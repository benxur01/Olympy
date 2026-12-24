# Olympy Go Backend API

Go 1.22 REST API built with Gin and GORM. Data is stored in SQLite (default) or Postgres.

## Structure

```text
backend/
├── cmd/api/
│   ├── main.go              # Entrypoint and router setup
│   └── main_test.go         # HTTP router, auth, RBAC, and exam flow tests
├── internal/
│   ├── config/              # Environment configuration loader
│   ├── database/            # SQLite/Postgres connection, schema migration and seed helpers
│   ├── models/              # GORM models (Core, Billing, Gamification, AntiCheat, OTP)
│   ├── handlers/            # REST API controllers, RBAC helpers, and serializers
│   ├── middleware/          # JWT access verification, CORS, and IP rate limiting
│   ├── services/            # Scoring (CEFR/IELTS), OTP, HTML/PDF certificates, workers
│   └── utils/               # Uzbek phone normalization, bcrypt, and JWT signing
├── Dockerfile
├── docker-compose.yml
├── go.mod & go.sum
└── start_go.bat
```

## Development & Verification

```bash
cd backend
go mod verify
go vet ./...
CGO_ENABLED=0 go test -v ./...
go run ./cmd/api
```

- **Health Check:** `http://127.0.0.1:8000/api/health/`
- **Swagger UI:** `http://127.0.0.1:8000/api/docs/`
- **OpenAPI Spec:** `http://127.0.0.1:8000/api/openapi.json`

An `olympy.db` made before Postgres support was added cannot be upgraded: older versions wrote a column default that breaks GORM's SQLite migration. Delete that file (or the Docker volume) once and start again.

## Postgres (Supabase)

| Variable | Value |
| --- | --- |
| `GIN_MODE` | `release` |
| `OLYMPY_DB_ENGINE` | `postgres` |
| `DATABASE_URL` | Supabase: Connect > **Session pooler** (port 5432) |
| `JWT_SECRET` | a random string of at least 32 characters |
| `OLYMPY_ADMIN_PHONE`, `OLYMPY_ADMIN_PASSWORD` | first platform admin; the password needs at least 12 characters |
| `ALLOWED_ORIGINS` | frontend addresses, comma separated |

- Percent-encode special characters in the database password (`@` is `%40`, `#` is `%23`, `/` is `%2F`).
- Supabase's direct connection works only over IPv6, and its transaction pooler (port 6543) does not support the prepared statements this server uses.
- Create the Supabase project in the same region as the server. Every start checks the whole schema with several hundred small queries, so a distant database makes startup slow.
- TLS is required by default. For a local Postgres without TLS add `?sslmode=disable` to the URL.
- The tables are created at the first start, with row level security on, so Supabase's public Data API cannot read them.
- The admin is created only if no account uses that phone. Changing `OLYMPY_ADMIN_PASSWORD` later does not change the password.
- Demo accounts are never created on Postgres or with `GIN_MODE=release`.

The HTTP tests also run against Postgres. Each test uses its own temporary schema:

```bash
OLYMPY_TEST_DATABASE_URL='postgresql://user:password@localhost:5432/dbname?sslmode=disable' go test ./...
```

## Payments and premium

Premium is given only when Click or Payme confirms a payment with a signed request, or by an admin in the admin panel. Checkout itself only creates an unpaid order.

| Variable | Value |
| --- | --- |
| `PAYME_MERCHANT_ID`, `PAYME_SECRET_KEY` | Payme Business: ID and key of the web cash register |
| `CLICK_MERCHANT_ID`, `CLICK_SERVICE_ID`, `CLICK_SECRET_KEY` | Click merchant cabinet |

- In Payme's settings enter `https://<api-host>/api/billing/payme/` as the endpoint and `order_id` as the account field.
- In Click's settings enter `https://<api-host>/api/billing/click/` as both the Prepare and the Complete URL.
- Without the keys checkout is refused and webhook requests are rejected, in development too.
- A refund in Payme's cabinet also ends the premium it paid for. Click's SHOP API has no request for refunds, so after a Click refund take the premium away in the admin panel.
