#!/usr/bin/env bash
#
# refresh-dev-db.sh — Pull the PRODUCTION database + uploaded files into this TEST/dev
# environment, while preserving dev's local secrets.
#
# What it does:
#   1. Online-snapshots the prod SQLite DB over SSH (no prod downtime) and pulls it down.
#   2. (optional) Tars prod ./uploads and ./data/ocr-archive and pulls them down.
#   3. Stops the dev container.
#   4. Backs up dev's `credentials` table (AES-GCM encrypted external API keys), dev's
#      scheduled-retrieval toggles and dev's external-service settings.
#   5. Replaces dev's DB with the prod snapshot; restores both of those over prod's values.
#   6. Mirrors the prod files into dev (so the DB's file references resolve).
#   7. Starts dev (the app runs `goose up` migrations on boot).
#
# Secrets model:
#   - .env secrets (CREDENTIAL_ENCRYPTION_KEY, SESSION_KEY) are NOT in the DB, so a DB-file
#     swap preserves them for free.
#   - The only DB-resident secret is the `credentials` table. Its blobs are encrypted with
#     CREDENTIAL_ENCRYPTION_KEY; dev and prod typically use different keys, so prod's blobs
#     won't decrypt in dev. Hence we restore dev's own `credentials` rows after the swap.
#
# Files model:
#   - `credentials` is preserved from dev. `./uploads` (Files feature) and `./data/ocr-archive`
#     are the opposite: the swapped DB references PROD's files, so we pull prod's to match.
#
# Scheduler model:
#   - The scheduled-retrieval toggles are preserved from dev, for the same reason as
#     `credentials`: they describe THIS environment, not the data. Prod normally runs the
#     scheduler; copying that flag in would make dev a second, uninvited client of the
#     volunteer-run lastrank.fun API — two environments sharing one 1-req/sec politeness
#     budget, re-fetching the same roster — and would fill dev's LastRank review queue with
#     the same rank changes, renames and departures already being actioned in prod.
#   - Preserved, not forced off: if you deliberately enabled the scheduler in dev to test it,
#     a refresh keeps it on. The normal dev value is off, so the normal result is off.
#   - Only the on/off flags are preserved. The tuning values (hour, interval, enrich max age)
#     come from prod, so a dev run you *do* enable exercises prod's real cadence.
#
# External-service model:
#   - The settings that say WHICH external services this environment talks to are preserved
#     from dev too (ENV_COLS below): the OCR backend and worker URL, the OCR archive
#     destination and bucket, and the translation backend and its monthly character cap.
#     Copied from prod, they point dev at PRODUCTION's OCR service (its instance slots and
#     Vision quota), PRODUCTION's archive bucket and PRODUCTION's translation budget the
#     moment anyone gives dev a service-account key — with nothing to say it is happening.
#   - A value that cannot be read (an old dev DB, no settings row) resolves to the safe
#     default listed in ENV_COLS — no worker URL, no archive, on-device translation — never
#     to prod's value. With no worker URL the OCR pipeline reports itself not ready.
#   - The restore SQL is written by SQLite's own quote(), never by shell interpolation:
#     the URL and the bucket are free text.
#   - OCR_BACKEND_MODE in dev's .env still wins at startup (reconcileOCRBackendFromEnv).
#   - Not preserved, and harmless: translation_cache comes from prod, and its char_count is
#     the monthly spend ledger, so dev's month starts with prod's spend counted against
#     dev's cap. That errs towards refusing a translation, never towards spending.
#
# Requirements: docker + ssh + scp locally; docker on the prod host. All SQLite/tar/file work
# runs inside a throwaway alpine container as root, so neither host needs sqlite3 installed and
# the uid-1001-owned ./data and ./uploads dirs stay writable.
#
# SSH auth: uses your system ssh, so anything ssh supports works — ssh-agent, a passphrase-
# protected key, or password-only auth (and ~/.ssh/config: User/Port/IdentityFile/ProxyJump…).
# Connection multiplexing means you're prompted for a password/passphrase at most once per run.
# (Requires an OpenSSH client with ControlMaster support — standard on Linux/macOS/WSL.)
#
# NOTE: TEST-env convenience only. It copies real production member data + files into dev, and
# is intentionally destructive to the local dev DB/uploads (no backup — re-pull to redo).

set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"

# ─── Config ─────────────────────────────────────────────────────────────────────
# Local values live in scripts/dev/refresh-dev-db.conf (gitignored). Copy
# scripts/dev/refresh-dev-db.conf.example to scripts/dev/refresh-dev-db.conf and edit it. This
# script (the logic) stays version-controlled.
# A value set in the .conf — or exported in the environment — overrides the default below.
# shellcheck disable=SC1091
[ -f "$HERE/refresh-dev-db.conf" ] && . "$HERE/refresh-dev-db.conf"

# The script (and its conf) moved from scripts/ into scripts/dev/, so that dev tooling is one
# directory the release classifier can call neutral. A conf left behind at the old location
# would be silently ignored, and the run would then fail on "set PROD_SSH" as if it had never
# been configured — so say what actually happened.
if [ ! -f "$HERE/refresh-dev-db.conf" ] && [ -f "$HERE/../refresh-dev-db.conf" ]; then
  printf '\033[1;31m✗ %s\033[0m\n' \
    "found refresh-dev-db.conf at the old location, scripts/ — move it to scripts/dev/" >&2
  exit 1
fi

PROD_SSH="${PROD_SSH:-}"                          # REQUIRED: ssh target, e.g. user@prod-host
PROD_DIR="${PROD_DIR:-}"                          # REQUIRED: compose project dir on prod (has ./data, ./uploads)
DEV_DIR="${DEV_DIR:-$(cd "$HERE/../.." && pwd)}"  # this repo (default: the repo root, two up from scripts/dev/)
DB_NAME="${DB_NAME:-alliance.db}"                # DB filename inside ./data (matches DATABASE_PATH)
DEV_SERVICE="${DEV_SERVICE:-alliance-manager}"   # compose service to stop/start
APP_UID="${APP_UID:-1001}"                        # in-container app user that must own the files
IMG="${IMG:-alpine:latest}"                       # throwaway image for sqlite/tar/file work
SYNC_UPLOADS="${SYNC_UPLOADS:-1}"                 # pull ./uploads from prod (Files feature) — usually yes
SYNC_OCR_ARCHIVE="${SYNC_OCR_ARCHIVE:-0}"        # pull ./data/ocr-archive (bulky audit data) — usually no
# ────────────────────────────────────────────────────────────────────────────────

log() { printf '\033[1;36m▶ %s\033[0m\n' "$*"; }
die() { printf '\033[1;31m✗ %s\033[0m\n' "$*" >&2; exit 1; }

[ -n "$PROD_SSH" ] && [ -n "$PROD_DIR" ] || \
  die "Set PROD_SSH and PROD_DIR — copy scripts/dev/refresh-dev-db.conf.example to scripts/dev/refresh-dev-db.conf and edit it."

printf '\033[1;33mThis REPLACES the local dev DB%s with production data.\033[0m\n' \
  "$([ "$SYNC_UPLOADS" = 1 ] && echo ' + uploaded files')"
read -r -p "Continue? [y/N] " ans; [ "$ans" = "y" ] || die "Aborted."

WORK="$(mktemp -d)"
CTL="$WORK/cm.sock"   # SSH connection-multiplexing socket
trap 'ssh -o ControlPath="$CTL" -O exit "$PROD_SSH" 2>/dev/null || true; rm -rf "$WORK"' EXIT

# Reuse ONE authenticated SSH connection for every ssh/scp below, so whatever auth your prod
# uses — ssh-agent, a passphrase-protected key, or password auth — is prompted for only once
# (instead of once per connection). Honors ~/.ssh/config (User/Port/IdentityFile/ProxyJump/…).
SSH=(ssh -o ControlMaster=auto -o ControlPath="$CTL" -o ControlPersist=120)
SCP=(scp -q -o ControlMaster=auto -o ControlPath="$CTL" -o ControlPersist=120)

log "Connecting to $PROD_SSH (you'll be prompted once for any password/passphrase)…"
"${SSH[@]}" "$PROD_SSH" "test -d '$PROD_DIR'" \
  || die "Can't reach $PROD_SSH, or PROD_DIR ($PROD_DIR) doesn't exist there."

# Produce an artifact under /out (=/tmp on prod) inside a root container on prod, scp it into
# $WORK, then remove the remote copy.  $1 = remote sh snippet, $2 = artifact filename.
pull_from_prod() {
  "${SSH[@]}" "$PROD_SSH" "cd '$PROD_DIR' && docker run --rm -v \"\$PWD\":/proj:ro -v /tmp:/out '$IMG' sh -c '$1'"
  "${SCP[@]}" "$PROD_SSH:/tmp/$2" "$WORK/$2"
  # The artifact is created root-owned by the container above; /tmp's sticky bit means the
  # non-root SSH login user can't rm it. Delete it via a root container, same as it was made.
  "${SSH[@]}" "$PROD_SSH" "docker run --rm -v /tmp:/out '$IMG' rm -f /out/$2"
}

# Wipe a dev dir and extract a $WORK tarball into it, as root, chowned to the app user.
# $1 = dev subpath (e.g. uploads), $2 = tarball name in $WORK.
replace_dev_dir() {
  [ -s "$WORK/$2" ] || die "Refusing to wipe dev/$1 — $2 missing or empty."
  docker run --rm -v "$DEV_DIR/$1":/d -v "$WORK":/work:ro "$IMG" sh -c '
    set -e
    find /d -mindepth 1 -delete
    tar xzf /work/'"$2"' -C /d
    chown -R '"$APP_UID"':'"$APP_UID"' /d
  '
}

# ─── 1. Prod DB → consistent online snapshot ────────────────────────────────────
log "Snapshotting prod DB (online .backup — no prod downtime)…"
pull_from_prod "apk add -q --no-cache sqlite && sqlite3 /proj/data/$DB_NAME \".backup /out/prod_snapshot.db\"" prod_snapshot.db
[ -s "$WORK/prod_snapshot.db" ] || die "DB snapshot empty — aborting before touching dev."

# ─── 2. Prod files (optional) ───────────────────────────────────────────────────
[ "$SYNC_UPLOADS" = 1 ]     && { log "Tarring prod ./uploads…";          pull_from_prod "tar czf /out/uploads.tgz -C /proj/uploads ." uploads.tgz; }
[ "$SYNC_OCR_ARCHIVE" = 1 ] && { log "Tarring prod ./data/ocr-archive…"; pull_from_prod "tar czf /out/ocrarch.tgz -C /proj/data/ocr-archive ." ocrarch.tgz; }

# ─── 3. Stop dev (never swap a DB file under a running SQLite) ───────────────────
log "Stopping dev service '$DEV_SERVICE'…"
( cd "$DEV_DIR" && docker compose stop "$DEV_SERVICE" )

# ─── 4+5. Back up dev credentials + scheduler flags + service settings, swap DB, restore ─
# The external-service columns and their safe defaults (see "External-service model").
# The defaults are SQL literals. For each column two files go to $WORK: a read that makes
# SQLite write the restoring UPDATE itself, and the UPDATE to fall back on.
ENV_COLS=(
  "ocr_backend_mode|'cloud'"
  "cv_worker_url|''"
  "ocr_archive_mode|'none'"
  "ocr_archive_bucket|''"
  "translation_backend_mode|'ondevice'"
  "translation_monthly_char_cap|400000"
)
ENV_COL_NAMES=""
for spec in "${ENV_COLS[@]}"; do
  col="${spec%%|*}"; def="${spec#*|}"
  printf "SELECT 'UPDATE settings SET %s = ' || quote(%s) || ' WHERE id = 1;' FROM settings WHERE id = 1;\n" \
    "$col" "$col" > "$WORK/envread_$col.sql"
  printf "UPDATE settings SET %s = %s WHERE id = 1;\n" "$col" "$def" > "$WORK/envdef_$col.sql"
  ENV_COL_NAMES="$ENV_COL_NAMES $col"
done
log "Backing up dev credentials + scheduler flags + service settings, swapping DB, restoring them…"
docker run --rm -v "$DEV_DIR/data":/data -v "$WORK":/work "$IMG" sh -c '
  set -e
  apk add -q --no-cache sqlite
  DB=/data/'"$DB_NAME"'
  sqlite3 "$DB" ".dump credentials" > /work/dev_credentials.sql   # BLOBs as X'"'"'..'"'"' hex

  # Scheduled-retrieval toggles: keep DEVs, not prods (see "Scheduler model" above).
  # A value we cannot read — dev DB predating migration 065, or no settings row yet — means
  # dev was not running that scheduler, so it resolves to 0. Never fall back to prods value:
  # that is the one outcome this whole block exists to prevent.
  for col in lastrank_auto_sync_enabled nap_auto_refresh_enabled prospect_auto_refresh_enabled; do
    val=$(sqlite3 "$DB" "SELECT $col FROM settings WHERE id = 1;" 2>/dev/null) || val=
    [ -n "$val" ] || val=0
    echo "UPDATE settings SET $col = $val WHERE id = 1;" >> /work/dev_schedule.sql
  done

  # External-service settings: keep DEVs (see "External-service model" above). Read one
  # column at a time, so a column dev lacks falls back on its own default and no other.
  for col in '"$ENV_COL_NAMES"'; do
    line=$(sqlite3 "$DB" < /work/envread_$col.sql 2>/dev/null) || line=
    if [ -n "$line" ]; then echo "$line"; else cat /work/envdef_$col.sql; fi >> /work/dev_env.sql
  done
  rm -f "$DB" "$DB"-wal "$DB"-shm
  cp /work/prod_snapshot.db "$DB"
  sqlite3 "$DB" "DROP TABLE IF EXISTS credentials;"
  sqlite3 "$DB" < /work/dev_credentials.sql
  # Tolerated, not required: if prods snapshot predates migration 065 the column does not
  # exist yet, and goose will create it default-off on boot — the same safe outcome.
  if [ -s /work/dev_schedule.sql ]; then
    sqlite3 "$DB" < /work/dev_schedule.sql 2>/dev/null || true
  fi
  # Every line is applied even if one fails (sqlite3 does not stop on an error without
  # -bail): a column prods snapshot lacks is created by goose on boot at its default.
  sqlite3 "$DB" < /work/dev_env.sql 2>/dev/null || true
  chown '"$APP_UID"':'"$APP_UID"' "$DB"
'

# ─── 6. Mirror prod files into dev ──────────────────────────────────────────────
[ "$SYNC_UPLOADS" = 1 ]     && { log "Replacing dev ./uploads…";          replace_dev_dir uploads uploads.tgz; }
[ "$SYNC_OCR_ARCHIVE" = 1 ] && { log "Replacing dev ./data/ocr-archive…"; replace_dev_dir data/ocr-archive ocrarch.tgz; }

# ─── 7. Start dev — migrations (goose up) run on boot ───────────────────────────
log "Starting dev service…"
( cd "$DEV_DIR" && docker compose up -d "$DEV_SERVICE" )

log "Recent migration / startup lines:"
( cd "$DEV_DIR" && docker compose logs --since 30s "$DEV_SERVICE" 2>&1 | grep -E 'OK   [0-9]|Server listening|ERROR' || true )

cat <<EOF

✓ Dev refreshed from prod. Preserved: dev .env secrets + dev credentials + dev scheduler flags
  + dev's OCR, archive and translation settings.
  Pulled: prod DB$([ "$SYNC_UPLOADS" = 1 ] && echo " + uploads")$([ "$SYNC_OCR_ARCHIVE" = 1 ] && echo " + ocr-archive").
  • OCR/Vision uses dev's restored credentials; add a dev key in Settings if dev had none.
  • Scheduled LastRank/NAP/prospect retrieval kept dev's on/off values, so dev won't start
    re-fetching prod's roster or refilling the review queue. Re-enable in Settings to test it.
  • OCR worker, OCR archive and translation backend kept dev's values, so a key added to dev
    never reaches prod's OCR service, archive bucket or translation budget.
  • goose only migrates up — keep this checkout at/ahead of prod's schema (your normal case).
EOF
