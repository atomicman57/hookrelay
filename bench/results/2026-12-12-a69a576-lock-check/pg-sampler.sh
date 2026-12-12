#!/usr/bin/env bash
D=$1; OUT=$2
while true; do
  /opt/homebrew/opt/postgresql@16/bin/psql -U bench -h 127.0.0.1 -p 55432 -d hookrelay_bench -XAtq -c "select to_char(clock_timestamp() at time zone 'UTC','HH24:MI:SS'), coalesce(to_char(last_autoanalyze at time zone 'UTC','HH24:MI:SS'),'never'), n_live_tup, n_mod_since_analyze, (select count(*) from pg_stat_activity where datname='hookrelay_bench' and state='active'), (select string_agg(distinct coalesce(wait_event,'cpu'),',') from pg_stat_activity where datname='hookrelay_bench' and state='active' and pid<>pg_backend_pid()) from pg_stat_user_tables where relname='deliveries'" >>"$OUT" 2>/dev/null
  sleep 2
done
