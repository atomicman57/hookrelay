#!/bin/sh
# Boot the public sandbox: ephemeral Postgres on 127.0.0.1, then relay.
# The password is generated here and is not printed. Data is discarded when
# the container exits (fsync is off on purpose).
set -eu

if [ -n "${PORT:-}" ]; then
	RELAY_HTTP_ADDR="0.0.0.0:${PORT}"
elif [ -z "${RELAY_HTTP_ADDR:-}" ]; then
	RELAY_HTTP_ADDR="0.0.0.0:10000"
fi
export RELAY_HTTP_ADDR
export RELAY_DEMO=on
export RELAY_ALLOW_INSECURE_TARGETS=off

PGDATA="${PGDATA:-/var/lib/postgresql/data}"
pw=$(tr -dc 'a-f0-9' </dev/urandom | head -c 32)
export RELAY_DATABASE_URL="postgres://hookrelay:${pw}@127.0.0.1:5432/hookrelay?sslmode=disable"

install -d -o postgres -g postgres "$PGDATA"
find "$PGDATA" -mindepth 1 -delete
printf '%s' "$pw" >/tmp/pgpw
unset pw
chown postgres:postgres /tmp/pgpw
chmod 600 /tmp/pgpw

gosu postgres initdb \
	--pgdata="$PGDATA" \
	--username=hookrelay \
	--pwfile=/tmp/pgpw \
	--auth-local=trust \
	--auth-host=scram-sha-256 \
	--locale=C \
	--encoding=UTF8 \
	--no-instructions
rm -f /tmp/pgpw

cat >"$PGDATA/pg_hba.conf" <<'EOF'
local all all trust
host all all 127.0.0.1/32 scram-sha-256
host all all ::1/128 reject
EOF
cat >>"$PGDATA/postgresql.conf" <<'EOF'
listen_addresses = '127.0.0.1'
port = 5432
max_connections = 20
shared_buffers = 16MB
work_mem = 1MB
maintenance_work_mem = 16MB
effective_cache_size = 64MB
wal_buffers = 512kB
fsync = off
synchronous_commit = off
full_page_writes = off
unix_socket_directories = '/tmp'
EOF
chown postgres:postgres "$PGDATA/pg_hba.conf" "$PGDATA/postgresql.conf"

gosu postgres pg_ctl -D "$PGDATA" -w start

# initdb creates the postgres database, not one named after the superuser.
gosu postgres psql -h /tmp -U hookrelay -d postgres -v ON_ERROR_STOP=1 \
	-c "CREATE DATABASE hookrelay OWNER hookrelay"

psqlq() {
	gosu postgres psql -h /tmp -U hookrelay -d hookrelay -tAc "$1" | tr -d '[:space:]'
}
listen=$(psqlq 'SHOW listen_addresses')
buffers=$(psqlq 'SHOW shared_buffers')
conns=$(psqlq 'SHOW max_connections')
if [ "$listen" != "127.0.0.1" ] || [ "$buffers" != "16MB" ] || [ "$conns" != "20" ]; then
	echo "demo: postgres settings listen=$listen buffers=$buffers connections=$conns" >&2
	exit 1
fi

# Nothing may be bound to a wildcard address before relay starts. Postgres
# should be the only listener, and only on 127.0.0.1.
public_bind() {
	awk 'NR > 1 { split($2, a, ":"); if (a[1] ~ /^0+$/) exit 0 } END { exit 1 }' "$1"
}
if public_bind /proc/net/tcp || { [ -f /proc/net/tcp6 ] && public_bind /proc/net/tcp6; }; then
	echo "demo: refusing to start, a process is listening on a wildcard address" >&2
	exit 1
fi

echo "demo: postgres ready on 127.0.0.1:5432; relay on ${RELAY_HTTP_ADDR}"
exec gosu postgres /usr/local/bin/relay serve
