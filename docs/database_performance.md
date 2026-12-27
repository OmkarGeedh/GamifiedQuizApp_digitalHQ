# Database performance: settings and monitoring

Settings that live on the PostgreSQL server, not in the code. Run them by hand as
the database owner. Replace `app_user` with the backend's own role.

## 1. Before deploying migration 000015 (unique display names)

It fails if two players already have the same name in different case. Both must return no rows:

```sql
SELECT lower(trim(username)), array_agg(id) FROM clients GROUP BY 1 HAVING count(*) > 1;
SELECT indexname FROM pg_indexes WHERE indexname = 'uq_clients_display_name_ci';
```

If a concurrent index build fails, PostgreSQL leaves an invalid index. Find it, drop it with
`DROP INDEX CONCURRENTLY`, then run the migration again:

```sql
SELECT indexrelid::regclass FROM pg_index WHERE NOT indisvalid;
```

## 2. Server-side limits

The backend cancels a request after 10 s (25 s for billing). These also stop a query whose
client is gone. Migrations must use a different role, or index builds are cancelled too.

```sql
ALTER ROLE app_user SET statement_timeout = '8s';
ALTER ROLE app_user SET lock_timeout = '3s';
ALTER ROLE app_user SET idle_in_transaction_session_timeout = '10s';
```

They apply to new connections.

## 3. Pool size

`DB_MAX_OPEN_CONNS` = (`SHOW max_connections;` - about 10 in reserve) / most instances that can run.
The log line `database pool: N requests waited ...` means it is too small, or queries are stuck.

## 4. Slow queries

The backend logs queries over 100 ms (`SLOW SQL`), without their values. For totals:

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements; -- may need enabling at the provider first
SELECT calls, round(mean_exec_time::numeric, 2) AS avg_ms,
       round(total_exec_time::numeric) AS total_ms, left(query, 120) AS query
FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 20;
```

If the provider allows it, also set `log_lock_waits = on` and `log_min_duration_statement = '250ms'`.

## 5. Unused indexes

Check monthly. `idx_wallet_ledger_type_created` is only used by reports; drop it if `idx_scan` stays near 0.

```sql
SELECT relname, indexrelname, idx_scan, pg_size_pretty(pg_relation_size(indexrelid))
FROM pg_stat_user_indexes ORDER BY idx_scan, pg_relation_size(indexrelid) DESC LIMIT 20;
```

## Wallet history paging

`GET /wallet/transactions?limit=20` returns `next_cursor`; pass it back as `?cursor=` for the next
page (empty on the last page, and `total` is left out). `?offset=` still works.
