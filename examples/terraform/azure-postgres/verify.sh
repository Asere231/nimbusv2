#!/bin/sh
# Proves the applied server with a real psql: TLS, the password, the firewall,
# the extension list, a parameter, and a restore to an earlier moment. psql is
# taken from the postgres image, so nothing has to be installed.
#
#   sh verify.sh            after terraform apply
#   NIMBUS_HOME=... PGPORT=... sh verify.sh   for a Nimbus started otherwise
set -eu
export MSYS_NO_PATHCONV=1 # Git Bash rewrites the paths otherwise
CA="${NIMBUS_HOME:-$HOME/.nimbus}/certs/nimbus-ca.pem"
PORT="${PGPORT:-5432}"
HOST=psql-ledger.postgres.database.nimbus.localhost
PW="${PGPASSWORD:-Lab-only-Passw0rd}"

# The container reaches this machine by Docker's name for it, and still sends
# and checks the server's own name.
sql() { # host database statement [password]
  docker run --rm -i --add-host "$1:host-gateway" -e PGPASSWORD="${4:-$PW}" -e PGCONNECT_TIMEOUT=15 \
    -e CA="$(cat "$CA")" postgres:15-alpine sh -c 'printf %s "$CA" > /tmp/ca.pem; exec psql "$1" -X -A -t -q -v ON_ERROR_STOP=1 -c "$2"' sh \
    "host=$1 port=$PORT user=ledger_admin dbname=$2 sslmode=${MODE:-verify-full} sslrootcert=/tmp/ca.pem" "$3" 2>&1
}
fail() { echo "FAILED: $1: got '$2', want '$3'"; exit 1; }
is() { # what, got, want: the last line, whole
  [ "$(printf '%s\n' "$2" | tail -n 1)" = "$3" ] || fail "$@"
  echo "ok: $1"
}
says() { # what, got, want: somewhere in it
  case "$2" in *"$3"*) echo "ok: $1" ;; *) fail "$@" ;; esac
}

if [ "${1:-}" = restored ]; then
  R=psql-restored.postgres.database.nimbus.localhost
  is "the restored server holds what was there then, and no more" "$(sql $R ledger 'SELECT count(*) FROM entries')" 1
  is "and is a server of its own" "$(sql $R ledger 'INSERT INTO entries VALUES (9); SELECT count(*) FROM entries')" 2
  is "which the first one does not see" "$(sql $HOST ledger 'SELECT count(*) FROM entries')" 2
  exit
fi
says "it is PostgreSQL 15, over TLS that verifies" "$(sql $HOST ledger 'SHOW server_version')" 15.
says "a wrong password is refused" "$(sql $HOST ledger 'SELECT 1' wrong || true)" "password authentication failed"
says "a connection without TLS is refused" "$(MODE=disable sql $HOST ledger 'SELECT 1' || true)" "no encryption"
is "an extension on the list can be made" "$(sql $HOST ledger 'CREATE EXTENSION IF NOT EXISTS pgcrypto; SELECT 7')" 7
says "one that is not cannot" "$(sql $HOST ledger 'CREATE EXTENSION hstore' || true)" "permission denied"
is "the administrator is no superuser" "$(sql $HOST ledger 'SELECT rolsuper FROM pg_roles WHERE rolname = current_user')" f
is "the parameter that needed a restart is there" "$(sql $HOST ledger 'SHOW max_connections')" 60
sql $HOST ledger 'DROP TABLE IF EXISTS entries; CREATE TABLE entries(n int); INSERT INTO entries VALUES (1)'
sleep 2; date -u +%Y-%m-%dT%H:%M:%SZ > restore-to.txt; sleep 2
is "a second row is written after $(cat restore-to.txt)" "$(sql $HOST ledger 'INSERT INTO entries VALUES (2); SELECT count(*) FROM entries')" 2
echo "Now: terraform apply -var restore_to=$(cat restore-to.txt), then sh verify.sh restored"
