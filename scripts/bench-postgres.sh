#!/bin/sh
# All migrations and writes target a disposable local container only.
set -eu
cd "$(dirname "$0")/.."
TASKLOOM_BENCH_PG_PASSWORD=$(openssl rand -hex 24)
export TASKLOOM_BENCH_PG_PASSWORD
container=$(POSTGRES_PASSWORD="$TASKLOOM_BENCH_PG_PASSWORD" docker run -d --rm \
  -e POSTGRES_PASSWORD -e POSTGRES_DB=taskloom_bench \
  -p 127.0.0.1::5432 postgres:17-alpine -c log_lock_waits=on -c deadlock_timeout=5ms)
trap 'docker stop "$container" >/dev/null' EXIT
trap 'exit 1' INT TERM
tries=0
until docker exec "$container" pg_isready -h 127.0.0.1 -U postgres -d taskloom_bench >/dev/null; do
  tries=$((tries + 1))
  if [ "$tries" -ge 60 ]; then echo 'PostgreSQL startup timeout' >&2; exit 1; fi
  sleep 1
done
TASKLOOM_BENCH_PG_PORT=$(docker port "$container" 5432/tcp | cut -d: -f2)
export TASKLOOM_BENCH_PG_PORT
test -n "$TASKLOOM_BENCH_PG_PORT"
go test ./plugins/storage/sql -run '^$' -bench '^BenchmarkWriteContention$' -benchtime=1000x -count=3
docker logs "$container" 2>&1 | awk '/still waiting for/ {waiting++} /STATEMENT:.*UPDATE "coordinations"/ {updates++} END {print "Waits over 5ms:",waiting+0,"coordination UPDATE log entries:",updates+0}'
