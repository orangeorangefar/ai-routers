#!/bin/sh
# PostgreSQL dumps for docker-compose.prod.yml (runs in the "backup" service).
#
#   backup.sh         loop: dump when the newest dump is older than
#                     BACKUP_INTERVAL_HOURS, keep the newest BACKUP_KEEP dumps
#   backup.sh now     dump once, e.g. before an upgrade:
#                     docker compose -f docker-compose.prod.yml exec backup sh /usr/local/bin/backup.sh now
#   backup.sh check   healthcheck: fails when no dump is younger than the interval + 2h
#
# Restore (replaces the whole database; see docs/commercial/DEPLOYMENT.md):
#   docker compose -f docker-compose.prod.yml stop gateway backup
#   docker compose -f docker-compose.prod.yml run --rm --no-deps --entrypoint sh backup -c \
#     'dropdb --force "$PGDATABASE" && createdb "$PGDATABASE" && pg_restore --no-owner --single-transaction -d "$PGDATABASE" /backups/<file>.dump'
#   docker compose -f docker-compose.prod.yml up -d
#
# Connection settings come from PGHOST/PGUSER/PGPASSWORD/PGDATABASE.
set -eu
umask 077 # dumps hold user data and password hashes: owner-only

dir=/backups
interval=${BACKUP_INTERVAL_HOURS:-24}
keep=${BACKUP_KEEP:-14}
[ "$keep" -ge 1 ] || keep=1 # never prune the dump just written

dump() {
  f="$dir/$PGDATABASE-$(date -u +%Y%m%dT%H%M%SZ).dump"
  pg_dump --format=custom --file="$f.partial" && mv "$f.partial" "$f" || {
    rm -f "$f.partial"
    echo "backup: pg_dump failed" >&2
    return 1
  }
  echo "backup: wrote $f"
  ls -1t "$dir"/*.dump | tail -n +"$((keep + 1))" | while read -r old; do
    rm -f "$old"
    echo "backup: removed $old"
  done
}

# Succeeds when a dump younger than $1 minutes exists.
fresh() {
  [ -n "$(find "$dir" -maxdepth 1 -name '*.dump' -mmin -"$1" | head -n 1)" ]
}

case "${1:-loop}" in
  now) dump ;;
  check) fresh "$((interval * 60 + 120))" ;;
  loop)
    trap 'exit 0' TERM INT
    rm -f "$dir"/*.partial # left behind if the container was killed mid-dump
    while :; do
      fresh "$((interval * 60))" || dump || true
      sleep 3600 &
      wait $!
    done
    ;;
  *)
    echo "usage: $0 [now|check]" >&2
    exit 2
    ;;
esac
