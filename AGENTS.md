# AGENTS.md — GamifiedQuizApp_digitalHQ (Go backend)

Single-service Go backend for the SkillVerse quiz app. Module `github.com/OmkarGeedh/GamifiedQuizApp_digitalHQ` (Go 1.25). Stack: Gin, GORM, PostgreSQL 18, Redis 7 (optional). Hosted on **Zoho Catalyst AppSail** (Railway is decommissioned; never use `*.up.railway.app`).

## Commands

```bash
go build ./...
go test ./...                                   # DB-backed tests skip if Postgres is unreachable
go test ./internal/services/ -run TestCalculatePoints -v
make run                                        # go run .
make docker-up / docker-down / docker-logs
```

CI (`.github/workflows/go.yml`): `go build -v ./...` then `go test -v ./...` on push/PR to `main`. No lint step.

### Running DB-backed tests for real
Handler tests in `internal/handlers` need Postgres (and Redis for logout revocation). Use the migration repo's local stack:
```bash
cd ../SkillVerse-SQL_Migration && POSTGRES_PORT=5434 docker compose up -d postgres
go run ./cmd/db migrate up -db "postgresql://skillverse:skillverse_secrets@127.0.0.1:5434/gamifiedapp?sslmode=disable"
go run ./cmd/db seed       -db "<same url>"
docker run -d --rm --name sv_test_redis -p 6380:6379 redis:7-alpine
cd ../GamifiedQuizApp_digitalHQ
DATABASE_URL="<same url>" REDIS_ADDR=127.0.0.1:6380 go test ./... -count=1
```
Tests create their own content via `internal/handlers/content_fixture_test.go` (throwaway subject, removed by cascade). After a schema squash run `go run ./cmd/db migrate reset -db ...` instead of `migrate up`. Never point tests at production. Note: `docker compose` in the migration repo reads `DB_URL` from its `.env` (Neon) — pass `-db` explicitly for local runs.

## Database (owned by SkillVerse-SQL_Migration)

The backend never migrates or seeds. Schema, content CSVs and seeds live in `../SkillVerse-SQL_Migration` (see its AGENTS.md); `make migrate-up && make seed` there.

Core tables (11, relational, natural keys; billing, ads and power-up tables are listed under Payments below): `clients` (login + profile + balances + streak counters in one row), `client_activity_days`, `wallet_ledger`, `subjects`, `chapters` (PK `subject, chapter_no`; every content row references it), `mcq_questions`, `sudden_death_questions`, `sort_it_out_questions`, `match_pairs`, `user_question_history`, `leaderboard_game_results`. Game sessions live only in Redis (in-memory fallback).

- Content tables are read directly and are read-only for the backend (never write content with GORM). Each row has `question_code` (PK), `subject`, `chapter_no`; models in `internal/models/game_model.go`. `v_content_counts` (subject → chapter → per-mode counts) feeds `GET /subjects` and Match board titles.
- API `topic_id` / `topic` = `subjects.code` (`accounts`, `economics`, `maths1`, `maths2`). Optional `chapter_no` narrows a session.
- Question codes: `<subject short>-<ch>-<mode>-<n>`, ≤ 20 chars (e.g. `acc11-04-mcq-0012`); unique across all games, so `GetQuestionsByCodes` checks the MCQ and Sudden Death tables.
- Sort It Out `pair_type` = `set_code` (items of one game share it; buckets are `bucket_a/b`).
- Match the Following: `match_pairs` stores single pairs. `services.DealMatchBoards` shuffles a subject/chapter's pairs and deals them evenly into boards of 4 per chapter (no repeated left/right text on a board), titled "<subject> · <chapter>" with session-local codes `board-<n>`. Pair IDs are pair question codes; history is written per pair.
- `Profile` and `Client` both map to `clients` (`Profile.ClientID` = `id`). Signup creates the full row with starter balances via DB defaults; `GetOrCreateProfile` only fills an empty `full_name` from the username. Streak days are rows in `client_activity_days` (`RecordDailyActivity`).
- `user_question_history` PK is `(session_id, question_code)`; inserts use `ON CONFLICT DO NOTHING`. `game_mode` is NOT NULL without default — always set `GameMode`.
- `leaderboard_game_results` (PK `session_id`) is created by migrations; do not reintroduce `AutoMigrate`.
- Demo login: `player@example.com` / `secretpassword123` (seeded by the migration repo).

## Game modes and transport

All gameplay is HTTP. **Zoho Catalyst does not tunnel WebSockets** (101 without `Upgrade`, no frames; see `docs/catalyst_websocket_issue.md`).

| Mode | Flow |
|---|---|
| MCQ | `POST /quiz/sessions/create` → `/quiz/answers/evaluate` → `/quiz/sessions/complete` |
| Sort It Out | create → `/quiz/sort-it-out/complete` (batch) |
| Match the Following | create → `/quiz/match-the-following/complete` (batch) |
| Sudden Death | create → `/quiz/sudden-death/question` → `/answer` / `/power-up` (turns; contract in `docs/sudden_death.md`) |

Sudden Death HTTP turns live in `internal/ws/turns.go` and return ordered events (`question`, `answer_result`, `power_up_result`, `game_over`, `error`). Timing is server-authoritative via `question_deadline` / `add_time_used` on the cached session (+1 s HTTP grace). Scoring (`scoreAnswer`) and finalization (`finalizeRun`) in `internal/ws/session_handlers.go` are shared with the legacy socket game — keep rules in one place.

`/ws/game` and `/ws/echo` still exist but no client uses them; they are deletion candidates. Don't build new features on WebSockets while hosted on Catalyst.

## Latency rules (production DB is remote: every query is a full network round trip)

- Gameplay requests must not touch PostgreSQL synchronously. Sessions are created, read and updated in Redis (`repo.CreateSession/GetSessionByID/UpdateSession`); answer history is written in a background goroutine (`EvaluateAnswer`, Sudden Death `turn.record`).
- The auth middleware caches the active-client check in Redis for 1 minute (`clientAuthCacheTTL`). A database error there is a 503, never a 401: a 401 signs the player out.
- Every request has a deadline (`middleware.RequestTimeout`: 10 s, billing 25 s, sockets none). Always pass the request context to the repo.
- Never write a whole `Profile` back (`Save`): it undoes concurrent coin/gem/XP changes. Use `repo.UpdateProfileColumns`.
- Transactions go through `repo.inTx` (retries deadlocks), so the function may run twice: reset outer variables at its start. Lock players with `NO KEY UPDATE`, not `UPDATE`, which blocks inserts that reference them.
- Background answer history goes through `repo.RecordAnswerAsync` (bounded, drained on shutdown).
- Data shared by all players goes through `cache.Snapshot` (process, then Redis, one load at a time). Do not change the returned value.
- Pool size is `DB_MAX_OPEN_CONNS` per instance (default 10). Server-side settings and monitoring: `docs/database_performance.md`.
- MCQ: the client grades locally (the session carries `correct_option`) and sends all answers with `POST /quiz/sessions/complete` (`answers`); the server re-grades from the Redis session via `applyAnswer`. `/quiz/answers/evaluate` still works; answers sent both ways count once.
- Completing a game is one SQL statement (`repo.finalizeSQL`: leaderboard row → ledger → activity day → balances/level via writable CTEs, idempotent on `session_id`) plus the profile read.
- Locally (DB next to the server) evaluate ≈ 1–2 ms and complete ≈ 5 ms; on Catalyst the time is the DB round trip, so keep the DB and Redis in the same region as AppSail.

## Scoring is deliberately fixed

`docs/points_calculation.md` is the authority. `CalculatePoints(...)` keeps its 4-arg signature but ignores every argument and returns `MCQCorrectAnswerPoints`. No speed/combo multipliers (Sudden Death's every-3rd-correct +5 streak bonus is the only exception). Coins/XP are awarded only on completion; level-up rewards are a separate event excluded from `xp_awarded` / `coins_awarded`.

A game must be finished within 30 minutes of its start (`services.SessionInactivityTTL`). Answering does not extend this, on purpose: the answer locks (`cache.AnswerLockTTL`) last just as long and are all that stops a question from being counted twice, so a game must never outlive them.

## Leaderboard bots

30 bots with Indian names are ranked among the real players on `GET /leaderboard` (`internal/services/leaderboard_bots.go`).

- **Calculated, never stored.** A bot's games on a day come from a random generator seeded with its name and the UTC date, so every instance agrees and there is no daily job (AppSail scales to zero). Bots have no `clients` or `leaderboard_game_results` rows: they can't log in, earn rewards or show up in analytics. Keep it that way.
- Their games use the real scoring functions, so a scoring change moves the bots too. Weekly average: about 3,000 points for the top bot and 940 for the middle one (`TestLeaderboardBots_MediumDifficulty`).
- "All Time" counts only a bot's last 30 days, so real players can overtake for good. A real player wins a tie. A bot with no points for the chosen filter is left out.
- `repo.GetLeaderboard` ranks them in the same query as the players (`jsonb_to_recordset`); keep the in-memory version in step. The page is shared by all players for 30 s; a player who is not on it gets 1 + the number of players and bots with more points, so ties share a rank.
- **Not labelled in the app** (product decision, 2026-12-26). The API's `user_id` is `bot-01`, `bot-02`…, so the app can label them later without a backend change.
- To add a bot, append a line to `leaderboardBotRoster`. When a subject gains a game or a new subject is added, update `botSubjects`.
- `LEADERBOARD_BOTS_ENABLED=false` switches them off (default `true`).
- `weeklyScore` and `weeklyRank` in `GET /profile` cover the last 7 days (`repo.WeeklyStanding`) and count real players only; the app does not show them. `clients.weekly_score` is no longer used.

## Daily goals

`GET /daily-goals` and `POST /daily-goals/claim` (`docs/daily_goals.md`). Goals live in `services.DailyGoals`; progress is counted from `leaderboard_game_results` for the UTC day (no table of its own). A claim is a `wallet_ledger` row (`daily_goal_reward`, reference `dg:<goal>:<YYYYMMDD>`) written under a per-player advisory lock, so it pays once per day. Wallet credit accepts only the app-reported rewards in `dto.ClientRewardRules` (`spin_wheel`, `chest_reward_*`), each with a per-credit and a daily cap enforced in SQL; debit and credit are rate limited per player (`middleware.RateLimitPerClient`).

## Streak rewards

`GET /streak` and `POST /streak/claim` (`docs/streak_rewards.md`): bonuses at 3/7/14/30 days (`services.StreakMilestones`), once per streak, as `streak_bonus` ledger rows. Daily goals and streak rewards share `repo.claimReward` (one transaction, per-player advisory lock). The streak itself still counts days the profile was loaded (app opened), not days a game was finished. Streak freezes (`POST /streak/freeze`, `bridgeMissedDays` in `streak_service.go`) need `clients.streak_freezes` from migration 000007 in the migration repo: apply it before deploying. The column is deliberately not on `models.Profile`; only `repo/streak_freeze_repo.go` touches it.

## Payments, rewarded ads and power-ups (`docs/monetization.md`)

- **Only the server grants value.** Google Play purchases (gem packs, topic packs, the Quiz Pass) are verified with the Play Developer API (`internal/services/playstore`, `billing_service.go`) and granted once per purchase token; rewarded ads pay only for AdMob SSV callbacks with a valid Google ECDSA signature (`internal/services/admob`, `ads_service.go`); power-ups (`fifty_fifty`, `add_time`, `skip`) are charged inside the power-up endpoints (`power_up_service.go`, `ws/turns.go`, `ws/session_handlers.go`). Never add an endpoint that lets the app credit itself.
- **Every value movement is one `wallet_ledger` row in the same transaction** as the balance change (coins, gems and the token currencies). Every ad reward is one `ad_rewards` row. Server-issued events use a unique reference (`uq_wallet_ledger_server_event`), so retries never pay or charge twice.
- Tables come from migrations 000009 (billing) and 000010 (topic packs, `client_power_ups`, `power_up_uses`, `ad_rewards`) in the migration repo; the repo reads them with plain SQL (`repo/billing_repo.go`, `repo/monetization_repo.go`). SQLite test stand-ins: `testutil.AddBillingTables`, `testutil.FundedPlayer`.
- Exception to the latency rules: a power-up use, a purchase and an ad reward each run one short PostgreSQL transaction (they move value; answers stay Redis-only).
- Topic packs: `CheckTopicAccess` at game start and on `/topics/:id/questions` (402 when locked). Quiz Pass: `services.IsPremium` (never trust the app).
- Production logs a `SECURITY WARNING` on start while `JWT_SECRET` is missing, short or the public default (`config.ProductionSecretProblems`). It must not refuse to start: that took the API down.
- Google Play compliance (`docs/monetization.md` §15): `POST /profile/delete` (password-confirmed account deletion; every table cascades, `billing_audit` keeps anonymised rows) and the public pages `/privacy` and `/account-deletion` (`internal/pages`, embedded templates, `SUPPORT_EMAIL`).

## Analytics

`POST /analytics/events` (`docs/analytics.md`): the app reports reminder choices, app opens and quitting a game into `analytics_events` (migration 000008). Event names are an allowlist (`dto.AnalyticsEventNames`); props are a flat object of numbers, booleans and short lowercase identifiers (no emails or names). It always answers 202: bad events are dropped one by one and a storage failure is only logged, because analytics must never break the app. Retention and usage reports read existing tables and live in the migration repo (`analytics/reports.sql`).

## Dual route registration

Every endpoint exists at the root and under `/api/v1`: each `Register*Routes` builds routes in a closure invoked for both groups. Add endpoints **inside the closure**; `internal/routes/routes_test.go` asserts the mirror. CORS is an inline func in `main.go` duplicated in `routes_test.go` — change both.

## Layering

`routes` → `handlers` (HTTP glue) → `services` (business logic, return `(result, status, error)`) → `repo` (GORM) → `models`. Responses via `internal/utils/response` (`{success, message, data, errors, timestamp}`). DTOs in `internal/dto` with `Validate()`. Passwords: bcrypt(password + `PASSWORD_SECRET` pepper).

## Env loading

- `config.LoadEnv()` reads `ENV`/`APP_ENV` (default `development`) and loads `.env.<env>.local` → `.env.<env>` → `.env.local` → `.env`, up to 4 parent dirs. Existing OS env always wins.
- `DATABASE_URL` / `REDIS_ADDR` override discrete `POSTGRES_*` / `REDIS_HOST`+`REDIS_PORT`.
- Redis is optional: without it rate limits are no-ops, signup cooldowns/sessions use in-memory maps, and logout token revocation does not work. Never assume Redis in code or tests. On Catalyst with >1 instance, Redis is required for shared session state.
- Production (`ENV=production`): Gin release mode, secure auth cookies.

## Deployment (Zoho Catalyst AppSail)

Audit `docs/deployment_checklist.md` before calling a deploy ready: external Postgres with `sslmode=require`; Redis via `rediss://` or in-memory fallback; bind `PORT` / `X_ZOHO_CATALYST_LISTEN_PORT` within 10 s; graceful `SIGTERM`; scale-to-zero safe session recovery. Image: `Dockerfile.catalyst`; config: `catalyst.json`; CLI: `catalyst deploy`.

Docker compose has no hot reload: it runs the prebuilt `bin/server`, so `go build -o bin/server .` before `make docker-up` and after every change.

## Repo hygiene

- No `.gitignore`: `.env` (real secrets), `bin/server`, `tmp/main`, `.DS_Store` are tracked. Never `git add -A`; stage paths explicitly and never paste `.env` contents anywhere.
- Work on `main`. **Never `git push`**; the user reviews and pushes.
- README/Postman are partly stale: OTP login routes were removed (`POST /auth/login` with email+password); Postman describes old scoring multipliers.
