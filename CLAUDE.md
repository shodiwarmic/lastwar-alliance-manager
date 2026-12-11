# Alliance Manager — Claude Code Guide

## Stack
- **Backend**: Go, gorilla/mux, gorilla/sessions, filippo.io/csrf (gorilla/csrf-compatible API), SQLite (`modernc.org/sqlite` — pure Go, no CGO)
- **Build**: `CGO_ENABLED=0` (no C compiler required in the build environment; see `Dockerfile`)
- **Migrations**: Goose (`-- +goose Up` / `-- +goose StatementBegin` headers required)
- **Frontend**: Vanilla JS, no build step. CSS custom properties (`var(--name)`) throughout.
- **Templates**: Go `html/template`, parsed as `layout.html` + page template pairs
- **Layout**: `package app` in `internal/app/` (every handler, model and job lives there) plus
  `internal/lastrank`, the only package allowed to talk to `lastrank.fun`, and three leaf
  packages the app imports: `internal/gametime` (the UTC−2 game clock and week rule),
  `internal/ooxml` (minimal .docx/.xlsx writer) and `internal/demo` (the demo seed); the binary is
  `cmd/server`, a four-line `main()` calling `app.Main()`. `migrations/`, `templates/` and
  `static/` stay at the repository root and are resolved **relative to the working directory**,
  so run the app from the root (`go run ./cmd/server`). Tests are chdir'd there by `TestMain`
  (`internal/app/main_test.go`). Deployment lives in `deploy/`, operator scripts in `scripts/`,
  long-form docs in `docs/`.

## Adding a new feature — checklist

1. **Migration** — name it `NNN_feature_name.sql` where NNN follows the last file in `migrations/`. Check before assuming.
2. **Permissions** — add `FieldName bool \`json:"key_name"\`` to `RankPermissions` in `models.go`, and add a `PermissionRow{Key: "key_name", Label: "View"/"Manage"/etc.}` to the appropriate `PermissionGroup` in `PermissionGroups` in `models.go` (or add a new group). **No migration required.** No SELECT/Scan update, no admin shortcut update, no JS change — all handled automatically.
3. **Routes** — register in `main.go` following the existing pattern. UI page routes go in the `pages` map and `pagePermissions` map.
4. **Handler file** — one file per feature, e.g. `handlers_feature.go`.
5. **Template** — `templates/feature.html`. Define `header_text` (page-specific title, not the app title), `head_tags`, `content`, `scripts`, and `modals` blocks. All modals go in `{{define "modals"}}` — not inside `{{define "content"}}`.
6. **CSS** — `static/feature.css`, linked via `{{define "head_tags"}}` as `<link rel="stylesheet" href="{{asset "/feature.css"}}">`. The `{{asset}}` wrapper is required — see "Static asset cache busting". Never embed `<style>` blocks in templates.
6a. **Global utility check** — before adding any CSS to your page file, check if `styles.css` already provides what you need: `.card`/`.card-header`, `.data-table`, `.filter-chip`, `.tab-toolbar`, `.status-msg`, `.badge-*`, `.btn`, `.form-input`, `.tab-bar`, `.tab-btn`. For metric tiles use a grid of `.card`s (see docs/DESIGN_STANDARD.md → Cards), not a bespoke `.stat-card`. Page CSS is for page-specific layout only.
7. **JS** — `static/feature.js`, loaded in `{{define "scripts"}}` as `<script src="{{asset "/feature.js"}}"></script>`. The `{{asset}}` wrapper is required — see "Static asset cache busting".
8. **Activity log** — call `logActivity` for every write operation (see section below).
9. **Mobile endpoint** — any new place that stores **game data** (something the game shows: a
   score, a level, a ranking, a roster change) ships with a matching `/api/mobile/*` endpoint in
   the same change, declared in the store registry (`mobile_stores.go`) with a `demoBlocked`
   row, so scanner features never wait on a backend release. Any other new table goes in
   `mobileExcludedTables` with the reason. `mobile_stores_test.go` fails the build otherwise —
   see "Mobile API" below.

## Activity logging

Every handler that creates, updates, or deletes data must call `logActivity`. The signature is:

```go
logActivity(userID int, username, action, entityType, entityName string, isSensitive bool, details ...string)
```

**Actions**: `"created"`, `"updated"`, `"deleted"`, `"archived"`, `"unarchived"`, `"imported"`, `"accepted"`, `"deferred"`, `"deactivated"`, `"reactivated"`, `"reset"`, `"started"` / `"ended"` (`rank_preview` only), and `"requested"` / `"installed"` / `"failed"` (`update` only)

> `"reset_password"` is retired — no handler emits it since the random-password flow was
> removed. Historical rows keep it, which is harmless: `activity.js` renders actions verbatim.

**`isSensitive`**: `true` for user accounts, permissions matrix, settings, credentials, and invite events. These are hidden from non-admin users on the activity page.

**`details`**: optional human-readable change summary. For updates, build a field-level diff and pass it as a single joined string:

```go
var changes []string
if old.Name != new.Name {
    changes = append(changes, "name: "+old.Name+" → "+new.Name)
}
// ... other fields ...
logActivity(userID, username, "updated", "entity_type", new.Name, false, strings.Join(changes, "; "))
```

For updates, fetch the old values **before** the UPDATE/Exec call, then compare after.

**Batching**: consecutive `"created"` calls for the same `entity_type` by the same user within 15 minutes are automatically merged (count increments). All other actions always create a new row.

> **Exempt from batching**: entity types listed in `neverBatched` (`activity.go`) always get
> their own row — currently `password_reset_link`, `invite`, the two participation types
> and `alias`. Batching overwrites
> `entity_name` with the most recent value and only bumps a counter, so three reset links
> in a row collapsed to one row naming only the last recipient. For anything that grants
> credentials or access, the audit trail has to answer "who was given access, and by
> whom" — add the entity type to `neverBatched` rather than accepting the merge. `alias`
> is there because a bulk save otherwise collapsed into one row naming only the last alias.
>
> **Writing the record inside the transaction.** `logActivity` goes through `db`, so it
> must run after `Commit()` (inside a transaction it waits on the transaction's own
> connection). Where a change and its record must land or fail together, use
> `logActivityTx(tx, …)`, which returns the error so the caller rolls back. Only alias
> writes do this today; every other write logs after commit, best effort.

### Alias writes go through `aliases.go`

`saveAliasTx`, `deleteAliasesTx` and `deleteAliasByIDTx` are the only code that writes
`member_aliases`; never `INSERT`/`DELETE` it directly. They apply the scope rules — a
**global** write replaces every global and OCR row with the same text; an **OCR** write
replaces only OCR rows and is refused (`isAliasRefusal`) over a global alias for another
member unless the caller passes `MayOverrideGlobal` (its `manage_members`, resolved
before `db.Begin()`); a **personal** write replaces only its owner's rows — and no write
touches another user's personal alias. Saving a mapping that already exists is a no-op,
and a text's duplicate rows heal to one when it is next saved. Each change logs one
`alias` row (`created` / `updated` / `deleted`, details `"<member> (<category>) · via
<path>"`, plus "re-pointed from …" or "category ocr → global" on an update) through
`logActivityTx`. There is no unique index on the text: another install may already hold
duplicates, and choosing which mapping wins is a human's call.

**`entity_type` values** (use these exact strings — they map to human labels in `activity.js`):
`member`, `alias`, `user`, `prospect`, `ally`, `agreement_type`, `train_log`, `eligibility_rule`, `oc_category`, `oc_responsibility`, `oc_assignee`, `award_type`, `awards`, `file`, `file_tag`, `schedule`, `storm_assignments`, `storm_config`, `storm_group`, `invite`, `password_reset_link`, `vs_points`, `power_records`, `permissions`, `settings`, `credentials`, `accountability_strike`, `strike_type`, `participation_board`, `participation_exception`, `storm_attendance`, `poll_template`, `poll_instance`, `lastrank_sync`, `lastrank_review`, `season_reward_tier`, `rank_preview`, `update`, `vs_week_minimum`, `donations`, `donation_week_minimum`, `schedule_translation`

When adding a new entity type, also add it to the `ENTITY_LABELS` (and `ENTITY_LABELS_PLURAL` if applicable) maps in `static/activity.js`.

## OCR backend (cloud vs local)

Two backends ship in this repo. The active one is stored in
`settings.ocr_backend_mode` (added in migration 032) and surfaced to
templates via `PageData.OCRBackendMode`.

| Mode | When to use | Picks the screen | Requires |
|---|---|---|---|
| `cloud` (default) | Hosted deployment | Auto-detects | GCP credentials in DB + Vision API enabled |
| `local` | Self-hosted, no Cloud Vision | User picks per batch | The `lastwar-ocr-service:local` Docker image (PaddleOCR sidecar) |

`scripts/install.sh` asks the operator (or takes `--ocr local`). When local is selected it:
1. Writes `OCR_BACKEND_MODE=local` and `COMPOSE_FILE=docker-compose.yml:docker-compose.local-ocr.yml` to `.env`.
2. Leaves the database alone: the app reconciles `settings.ocr_backend_mode` and the default
   `cv_worker_url = 'http://ocr-local:8080'` from the env var on startup
   (`reconcileOCRBackendFromEnv`). A host-side `sqlite3` write raced the in-container
   migrations and left root-owned `-wal`/`-shm` files, which is why none remains.
3. The `docker compose up -d` brings up the `ocr-local` sidecar service defined in `docker-compose.local-ocr.yml`.

There is no prompt on update: an install whose `.env` predates the setting gets
`OCR_BACKEND_MODE=cloud` written silently, because a prompt inside an updater is what makes it
unautomatable.

Handlers should call `ProcessImages(ctx, files, category)` (in
`image_processing.go`), which dispatches on `LoadOCRBackendConfig()` to one
`postProcessBatch` for both backends (an ID-token client in cloud mode, plain HTTP
for the sidecar). `ProcessImages` sends `category` **only in local mode** — the VS
upload keeps cloud auto-detection, so a stray screenshot in a batch is read for what
it is. `ProcessImagesForCategory` sends it in both modes, for a feature where every
frame must be read as one category (the participation import: the service never
auto-detects a mail). Don't hand-roll the dispatch in new handlers.

**The wire contract is versioned** (canonical text: `lastwar-screen-definitions`
README → Wire contract v1). `ocrContractVersion = 1`: every request writes
`schema_version`, `decodeWorkerResponse` reads a missing one as 1 and refuses any
other, and a 4xx carrying `{error, code}` comes back as `*OCRServiceError` whose
message is the service's own sentence. Before relying on a capability, ask
`ocrServiceInfo(ctx)` — `/health` through the same client, cached five minutes per
(mode, URL), successful answers only; `*OCRUnreachableError` means "try again", a
service with no `schema_versions` reads as v1 with the 23 ranking categories.
`OCRPlayer` carries the v1 additions `rank`, `rank_inferred`, `score_unread` so the
archive keeps them.

These return `(CVWorkerResponse, *OCRDiagnostics, error)`. The worker
response is read by `decodeWorkerResponse`, which expects the
`{"results": {...}, "diagnostics": {...}}` envelope (a missing top-level
`results` key is an error). The `diagnostics` block is
persisted opaquely as `diagnostics.json` in the OCR archive (alongside
`response.json`) and parsed into the lean `*OCRDiagnostics` only to build the
one-line activity-log summary via `summarizeOCRDiagnostics` (`nil` /`""` when
the OCR service returns no diagnostics — always nil-check). It is treated as an
opaque blob for storage, so OCR-side schema changes need no Go change.

### OCR service deploy ordering

The OCR service releases first: a tag deploys its production, and an app release that needs
a capability is tagged only once production runs it (v2.1.0's mail import needs OCR v1.0.0).
An older service still works for everything it can do — the app asks `/health` before using a
capability and refuses readably. The app also requires the response-envelope format
(`decodeWorkerResponse` treats a missing top-level `results` key as an error). Deploy accordingly:

- `lastwar-ocr-service` must be deployed **before or simultaneously with** the
  Alliance Manager app.
- Rolling `lastwar-ocr-service` back to a pre-envelope version while the app is
  on the current version will cause OCR imports to fail.
- The backward-compat shim that tolerated the old flat response was
  intentionally removed in Epic 42.

`category` is required for local mode. Allowed values are the OCR service's
categories (its `/health` lists them) — `monday`–`saturday`, `weekly`, `power`,
`kills`, `donation_daily`, `donation_weekly`, the 12 `<category>_<period>` keys for
Alliance Contribution, and from OCR service v1.0.0 the three mails
(`alliance_exercise`, `zombie_siege`, `desert_storm`). The upload UI's "Image
Category" dropdown enumerates the ranking ones; the mails belong to the
participation import.

Why local mode requires manual selection: PaddleOCR's English model
can't reliably read Last War's stylised header text
(`STRENGTH RANKING`, `ALLIANCE CONTRIBUTION RANKING`), so the page-
identification stage isn't trustworthy. Body OCR (player rows, scores,
tab labels) is comparable to Cloud Vision; that's enough for extraction
once the user supplies the screen + tab.

## Mobile API (`/api/mobile/*`)

Serves the Android scanner (`lastwar-android-scanner` repo), a separately released client: the
JSON here is a versioned contract with its own tests (`mobile_api_test.go`), never a web
handler's internal shape.

**Permissions are live.** `mobileBearerMiddleware` checks the token (signature, issuer, the
account still active, minted after the last password change), then loads the user with
`loadUserFromDB` and stores it under `authUserKey` — the session path's key — so
`getAuthUser`, `requirePermission` and `userHasPermission` work exactly as on the web. The
token's permission claims stay in the token and the login response for old clients but are
**never read for authorization**: a rank change or a matrix edit takes effect on the next
request. Gates use real `RankPermissions` keys (`requirePermission`, or `requireAnyPermission`
for an any-of gate).

**No `db` call inside an open transaction.** A mobile write that needs a permission (or any
other `db`-level read: `isOwnAlliance`, `logActivity`, …) resolves it **before** `db.Begin()`
and passes a plain boolean into the shared write; the pool's one connection belongs to the
transaction until it ends (see "One DB connection" below).

**The contract reports itself.** `GET /api/mobile/capabilities` answers `api_version`,
`app_version`, `stores` (`{"<store>": {"read", "write"}}`, computed live for the caller) and
`commit_categories` (`{"<category>": bool}`); login also carries `api_version`. Changes are
**additive only**: `api_version` rises when the capabilities grow, and clients test the maps'
keys, not the number. The scanner parses with `org.json`'s `opt*` accessors, which ignore
unknown keys; a client that rejected them would need a version gate instead. A server that
answers 404 on capabilities speaks contract 1 (login, members, preview, commit; categories
`monday`–`saturday`, `power`, `kills`).

**Adding a store** (checklist step 9): declare it in `mobileStores()` (`mobile_stores.go`) —
its tables, read/write permissions and routes; routes are registered from the registry by
`registerMobileRoutes`, wrapped in `demoBlock` and the bearer middleware. Add each route's row
to `demoBlocked` (`demo_mode_test.go`), its row to the table below, and its bullet to
`docs/FEATURES.md`. `mobile_stores_test.go` fails the build if a table of a migrated database
is neither a store's nor in `mobileExcludedTables` with a reason, if a registered
`/api/mobile/` route is undeclared or not demo-blocked, or if a gate names a key that is not a
`RankPermissions` JSON tag.

| Method | Path | Handler | Gate (live) | Purpose |
|---|---|---|---|---|
| POST | `/api/mobile/login` | `mobileLogin` | rate-limited | Issue JWT |
| GET | `/api/mobile/members` | `getMobileMembers` | any user | Roster + aliases for client-side resolution |
| GET | `/api/mobile/capabilities` | `getMobileCapabilities` | any user | What this server accepts, for this caller |
| POST | `/api/mobile/preview` | `mobilePreview` | `manage_vs_points` or `manage_members` | Resolve scanned entries to members; returns matched/unresolved split |
| POST | `/api/mobile/commit` | `mobileCommit` | as preview; per record by category | Persist confirmed scan data + optional alias mappings |
| POST | `/api/mobile/members/attributes` | `mobileMemberAttributes` | `manage_members` | Troop level, squad type, profession; only the fields sent change |
| POST | `/api/mobile/roster/changes` | `mobileRosterChanges` | `manage_members` | Officer-confirmed rank, rename, join, rejoin, leave |
| GET | `/api/mobile/prospects` | `getMobileProspects` | `view_recruiting` | Prospects' game-read fields, for matching a scanned profile |
| POST | `/api/mobile/prospects` | `postMobileProspect` | `manage_recruiting` | Update by `prospect_id` (fields sent only), or create — 409 with the id on a same-name, same-server duplicate |
| GET | `/api/mobile/season-hub` | `getMobileSeasonHub` | `view_season_hub` | Active season, trackables, accepted categories |
| POST | `/api/mobile/season-hub/contributions/preview` | `mobileContributionsPreview` | `manage_season_contributions` | Resolve contribution rows (no OCR — the phone read them) |
| POST | `/api/mobile/season-hub/contributions/commit` | `mobileContributionsCommit` | `manage_season_contributions` | Save rows + aliases; the web import's target, resolution and upsert (`contributionTarget`, `resolveContributionRows`, `saveContributionTx`) |
| GET | `/api/mobile/season-hub/war` | `getMobileSeasonWar` | `view_season_war` | The active season's factions, alliance rows (tag, server, faction, relationship) wars (date, role, status) and Trade Posts (key, name), to match what the phone reads |
| POST | `/api/mobile/season-hub/war/observations` | `postMobileSeasonWarObservations` | `manage_season_war` | `{captured_at, alliances: [{tag, server, name?, faction_key?, power?, member_count?, group_rank?, top10_thp?, top5_thp?, top3_thp?, resource_total?, war_rank?}], own?: {resource_total, war_rank?}, cutoffs?: [{rank, resource_total}], trade_posts?: [{post_key, owner_season_alliance_id? \| (owner_tag, owner_server)}]}` → `season_opponent_observations`, `season_resource_observations`, `season_rank_cutoffs`, `season_trade_post_observations` (an owner the season does not list is kept as its label) (source `mobile`) for the active season; tag AND server, an alliance the registry lacks lands in `errors[]` (never minted from a phone); a known one without a season row gets one; a faction key sets its faction |
| POST | `/api/mobile/season-hub/war/results` | `postMobileSeasonWarResults` | `manage_season_war` | `{captured_at, wars: [{war_id \| (battle_date, role), outcome, participant_count?, resource_result?}], faction_battles: [{battle_date, alliance_tag, alliance_server, opponent_tag?, opponent_server?, role, outcome}]}` — result columns only (the status stays the officers'), faction battles source `mobile`; per item written / unchanged / `errors[]` |
| GET | `/api/mobile/season-hub/land` | `getMobileSeasonLand` | `view_season_land` | The active season's Land rules, level table and current holdings (derived from its events) |
| POST | `/api/mobile/season-hub/land/events` | `postMobileSeasonLandEvents` | `manage_season_land` | `{captured_at, events: [{area_id, name, kind, level, action, at}]}` appended (source `mobile`), the web form's validation (`normaliseLandEvent`); per event `written`, `unchanged` (same area, action, instant) or `refused` |
| GET | `/api/mobile/participation/types` | `getMobileParticipationTypes` | `view_` or `manage_participation` | Tracked types, absence rule, mail category, trackables |
| POST | `/api/mobile/participation/preview` | `mobileParticipationPreview` | `manage_participation` | Rows the phone read (OCR wire shape, per frame) → the web import's answer |
| POST | `/api/mobile/participation/import` | `mobileParticipationImport` | `manage_participation` | Frames (multipart, the web import's limits) → the same answer |
| POST | `/api/mobile/participation/occurrences` | `mobileParticipationOccurrence` | `manage_participation` | Create the occurrence a board hangs on (the web body) |
| PUT | `/api/mobile/participation/boards/{eventID}` | `mobileParticipationBoardPut` | `manage_participation` | Entries and values only; roles, result, notes and exceptions kept |
| GET | `/api/mobile/vs-league/current` | `getMobileVSLeagueCurrent` | `view_vs_points` | Active season, current week date, the current week's game-read fields, days and bracket |
| POST | `/api/mobile/vs-league/week` | `postMobileVSLeagueWeek` | `manage_vs_points` | Week fields, days and bracket in one transaction (`upsertLeagueWeekTx`, `saveLeagueDaysTx`, `replaceLeagueMatchupsTx`, shared with the web); 409 with no active season |
| POST | `/api/mobile/train-logs` | `postMobileTrainLog` | `manage_train` | Date, type, conductor, VIP; a retry within 10 minutes returns the first log (`duplicate`). Shares `writeTrainLogTx` with the web create and update |
| POST | `/api/mobile/alliance-stats` | `postMobileAllianceStats` | `manage_allies` | Alliance ranking observations → history (source `mobile`) and registry identity; 409 until `alliance_tag` is set |

### Roster writes (`roster_apply.go`)

Rank change, rename, archive, add and rejoin are **shared primitives** — the member modal,
the former-member edit, LastRank's commit and review queue, and the mobile roster route all
call them, so a rename means one thing everywhere: `renameMemberTx` makes the old name a
global alias through the alias helper (re-pointing an existing one; a change of case alone
writes none) and drops an OCR alias spelling the new name. `applyArchive` takes the leave
reason (`leaveReasonLastRank`, `leaveReasonSeen`, or the officer's). The attribute diff
wording is `memberAttributeChanges`, shared with My Profile.

The mobile roster route takes **confirmed** changes only: every change carries the value the
officer saw (`from`) and is refused if the roster no longer holds it, so a stale or blind
change can't land. A batch runs in one transaction, each change checked against the roster
as the batch has left it; a refused change is reported in `results[]` and doesn't stop the
others. A `join` must resolve to nobody (tiers 1–3) — a former member's match points at
`rejoin`. Squad type, profession and troop level are validated against the modal's lists
(`ValidSquadTypes`, `ValidProfessions`, the keys of `TroopTierMinHQ`), and troop level never
goes down; the web paths keep accepting what they accept.

### Commit categories (`mobileCategories`, `handlers_mobile.go`)

Each record is checked against its category's permission — the gate of the web page that
writes the same data — resolved before the transaction; a denied record lands in `errors[]`
and the rest of the upload saves.

| Category | Writes | Needs | Rule |
|---|---|---|---|
| `monday`–`saturday` | `vs_points` day column | `manage_vs_points` | upsert into the week |
| `weekly` | `vs_points.saturday` | `manage_vs_points` | Saturday = total − Mon–Fri (`saturdayFromTotal`, shared with the web preview); never from an incomplete week |
| `power`, `hero_power`, `squad_power` | their history tables | `manage_members` | > 0, change-only |
| `kills` | `kill_history` | `manage_members` | ≥ 0, change-only |
| `hq_level` | `hq_level_history` | `manage_members` | ≥ 1, never below the latest (a lower reading is a misread) |
| `profession_level` | `profession_level_history` | `manage_members` | ≥ 1, change-only |
| `donation_daily`, `donation_weekly` | `donation_readings` (`today` / `week` half) | `manage_members` | ≥ 0, dated by `captured_at`'s game day; see "Donations" below |

A record may name a **former member** (rank `EX`): the reading is true history, dated by
`captured_at` / `week_date`. Only a `member_id` that names no member row is refused. The rule
(owner, 2026-10-19, private-docs 302): **anywhere data is historical and dated accepts a former
member** — this commit, the mobile season contributions commit and the donation day entries (and
their CSV preview's match) all do. Writes of current state (member attributes, roster changes) and
an undated manual kill entry still refuse one.

Days follow the VS page's `manage_vs_points`, not the web import's stricter `manage_members`, so
an officer who can type days in can upload them. A new category is a row in `mobileCategories`
(and, for a member history, in `memberStats`); capabilities' `commit_categories` follows.

### Roster shape (`MobileMember` — see `models.go`)

Both `getMobileMembers` and `mobilePreview` return members in this shape. Active members only;
`GET /api/mobile/members?include_former=true` adds former members (`"rank": "EX"`), which a
roster `rejoin` names, and needs `manage_members`.

```json
{
  "id": 42,
  "name": "ShodiWarmic",
  "rank": "R5",
  "troop_level": 11,
  "squad_type": "Tank",
  "profession": "Engineer",
  "aliases": [
    {"alias": "ShodiW", "category": "personal"},
    {"alias": "Shodi",  "category": "global"}
  ]
}
```

`aliases` is **scoped to the requesting user**: each entry is either the current user's `personal` alias, or any user's `global` / `ocr` alias. Other users' personal aliases are filtered out by the `LEFT JOIN` clause in `loadMobileRoster`:

```sql
LEFT JOIN member_aliases a
  ON a.member_id = m.id
  AND (a.user_id IS NULL OR a.user_id = ?)  -- ? = current user
```

If you add a new alias category that should be visible to mobile clients, update `loadMobileRoster` and the `MobileAlias` struct accordingly. Don't widen the `WHERE` clause to include other users' personals — the scanner uses these for on-device name disambiguation and including personals from other users would leak private mappings.

### Wire format for `/api/mobile/preview` entries

Scanner → backend payload is `{name, score, category}` per entry, plus an optional
`captured_at` (RFC 3339: when the phone read the screen) — **no `candidates[]` array**. The
preview echoes `captured_at` from the request; the commit dates a member-stat record by it
(`parseCapturedAt`: refused more than 10 minutes ahead or 30 days back, naming the phone's
clock; absent means now). A donation half is filed on `captured_at`'s game day
(`parseDonationCapturedAt`: the same window, plus the reset window; absent means now). VS days are keyed by `week_date` and take no time. The scanner runs its own crash-token disambiguation (using the cached roster + the same Exact → Personal → Global → OCR alias hierarchy as `resolveMemberAlias`) before sending. The backend's `resolveMemberAlias` runs once per received name as a final safety net, but cannot fix a wrong score because by the time the entry hits the API only one `(name, score)` pair survives.

This intentionally differs from the OCR-service path, which sends `candidates[]` because it has no roster access. Both paths converge on the same backend disambiguation rules — see the "Name resolution" section of `lastwar-screen-definitions/README.md` for the canonical algorithm both implementations must agree on.

### Activity logging

`mobileCommit` writes one activity row per store per upload — `vs_points`, `power_records`,
`kill_count`, entity types shared with the web import — not one per record; each alias it saves
gets its own row through the alias helper. New mobile endpoints that write data log with
their web path's entity type and action, details ending "via mobile".

### Week date normalization

The server is authoritative on `week_date`. `mobileCommit` snaps every submitted value to the game-time VS-week Monday (UTC−2 fixed offset) via `normalizeToGameWeekMonday()` on ingest, overwriting whatever the client sent. Scanner clients need not compute the correct game-time Monday themselves — any Monday within ±3 days of the correct week is corrected server-side. (The `lastwar-android-scanner` repo should still compute it consistently so its local previews bucket the same way as the committed data.)

## LastRank integration (`/api/lastrank/*`)

Enrichment from the unofficial `lastrank.fun` `/v1/` API. All upstream calls go
through the **`internal/lastrank` package**, which owns a single package-level
`rate.NewLimiter(1/sec)` (shared across all callers — the volunteer-run service
must never see more than 1 req/sec) and a 10s-timeout client.

**The base URL, both HTTP clients and the limiter are unexported**, and every
exported fetch goes through the package's `do`. That is the point of it being a
package rather than a file: in one `package main` the limiter was a var any of
eighty files could sidestep. Nothing outside can now issue a request that skips
the politeness budget, and there is no reason to add an escape hatch. CI's
**"LastRank host isolation check"** greps for the host outside the package as a
cheap early warning; the compiler-enforced boundary and the package tests
(`client_test.go` — request counts per strategy, limiter pacing) are what actually
carry the invariant.

Wire structs use pointers for every nullable field and are the package's exported
return types; `internal/app/lastrank_map.go` is the only place that turns one into
an app-facing payload from `models.go`. The boundary is one-directional —
`internal/lastrank` must never import the app. Never return a raw upstream error to
the client: log with `slogLastRank` and return a generic message.

Two phases, both manual-trigger only:
- **Phase 1** (`/preview` → `/commit`): one `fetchLastRankAlliance` GET, matched
  to the roster via `resolveMemberAlias`. Power/hero/HQ apply automatically; rank
  diffs and **name changes** (matched-via-alias, name ≠ roster primary) are
  review-only; unmatched names → global alias / rename / add; members absent or
  unranked on LastRank are offered for archive (default off). Member
  `lastrank_public_id` is captured here.
- **Phase 2** (`/player` per member, then `/finish`): browser-driven loop,
  oldest-`lastrank_synced_at` first so an interrupted run resumes. Each player
  refreshes kills + power + hero + HQ + avatar from the one record. `/player`
  writes are deferred-logged — `/finish` writes the single `lastrank_sync`
  activity row. Prospect lookups (`/prospect`, `/prospect/finish`) mirror this.

**NAP ladder sync** (`/api/allies/nap/*`) follows the same three-phase shape:
`/refresh` (one ladder call, writes the registry + history) → per-alliance member counts (member
counts are NOT on the ladder endpoint, only on the per-alliance detail record, so each costs its own
upstream call at ~1/sec) → `/finish` (one activity row). Phase-2 writes are deferred-logged. It gives
per-item progress, an interrupted run keeps what it wrote, and it never blocks one request for ~15s.

> **The bulk phase runs SERVER-SIDE** as the `nap_members` job (`jobs_nap.go`), not as a browser
> loop — as do the Members extended sync and the External Alliances gather. The three
> byte-identical `.lr-prog-*` / `.ext-prog-*` / `.nap-prog-*` CSS blocks were consolidated into
> **`job-progress.css`** (`.job-progress` / `.job-prog-row` / `.job-prog-name` / `.job-prog-status`,
> states `queued|active|done|skip|err`), driven by `JobProgress.attach()`. Use those classes for any
> per-item progress list — don't invent a fourth progress mechanism, and don't reintroduce the
> per-page prefixes. `/api/allies/nap/member` still exists as the single-alliance endpoint the job's
> `Step` shares with the HTTP path.

**The one sanctioned browser-driven loop** is the Scout Report's extended pass
(`static/alliance-report.js`). It is a deliberate exception to the server-side-jobs rule, for two
reasons that don't apply to any other flow:
1. `jobKind.New` takes only a `jobActor` — the framework has **no per-run target**, and every other
   runner derives its work from the DB. "Report on *this* alliance" can't be expressed without
   changing the framework.
2. `background_job_items.label` persists one row per item, which would write every opponent player's
   name into the database — exactly the data the report exists to *not* store.

It still reuses `job-progress.css`, and pacing is enforced server-side by `internal/lastrank`'s shared limiter, so the
client cannot outrun the politeness budget however fast it iterates. Don't "fix" it into a job.

**Fetch strategy** (`internal/lastrank/client.go`): `GET /v1/players/{id}` is the cheap
cached read; `POST /v1/players/{id}/enrich` re-derives the player from LastRank's
most recent scan — **it does not query the live game** — and is slow enough to need
a separate 25s-timeout client. The freshness ceiling is therefore LastRank's scan
cadence, not our polling rate: enriching more often than they scan returns the same
reading, so tightening `lastRankEnrichMaxAge` buys nothing. The enrich response is
also **not** a superset of the GET — it nulls `origin_server_id` and `power_detail`.

Bulk paths use `lastrank.PlayerBulk(ctx, id, maxAge)` (GET, upgraded to enrich only
if `last_enriched_at` is older than `maxAge`); the app wrapper `lastRankPlayerBulk`
supplies `lastRankEnrichMaxAge()`. **The package clamps `maxAge` to at least
`lastrank.MinEnrichAge` (1h)** — a caller passing zero cannot turn a roster sweep
into an enrich per member, which is a constraint the package owns rather than one
every call site must remember. `getPlayer` / `enrichPlayer` are unexported, so
`PlayerBulk` and `PlayerFresh` are the only two strategies.

Single prospect lookups use `lastrank.PlayerFresh` (always enrich + GET fallback) —
that is its documented purpose, and it is why it must never be used over a roster.
Never bulk-enrich the whole roster: it's slow and abusive to the volunteer service.

`lastrank.EnrichTimeout` (25s) is exported so a handler wrapping a bulk fetch can
assert at **compile time** that its own ceiling clears it —
`handlers_alliance_report.go` does exactly that with a `const _ = uint(...)`, so
lowering `allianceReportEnrichTimeout` below enrich + the limiter's one-second slack
fails the build instead of silently cancelling the re-pull it asked for.

**Adding a global alias** uses `addGlobalAliasOverwritingOCR`, a wrapper over the one
alias helper (`saveAliasTx`, see "Alias writes go through `aliases.go`"): a global write
replaces any same-named OCR/global alias so global wins over background OCR, leaves
per-user personal aliases alone, and logs the change inside the LastRank transaction.

## Scout Report (`handlers_alliance_report.go`)

A member-by-member report on an **outside** alliance — the Scout Report tab on
`/external-alliances`. Two endpoints, deliberately asymmetric:

| | Route | Cost | Writes? |
|---|---|---|---|
| Basic | `POST /api/external-alliances/report` | 1 upstream request, whole roster | alliance stats only |
| Extended | `GET /api/external-alliances/report/player` | 1 per member | **nothing** |

**The member data is NEVER persisted.** It is scouting data about players in somebody else's
alliance; the app keeps no shadow roster of them. The rows live in the browser tab and are
exported from there. Adding a table for them would be the wrong fix for any feature request
that seems to want one.

**Three rules that must hold:**

1. **The roster fetch is POST, not GET** — it writes (registry stats, a history datapoint, an
   activity row), and the CSRF check skips GET/HEAD/OPTIONS. The per-player step is a pure
   read and stays GET.
2. **The extended pass uses `lastRankPlayerBulk`** (`lastrank.PlayerBulk`) — the shared bulk strategy: cheap cached
   GET, upgraded to a live enrich only when the record is older than `lastRankEnrichMaxAge`.
   Scouting on stale figures is worse than useless, because it invites planning against a
   version of the alliance that no longer exists.

   The cost is **variable and can be large**: a well-tracked alliance is nearly all cached
   GETs, while one nobody has looked at can need an enrich per member (25s ceiling each, plus
   the 1/sec limiter). That is contained by the pass being opt-in, cancellable mid-run, and
   reporting `enrich_status` per row so a 20-second row reads as "refreshed live" rather than
   as a hang. The handler ceiling is `allianceReportEnrichTimeout` (30s) — it must stay above
   `lastrank.EnrichTimeout`'s 25s, or it would cancel the very re-pull it asked for.

   This is the one bulk path over players we do **not** own, so it is also the one most
   exposed to the volunteer service. Don't widen it — no auto-run, no scheduled variant, and
   never `lastRankPlayerFresh` (which enriches unconditionally).
3. **The alliance save NEVER mints a registry row.** `saveReportAllianceStats` resolves an
   *existing* row (by `lastrank_id`, then by tag — **backfilling `lastrank_id` before the
   write**, since `storeNAPAllianceSnapshot` resolves by that column alone) and otherwise saves
   nothing, reporting `in_registry:false` so the UI can offer to add it. Deliberately not
   `findOrCreateExternalAllianceTx`: looking an opponent up must not grow the registry. A
   same-tag row carrying a *different* `lastrank_id` is treated as untracked — tags are
   reusable, and retargeting it would overwrite an unrelated alliance's stats.

Our own alliance is handled by the `IsOwn` branch (Rule 2 → no registry row; the datapoint
lands in the `is_own` series), and the activity row is written **only when something actually
changed** — a report on unchanged numbers is a pure read.

> **`last_seen_at` is a SCAN timestamp, not player activity.** It is when lastrank scanned
> that player from the game — the as-of date of the data — while `last_enriched_at` is when
> the enrich endpoint was last *called* on them (a record of our polling, not of the game).
> Members of one alliance are scanned together, so their timestamps cluster within seconds of
> each other and of the alliance's own.
>
> The report column is therefore labelled **"Scanned"**, and there is deliberately **no
> "last active" filter** — one would let an officer write off a live player as dormant on the
> strength of scan scheduling. The `// game-side "last active"` comment in the client
> that seeded this misreading has been corrected; don't reintroduce that framing. If a genuine
> activity signal ever appears upstream, that is what such a filter should key on.

**Extended filters only exist once extended data does.** The profession / kills / origin chip
rows (`.rep-ext-row`) are hidden until the first extended row lands and are reset when a new
basic report starts — a stale extended filter left active over a basic report would silently
hide rows with no visible chip explaining why. Rows still awaiting their lookup legitimately
fail an extended predicate and drop out mid-run; that is correct, and it is the reason the
chips stay hidden beforehand rather than matching nothing.

> **`members[]` is sparse upstream, and that is not a bug.** `GET /v1/alliances/{id}` returns
> only players LastRank actually holds a record for — a function of who has been looked up
> there, not of the alliance's real size. Verified live 2026-08-18: our own alliance returned
> 99 members (`cur_member` 91 — it includes recently-departed players), while `Clts`
> (`cur_member` 67) returned **0** and `WARK` (24) returned **1**. `member_limit` does not
> change this, and `GET /v1/global/players?alliance_abbr=` agrees (0 rows for `Clts`), so
> there is no alternative endpoint to switch to. `POST /v1/alliances/{id}/enrich` does exist,
> but it returns only the alliance *profile* (`gift_level`, `create_time`, `engagement_point`)
> and no `members[]` — verified live 2026-09-03 — so it is no answer to this either.
> The UI states this explicitly rather than rendering an empty table, because an unexplained
> empty result reads as a broken lookup and invites pointless retries. Don't "fix" it by
> hunting for another endpoint; do preserve the empty-state explanation.

**Alliance search: two strategies, one endpoint.** `GET /api/external-alliances/search` takes a
`scope` param, and both branches return `[]VSLeagueAllianceSearchResult`:

| `scope` | Upstream | Use |
|---|---|---|
| *(default)* | `/v1/global/alliances?search=&server_id=` | Registry add/edit modal — strict server, fuzzy name, carries power/kills |
| `any` | `/v1/search?kind=alliance` | Scout picker — the site's own relevance search, **every server**, no power |

**The scout picker must never assume our server.** VS Duel League is cross-server, so the
opponent an officer is looking for is usually *not* on our server — filtering to it hides
exactly the alliance they want. The two upstreams also rank differently: `/v1/global/alliances`
substring-matches names sorted by power, so searching `cROw` surfaces "Crowned Vengeance" and
"NeCROWmancers" above the real tag match, while `/v1/search` returns the tag hits the site's
own search box shows. `/v1/search` returns `power` as **null on every hit** (verified live
2026-09-03, 20 of 20) — that's why `Power` stays a nil pointer rather than 0, and why a picked
hit resolves its details on the follow-up by-id fetch. `/v1/search/suggest`, which the site's own
dropdown uses, *does* populate `power` and `member_count`; switching to it is tracked, not done.

Because a tag search routinely returns the same tag on 20 different servers (verified live:
`cROw` → 20 hits, 20 distinct servers), **the server number is the only disambiguator** — keep
it first in the picker's meta line, and keep `mapLastRankSearchHits` dropping `kind != "alliance"`
and id-less rows.

> Careless probing of `lastrank.fun` **will trip Cloudflare's bot challenge** (an HTML
> "Just a moment…" page, not JSON). Always send the `User-Agent` that `lastRankDo` sets and
> keep to ~1 req/sec — the limiter does this for app traffic, but hand-run `curl` checks
> bypass it entirely.

## Name matching — the folded fallback tier

`resolveMemberAlias` (`handlers_vs_import.go`) resolves in three tiers: exact name →
alias hierarchy (personal → global → OCR) → **accent-folded**. Tier 3 exists because
SQLite's `LOWER()` and the `NOCASE` collation are both ASCII-only, so a roster
`Pàcha` never matched an incoming `Pacha`. In the LastRank sync that miss cost
twice: the member landed in "Unmatched names" *and* in "Possibly left the alliance",
inviting an officer to archive an active member over a stray accent.

`foldName` (`namematch.go`) is the Go counterpart of `window.foldSearch`
(`static/global.js`) — NFD, drop `unicode.Mn`, lowercase. **Keep the two in sync**,
or client-side search and server-side matching disagree about what is the same name.

Two rules for tier 3:

1. **A folded key reaching two or more distinct members is NO match.** Guessing
   would silently attribute one player's stats to another; leaving the row unmatched
   puts it in front of an officer. `foldedNameIndex.lookup` enforces this.
2. **Build the index once per batch.** `resolveMemberAlias` is called once per
   incoming row inside loops over the whole roster, so a tier 3 that rebuilds per
   lookup is O(N²) queries on the single DB connection. Bulk callers use
   `buildFoldedNameIndex` + `resolveMemberAliasWithIndex(tx, name, userID, idx)`;
   plain `resolveMemberAlias` keeps the old signature and builds on demand (only on
   a tier 1/2 miss) for genuine one-shot callers. Existing bulk sites: the LastRank
   preview, `mobilePreview`, the OCR import, the contributions import, and the CSV
   import. `namematch_test.go` guards the no-rebuild contract.

**One caller skips tier 3 on purpose:** the participation board import resolves through
`resolveMemberNameOrAlias` (tiers 1–2 alone). Its automatic matches are not reviewed
name-by-name, and a wrong one credits one member with another's result — so there a
near-miss stays unmatched for an officer to pick. Don't "fix" it back to the full engine.

Folding is **strictly additive** — it only runs after tiers 1 and 2 miss, so it can
turn a miss into a match but never change an existing match.

**Avatars** are hotlinked from the game CDN (`lastwar-cdn.akamaized.net` /
`lastwar-cdn.lastwarapp.net`) — built via `buildPlayerAvatar()` in `global.js`
with host failover (Members, Recruiting and the sidebar user tile all use it). These hosts MUST be in the reverse-proxy CSP `img-src`
(`deploy/Caddyfile`, the one template: `scripts/install.sh` renders it, and
`scripts/manage.sh update` re-renders a deployed file whose revision is lower — so a CSP
change there needs the revision bumped, or no existing install receives it). Without them
avatars are blocked in production (they work in dev because there's no proxy CSP) and fall
back to initials.

**Two rules that must hold for every history write from LastRank:**
1. **Staleness** — only insert if LastRank's capture date (`last_seen_at` /
   `captured_at`) is strictly newer than our latest `recorded_at` for that
   member+metric (`lastRankCaptureNewer`), compared as parsed `time.Time`, never
   as strings (ISO `T`/`Z` vs SQLite space form mis-sorts lexically). HQ never
   regresses (only apply if higher).
2. **Capture date as `recorded_at`** — inserted rows are stamped with the LastRank
   capture date (`lastRankCaptureToSQLite`), not the sync time, so the history is
   faithful and "stale never wins" falls out of the existing "latest by
   recorded_at" query for free.

**Datapoint provenance** — the history tables (`power_history`,
`hero_power_history`, `kill_history`, `squad_power_history`, `hq_level_history`,
`profession_level_history`) carry a
`source` column: `lastrank` | `ocr` | `csv` | `mobile` | `manual` (default
`manual`; pre-migration rows can't be reclassified). New write paths must stamp
their true source; `provenanceSource()` normalizes a client-declared origin. The
OCR-vs-CSV split is carried by a `source` field on the import commit payloads
(`upload.js`='ocr', `vs.js`='csv', roster `confirmMemberUpdates`='csv').

## History table source provenance

The `source TEXT NOT NULL DEFAULT 'manual'` column lives on these seven history
tables. Six are **member-level** — `power_history`, `hero_power_history`,
`kill_history`, `squad_power_history` (source added in `050_lastrank.sql`), and
`hq_level_history`, `profession_level_history` (created with the column in
`055_career_hq_history.sql`). One is **alliance-level** —
`alliance_stats_history` (`058_our_server_and_nap.sql`). It records how each row
was created:

| Value | Meaning |
|---|---|
| `manual` | Entered by an officer via the UI (also the default for pre-migration rows, which can't be reclassified) |
| `lastrank` | Synced from LastRank.fun (the per-player endpoint, or the per-server alliance ladder) |
| `ocr` | Extracted from an uploaded screenshot |
| `csv` | Imported via CSV file |
| `mobile` | Submitted by the Android scanner app |

Every new write path must stamp its true source; `provenanceSource()`
normalizes a client-declared origin.

**Scan and import writes to the member history tables are change-only.** They go through
`recordHistoryIfChanged` (`handlers_career.go`), which skips a value equal to the member's
latest row and reports it as unchanged; `memberStats` (`memberstats.go`) maps each commit
category to its table, column and minimum. The mobile commit, the VS import commit and the
Members CSV import use it — a repeat upload adds no rows. Its `at` argument dates a
reading (the mobile `captured_at`): the comparison is then against the latest row at or
before it, the row is inserted with that `recorded_at`, and later rows are left alone. No other history/state tables carry a
`source` column — don't assume one on tables outside this list, with one exception of a different shape:
`donation_readings` stamps `source` per row too, but it is one row per member, game day and half
(latest reading wins, `recordDonationReading`), not an append-only history — see "Donations".

> **`alliance_stats_history` is keyed on `external_alliance_id`, not
> `lastrank_id`.** LastRank is *a source, not a required service*: a datapoint may
> equally come from OCR, CSV, mobile, or an officer typing it in, and none of those
> have a `lastrank_id` — keying on it would make those rows unstorable and
> contradict the `source` column. `lastrank_id` is a nullable reference attribute,
> exactly as migration `057` specifies for the registry itself. Every ingest path
> must therefore resolve its alliance into `external_alliances` first (via
> `findOrCreateExternalAllianceTx`), which mints the subject key.
>
> **Our own alliance is the one subject with no registry row** — see the Rule 2 note
> below — so its series is identified by `is_own = 1` with a NULL
> `external_alliance_id`, enforced by a `CHECK`. Beware: `INSERT OR IGNORE` (used for
> capture idempotency) silently swallows `CHECK` violations too, so assert the
> registry id is valid *before* inserting rather than letting `OR IGNORE` mask a bug.

> **Two writers, two clocks — and change-only datapoints.** The ladder refresh
> (`insertLadderStats`) appends a row per ladder capture, carrying `power_rank` /
> `kills_rank`, stamped `recorded_at = <ladder captured_at>`. The NAP member gather
> uses the per-alliance DETAIL endpoint and appends via `appendDetailDatapoint`,
> stamped `recorded_at = <detail last_seen_at>` with ranks left **NULL** — a rank is
> a position within one ladder capture, and the detail endpoint has no ladder to
> rank against.
>
> The detail path writes a datapoint **only when power, kills and member_count all
> differ from the temporally preceding row**. A point identical to its predecessor
> carries no information: the series already says the value was that and has been
> since, so recording it again just inflates the history at whatever cadence the
> gather happens to run and makes "when did this change?" harder to read.
>
> The detail path must never touch `external_alliances.lastrank_captured_at`,
> `power_rank` or `kills_rank` — see migration 058 for why mixing the two clocks
> strands a row's rank at NULL forever. It guards on and writes `lastrank_seen_at`.
>
> **A third writer: the mobile route (`postMobileAllianceStats`), source `mobile`.** It writes
> change-only history datapoints (inserted `ON CONFLICT DO NOTHING`, so a same-second repeat is
> "unchanged", not a 500) and registry **identity** only — tag, name, server, through the
> server-strict `upsertExternalAllianceIdentityTx` (tags repeat across servers) — never the
> registry's power, kills, ranks, member count or `lastrank_captured_at`. Its datapoints are
> **history only**: the NAP view's three readers (`getNAP`'s capture date, `napMembersJob.Plan`'s
> key, `loadOwnLadderRow`) filter on `source = 'lastrank'`, so a newer mobile point can't move
> the capture date, starve the member-count backfill or replace our ranked row. A
> provider-agnostic view is private-docs 154. Our own alliance is recognised by
> `settings.alliance_tag` alone (the phone has no LastRank id), so the route refuses with 409
> while it is empty rather than registering us.

## Our own alliance must never be in `external_alliances` (Rule 2)

`external_alliances` is a registry of **external** alliances. It feeds the VS League
opponent picker, the prospect source-alliance field, and ally prefill — so a row for
our own alliance would let an officer pick their own alliance as a VS opponent.

This is an invariant to **enforce**, not merely maintain: "stop inserting" is not the
same as "not present". It is upheld at four points:

1. `findOrCreateExternalAllianceTx` refuses to mint a row whose tag is ours (an ally or
   prospect carrying our tag still saves — it just gets no registry link).
2. `cacheExternalAlliance` refuses to cache us (reachable by pasting our own LastRank
   URL into the VS opponent field).
3. `updateSettings` scrubs the registry when the LastRank alliance **id** changes — the
   new identity may already be cached from when it was somebody else. Deliberately
   id-only: scrubbing by tag on a settings save would let a tag typo delete an innocent
   alliance's row.
4. The NAP refresh re-asserts the scrub as a backstop.

Use `isOwnAlliance(lastrankID, tag)` for the test and `scrubOwnAllianceFromRegistry` for
the removal. Both sides of any comparison must be non-empty — an empty configured tag
matching a blank upstream `abbr` would brand a *foreign* alliance as us. Note the scrub
**detaches** ally/prospect references before deleting, unlike `deleteExternalAlliance`,
which refuses with 409 when an ally references the row (blocking would strand the
invariant).

> **HQ level & profession level are history-only.** There is no `members.level`
> column (dropped in `055`; seeded into `hq_level_history` first) and no
> `members.profession_level` column. "Current" HQ / profession level is the
> latest row in `hq_level_history` / `profession_level_history`, derived via a
> `ORDER BY recorded_at DESC LIMIT 1` subquery in the roster and profile queries
> — same pattern as power/hero/kills. The `Member.Level` / `Member.ProfessionLevel`
> JSON fields are populated from those subqueries. Manual edits (member modal,
> My Profile, CSV import, prospect accept) and LastRank sync all append rows;
> HQ never regresses (only a higher value is recorded).

## The update gate (`update_gate.go`, `handlers_update.go`)

The app's half of installing an update from the Admin page; the host update agent
(`scripts/lib/update-agent.sh`) is the other. They talk only through `data/update/` beside the
database, in line-oriented `key=value` files whose first line names their kind and format.

- **The gate is initialised straight after `initDB`**, before anything else that writes
  (`initUpdateGate`), then re-read every 2 s: `running` plus a `status` naming the same request,
  under two minutes old and not `kind=noop`, sets it. Under it `updateGateMiddleware` answers
  every mutating request 503 except `/api/login` and `/api/logout`; `startJob`, the LastRank
  scheduler and `checkLatestRelease` refuse; `trackLogin` counts its goroutine as a writer and
  writes nothing.
- **A new background writer must stand down under the gate**, or the agent's restore can lose its
  write: check `updateGateActive()`, or count itself in with `beginWrite`/`endWrite`.
- **The acknowledgement means stopped, not asked to stop.** `gate-ack` is written only when
  in-flight writes are zero and `drainJobs` reports the runner exited; `startJob` admits and
  `jobWG.Add`s under one hold of `jobMu` so a drain cannot miss a job.
- **A lapsed lease writes `gate-released` before the gate opens**, and a failed write keeps it
  shut. Outcomes reach the activity log once: `update_outcomes` (migration 084) and the activity
  row in one transaction, then `result-<id>` → `done-<id>`.

## Release check (`release_check.go`)

The daily "is there a newer release?" check behind Admin → Security & API → **About this
install and updates** and the admins' once-per-session toast. `startReleaseChecker()` starts it
in `Main()` beside the LastRank scheduler: a minute after boot, then hourly, it calls GitHub
only when `release_state.attempted_at` is over 23 hours old and any rate-limit reset GitHub
named (`next_check_after`) has passed. Rules that must hold:

- **`checkLatestRelease` is the one entry point.** The checker and `POST
  /api/admin/update/check` both go through it, and it refuses before any request under
  `UPDATE_CHECK=off` or `DEMO_MODE=true` — so the opt-out cannot be bypassed by a new caller.
  A `TryLock` keeps two checks from running at once.
- **`attempted_at` is written before the request**, so a failed or hung check waits a day too
  (the LastRank "three timestamps" lesson). `checked_at` is every answer GitHub gave (200 or a
  304 against the stored ETag).
- **`release_state` is a singleton table of its own** (migration 083, `CHECK (id = 1)`), not
  columns on `settings`, and is in `mobileExcludedTables` (app data, not game data).
- **The notes render as text** (`textContent`, `pre-wrap`, capped), never as markdown.

## Scheduled LastRank retrieval (`lastrank_schedule.go`)

Opt-in, off by default. A 15-minute ticker checks whether the current slot has been
crossed since the last **completed scheduled** run of each kind — derived from
`background_jobs`, so it self-heals across restarts with no extra state. A manual
run deliberately does NOT satisfy the schedule.

### The two numbers are coupled — do not tune one alone

The tick **interval** decides how often we look; the enrich **max age** decides, per
member, whether that tick actually re-pulls. At the 6h/21h default, ages of 6/12/18h
all fall under 21h, so only the 24h slot clears it:

| tick | age | enrich? | extended-sweep cost |
|---|---|---|---|
| 04:00 | 24h | **yes** | ~200 reqs, 10–40 min |
| 10:00 | 6h | no | **0 reqs** |
| 16:00 | 12h | no | **0 reqs** |
| 22:00 | 18h | no | **0 reqs** |

One enrich per member per 24h — a hard "refreshed within a day" guarantee — while
the 1-request alliance pull runs 4×/day so decisions reach the review queue within
6h. The legal band is `24 − interval < max_age ≤ 23`, computed by
`enrichMaxAgeBand` and enforced in `updateSettings`.

### Three timestamps, three questions

Conflating any two reintroduces a starvation bug:

| Column | Written | Used for |
|---|---|---|
| `lastrank_synced_at` | every attempt | **ordering** (always advances) |
| `lastrank_enriched_at` | only on `enrich_status: "fetched"` | **freshness filter** |
| `lastrank_attempted_at` | every per-player attempt | **scheduled backoff** |

`attempted_at` exists because Phase-1 commit paths also stamp `synced_at` — a commit
before a heavy tick would otherwise make the roster look freshly attempted. And
without it, a permanently `gated` member never advances `enriched_at`, stays due
forever, and is retried every tick — which is what stops the cheap ticks being
free. Prospects need no `attempted_at`: nothing else writes their `synced_at`.

**`TestScheduledSweepPlansNothingWhenNobodyIsDue` is the cost-model guard.** If the
pre-filter in `lastRankExtendedJob.Plan` regresses, every tick costs a full roster
of GETs and the tighter interval silently becomes more expensive than a looser one.

### Tiering

Scheduled Phase-1 (`jobs_alliance.go`) auto-applies **stats only** — staleness-gated,
provenance-stamped, append-only history that needs no human. Rank changes, renames,
unmatched names and archives always go to the queue and are **never** applied
unattended. It stamps `lastrank_public_id` but deliberately not `lastrank_synced_at`:
bumping that for the whole roster every 6h would scramble the extended sweep's
ordering. It resolves with `userID 0`, so no officer's private aliases influence an
unattended run.

## LastRank review queue (`lastrank_queue.go`)

Phase-1 **decisions** are durable: rank changes, name changes, unmatched names and
possible departures live in `lastrank_pending_changes` (migration 064) instead of
vanishing when the modal closes. Stats are deliberately NOT queued — power / hero /
HQ are staleness-gated, provenance-stamped, append-only history, so there is
nothing for a human to decide.

**Keyed on `(kind, subject_key)`.** A naive `(member_id, lastrank_public_id)` key
collides: `lastrankAllianceMember.PublicID` is a non-pointer `int`, so a missing
upstream id decodes to `0` and two unmatched entries without one would both key on
`('unmatched', 0, 0)`. Build keys with `lastRankSubjectKey` — the no-id case folds
the name through `foldName`, so a re-accented name can't mint a duplicate.

**Two kinds of "no".** `reconcilePendingChanges` re-opens a row when:
- the **fingerprint changed** (LastRank now proposes something different), or
- it was `deferred_once` and the **capture date advanced**.

Keying "not now" on the capture date *advancing* — rather than on any refresh —
means clicking Fetch twice in a minute doesn't evaporate the deferral. Proposals a
pull no longer makes are **deleted**: upstream withdrew them.

**Apply re-validates.** A queued proposal can be days old. Every apply goes through
the shared helpers in `lastrank_apply.go` (`applyRankChange` / `applyNameChange` /
`applyArchive` / `applyUnmatchedAction`), each of which reports whether it actually
changed anything. A proposal reality already overtook resolves as **superseded**,
not as a phantom success. Those helpers are shared with `lastRankCommit` on purpose
— two paths that both "apply a rank change" would drift, and the queue path is the
one nobody watches.

**Three alert surfaces**, all fed by `GET /api/lastrank/review/summary` and all
gated on `manage_members` — only someone who can act on a decision is told one is
waiting: the `lastrank-review` dashboard card (registered in `allowedCards` +
`CARD_META`), the Members-panel count badge, and a once-per-session login toast in
`global.js`. The toast reads its permission from a `data-*` attribute on
`#layout-config` rather than an inline `<script>`, which `script-src 'self'` would
silently block. Deliberately no nav badge — `nav-links` renders twice from one
block, so IDs there would collide.

**Unmatched names resolve one at a time.** Resolving one needs a per-row target
(which member, or "add as new"), and the request carries only one; a batch
containing an unmatched row is rejected rather than aliasing several different
LastRank players to the same member.

## Background jobs (`jobs.go`)

Four bulk flows run server-side rather than as browser loops: `lastrank_extended`,
`nap_members`, `ext_alliance_gather`, `prospect_refresh_transfer` /
`prospect_refresh_prospect`. Progress is persisted to `background_jobs` /
`background_job_items` (migration 063), so any browser can watch a run — and the
run survives the tab closing.

### THE RULE — read → fetch → write

`database.go` sets `db.SetMaxOpenConns(1)`. A `Step` that holds a rows cursor or an
open transaction across its upstream HTTP call waits forever for a connection that
can never be freed, and it **hangs the whole process silently** — no error, no log,
no panic. Every `Step` must be shaped:

```
read what you need (short query, cursor closed)
  → upstream fetch (NO db handle held, no open tx)
    → db.Begin() → write → Commit()
```

`syncOneMember`, `refreshOneExternalAlliance` and `refreshOneProspect` are written
this way and shared by both the HTTP handler and the job. `TestRunnerDoesNotHoldTheConnectionDuringStep`
guards the runner half: it hangs (rather than failing cleanly) if that regresses.

### Adding a flow

Implement `jobRunner` (`Plan` / `Step` / `Finish`) in a `jobs_<feature>.go` and call
`registerJobKind` from that file's `init()` — registration lives next to the
implementation, so adding a flow never touches `jobs.go`. Then attach the UI with
`JobProgress.attach()` (`static/job-progress.js` + `job-progress.css`).

**Gating: `Permission` for a single key, `Allow` for anything else.** `resolveJobKind`
prefers `jobKind.Allow` when set. Use it whenever the flow's HTTP surface gates on a
*disjunction* — the external-alliance gather is writable by `manage_allies` **or**
`manage_vs_points` — and pass the same predicate the handler uses (`Allow:
canManageExternalAlliances`). A single string silently can't express that:
`userHasPermission` resolves an unknown key to `false` via
`COALESCE(json_extract(...), 0)`, so the button renders for both manage ranks and the start
403s for everyone but admins. That was a live bug until the `Allow` predicate landed — if
you find yourself inventing a permission string, check it is a real `RankPermissions` field
first.

- **`Plan` must fully drain any cursor before returning** — the runner writes
  immediately afterwards.
- **Returning zero items is a success, not an error.** No items → no `Finish`, so
  no activity row. Idle ticks must not write audit noise.
- **`Step` returning an error records that item as `err` and the run CONTINUES.**
  One unreachable player must never sink a hundred-item sweep.
- **Order oldest-touched-first** so an interrupted run resumes rather than
  restarting. Advance the ordering column even for skipped items, or the sweep
  retries the same row forever.
- **`Finish` writes ONE summary activity row** for the whole run, not one per item.

### Operational notes

- **One job at a time, process-wide.** Every flow shares the same 1 req/sec upstream
  limiter, so a second concurrent run would only halve both rates while doubling
  contention on the single connection. A second start returns **409** naming the
  running kind and how long it has been going.
- **Restart handling**: `reconcileInterruptedJobs()` at boot marks any row still
  `running` as `interrupted` — that process is gone. No resume machinery exists or
  is needed, because re-running *is* resuming.
- **Shutdown**: `drainJobs` cancels and waits, bounded. An in-flight enrich has its
  own 25s ceiling and can outlast the drain; the boot-time reconcile is the backstop.
- **Retention**: `pruneOldJobs` keeps the newest 10 runs per kind and deletes item
  rows **explicitly** — `foreign_keys` is off app-wide so the schema's
  `ON DELETE CASCADE` never fires.
- **Scheduled runs** use `jobActor{UserID: 0, Scheduled: true}`; `logActivity` maps a
  non-positive id to `NULL` rather than a dangling `users(id)` reference.

## Schedule game rules live in one validator

`schedule_events` has **four** write paths — manual create, manual update, bulk
generate (`generateScheduleEvents`) and the Season Hub push
(`pushSeasonEventsToSchedule`) — and until Project 5 only the two manual ones applied
any game rule. A generated or pushed event could therefore sit on the calendar in a
state the same officer would have been refused by hand, which is worse than no
validation: the schedule is read by the whole alliance as if it were checked.

**Any new write into `schedule_events` calls `validateEventRules(q, typeRules,
eventCandidate{Date, Time, TaskForce}, excludeID)`** plus the level rule
(`handlers_schedule.go`). The date/time rules live behind it and nowhere else; the
level rule stays separate because its call timing is caller-specific — the update
path deliberately grandfathers a level the officer did not touch. All four write
paths go through `validateEventRules`, the generator included (it once called
`validateSystemEventRules` directly, which silently skipped any rule not keyed on
`is_system`). The candidate is a struct so a rule needing more than a date and a time
lives in the validator, not at a call site.

**Desert Storm is one type (`DS`) with a nullable `task_force`**, not two types (081).
Each task force fights its own battle, so a new DS row must name `A` or `B`, it is
always on a game-day **Friday** (the validator refuses any other weekday unless an
update leaves the date unchanged, worded like the cooldown rejections with the next
eligible date; the event modal and the recording screen show the same message under
the date field via `desertStormDayError` in `global.js` and disable saving — keep the
two texts identical), and a task force has at most one battle per date — the validator names that rule, and a
partial unique index `(event_date, event_type_id, task_force) WHERE task_force IS NOT
NULL` is the race backstop. `NULL` occurs only on legacy battles migrated from
`storm_attendance`, which never recorded a task force; `KeepMissingTaskForce`
grandfathers those on update only. Any other type refuses a task force. The
generator makes one battle per participating task force per Friday from
`storm_tf_config` + `storm_slot_times`; its existence check binds `task_force IS ?`
(`= NULL` is never true, and every non-DS candidate binds NULL). Changing the storm
config never moves generated battles. The Season Hub push declines a DS template row
(no task force) as invalid. The schedule's four renderers draw DS from these rows —
there are no display-only storm entries any more.

**A bulk caller validates and INSERTs one row at a time, in date order**, so each
accepted row is in the database before the next candidate is checked and the batch is
validated against itself. Do not plan a batch and insert it afterwards: the batch
would only ever be checked against what existed before it started. There is
deliberately no in-memory "pending" list either — it would be a second copy of rows
the database already holds, and a second thing to keep in step.
`TestGeneratorValidatesAgainstItsOwnBatch` (`schedule_rules_test.go`) pins this by
generating a self-conflicting weekday pair over an empty schedule.

**The ZS rule is a gap between DATES, not an interval in hours.** `zsGapDays = 3`:
two clear game days between sieges, checked in **both** directions, because a siege
placed the day before an existing one is as illegal as one placed the day after. The
71.5-hour figure it replaced was a single observation from a 00:30 start generalised
into an interval, and it was wrong both ways round. Start time plays no part — an
all-day ZS stores `00:00` and needs no special case. Dates are stepped with
`time.AddDate` (calendar arithmetic on y/m/d over `time.Parse` values, which are UTC),
never by adding a `Duration`, which is what let the old chain drift across a day
boundary. `settings.zs_anchor_time` is retired from the UI; the column survives as
dead schema — see below.

### Dead schema on `settings`

Columns nothing reads and nothing writes. They are **deliberately not dropped one at a
time**: a SQLite column drop rewrites the table, and `getSettings` / `updateSettings`
carry ~50-entry positional SELECT/Scan/UPDATE lists that one careless drop shifts
silently. One future settings cleanup drops them together.

| Column | Retired by | What replaced it |
|---|---|---|
| `current_season` | Season Hub | Derived in `getSettings` from `seasons` (latest started season). The `Settings` JSON fields of the same names stay — the schedule page reads them. |
| `season_start_date` | Season Hub | As above. |
| `zs_anchor_time` | Project 5 | The ZS rule is a gap between dates; every insert uses `zs_default_time`. |
| `mg_baseline`, `zs_baseline`, `max_mg_level`, `max_zs_level` | Migration 073 | Levels live on `schedule_event_types` (`has_level` / `baseline_level` / `max_level`). See "Event levels live on the TYPE row" below. |

Do not add a reader for any of them. If one looks useful, the live value is somewhere
else and the column is stale.

### Event levels live on the TYPE row, never on `settings`

Migration 073 moved them. `schedule_event_types` carries `has_level`,
`baseline_level` and `max_level`; `loadTypeLevels(q, typeID)` is the only reader.

What it replaced was two settings column pairs behind a string switch that
**defaulted to MG's columns for anything that was not `ZS`**. Two live consequences,
both reproduced before the change: a level could be carried onto a custom type by
switching the event modal's type dropdown (the field hides but keeps its value, and
the write path only checked `is_system`), and a brand-new system type silently
inherited Marshal's Guard's baseline and ceiling.

Four rules:

- **A system type with `has_level` and a NULL baseline or ceiling is a 500**, not a
  fallback. There is deliberately no other type's numbers left to borrow — that
  borrowing *was* the bug. Migration 073 fills both for every system type it flags.
- **A custom type has no baseline and no ceiling.** A blank level stays blank
  (nothing may invent a number the officer did not choose), and the only rule is the
  floor of 1 — the app does not know what a custom scale runs to, so it does not
  pretend to bound one.
- **`max_level` is written ONLY by `PUT /api/schedule/event-types/{id}/ceiling`**,
  gated `manage_settings`, while every other field on that row is `manage_schedule`.
  The ceiling used to live in Settings → Game Limits; moving it onto the type row
  must not widen who can raise it. Do not add it to the general type PUT.
  Game Limits therefore reads `GET /api/schedule/event-types/ceilings`, its own
  `manage_settings` endpoint — the general list is `view_schedule`, and
  `requirePermission` takes one key, so a `manage_settings` holder without
  `view_schedule` would see an empty section with nothing explaining it.
- **Every field the event-type modal carries is accepted by BOTH the POST and the
  PUT.** The modal creates rows through the POST, so a field only the PUT decodes is
  lost on create and looks exactly like a broken checkbox.

Adding a system type is now a migration inserting a row with its own numbers — not a
fourth column pair and a fourth branch.

### The Alliance Exercise is ONE slot with TWO events

`allianceExerciseShorts = {"MG", "LS"}`. The every-other-day slot runs **Marshal's
Guard** up to Season 3 day 57 and **Large Sandworm** from day 58, on different level
scales (1–12 versus tens). Until migration 074 both were stored as `MG` against one
ceiling, which is why the live database held MG rows at level 70 beside MG rows at
level 12 — one column carrying two scales — and why the generator kept producing
Marshal's Guards past the cutover (confirmed in production data: four rows written in
one batch on 2026-08-31 at `mg_baseline`, dated 2026-09-21 to 09-27).

Three consequences for any new code:

- **The cutover is computed from `seasons`, never hardcoded.** `sandwormCutover(q)`
  reads Season 3's `start_date` and adds `sandwormCutoverDays` (57). It returns an
  `ok` flag, and **every caller must test it** — a Go string compare against `""` is
  true for every date, so an unguarded `date >= cutover` would push the whole calendar
  past a cutover that does not exist. `ok == false` means "no cutover", which is the
  correct answer for a server that has not reached Season 3, not an error.
- **The cadence spans the family.** `nearestSystemEventWithin` takes a SET of short
  names for this reason: an MG on Monday blocks a Large Sandworm on Tuesday, because
  the game has one slot. It returns the conflicting type's name so the rejection can
  say which event it compared against.
- **The variant rule is validation, in both directions**, not just a migration.
  Without it the retyping is a one-off tidy-up that the next generate, push or manual
  create undoes.

### Encounters belong to a server-event WINDOW

`server_events` describes a repeating window; the things that happen inside it are
**encounters**. Migration 075 adds `schedule_event_types.server_event_id`, linking
Sky Predator to General's Trial and Glacieradon to Zombie Invasion.

- **The rule dispatch no longer gates on `is_system`.** `validateEventRules(q,
  scheduleTypeRules, date, time, excludeID)` is the single entry point for all four
  write paths; the *validator* decides what applies — system-only rules when
  `IsSystem`, the window rule whenever `ServerEventID` is set. The old
  `if isSystem == 1 { validate… }` gates at each call site would have left the
  window rule bypassable for Glacieradon, a **custom** type with a parent, on create,
  on update and on the push. Add a rule in the validator, never a condition at a
  call site.
- **The occurrence arithmetic exists twice, deliberately** — `encounters.go` in Go,
  `getServerEventOccurrencesInWeek` in `schedule.js`. There is no shared language;
  the Go side is table-tested against dates the JS is known to produce, and
  **the server is right** if they ever disagree. The browser's copy is display only.
- **An unanchored parent SKIPS the rule, it does not fail it.** Migration 025 seeds
  the five windows with no `anchor_date`; 075 links Sky Predator on every install
  regardless. Enforcing would make Sky Predator unschedulable for anyone who had not
  set that anchor yet — and the rejection could name neither a window nor a date,
  which every other schedule rejection does. The calendar draws no banner for an
  unanchored window either, so "unknown" keeps the two consistent. The event modal
  says so where the officer is standing.
- **Every path that deletes a `server_events` row must clear the links it orphans.**
  `foreign_keys` is off app-wide, so the `REFERENCES` clause is documentation.
  `deleteServerEvent` **refuses** with 409 (a human is asking, and can be told);
  the Season Hub's purge paths **detach** via `detachEncounterParents` /
  `detachEncounterParentsByAnchor` in the same transaction and report the count —
  there the window is going whatever happens, and refusing a season delete over a
  link nobody mentioned would be the wrong shape.
- **Moving a window never moves the events inside it.** `updateServerEvent` returns
  `{stranded: [...]}` — today-or-later encounters now outside every occurrence — and
  the client toasts them. `getScheduleEvents` flags the same condition per event as
  `outside_window` + `parent_name`. The app does not know whether the window or the
  event is the wrong one, so it reports and leaves both alone.

### A pushed season event is identified by `(season_event_id, season_week)`

Migration 078 stamps both `schedule_events` and `server_events`. Before it, a
pushed event's only identity was the date it landed on — so moving a season's
`start_date` by a day and pushing again duplicated everything, and deleting the
season then purged **nothing**, because both queries recomputed a date that no
longer matched. Six one-day-offset duplicates were reproduced against a copy of
the live database.

- **The identity is a DATABASE fact**, not a convention: a **partial** unique index
  on each table (`WHERE season_event_id IS NOT NULL`, so the manual schedule's
  unstamped rows are unaffected). The push is check-then-insert with no
  transaction, so two simultaneous pushes could both see no match — the index makes
  the loser fail, and `isUniqueViolation` maps that to `Skipped`, which is what it
  is.
- **The legacy match carries `AND season_event_id IS NULL`.** Back-stamping uses
  exactly the `(date, type)` / `(name, anchor_date)` match the push already relied
  on to skip a row, so it adds no new assumption — but a row already claimed by a
  different `(event, week)` must never be re-stamped.
- **Drift is REPORTED, never corrected.** A stamped row whose date disagrees with
  the template counts as `drifted`. The app cannot tell whether the season moved or
  the officer moved that one event, and silently dragging somebody's calendar back
  is the worse mistake.
- **Deleting a season purges by origin FIRST**, then runs the old recomputed-date
  purge for rows pushed before 078. Deleting a season *event* clears the stamps but
  keeps the calendar rows: changing the plan is not retracting what is already
  scheduled.

### Schedule pictures in other languages: one store, English as the fallback

The Week Image and Day Card can be drawn in the alliance's extra languages
(`schedule_image_languages`, migration 092). Every string the two canvas renderers draw
goes through an **image context** (`imageContext` / `prepareImageContext`, `schedule.js`).
For English it returns exactly the English. For any other language it looks the string
up in `schedule_translations` and **falls back to the English, never to a blank**,
recording the fallback for the preview's "Shown in English" line.

- **One table, four kinds**, keyed `(lang, kind, ref)`: `label` (a key of
  `scheduleImageLabels`, `schedule_translations.go`), `event_type` / `server_event` (the
  row id), and `note` (one event's notes, an officer's override of the machine
  translation). **The server writes `source_text`**, the English a value was translated
  from, on every save. A renamed type shows "English changed" in the editor, and a note
  override applies only while it still matches the note. Never let the client supply it.
- **A label is defined twice, on purpose:** in `scheduleImageLabels` (the server needs the
  English to stamp `source_text` and to build the CSV) and as the fallback literal at its
  `X.t(key, English)` call in `schedule.js`. `TestScheduleImageLabelsMatchRenderer`
  reads `schedule.js` and `global.js` and fails on any drift, including the computed `vs.N`
  and `colour.N` keys. Adding a drawn string means adding it in both places.
- **A picture never draws a short code, in any language** (owner, 2026-12-02). A name
  that does not fit first **widens the layout** (each renderer measures every string
  before laying out: week columns grow from 230 up to 290px, the Day Card from 600 up to
  720px), then **shrinks** (`setFittedFont`, down to 75% of its size); `fillText`'s
  `maxWidth` condenses anything past that. Use `setFittedFont` and `imageEventName` for
  any new drawn string, never a full/short pair. The page grid and the text export keep
  their short codes; this rule is about the pictures.
- **Times on a picture carry no "ST"** (owner, 2026-12-06). The game never abbreviates
  server time, so each picture ends with one footnote, `server_time_note` ("All dates and
  times are in server time"), built from the game's own "Server Time" wording in each
  language. The page and the text export keep "ST".
- **Placeholders must match.** `{x}` in a label is filled by the renderer; a value whose
  placeholder set differs from its English is refused (`checkPlaceholders`), so a
  translated `Lv.` cannot silently drop `{level}`.
- **Language codes are canonical** (`canonicalLangTag`): the base subtag, except Chinese,
  which keeps `zh-CN` / `zh-TW` apart. English and right-to-left languages are refused
  (`imageLangTag`). The column layout pins names left and times right, and RTL has not
  been designed.
- **What migration 092 seeds**, for the game's 15 left-to-right languages, all
  `ON CONFLICT DO NOTHING`. Public text says these names are "sourced from the game" and
  nothing about how they were obtained.
  - **System types** the game names (MG, ZS, Sky Predator, Large Sandworm, Desert Storm),
    matched on short name **and** English name, so a renamed type gets none.
  - **VS day titles**, from the game.
  - **Every name the app ships**: the default server events and everything a Season Hub
    template creates when pushed (server events by their template `label`, types by
    `type_name`), plus types the game names exactly (Capitol Conquest, Warzone Duel, …).
    The game's own name when it has one (confirmed). Otherwise the name is built from
    the game's own words, like "Exclusive Weapon: Adam (Missile)", or "Copper War" →
    the game's "Copper Conquest", with our words only for the joins ("begins", "(14
    days)"). Those are drafts, since the assembly is ours. All are matched on the
    trimmed English name. **A new template event or default name needs its row added
    here too.** Three template labels have no clean game words and are left for an
    officer: "Faction Duel — Capitol clash", "Faction Duel — Invasion Right Contest",
    "Season Settlement".
  - **The level prefix**, from the game (`Nvl. {level}`, `{level}레벨`, …). It is not "Lv."
    everywhere, so never assume a game abbreviation carries over unchanged.
  - **The app's own labels**, written by us. Colours, "Group", ST and the task
    force are confirmed; the sentence-like ones are drafts. The group colours are ours
    on purpose: in the game's text "Blue" and "Green" are rarity words.
  Anything else (an alliance's own type or server-event names) is typed, imported or
  machine-drafted.
- **Machine drafts go through `POST /api/translate/batch`**, never a loop over
  `/api/translate`. That endpoint allows 20 calls per user per minute, one string each.
  The batch endpoint takes up to 128 strings and 5000 characters in total, uses one
  rate-limit token, runs one budget check on the summed misses, and makes one upstream
  call. Labels and names are sent with `source: "en"` (too short to detect); notes are
  sent without, as prose.

### The announcement selects server-side

`selectAnnouncementEvents(window, onD, onD1)` (`announcement.go`) is a **pure
function**, and the browser renders lines from its output rather than deciding
anything. It is the one piece of arithmetic in the feature that can misfire — a
window with `end <= start` wraps past midnight and has to reach into the next game
day — so it belongs somewhere CI can exercise it.

- **Both bounds are inclusive.** The default end is `23:59`; an exclusive end would
  silently drop a 23:59 event on every install that never touched the setting.
- **All-day events attach to the DATE**, never to a time, so one dated D is always
  in and one dated D+1 never is, whatever the window does.
- **An excluded event is REPORTED, not omitted.** `dropped[]` carries a reason
  (`type not flagged`, or one naming the window) and the page prints it. A post
  quietly missing an event reads exactly like a correct one.
- **`announce` defaults to 1** for every existing and new type — a forgotten tick is
  an invisible failure, opting out is a visible choice.
- **`validHHMM`, not `reHHMM`.** The bare regex accepts `29:99`; these values take
  part in the string comparisons above, where a nonsense bound would silently empty
  a window. It now guards the event write paths too.
- **`slugPrefilledVars` is authoritative, `required_vars` is not.** The comms
  handler lets an officer edit `required_vars`, so it cannot also be the source of
  truth about what the generator supplies. Only the `required` half feeds
  `missing_vars`: warning about the optional starred variables on every untouched
  save would teach officers to dismiss the warning that matters.

### Starred missions: the residue lives in Go, and only in Go

`starredGroup(date)` (`starred.go`) is the three-day cycle, and the API hands the
client an explicit `days` map (date → group) for the range it asked about. **Do not
reimplement the residue in JavaScript.** One rule, one implementation; a browser
copy would be free to drift out of step with the group lists it labels.

- **The A/B/C letters are never stored, and the UI labels groups by COLOUR.** The
  lettered calendar officers circulate is **community-made, not an in-game artefact**,
  and its letters rotate month to month — so a stored mapping would both expire and
  lend one player's chart false authority. Groups are 1/2/3 by residue internally and
  are stable forever; every surface renders them as Blue / Green / Amber
  (`starredGroupLabel`, `schedule.js`), because a number reads as one more server
  number beside a four-digit list and a letter would imply a correspondence with that
  chart that does not hold. Shiny missions also carry their own icon rather than the
  star, which is already the VS theme icon for the Alliance Star day. The regression
  fixture
  (`internal/app/testdata/starred_sector_1701_1764.json`) is therefore used as an
  **equivalence relation** — servers sharing a letter share a group — not as a
  letter → number map, so it keeps testing the derivation after the next rotation.
- **`gameDateOf` is the load-bearing step.** A server opening in the small hours UTC
  belongs to the previous game day (UTC−2), which moves roughly one server in nine
  into a different group. Taking the date off the raw timestamp is wrong.
- **The sector is two editable settings, not a width constant.** The 64-wide grid
  rests on a single tested boundary pair and sources claim 128 after Season 4.
  `maxSectorWidth` (128) is an *operational* cap — the sweep costs one paced request
  per server and holds the single job slot — not a game rule.
- **Out-of-sector servers fail closed**, bounded in SQL in `loadSectorOpenDates`
  rather than trusted from the table, so a sector correction takes effect at once.
- **The sweep is a one-off, not a refresh.** An opening date is a fact about the past,
  so `Plan` lists only servers with **no** row. That is what makes a manual
  correction permanent, makes a cancelled run resume by being re-run, and makes a
  second run over a complete sector free. Do not add an age-based re-fetch.

The split is deliberately **not** expressed by renaming the stored type:
`season_events.type_name` and `season_templates.events[].type_name` are stored strings
that Sync Event Types re-links on, and migration 070 exists because those links broke
once. The family is a Go constant.

**The 21:59 start cutoff and the `mgGapDays = 2` date rule are independent.** They
never interact: an Alliance Exercise starting at 21:59 still permits one two days
later at 00:30. The cadence was advertised in the event-form hint and enforced
nowhere; the generator's `AddDate(0, 0, 2)` stepping happened to satisfy it, so only a
manual create or edit could break it.

Both date rules share `nearestSystemEventWithin` — the same query with a different
radius — so they cannot drift apart.

**The rules are constants, not Game Limits** — see `standing-decisions.md`. The
compensation is that **every rejection names the rule and the date it compared
against**, so a disagreement with the game is visible the day it happens. Keep that
property in any new message.

**Bulk paths skip and count; they never abort.** One illegal template row must not
sink the rest of a push or a 90-day generate, which is the semantics the duplicate
check already had. Both report `skipped_invalid` plus a capped `invalid[]` list of
`{date, type, reason}` — a smaller number than the officer expected, with no
explanation, reads as a broken generator.

The per-candidate queries are not an N+1 worth removing: a generate is bounded at 90
days, i.e. ≤ ~75 candidates × 3 indexed point queries against an in-process SQLite
file, measured at ~10 ms for 300 such statements. A pre-fetch would reintroduce
exactly the in-memory bookkeeping the paragraph above rules out.

## Participation framework (`participation.go`, `handlers_participation.go`)

> **One import core, one board write.** The screenshot import is three pieces —
> `readImportForm`, `readParticipationFrames` (the OCR half) and `participationImportCore`
> (merge, resolve, suggest; it runs with **no transaction open**: `resolveBoardNames` opens
> its own) — shared by the web import and the two mobile inputs. The board PUT's write is
> `saveBoardTx`; its `keepJudgement` switch (the mobile save) keeps the board's roles, result
> and notes instead of replacing them from the body, and every save keeps exceptions. A
> role-rule board with **no roles** — one first saved from a phone — is offered the planner's
> `roles_prefill` exactly as a new board is (`buildBoardDetail`, `participation.js`).

Per-member results for the events that mail a ranked board after they finish, built
**once over `schedule_events` occurrences** — not as a table pair per event, which is the
mistake upstream made three times. It is `033_season_trackables.sql` re-scoped from a
season to an event type: `participation_trackables` declares a type's measures and
`participation_values` stores them (EAV). Rank is a column on the entry, not a trackable.

**Recording is optional, and that shapes everything.** An occurrence with no board means
nobody recorded it and says nothing about any member. Views list recorded boards only,
nothing prompts for coverage, and a strike can only ever be suggested from within a board
that exists. Do not add a "missing boards" view or count.

**Status is derived, never stored.** A board stores what the mail said (entries +
values), the roles for that battle, and the officer's judgements (exceptions).
`deriveBoard` is the ONE function that turns those into present / late / zero / missed /
excused under the type's declared `absence_rule` — nothing else decides status:

| Rule | Types | Missed means |
|---|---|---|
| `absent` | Marshal's Guard, Large Sandworm | an eligible roster member with no entry (appearing means you attacked) |
| `zero` | Zombie Siege | an entry whose primary value is **present and 0** — absence is blameless (the game picks who is attacked) |
| `role` | Desert Storm | a **starter** with no entry — an absent sub is ignored unless manually marked missed |

The rule is a declared property of the type (`participation_types`), because getting it
wrong manufactures accusations automatically. A **missing value is not a zero**: the
board PUT refuses an entry lacking a value for any of the type's trackables.

**Suggestions are derived on every read and never stored**; a strike is created only by
an explicit confirm. The confirm re-derives and checks for an existing strike of the
type's `strike_type` on `ref_date = event_date` **inside one transaction** — with one
connection that is the serialisation point, which `handleStrikeCreate`'s
check-then-insert lacks. Dismissing (`dismissed`) and excusing (`excused` + reason +
author) are stored per `(board, member)` so a re-save never resurfaces them.
`missed` exceptions represent legacy `storm_attendance` no-shows (081) or an
explicit officer mark for an absent substitute on a current role-based Desert Storm
board (085). `manual_missed` retains that underlying judgement across Excuse / Dismiss;
undoing either restores Missed, and Undo missed removes the manual mark. Legacy misses
remain protected. `late` is an informational judgement for a saved DS results entry;
undo restores Present. Late preserves rank, score and role and never suggests a strike.

**Reads gate on `canViewParticipation`** (`view_participation` OR
`manage_participation`): `userHasPermission` reads one key and manage does not imply
view, and the recording screen reads what it writes. `/api/participation/me` needs no
permission; `/members/{id}` also accepts `view_accountability`, because the page it
feeds is gated on that.

**Every read is load → derive → write**, in a fixed number of queries whatever the board
count (`loadBoards`). Never derive per row inside an open cursor.

**Recording input is a CSV import or a member search — there is no text box.** The CSV
endpoint (`POST /api/participation/boards/{id}/csv`, `handleParticipationCSV`) maps
headers before any row, matches names through `resolveBoardNames` (a member's name or
alias only — **no accent-folded tier**, unlike every other import, because a board's
automatic matches are taken as read and a guess would credit one member with another's
result; tags stripped; a second row matching an already-claimed member left unmatched) and
**saves nothing**: its rows go to the check table and are saved by the ordinary PUT.
A hand-added row is a member picked from search, whose current name becomes the
snapshot. **A member on the board twice blocks saving** — the same matched member or the same
name (case-insensitive) on two rows; the check table marks both rows and disables Save,
and the PUT refuses it too. **Rank is the row's position** in the table (rows move up and down) for
hand-added and CSV boards; a legacy board keeps its NULL ranks rather than being given invented ones.

**The screenshot import keeps its own ranks** (`POST /api/participation/import`,
`handlers_participation_import.go`). Like the CSV endpoint it saves nothing. It reads the
type's mail category (`participation_types.ocr_category`, migration 082 — MG and LS share
`alliance_exercise`) through `ProcessImagesForCategory`, after `ocrServiceInfo` says the service
reads it (409 naming the release needed; 503 when unreachable), in chunks of at most 20 MiB
(Cloud Run's request cap is 32 MiB). `mergeImportedRows` merges overlapping frames by name and
rank and **flags, never resolves**: `rank_conflict`, `rank_disagreement`, `rank_unread`,
`score_unread`. The one fold it makes is a row OCR read with different trailing marks on
different frames (`Ragnarocket 뀨우` / `Ragnarocket #¦`): equal read scores, equal ranks (or
one unread) and one name's letters and digits a prefix of the other's → one row, flagged
`name_variants` with the other spellings. Equal ranks, not adjacent ones: Zombie Siege scores
tie constantly, so a shared score and a shared start are not enough. The mail's modal timestamp (phone-local; converted with the browser's IANA
zone, so the offset is the one on the mail's date — the binary embeds `time/tzdata`) picks the
occurrence whose game-time start is before it, nearest first, within three days; an all-day
occurrence starts at its game day's 00:00. A Desert Storm tie is settled by matched members
against the planner, else left. In the check table such a board is in **'own' rank mode**: the
save sends each row's rank as shown (an unread one as NULL), a rank on two rows blocks Save
like a duplicate member, and moving a row renumbers only that row. The PUT body carries
`source` (`manual` | `import`; never `legacy`), stored on insert and on replace; an import
replacing a `legacy` board deletes its `missed` exceptions (written by 081 only because legacy
boards have no entries) and keeps `excused` / `dismissed`. The chooser hands the rows to the
board page through `sessionStorage`; a lost preview costs a re-upload.
`parseBoardAmount` (Go) and `ParticipationParse.parseAmount` (JS) read scores the same
way — K/M/G/B suffixes, comma grouping — keep them in step.

**`foreign_keys` is off, so every delete path clears participation rows explicitly:**
- `deleteMemberTx` — values → entries → roles → exceptions → history → (clear
  `recorded_by`) → linked user → member, in **one transaction** that rolls back on the
  first failure. Used by the single delete and the import's bulk removal.
- The board DELETE — values → entries → roles → exceptions → board.
- The board PUT replaces values → entries → roles but **keeps exceptions**.
- `deleteScheduleEvent` refuses (409) an event with a board; `updateScheduleEvent`
  refuses a type change on one (date/time/level/notes stay editable).
- The season delete **detaches** stamped rows that carry a board instead of deleting
  them, and reports `kept_with_boards`.
- Every user delete (`clearUserReferences`) nulls `recorded_by` on boards and
  exceptions first; readers `LEFT JOIN users` and tolerate a dangling id anyway.

**Creating an occurrence from the recording screen** (`POST /api/participation/occurrences`)
goes through `insertScheduleEvent`, the same helper as the Schedule page's create, so
it passes exactly the same rules and returns exactly the same messages. It needs
`manage_participation`, not `manage_schedule`.

`participation_board` and `participation_exception` are in `neverBatched`: two boards
recorded in fifteen minutes are two events, and five excusals are five members.

## Donations (`donations.go`)

The game shows two numbers per member on the Donation screen, both "so far": **today** (since
the 02:00 UTC reset) and **week** (since Monday, game time — the donation week is
**Monday–Sunday**, unlike VS's Monday–Saturday). Each is a **half**; the store holds halves,
never derived figures.

- **One row per member, game day and half** (`donation_readings`, `UNIQUE(member_id,
  game_date, kind)`), written only by `recordDonationReading`: a guarded upsert whose
  `captured_at >=` comparison is in SQL, so an older screenshot never overwrites a newer
  reading; an equal amount still advances `captured_at` (Sunday's last reading is what makes a
  week final) but reports *unchanged*. `captured_at` is `TEXT` in `SQLiteLayout`.
- **The days are derived on read, once**: `deriveDonationWeek` over `loadDonationWeeks`, the one
  reader every surface uses. Day *d* is **exact** when what was given by the end of *d−1* and of
  *d* are both known — each from the next day's pair, `week − today`, Monday starting at 0 —
  else **so far** at its own *today*, else **blank**. A pair counts only when its two halves
  were read **within 15 minutes** of each other; an incoherent pair says nothing about the day
  before and is noted on its day. Sunday is never exact (Monday's week restarts); its last
  reading is final once the week is over (`week_over`). The week total is the latest *week*
  half; `final` only from a Sunday reading after the week.
- **Refused, never guessed**: a supplied `captured_at` in 02:00–02:09:59 UTC (lists then carry
  yesterday's today beside the new week's 0); a member whose *today* exceeds their *week* in one
  request when the today half was read no later than the week half. A time the server made up
  (the web upload) is clamped out of the reset window instead.
- **The web upload has no capture time** (no EXIF, no file time reaches the server), so the
  page asks which game day the screens were read on (`donation_date`, `parseDonationDate`:
  today or up to 30 days back). Its halves are dated `donationUploadInstant`: today → the
  upload instant clamped past the reset window; a past day → `D 02:10:00` UTC, the day's
  earliest accepted instant, so any timed reading of that day wins over it.
- **Minimums are dated per week** (`donation_week_minimums`, one row holding both): the
  Settings save records the current game week's row when either changes, in the settings
  transaction; `donationMinimumsForWeek(s)` resolve a week to the row with the greatest
  `week_date <=` it, else today's settings (`current_setting`). 0 is a real value — off — so
  the Settings payload's two minimums are pointers (absent keeps them).
- **One judgement** (`judgeDonationWeek`) for every surface. The weekly rule judges only a
  final total; read but not on Sunday is "not read to the end", never below; never read is neither. The daily rule
  judges exact days (and Sunday once the week is over) from the join date, N+ days below.
- **Accountability judges two weeks**: weekly on the last complete week, daily on the current
  one (or the last while the current has no judged day). `/api/accountability/members`
  returns `{context, members}`: the weeks, the minimums and the VS evaluated week travel with
  the verdicts, and each member carries its `donation_strikes` (one per member and judged
  week, reason naming every rule). **Strikes take their week from the response, never from
  the browser** (private-docs 266). `handleStrikeCreate`'s one-per-week guard covers
  `vs_below_threshold` and `donation_below_minimum` and runs in the insert's transaction.
- **Days entered by hand** (`donation_day_entries`, migration 087, private-docs 290) are a second
  fact beside the readings: an officer's amount for a member and day, typed on Tracking →
  Donations or imported from CSV. An entered day is exact (`entered: true`) and replaces the
  derived amount for that day only; a week with all seven days entered totals their sum. Written
  only by `saveDonationEntriesTx`: changed cells only, each with the value the page loaded
  (`was`). A manual save follows the VS page's rule (209): stored == `was` → written; stored ==
  typed → skipped; otherwise a conflict — 409 with every conflict, **nothing written**, and the
  page's review resubmits "keep mine" against the value it showed (`overridden`). A CSV confirm
  replaces. In
  `mobileExcludedTables`: phones send readings.
- **Member delete** removes the readings and entries (`deleteMemberTx`); `foreign_keys` is off.

## Season Hub (`handlers_season_*.go`, `season_*.go`)

One season's tracking: participation, contributions, rewards, Land, War, its schedule, comms and
files, and a dashboard. Project 21 (v3.3.0) rebuilt it; the rules below are the ones a change is
most likely to break.

- **Nine permission keys** (`models.go`): `view_season_hub` opens it; `manage_season_config`
  (season setup — tiers and their rules, trackables, layout, factions, Land and War settings,
  exemptions), `manage_season_rewards`, `manage_season_participation` (scores, war attendance,
  polls, week events), `manage_season_contributions`, and a view/manage pair each for Land and
  War. A route that writes **another feature's** data needs that feature's key too, through
  `requireAlsoPermission(key, why, …)` inside `requirePermission` — season events and Push to
  Schedule write the calendar, so they also need `manage_schedule`. Never widen a Hub key to
  cover the calendar.
- **The status engine is `season_status.go`, and it is pure.** `computeSeasonStanding` is the
  one place rows become a member's standing; `buildSeasonMembersQ(q, season, now)` feeds it and
  every surface (Rankings, the grid, the dashboard, eligibility, the Season Participation
  report) reads its result — none recomputes a percentage. **Only completed weeks count**
  (`completedSeasonWeeks`: a week's last game day has passed, or the season is archived); the
  current week counts for nobody. A completed week with no score counts as Absent and the
  reason names it "not scored". **Excused** (a seeded score level, `excusedScoreKey`) leaves
  the week out of the denominator, and so does a week in the season's `uncounted_weeks`
  (migration 090: the reward week, 8, on the shipped templates; `Season.countsWeek`) — the
  engine skips it, so no reader filters weeks itself. Eligibility's Core events skip it too. Wars count attended over completed wars with known
  attendance; polls count yes-or-no over completed wars that held one. The final status is the
  worst applicable category. A season with no war records keeps the legacy weekly key-event
  count.
- **Eligibility** (`computeSeasonEligibility`) judges each member against each tier's rules
  (wars required, the week's Core events) with exemptions. A reward transferred to a member who
  fails the Elite rule (`eliteRuleTier`, `transferCheck`) is refused unless it carries an
  override reason, which the report shows.
- **Hub records own calendar rows** (`schedule_sync.go`). A Land capture, abandonment, a war and
  a Trade Post action each keep one `schedule_events` row in step through
  `syncSourcedScheduleEvent(tx, sourcedEvent{…}, actor)`, found by `(source_kind, source_id)`
  (a unique index), created through the schedule's own validator, moved when the source
  moves, and **cancelled, never deleted**, when the source is. A validator refusal comes back
  for the page to show; it never fails the source's own write. `AdoptPushed` lets a war adopt
  the pushed Copper War already on its date instead of inserting a second. Any new record type
  that belongs on the calendar goes through this function.
- **Observations are append-only.** Opponent figures, resource totals, cutoffs and Trade Post
  owners are rows with an `observed_at` and a `source` (`manual` | `csv` | `mobile` |
  `lastrank`); the latest counts and nothing edits an old one. A figure nobody has seen is NULL,
  never 0. `lastrank` rows come from the War tab linking an opponent (`PUT
  /api/season-hub/alliances` with `lastrank_id`: the add-opponent pick, or Compare players) or
  from *From LastRank* on a linked one (`POST /api/season-hub/war/observations/lastrank`, demo-blocked) —
  power, member count and top 10/5/3 THP (`lastRankTopTHP`: LastRank's players come from the server
  rankings, so each top N is summed once N players' hero power is known, else NULL), dated LastRank's
  `last_seen_at`, never now. Group rank is the season's; LastRank has none. That link fills an empty
  registry `lastrank_id` only: a row linked elsewhere is refused, never retargeted.
- **A war's rating is live until it is completed, then frozen** (`season_war_snapshot.go`,
  migration 091, private-docs 324). `season_war_snapshots` holds one row per war: both sides'
  `warSide` (each figure's value, instant and source) and the `matchupResult`, taken in `saveWar`'s
  transaction when a war becomes declared or confirmed (or changes opponent while it is), re-taken
  by `POST …/wars/{id}/snapshot` until completed, and taken as of the battle
  (`ownWarSideAt`, observations at or before it) when a war is completed without one. Faction
  battles have none. A war or season delete removes it.
- **One CSV import pair for every kind** (`season_import.go`): `POST
  /api/season-hub/import/preview|confirm`, kinds registered with `registerSeasonImportKind`
  from their own file's `init()`. A kind declares its columns (with header aliases), its
  any-of permissions, `Parse` per row and `Write` in the caller's transaction; the confirm
  re-parses the same text and refuses if any row errors, so it writes exactly what the preview
  showed. Members resolve through `resolveMemberAliasWithIndex`, alliances by **tag and
  server**. A new import is a kind, not a route.
- **Engines are pure and shared**: Land readiness (`activeRouteReadiness`), holdings
  (`landHoldingsAt`) and daily capacity (`landDailyCards`); the matchup (`computeMatchup`);
  the war record (`warRecordsFor`); the resource projection and reward-tier status
  (`resource_projection.go`, `loadWarResources`). The dashboard (`handleSeasonDashboard`)
  computes every card server-side from these, filtered by permission; strategy fields never
  reach it.
- **Layout** (`season_tabs`, `season_dashboard_cards`): each season orders, renames and hides
  its tabs and cards. Readers merge the defaults (`seasonTabKeys`, `seasonCardKeys`) in memory
  — a GET never writes.
- **Archives never move** (`archiveSeason`): files are copied first, then one transaction
  freezes the roster (`season_roster_snapshot`) and marks the season archived; a failed copy
  archives nothing. An archived Hub reads the frozen roster, and every configuration write
  refuses an archived season. Copying a season copies configuration (`copySeasonConfigTx`),
  never records.
- **Templates never rewrite a season** — see "Season templates carry provenance" below.
- **`foreign_keys` is off**: the season delete, the member delete, the user delete, a file
  delete and a mail delete each clear or unlink the Hub rows that name them
  (`season_lifecycle.go` lists every child table). A new table naming one of those gets a line
  there.

## Reporting layer (`reports_*.go`)

The Reports page (`/reports`) and every report on it sit on one layer, and that layer is
also the boundary a non-web caller (the planned MCP adapter) uses — so the rule is about
signatures, not packages:

```go
func run<Name>Report(q rowQueryer, p <Name>Params, now time.Time) (*<Name>Report, error)
```

- **No HTTP types, no session, no global `db`, no `time.Now()`** inside a `reports_*.go`
  function. The web handler passes a read transaction, a test a temp DB, an adapter its own
  transaction. Helpers the layer needs take `q`/`now` (`…Q(q, …)`, `…At(q, now)`), with the
  old zero-argument names kept as wrappers over `db` and `time.Now()` for existing callers.
  Today's game date is `gametime.DateOf(now)`, never `gameDate()`.
- **Params are plain structs** that decode from JSON or a query string; **results are plain
  structs** carrying member ids, explicit `from`/`to` game dates and `generated_at`.
- **Ranges resolve server-side** in `resolveReportRange` (`reports.go`): `weeks=N` is the N
  most recent *complete* VS weeks, ending the last Saturday before today's game date;
  `current=1` adds the current partial week; `weeks=all` starts at the earliest
  `vs_points` week; or explicit `from`/`to`, clamped at today. No span cap. A report in
  donation weeks calls `resolveReportRangeFor(…, reportWeekDonation)`: Monday–Sunday,
  ending on `lastCompleteSunday`, `all` from the earliest donation reading's Monday. Cutoffs that
  need a time are computed in Go, in UTC, and bound as `gametime.SQLiteLayout` strings —
  no `datetime('now', …)` in report SQL.
- **The registry is `reportDefs`** (`reports.go`): key → title → permission key. Web
  handlers and any adapter authorise with `userHasPermission(user, def.Permission)`. Each
  report has its own key (`view_report_*`, the `Reports` group); the page opens for anyone
  holding one and renders only the tabs they hold. No rank comparisons anywhere.
- **Handlers are thin** (`handlers_reports.go`): parse → permission (on the route) →
  `serveReport`, which opens a read transaction and runs the report on it, so a report's
  several queries see one snapshot (`tx.*` calls are not guarded; the transaction ends when
  the handler returns). A `reportParamError` becomes a 400, anything else a logged 500.

**Adding a report:** a def in `reportDefs` and a key in `RankPermissions` +
`PermissionGroups`; a `run…Report` in a `reports_*.go` with its test; a handler calling
`serveReport` behind `requirePermission(def.Permission, …)`; a tab and panel in
`reports.html` (export tables as template skeletons with `data-export-csv` and
`translate="no"` — `table-utils.js` wires them at load, so the renderer only fills
`<tbody>` and calls `exportReady`); a renderer in `reports.js`'s `REPORTS`.

### The VS daily minimum is per week (`vs_week_minimums`, `reports_vs.go`)

A week is judged against the minimum that applied to *it*, not today's. `vsMinimumForWeek(q,
week)` resolves, in order: the week's **override** (an officer's value, set in the VS League
week modal — and only there); else the **setting** row with the greatest `week_date <=` the
week (the Settings save writes the current game week's row, in one transaction with the
settings UPDATE); else **today's setting**, with source `current_setting`, which reports
label "no record for this week". `vsMinimumsForWeeks` does the same for many weeks in two
reads. Every current-week surface (dashboard, Accountability members/summary, the weekly
summary) reads the evaluated week's minimum through it, so none disagrees with a report.

- A minimum is always **≥ 1**: schema `CHECK`, Settings and the League payload refuse less;
  `0` on the League payload means *clear the override*.
- An override **follows its week**: a League week's date correction moves it, a week delete
  removes it, both in the week's own transaction. A week outside any league season has no
  override UI.
- An override is **always named** where a minimum is shown ("5.0M, this week's override").
- **No row is no score, not a 0** (owner, 2026-10-15). `vsDayStatuses` takes `hasRow`: a
  member with no `vs_points` row for the week had nothing read (imports write a row for every
  member they match, real 0s included), so those days are `vsDayNoScore` — never a miss, on
  the dashboard (`countDaysBelowMinimum` in `dashboard.js`), Accountability or the reports,
  which list them as "No score". A never-read day *inside* a row still reads as the column's
  `0`: the day columns are `NOT NULL DEFAULT 0` and cannot say "blank".
- `getVSAccountabilitySettings` still returns today's setting and the flag-days threshold;
  call `vsMinimumForWeek` **before** opening a rows cursor, never inside one.

**Print** is `@media print` in `reports.css` (a device query, not a width breakpoint): it
hides the chrome and un-scrolls `.content-scroll` and the 100vh shell, without which a
print is one viewport tall.

## Known gotchas

### One DB connection — a query issued while a cursor is open DEADLOCKS

`database.go` sets `db.SetMaxOpenConns(1)`. `db.Query` holds that single connection until
`rows.Close()`, so **any** `db.Query` / `db.QueryRow` / `db.Exec` issued while a rows cursor is
still open waits forever for a connection that will never be free.

**The guard (`dbguard.go`) makes that failure loud, it does not make it legal.** `db` is a
`*guardedDB` — a `*sql.DB` with a **statement ceiling** (`dbAcquireCeiling`: 10s in production,
5s otherwise) on every call that enters the pool. The ceiling bounds the wait for the single
connection *plus* the execution of that one statement, and is disarmed the moment the call
returns, so a long-lived cursor or transaction is never killed by it. A call that blocks past
the ceiling returns an error wrapping `errDBAcquireTimeout`, the handler's deferred
`rows.Close()` / `tx.Rollback()` frees the connection, and the request 500s: one log line
instead of a dead process. **The rule below still stands** — the guard is a smoke alarm, not a
sprinkler.

Reading the log line: it is written at `Error` level at the moment the ceiling fires and names
the ceiling, the first line of the SQL, the calling `file:line`, and a full stack. The cursor
or transaction still holding the connection is on the **same goroutine**, so that one stack
names both ends of the deadlock.

Two behaviours worth knowing:
- **`QueryRow` cannot carry the error.** `sql.Row` has no public constructor, and the
  `*sql.Row` return type is what lets `*sql.Tx` satisfy the same `rowQuerier` /
  `historyQuerier` / `mobileRosterQuerier` interfaces. When the ceiling fires there, `Scan`
  returns `context.Canceled` — never `sql.ErrNoRows`, so the caller takes its ordinary
  unexpected-error path — and the log line is the diagnostic.
- **`tx.*` calls are not wrapped**, and migrations run on the raw `db.DB`: a transaction
  already owns the connection and cannot self-deadlock at the pool, and a schema change
  legitimately outlasts the ceiling.

Tests shrink `dbAcquireCeiling` via `withCeiling(t, …)` (`dbguard_test.go`).

```go
// WRONG — deadlocks the server
rows, _ := db.Query(`SELECT ... FROM external_alliances`)
defer rows.Close()
cfg := loadSomeConfig()          // <-- db.QueryRow while rows is open. Hangs forever.
for rows.Next() { ... }

// CORRECT — read everything you need BEFORE opening the cursor
cfg := loadSomeConfig()
rows, _ := db.Query(`SELECT ... FROM external_alliances`)
defer rows.Close()
for rows.Next() { ... }
```

The same applies inside a transaction: read on `tx` (never `db`), and `rows.Close()` before the
next statement on that `tx`. When a handler needs both a network call and a transaction, do the
**entire** network call before `db.Begin()` — never hold the connection across the wire.

Shape any read-then-write handler as **read-all-into-memory → close cursor → write-all**. See
`refreshNAP`/`applyNAPLadder` in `handlers_nap.go` and the note at `handlers_polls.go:854`.

### Timestamps: compute in SQL, and never assume the shape you read back

Two separate traps, both silent.

**Writing — never bind a Go `time.Time` to a timestamp column.** `database.go` opens the
DB with a bare path (no `_time_format` in the DSN), so the driver formats a bound
`time.Time` with `time.Time.String()`:

```
2026-08-04 12:34:56.789012345 +0200 CEST     ← what lands in the column
2026-08-02 10:34:56                          ← what CURRENT_TIMESTAMP writes (UTC)
```

Both are TEXT, so `expires_at > CURRENT_TIMESTAMP` is a **lexical string comparison**
between a local wall-clock value carrying an offset and zone name and a UTC value with
neither — the effective TTL silently shifts by the host's UTC offset. This bit
`invite_tokens` (a 48h invite expired after ~37h under `TZ=Pacific/Midway`); it was
invisible in production only because nothing sets `TZ`, so containers default to UTC.

Compute the value in SQL instead — same shape, same basis, no host timezone in the path:

```sql
INSERT INTO password_reset_tokens (..., expires_at) VALUES (..., datetime('now', '+24 hours'))
```

When Go genuinely must supply the value, format with `sqliteTimeLayout`
(`internal/app/timeparse.go`) — never `time.RFC3339`.

**Reading — a column DECLARED `TIMESTAMP`/`DATETIME`/`DATE` does not come back as you
wrote it.** The driver parses those declared types into a `time.Time`, and `database/sql`
then renders that into a string destination as **RFC3339Nano**. So a column written by
`CURRENT_TIMESTAMP` as `2026-08-02 23:24:33` scans into a `string`/`sql.NullString` as
`2026-08-02T23:24:33Z`. Parsing it with a single space-form layout silently never
matches. This turned the mobile token-revocation check into a no-op that allowed every
token until it was caught in end-to-end testing.

Parse with `lastRankParseTime`, which handles both shapes, and compare as `time.Time` —
never as strings.

### CSP — no inline scripts allowed (`script-src 'self'` only)
`scripts/install.sh` sets `script-src 'self' https://cdn.jsdelivr.net` — **`'unsafe-inline'` is not in `script-src`**. Any inline `<script>` block in a template will be silently blocked in production (and on Android, this is immediately visible as a broken feature).

All template config vars have been migrated to `data-*` attributes. **Never add a bare `<script>` block to a template.** Use `data-*` on a container element instead:

```html
<!-- After (in template) -->
{{define "scripts"}}
<div id="page-config" data-can-manage="{{if .CanManage}}true{{else}}false{{end}}" hidden></div>
<script src="/feature.js"></script>
{{end}}
```

```javascript
// After (in JS)
const cfg = document.getElementById('page-config').dataset;
const CAN_MANAGE = cfg.canManage === 'true';
```

If you need layout.html-level JS (e.g. mobile nav handlers), add it to `static/global.js` — not as an inline script.

### XLSX export needs the SheetJS tag on that page template

CSV export is self-contained in `table-utils.js`; **XLSX is not**. `TableExport.xlsx`
depends on SheetJS, which is a per-template CDN script:

```html
<script src="https://cdn.jsdelivr.net/npm/xlsx@0.18.5/dist/xlsx.mini.min.js"></script>
```

The trap is that the button is wired up whether or not the lib is there:
`table-utils.js` auto-attaches **both** a CSV and an XLSX button to every
`table[data-export-csv]`. Miss the script tag and CSV works while XLSX throws a
`ReferenceError` — a dead button, no toast, nothing but a console line. The
Members page shipped that way.

So a page needs the tag if **either** is true:
- it has a `data-export-csv` table (the buttons are auto-wired), or
- its JS calls `TableExport.attach(` / `TableExport.xlsx(` / `XLSX.*` directly (e.g. `polls.js`, whose
  tag lives in `comms.html` — the template that loads it, which is not always
  the one named after it).

`build-check.yml`'s **"XLSX export dependency check"** fails the PR on both
cases. `TableExport.xlsx` also guards on the lib being absent and shows a toast,
so a miss degrades visibly rather than silently — but the check is what stops it
reaching a user.

### Browser translation — never build a payload from rendered DOM text

The app has no i18n framework; non-English speakers use the browser's built-in
translation (Chrome/Edge/Safari). That rewrites **text nodes in place**, so any
value read back out of the DOM is whatever the translator last put there.

The corollary is that **attributes are safe** — the translator never rewrites
them. Quick Search relies on exactly this, matching on `row.dataset.search`
rather than `textContent`; see the comment above `QuickSearch` in
`static/global.js` and rule 2 of "Searchable lists" below. Same rule, two
readings: what the translator can reach is text nodes, not attributes.

```javascript
// Wrong — copies/saves/exports the browser's translation
element.textContent = generatedText;
// ...later...
save(element.textContent);

// Correct — the rendered node is display-only
let sourceText = generatedText;
element.textContent = sourceText;
// ...later...
save(sourceText);
```

Retain the original value in a variable (or re-read the data object that
produced it) and build every clipboard copy, save body, and export from there.
This is already the pattern in `copyWithVariables` (`mail.js`), which copies
from the fetched template `content` and from `input.value` — never from
rendered text. `storm.js`'s battle mail was the exception and now holds
`generatedMailText`.

Form controls are the mirror image of the same trap: **never render user
content into a form control server-side.**

```html
<!-- Wrong — a translatable text node; saving the form writes the translation back -->
<textarea>{{.Notes}}</textarea>

<!-- Correct — ship it empty and populate from JS -->
<textarea id="notes-field"></textarea>
```

```javascript
document.getElementById('notes-field').value = data.notes;
```

`.value` set from JS is not a text node and is not translated, so the round
trip is safe. Server-rendered `<textarea>{{...}}</textarea>` content is, and
overwriting the original is silent — no error, no log line. `build-check.yml`
fails the build on that pattern.

### `translate="no"` on identifier surfaces, not on prose

`translate="no"` is inherited by descendants and can be overridden by
`translate="yes"` further down, so mark a container once rather than every leaf.

Apply it to surfaces whose text is an **identifier or a payload** — player and
alliance names, tags, anything pasted into the game verbatim, and every table
the CSV/XLSX helper can reach. The export (`table-utils.js`) reads
`th.textContent` / `td.textContent`, so a translated table exports translated
member names that no longer match on re-import. **Any new table given
`data-export-csv` must also carry `translate="no"`** — and so must any template
table with a name column (`Member`, `Name`, `Player`, `Commander`, `Conductor`,
`VIP`, `Alliance`, `User`, …), exportable or not: a translated player name is one
nobody can find in the game. `build-check.yml` enforces both, keyed on the `<th>`
text for the second.

Do **not** apply it to member-written prose — shout-out notes, mail bodies,
ally/prospect notes, strike reasons, reward notes. That content is exactly what
a non-English speaker needs translated. Where prose sits inside a marked table,
opt the cell back in (see the Note cell in `renderRewardsTable`, `season-hub.js`).

Two things that look like they need it but don't:

- **A table built detached from the document** — the translator never sees it.
  `buildExportTable` (`members.js`) constructs its export table at click time
  from the data array, so that export is already safe.
- **`<input>` / `<select>` values** — `input.value` and `option.value` are not
  translated. Only `option.text` is, which is why reading `.value` is correct
  and `storm.js`'s registration table reading `option.text` for its time-slot
  headers is fine (display text, not payload). The flip side still bites the
  *reader*: a `<select>` listing member names **renders** translated names, so a
  roster dropdown needs `translate="no"` on the control even though what it
  submits is safe.

#### Marking JS-built DOM: `noTranslate` (`global.js`)

Templates say this with a `translate="no"` attribute. JS-built DOM has no such
container to mark, so mark the node as it is built — three helpers, all in
`global.js` and therefore loaded before every page script:

| Helper | Use |
|---|---|
| `noTranslate(el)` | Stamp (and return) the element holding an identifier. |
| `setLabeledName(el, label, name)` | Render `"<prose label><identifier>"` — e.g. `setLabeledName(h2, 'Archive ', name)`. Keeps the label translatable; a plain `el.textContent = 'Archive ' + name` freezes both or neither. |
| `noTranslateChoices(instance)` | Wrap every `new Choices(…)` over a list of names. **Choices.js wraps the original `<select>` and renders the visible list as a SIBLING of it**, so `translate="no"` on the `<select>` never reaches the rendered items. |

The `el()` helpers in `dashboard.js` / `lastrank.js` / `vs-league.js` /
`external-alliances.js` / `alliance-report.js` pass unknown keys through to
`setAttribute`, so those files write `translate: 'no'` in the props object
instead.

**Mark the smallest element that wraps the identifier.** Marking a whole card,
row or table also freezes its buttons, headings and empty states, which are UI
prose a non-English reader does need. Where a row genuinely mixes the two, split
it: a bare text node can't be opted out, so give the name a `<span>` of its own
(see `buildMemberChip` in `storm.js` and `defaultRenderRow` in `member-picker.js`).

A leaf already inside a marked ancestor needs nothing — the rows built by
`rankings.js`, `vs.js`, `upload.js` and `season-hub.js` land in tables the
template already marked.

### Inline translation of member prose: `TranslateBlock`

Page translation is all-or-nothing and can only run in one direction. It does
nothing for the opposite case — an English reader meeting one Spanish shout-out
inside an English page — because `layout.html` declares `lang="en"` and Chrome
detects the page as English, so the bar is never offered however foreign that
card is.

`TranslateBlock.attach(el, sourceText)` (`static/translate.js`, loaded from
`layout.html` after `global.js` so `svgIcon` exists) puts a per-block Translate
control on member-written prose. Always pass the text from the **data**, not
`el.textContent`. Currently wired to 8 render sites: shout-out notes
(`dyno.js`), season mail items (`season-hub.js`), prospect notes
(`recruiting.js`), ally notes (`allies.js`), schedule event notes
(`schedule.js`), and the strike/excuse reason cells (`accountability.js`,
`accountability_profile.js`).

**Three tiers, in this order** (`resolve()` in `translate.js`):

1. **Shared server cache** — keyed on `sha256(text) + target_lang`, so it needs
   **no language detection at all**. That is what makes it viable as the first tier.
2. **On-device, only when `Translator.availability()` is `'available'`** — never at
   `'downloadable'`, which is the path that stalls. Note Chrome **masks** pack status
   for anti-fingerprinting and reports `'downloadable'` regardless of what is cached,
   so this tier rarely fires there. It is honest, not load-bearing: **do not build
   anything that depends on it firing.** With a backend configured, the practical
   behaviour is server-wins.
3. **Server backend** (`translation.go`) — Cloud Translation auto-detects the source,
   so this tier needs no client detection either. That is what makes it work on a
   phone, where the built-in APIs do not exist.

The extra cache round trip is only spent when tier 2 is plausible; otherwise the
client goes straight to the full request, which checks the cache server-side anyway.
Common path: **one** round trip.

**Rules that must hold:**

- **On-device results are NEVER written to the shared cache.** Every user reads that
  store; letting a client write to it is a way to put words in another member's mouth.
  Server-authored only.
- **The cache is also the spend ledger.** `monthlyCharsUsed()` sums `char_count` for
  the month, so **rows are never DELETEd** — a delete undercounts the month and the cap
  leaks. Anything retiring an entry (a future "this translation is wrong" flag) must use
  a column, not a DELETE.
- **Same-language answers store an EMPTY `translated_text`**, with `source_lang ==
  target_lang` as the marker. Writing the original back would put a second copy of
  member prose in a table that deliberately holds only a hash of it.
- **Hashing happens server-side.** The obvious alternative — the client hashing and
  asking about a digest — needs `crypto.subtle`, which exists only in a **secure
  context**. This app is routinely reached over plain HTTP on a LAN, which is exactly
  the deployment a server backend exists to serve.
- **`/api/translate` refuses unless the mode is a server mode.** Without that, an
  install holding `gcp_vision` credentials for OCR could have its Translation quota
  spent on a feature the operator never enabled. It is also the only route in the app
  that spends a metered external quota, hence the per-user rate limit.
- **`Translate()` is shaped read → fetch → write** — cache read and budget SUM complete
  before the upstream call, the INSERT after. With `SetMaxOpenConns(1)` anything else is
  the silent process-hang gotcha.

**Cloud setup** reuses the existing `gcp_vision` service-account credential — no second
key. The operator enables the Cloud Translation API and grants
`roles/cloudtranslate.user`; the project id is parsed from the key itself. `mimeType` is
set to `text/plain`, or the v3 default (HTML) mangles `&` and `<` in ordinary prose.

Three things to know before extending it:

1. **It is desktop-only, by nature of the API.** Chrome/Edge's built-in
   `Translator` / `LanguageDetector` do not exist on mobile browsers and need a
   secure context, so the control never renders on a phone or over plain-HTTP
   LAN access — absent, not broken. Do not "fix" this with a polyfill; making it
   work on mobile means a server-side fallback, which is a cost and privacy
   decision, not a coding one.

   > **The two engines disagree on `downloadprogress`.** Chrome reports `loaded`
   > as a 0–1 fraction; Edge reports `loaded`/`total` as byte counts. Normalise
   > via `progressPct()` — multiplying Edge's byte count by 100 renders
   > "Downloading 4823700%". Never branch on user agent here: the API is a
   > standards-track proposal, so treat it as a capability and tolerate both
   > shapes.
   >
   > **A first-run model download sometimes never starts**, leaving `create()`
   > pending with zero progress events. Microsoft documents the remedy as
   > restarting the browser. That is why the stall guard exists and why its
   > message invites a retry instead of reporting permanent failure.

   > **Testing it locally: use `localhost`, not the LAN IP.** `localhost` and
   > `127.0.0.1` are secure contexts without TLS, so `http://localhost:8080`
   > shows the control. `http://10.7.1.16:8080` — the same dev server reached by
   > IP, which is a normal way this app gets opened — is *not*, so the control
   > is silently absent and the feature reads as broken. Production behind Caddy
   > is HTTPS and fine.
2. **`attach` restructures the element.** The prose moves into a
   `<span class="tl-text">` so the control survives swapping text back and forth,
   and the element is stamped `data-export-text` with the **original**.
   The export (`table-utils.js`) prefers that attribute, so a translated cell
   still exports its source text — without it, this feature would reintroduce
   precisely the export bug the rules above exist to prevent.
3. **Detection is deliberately two-track.** A model download needs user
   activation, which a render pass does not have. So the detector is created at
   render time only when it needs no download (giving the precise behaviour: no
   control at all on prose already in the reader's language); otherwise the
   control is shown and the language settled on first click, which does carry
   activation.

### One structural width breakpoint — everything else is fluid

The site has a **single** width breakpoint: `@media (max-width: 768px)` (and its
complement `@media (min-width: 769px)`). It exists for one structural reason — it
swaps the whole navigation chrome: desktop sidebar ↔ mobile header + fixed
bottom-tabs + off-canvas menu (`.app-shell` goes column, `.sidebar` hidden). That
discrete component swap can't be expressed fluidly, so it stays.

**Do not add new width breakpoints.** All other responsiveness is fluid:
- **Type & spacing** → `clamp(min, vw-based, max)` (e.g. `main { padding: clamp(15px, 3vw, 30px) }`).
- **Card/column grids** → intrinsic `columns: <width>` or `grid-template-columns: repeat(auto-fit, minmax(<min>, 1fr))` so they reflow on their own (see `#dashboard-grid`). For a *fixed set* of column counts, use **container queries** (`container-type: inline-size` + `@container`), which are component-scoped — not page breakpoints (see `.week-grid`'s 7/4/2/1 stepping).
- **Toolbars / button rows / headers** → `flex-wrap` + `margin-left:auto` / `justify-content` (see `.season-header`).
- **Overflowing tabs / wide tables** → `overflow-x: auto` (tab strip scrolls at all widths; tables use `.table-scroll`).

A genuine *mobile-shell* behaviour (something that only makes sense because the
bottom-tabs / off-canvas nav exists — e.g. the `--table-vh-buffer`, the mobile
sticky first table column, capping a drag pool's height) belongs **inside the
existing `≤768px` block**, not in a new breakpoint. Avoid coupling JS to a width
via `matchMedia`; prefer CSS. If you must, key it to `768px` so CSS and JS agree.

### Season templates carry provenance, and a corrected template never rewrites a season

Migration 088 gave every template event row a stable `key`, a `source` and a `grade`
(`validEventGrades`: official, cpt_hedge, guide, owner, requester, conflict, unverified), and
`season_events` the same three as `template_key` / `source` / `grade`, stamped at season create.

- **A seed correction replaces a template column only while it still reads as shipped** —
  `json(col) = json('<the old shipped text>')`, column by column, inside a `CASE WHEN
  json_valid(col)` so a malformed blob is left alone instead of aborting the migration (and
  blocking boot). An operator's edited column is never overwritten. Copy that shape for any
  future seed fix.
- **Seasons are never rewritten.** `GET /api/season-hub/seasons/{id}/template-diff`
  (`season_template_diff.go`) compares a season's rows with its template's — by
  `template_key`, else a fallback for pre-088 rows (same label/type/week/day; else same type
  in the same slot; else same label and type), reporting more than one candidate as
  *ambiguous* rather than guessing. Edit Season shows it with a per-row Apply through the
  ordinary season-event endpoints. Pushed calendar rows don't move; the next push reports drift.
- **The template editors round-trip what they don't show.** `buildEventsEditor.getJSON`
  starts each row from its parsed original; the template write handlers refuse malformed
  JSON (`validateTemplateJSON`) and key any row that has none (`ensureTemplateEventKeys`).

### Season reward tiers are per-season rows, and `reward_tier` has no CHECK

Reward tiers were four fixed columns on `seasons` (`tier_count_leader`/`core`/
`elite`/`valued`) plus a `CHECK(reward_tier IN (...))` on `season_rewards`.
Migration `068` replaced both with `season_reward_tiers` — a per-season list
keyed `(season_id, key)`, modelled on `season_trackables`.

**Dropping the CHECK required rebuilding `season_rewards`** (SQLite cannot ALTER
a CHECK away — same create-copy-drop-rename as `030_season_mail_text.sql`). That
CHECK was the *only* validation on `reward_tier`, so it is now enforced in Go by
`rewardTierExists`, called from **both** `handleRewardSave` and
`handleRewardUpdate`. Any new path that writes `season_rewards.reward_tier` must
call it too — without it the column accepts arbitrary strings.

Three more rules:

1. **A tier's `key` is immutable; its `label` is not.** The key is the value
   stored on every `season_rewards` row. Renaming the label deliberately flows
   through to rewards already assigned — safe because the tier list is
   per-season, so past seasons keep their own rows.
2. **A tier with rewards assigned cannot be deleted** (409), exactly as a
   trackable with recorded data cannot. Renders of an orphaned key still fall
   back to showing the raw key rather than blanking.
3. **Tier CRUD is gated on `manage_season_config` (R5)** — season setup, seeded
   from `manage_season_rewards`, which now covers only assigning rewards. Tier
   counts were always R5-only; a wider gate would silently extend access to R4.

**Tiers belong to the template** (migration 088, private-docs 299): the game's counts
change by season (S1–S2 Leader 1 / Core 10 / Elite 20 / Valued 69; S3+ add Tactician 4
and take Core 15 / Elite 30 / Valued 50). `season_templates.reward_tiers` is its own
column, edited in Settings → Season Templates, and a season created from a template
starts with it (`templateRewardTiers`). The global list in
`settings.season_reward_tiers_default` is the **fallback** — for a blank season, a
custom template with none, or a template list that no longer validates. Both lists pass
`cleanRewardTierList`. The tiers are a column rather than a key inside `defaults` because
older `buildDefaultsEditor`s re-emitted a fixed three-key object; that editor now starts
from the parsed original, so `defaults` round-trips keys it doesn't show
(`key_event_total`, `resource_name`).

Badge colours are palette slots (`purple`/`info`/`success`/`warning`/`danger`/
`neutral`) validated against `validTierColors` in Go and rendered as
`.tier-badge.tone-*` in **`styles.css`** (global — the Settings page previews
them and does not load `season-hub.css`). There are exactly **two** lists to keep
in sync: `validTierColors` (Go) and `PALETTE_COLORS` (`color-picker.js`).

**Colour pickers live in `color-picker.js`, NOT `global.js`.** The `ColorPicker`
namespace (`PALETTE` / `buildSelect` / `make` / `setValue` / `upgradeAll` /
`destroyIn`) drives both the file-tag editor and the two reward-tier editors, with
its preview CSS in `color-picker.css`. Pass `'tier-color-choices'` as `extraClass`
to render each option as the badge it produces instead of a swatch dot.

> **Why not `global.js`:** the upgrade needs Choices.js, a per-template CDN
> script, while `global.js` loads on every page — so a helper there implies an
> availability it cannot promise. The XLSX export was the cautionary tale in
> the other direction (see "XLSX export needs the SheetJS tag"): it sat in
> `global.js`, depended on the per-template SheetJS tag, and shipped as a dead
> button on the Members page. Keep a CDN-dependent helper beside its dependency.
>
> `build-check.yml`'s **"Colour picker dependency check"** enforces it, failing a
> template that loads `color-picker.js` without Choices or without
> `color-picker.css`, and one whose page JS calls `ColorPicker.*` without loading
> the module at all.

Every entry point degrades to a plain, working `<select>` when Choices is absent —
a missed tag costs the preview, never the feature. **Keep the Choices-dependent
half separate from anything that isn't**: an early `if (!window.Choices) return`
that also guards unrelated work silently disables it. That exact bug existed here
in review — `refreshOrderButtons` sat behind the Choices guard, so a page without
the lib would have lost its reorder end-stops too.

> The badge variant has to out-specify `choices-theme.css`, which paints the
> highlighted row accent-on-white at specificity **0-4-0**. Left alone it renders
> every option's text white on its own pale background — unreadable, and it
> defeats the preview. The per-tone `is-highlighted[data-value]` rules restate the
> tone at 0-5-0 and turn hover into a ring instead of a fill. Any new
> `.color-choices` variant needs the same treatment.

**User-ordered lists use buttons, not a `sort_order` field.** `buildOrderButtons(tr,
onMove)` / `refreshOrderButtons(tbody)` / `rowPosition(tr)` (`global.js`) move a row
among its siblings and disable the direction it can't go. `rowPosition` is
deliberately not `tr.rowIndex`, which counts header rows. In the per-season editor a
move persists immediately (one PUT per row whose position actually changed) so the
badges behind the modal stay in step; unsaved new rows are skipped and pick up their
position when first saved.

### Former/archived members have rank `'EX'`, not `'Former'`
Members removed from the alliance are stored with `rank = 'EX'`. Any query or JS filter that needs only active members must exclude this rank explicitly. Filtering by `'Former'` silently does nothing — that string does not exist in the data.

```sql
-- Wrong — 'Former' never matches anything
WHERE m.rank != 'Former'

-- Correct
WHERE m.rank != 'EX'
```

```javascript
// Wrong
members.filter(m => m.rank !== 'Former')

// Correct
members.filter(m => m.rank !== 'EX')
```

### rank is TEXT, not INTEGER
`rank_permissions.rank` is `TEXT PRIMARY KEY` with values `'R1'`–`'R5'`. Integer comparisons silently do nothing.

```sql
-- Wrong
UPDATE rank_permissions SET col = true WHERE rank >= 4;

-- Correct (see 008_schedules.sql as the canonical pattern)
UPDATE rank_permissions SET col = 1 WHERE rank IN ('R4', 'R5');
```

### Modals must go in `{{define "modals"}}`, not `{{define "content"}}`
`layout.html` renders `{{block "modals" .}}` **outside** the `.container` div. Modals placed inside `{{define "content"}}` are trapped inside the container, which creates a stacking context that breaks `position: fixed` overlays — the backdrop won't cover the page correctly.

```html
{{define "content"}}
  <!-- page body only -->
{{end}}

{{define "modals"}}
  <div id="my-modal" class="modal">
    <div class="modal-content">...</div>
  </div>
{{end}}
```

### Use the global `.modal` / `.modal-content` classes
`styles.css` already defines `.modal` (hidden by default, toggled via `style.display='flex'`) and `.modal-content` (styled box). Don't write custom modal CSS — use these.

### Never add `class="hidden"` to a `.modal` element
`.modal` is already `display: none` by default. Adding `.hidden` (which is `display: none !important`) is redundant, but more importantly it **breaks the open logic**: `element.style.display = 'flex'` cannot override `!important` from a stylesheet rule, so the modal will silently stay hidden.

- **Open**: `modal.style.display = 'flex'`
- **Close**: `modal.style.display = ''` (clears the inline style; `.modal`'s own `display: none` takes back over)

```html
<!-- Correct — no extra hidden class needed -->
<div id="my-modal" class="modal">
```

### Tab switching: use `style.display = 'block'`, never `style.display = ''`
`styles.css` has a global rule `.tab-content { display: none }`. If you clear a tab's inline style with `style.display = ''`, the element reverts to the CSS rule and stays hidden — tabs appear broken (cursor changes, nothing happens).

Always show the active tab with an explicit value:
```javascript
// Wrong — reverts to CSS display:none
target.style.display = '';

// Correct
target.style.display = 'block';
```

Also show the **initial** active tab explicitly in `DOMContentLoaded` — CSS hides all `.tab-content` by default, so nothing is visible on load until JS sets it:
```javascript
const activeBtn = document.querySelector('.tab-btn.active');
if (activeBtn) {
    const target = document.getElementById('tab-' + activeBtn.dataset.tab);
    if (target) target.style.display = 'block';
}
```

`.tab-bar` / `.tab-btn` styles are defined in `styles.css` (globally available). No need to add them to page CSS — they work automatically on any page that uses `.tab-bar` / `.tab-btn` markup.

### Inline `style="display:none"` in templates is intentional (Category B)

Dozens of `style="display:none"` inline styles remain across `templates/`. These
were triaged in Epic 43 and confirmed as **Category B**: elements that JS reveals
later via `element.style.display = 'block'` (or `'flex'`). The inline style hides
them on first paint, before the page script runs — removing it would flash the
element visible on load.

Do **not** bulk-remove these. Before deleting any one of them, find the matching
JS toggle that shows it (`getElementById(...)...style.display = ...`) and confirm
it isn't the initial-hidden state for that element.
When a [Choices.js](https://cdn.jsdelivr.net/npm/choices.js@10.2) `<select>` lives inside a `<form>`, Choices attaches a `reset` listener to that form. On `form.reset()` it restores the dropdown to the state captured **at init** — i.e. only the `<option>`s present in the template HTML — silently discarding anything you added later via `setChoices()`.

This bit `admin.js`: the roster is loaded once at page-load (`populateMemberDropdown` → `setChoices`), but `showCreateUserModal()` calls `user-form.reset()`, which emptied the member dropdown every time the New User modal opened.

If you call `form.reset()` on a form containing a Choices select, **re-run your `setChoices()` populate immediately after the reset** (see `showCreateUserModal` in `admin.js`). Selecting a value with `setChoiceByValue()` is not enough — that sets the selection, it does not restore the option list.

### CSRF is handled globally
`filippo.io/csrf/gorilla` rejects cross-origin browser requests on every method except GET/HEAD/OPTIONS, using `Sec-Fetch-Site` and falling back to `Origin` vs `Host`. Requests carrying neither header (non-browser clients) pass. It ignores tokens: `csrf.TemplateField` and `static/csrf.js`'s `X-CSRF-Token` header are kept only for API compatibility. Page JS needs to do nothing — and must not mutate state on a GET.

### Admin preview as rank: `IsAdmin` is false under a preview

`loadSessionUser` (`middleware.go`) is where a session becomes an `AuthUser`, and both
`authMiddleware` and `getPageData` go through it. When an admin's session carries
`preview_rank`, it sets `IsAdmin = false`, `Rank = <previewed rank>`, `PreviewRank` and
`RealIsAdmin = true`, so every downstream check answers as that rank. `MemberID` stays the
admin's own — "own" data is untouched. `userHasPermission` accepts a nil `MemberID` while a
preview is active (an unlinked admin has none).

- **Gate on `IsAdmin`, never on `RealIsAdmin`.** Only `requireRealAdmin`, which guards the two
  `/api/preview-rank` routes, reads `RealIsAdmin` — it is what lets an admin switch or exit a
  preview at all. Anything else reading it would leak admin rights into the preview.
- **New permission checks go through `userHasPermission`**, not a hand-rolled
  `MemberID != nil` test — `getActivityLog` had one and would have 403'd an unlinked admin
  previewing a rank that holds `view_activity`.
- The `rank_preview` activity rows are sensitive, so they show only after Exit.

### Pass `canManage` to the template, not the permission column name
Handlers resolve the boolean server-side and pass it to the template. The column name never reaches the frontend.

```go
data := getPageData(r, "...", "feature")
data.CanManage = data.Permissions.ManageFeature
renderTemplate(w, r, "feature.html", data)
```

```html
{{define "scripts"}}
<script>window.CAN_MANAGE = {{if .CanManage}}true{{else}}false{{end}};</script>
<script src="/feature.js"></script>
{{end}}
```

### Parameterised queries everywhere
No string-formatted SQL for user input. All DB writes should use `?` placeholders.

### Wrap deletes in a transaction
Even when cascades handle children, wrap category/parent deletes in a transaction — consistent with existing handlers.

### Validate required CSV columns before the row loop — never silently skip
After building a `colMap` from CSV headers, check that all required columns are present **before** entering the row loop. A missing column causes every row to hit a `continue`, returning an empty result with no error — a silent failure that's very hard to debug.

```go
// Wrong — silently skips all rows if "name" column is missing
for _, row := range records[1:] {
    nameIdx, ok := colMap["name"]
    if !ok { continue }
    ...
}

// Correct — fail fast with a clear error
nameIdx, ok := colMap["name"]
if !ok {
    http.Error(w, "CSV missing required column: Member (or Name)", http.StatusBadRequest)
    return
}
for _, row := range records[1:] { ... }
```

Also map expected header aliases up front (e.g. `"member"` → `"name"`, `"day 1"` → `"monday"`) so the column check is reliable regardless of export format.

### Never leak raw errors to the client
Do not pass `err.Error()` (or any internal error string) directly to `http.Error`. Log the detail server-side with `slog.Error` and return a generic message to the client.

```go
// Wrong
http.Error(w, err.Error(), http.StatusInternalServerError)

// Correct
slog.Error("short description of what failed", "error", err)
http.Error(w, "Database error", http.StatusInternalServerError)
```

For bad-request (400) errors from JSON decode failures, use `"Invalid request body"` — no logging needed since it's a client error. Validation messages (missing fields, bad enum values) are safe to return as-is since they are written by us, not sourced from the DB or runtime.

## Template blocks

| Block | Purpose |
|-------|---------|
| `header_text` | `<h1>emoji Title</h1><h2>Subtitle</h2>` — matches page header style |
| `head_tags` | Link page CSS: `<link rel="stylesheet" href="{{asset "/feature.css"}}">` |
| `content` | Main page body |
| `scripts` | JS includes + inline `window.*` config vars |
| `modals` | Modal HTML — rendered outside the container div |

## Adding a new permission

Permissions are stored as a JSON blob in the `rank_permissions.permissions`
column (one row per rank), serialized from the `RankPermissions` struct — **not**
as one column per permission. Since Epic 30 there is no migration and no
SELECT/Scan change; adding a permission is two edits in `models.go`:

1. Add `FieldName bool \`json:"key_name"\`` to the `RankPermissions` struct.
2. Add a `PermissionRow{Key: "key_name", Label: "Human Label"}` to the
   appropriate `PermissionGroup` in `PermissionGroups` (or add a new group).

No migration required — the new key round-trips through `json.Marshal` /
`json.Unmarshal` automatically and appears in the Settings → Permissions Matrix
UI. `allPermissionsTrue()` (admin shortcut) reflects it via struct reflection,
so nothing else needs touching.

> Note: legacy per-rank permission *columns* added by `008_schedules.sql` and
> friends predate the JSON blob and are no longer the write path — do not add
> new ones.

## Frontend JS hardening — build DOM, never HTML strings

Every file in `static/` has been migrated off `innerHTML` string injection to safe DOM
construction. **Keep it that way**: new code builds nodes, it does not concatenate markup.

**Target pattern** — `createElement` + `textContent`, never HTML strings:
```javascript
// Safe
const card = document.createElement('div');
card.className = 'member-card';
card.textContent = member.name;   // never executes HTML
container.appendChild(card);

// For clearing + replacing children
container.replaceChildren(...items);  // or replaceChildren(singleNode)
```

**Event handling** — wire via `addEventListener`, never inline `onclick` in generated markup:
```javascript
btn.addEventListener('click', () => editMember(member.id));
```

**`escapeHtml()`** — there is no injection point left that needs it. If you find yourself
reaching for it, you are building a string where you should be building a node.

**Modals** — the global `.modal` class centres with `display: flex`. Open with
`modal.style.display = 'flex'` (never `'block'`), close with `modal.style.display = ''`, and
never add `class="hidden"` to a `.modal` — see the gotcha above for why that breaks opening.

`static/dashboard.js`'s `el()` helper (documented below) is the reference implementation for any
new file that builds significant DOM.

## JS DOM standards — colors and styles

The same token rules that apply to CSS apply to JavaScript. Every color set via `element.style.cssText` or `element.style.color` must use `var(--token)`. Hardcoded hex values do not respond to theme changes.

```javascript
// ❌ Wrong — hardcoded, breaks dark mode
span.style.cssText = 'color:#63b3ed;font-size:0.85em;';

// ❌ Wrong — non-existent token, silently falls back
span.style.color = 'var(--danger-color)';

// ✅ Correct
span.style.cssText = 'color:var(--color-info);font-size:0.85em;';
span.style.color = 'var(--color-danger)';
```

When JS creates the same styled element repeatedly (e.g. a badge), the color belongs in a CSS class — not a `style.cssText` string duplicated across every render call. Apply classes via `element.classList.add('badge-hq')`.

**Chart.js** — read the color token at init time rather than hardcoding:

```javascript
// ❌ Wrong
Chart.defaults.color = '#718096';

// ✅ Correct
Chart.defaults.color = getComputedStyle(document.documentElement)
    .getPropertyValue('--text-muted').trim();
```

### Reference: `dashboard.js` `el()` helper

`dashboard.js` defines a clean DOM builder that never uses `innerHTML` or hardcoded colors. Use it as a reference pattern for any new JS file that constructs significant DOM:

```javascript
function el(tag, props, ...children) {
    const node = document.createElement(tag);
    if (props) {
        Object.entries(props).forEach(([k, v]) => {
            if (k === 'className')    node.className = v;
            else if (k === 'textContent') node.textContent = v;
            else if (k === 'style')   Object.assign(node.style, v);
            else node.setAttribute(k, v);
        });
    }
    children.forEach(c => {
        if (c == null) return;
        node.appendChild(typeof c === 'string' ? document.createTextNode(c) : c);
    });
    return node;
}
```

## UI feedback — never use browser dialogs

All user-facing feedback must go through the helpers in `static/global.js`. Browser-native `alert()`, `confirm()`, and `prompt()` are banned — they block the main thread, ignore theming, look out of place, vary wildly across browsers and operating systems, and break automated tests.

| Need | Use |
|------|-----|
| Success/error notification | `showToast(message, type, duration)` — `type` is `'success'` (default), `'error'`, or `'info'` |
| Destructive confirmation | `await showConfirm(message, confirmLabel, title)` — returns `true`/`false` |
| Inline field validation | `setFieldError(fieldEl, message)` / `clearFieldError(fieldEl)` / `clearAllFieldErrors(formEl)` |
| Input from user | Add a dedicated `<div class="modal">` in `{{define "modals"}}` with its own form |

```javascript
// Confirmation before delete
if (!await showConfirm('Delete this entry?', 'Delete')) return;

// Toast on success
showToast('Entry deleted.');
showToast('Something went wrong.', 'error');

// Inline field error
setFieldError(document.getElementById('name-input'), 'Name is required.');
```

`showConfirm` supports a `title` parameter (third arg) for cases where the heading should differ from the body, e.g. displaying newly-created credentials.

For feedback tied to one control rather than to the page, an inline `<p class="status-msg">` beside
the triggering action is also fine — set its `textContent` and clear it after a few seconds.

> The older inline button-swap pattern — hide the Delete button, append a `"Sure?" [Yes] [No]`
> span in its place, restore it on No — is **retired**. It was temperamental and inconsistent.
> No page uses it any more and neither `alert()` nor `confirm()` appears anywhere in `static/`;
> don't reintroduce either.

## CSS variables — always use tokens, never hardcode colors

`styles.css` defines a semantic token layer in all four theme blocks (`:root`, `html.theme-light`, `html.theme-dark`, `@media (prefers-color-scheme: dark) html.theme-auto`). New feature CSS files must use these tokens exclusively — hardcoded hex/rgb values do not adapt to dark mode.

### Available tokens

| Token | Light value | Dark value | Usage |
|-------|-------------|------------|-------|
| `--bg-primary` | `white` | `#1a1f2e` | Main page / card backgrounds. Prefer over `--container-bg` in new code. |
| `--bg-secondary` | `#f8f9fa` | `rgba(255,255,255,0.05)` | Toolbars, filter bars, form sections, table row hover. |
| `--bg-tertiary` | `#edf2f7` | `rgba(255,255,255,0.08)` | Nested backgrounds, code snippets, non-primary table headers. |
| `--text-primary` | `#333` | `#e9ecef` | Body text, headings, labels. |
| `--text-secondary` | `#666` | `rgba(255,255,255,0.7)` | Subtext, metadata, table column headers. |
| `--text-muted` | `#6c757d` | `rgba(255,255,255,0.6)` | Placeholders, hints, timestamps. |
| `--border-color` | `#e9ecef` | `rgba(255,255,255,0.1)` | All borders, dividers, table separators. |
| `--color-primary` | `#667eea` | `#667eea` | Accent, focus rings, active states. |
| `--color-info-bg` / `--color-info` | `#dbeafe` / `#1d4ed8` | `rgba(59,130,246,0.15)` / `#93c5fd` | Info panels, at-risk badges. |
| `--color-success-bg` / `--color-success` | `#dcfce7` / `#15803d` | `rgba(34,197,94,0.15)` / `#86efac` | Success states, eligible badges. |
| `--color-warning-bg` / `--color-warning` | `#fef3c7` / `#d97706` | `rgba(251,191,36,0.12)` / `#fbbf24` | Warnings, needs-improvement badges, profile expiry notices. |
| `--color-danger-bg` / `--color-danger` | `#fee2e2` / `#dc2626` | `rgba(248,113,113,0.12)` / `#f87171` | Errors, destructive actions. |
| `--color-purple-bg` / `--color-purple` | `#ede9fe` / `#6d28d9` | `rgba(109,40,217,0.15)` / `#c4b5fd` | Role/privilege indicators, Admin nav, profession badges. |
| `--input-bg` / `--input-border` | `white` / `#dee2e6` | `#252b3b` / `rgba(255,255,255,0.2)` | Form inputs, selects, textareas. |

### Non-existent token names — do not use

These names appear in older code but are NOT defined in `styles.css`. They silently fall through to browser defaults in dark mode:

- `--danger-color` → use `--color-danger`
- `--accent-color` → use `--color-primary`
- `--primary-color` → use `--color-primary`
- `--text-color` → use `--text-primary`

### Additional CSS rules

- **New page CSS** goes in `static/feature.css`, linked via `{{define "head_tags"}}`. Never embed `<style>` in templates.
- **Prefer `--bg-primary`** over `--container-bg` in new page CSS files. `--container-bg` remains in the core layout rules where it already exists.
- **Buttons**: use `.btn .btn-primary / .btn-secondary / .btn-danger` (+ `.btn-sm`). The older `.primary-action-btn` / `.secondary-action-btn` classes are deprecated — do not use in new code.
- **Card borders**: interactive data-entity cards (member, award, day, mail item) use `border: 2px solid var(--border-color)`. Toolbar/filter panel cards use `border: 1px solid var(--border-color)`.
- **Global utilities** — the following classes are defined in `styles.css` and available on every page without importing page CSS:
  - `.data-table` — standard table with gradient header
  - `.filter-chip` / `.filter-chip-label` — pill-shaped filter button with active state
  - `.tab-toolbar` / `.status-msg` — tab action row and async status text
  - `.badge-hq` / `.badge-troop` / `.badge-profession` / `.badge-squad-type` — secondary member badges (used alongside `.member-rank`)
  - `.btn`, `.btn-primary`, `.btn-secondary`, `.btn-danger`, `.btn-sm`
  - `.form-input` — input/select/textarea styling (alias for `.form-group input`)
  - `.filter-search-wrap` — the search box + clear (×) button, used both inside the
    filter panel and by QuickSearch (its `.quick-search` modifiers, and the export
    group's `.table-export-actions` / `.export-scope`, live in `table-utils.css`)
  - `.tab-count` — row-count text beside a toolbar search ("12 of 98")

### Compact numbers: `formatCompact`

`formatCompact(n, opts)` (`static/global.js`) is the **only** compact-number formatter —
`123456789` → `123.46M`. Never write a page copy: they drifted three ways before this landed,
and `build-check.yml`'s "Compact number check" fails a `toFixed(…) + 'M'`-style formatter, or a
page-level `function formatCompact`, in any page script.

- **The rule:** two decimals with trailing zeros dropped (`2.5M`, never `2.50M`); the tier from
  `Math.abs(n)`, so negatives abbreviate (`-2.5M`); a value that rounds to 1,000 of its tier moves
  up (`999,995` → `1M`); below 1,000 the number as is. No `+` — a caller that wants one adds it,
  sign-aware (`(v > 0 ? '+' : '') + formatCompact(v)`).
- **`opts.decimals`** (0–3) for a page that needs another precision. No page passes it today.
- **`opts.empty`** (default `—`) is what `null` / non-numeric input returns. `0` is a number and
  prints `0`, so a field the API sends as `0` for "none" keeps its own truthiness guard.
- **Billions as B or G.** `opts.suffixes` (`'short'` K/M/B, `'metric'` K/M/G as the game prints) —
  normally omitted, so the user's `numberSuffixes` preference (`UserPrefs`, per browser; the
  Numbers options in the user menu) decides. `setNumberSuffixes(style)` switches **in place**: it
  swaps the letter on the billions this formatter has written to the page (text, `title`,
  `aria-label`; never editable fields, `.tl-text` prose or the menu's own examples) and fires
  `numberstylechange`. A page that draws compact numbers on a **canvas** must redraw on that
  event, as `rankings.js` does for its VS chart ticks.
- `participation-parse.js` only **parses** game strings (`81.20G`, `392.35M`); it formats nothing.

### Searchable lists: use `QuickSearch`

`QuickSearch` (`static/table-utils.js`) is the shared list filter. Every member list in
the app goes through it, and **it folds diacritics** — a roster `Pàcha` matches a
typed `Pacha`, the same equivalence `foldName` (`namematch.go`) enforces server-side.
Hand-rolling `.toLowerCase().includes(...)` reintroduces the mismatch and **fails the
build** (`build-check.yml` → "Accent-folded search check").

```js
// Hide mode (default) — the row set is stable; only visibility changes.
QuickSearch.attach({
    input: 'thing-search', container: 'thing-tbody', rows: 'tr',
    emptyText: 'No members match your search.',
});
// ...and at the END of the render fn, so the filter survives a re-render:
QuickSearch.apply('thing-search');
```

Four rules:

1. **A list with editable cells or DOM-held state MUST use hide mode.** Re-rendering
   on every keystroke throws away unsaved input. `renderManualTable` (`season-hub.js`)
   did exactly that: typing in the Contributions search blanked every `.contrib-input`,
   re-fetched the values one request per keystroke, and dropped the hidden members
   from the save payload. Hiding also means the save loops — which walk rows, not the
   data array — still submit everyone while a filter is active.
2. **Stamp `row.dataset.search` from the SOURCE data**, not the rendered text.
   An attribute is never rewritten by the browser's translator, and whole-row
   `textContent` includes rank chips and button labels, so `e` would match every row
   with an Edit button. Store the raw value; folding happens at match time.
3. **Call `QuickSearch.apply('<input-id>')` at the end of the render fn.** Any
   re-render (week change, status filter, save, reload) drops the filter otherwise.
   `apply` looks the handle up off the input, so the render fn needs no reference to it.
4. **One search per list — never a quick search *and* the filter panel.** The panel
   already bundles its own box. Pages using `FilterPanel` (Members roster, Train logs,
   Files, External Alliances, Scout Report) must not gain a second one.

For pages that legitimately rebuild from their data array, `QuickSearch.match(text, q)`,
`.matcher(q)` and `.filter(list, q, pick)` are the folded predicates. `QuickSearch.widget()`
builds the standard input + clear button for toolbars constructed in JS.

`table-utils.js` is an opt-in module: a page using QuickSearch or an export links
`table-utils.css` first in `head_tags` and loads `table-utils.js` before its page script
(CI: "Opt-in module dependency check").

**Export scope**: the export skips rows QuickSearch has hidden, so a
`data-export-csv` table exports what the officer can see. A "Filtered only" checkbox
appears beside the export buttons *only* while a filter is narrowing that table, and
the button labels carry the row count. This is automatic for hide mode; a table
filtered by re-rendering has no hidden rows to restore and would need to register a
full-data provider.

**Export options** (`TableExport`, `table-utils.js`). Every export group has an
**Options** button: numbers **raw** (default — typed numbers a spreadsheet can sort
and sum) or **as shown**, and which columns to include. Saved **per browser** per
export key (the `data-export-csv` name without `.csv`) through `UserPrefs`
(`exportSettings`) — `TableExport.settings` is the only code that touches storage.
- A cell whose text isn't its raw value (anything from `formatCompact`, a
  locale-formatted number) carries **`data-export-value="<raw>"`**. Plain and
  comma-grouped numerals are parsed without one; `—` exports empty.
- Columns are keyed by header text, so a header whose text **changes at run time**
  (VS's Day 6 / Total, Season Hub's key-event and trackable columns) carries
  **`data-export-key`** — or an excluded column comes back.
- An identifier cell (a tag) carries `data-export-text` with the bare value.
- CSV text fields beginning with `=` `+` `-` `@` TAB or CR get a leading `'`
  (`TableExport.csvField`; OWASP CSV injection). Typed numbers never do, nor a lone `+`/`-`. Any other
  CSV writer (`polls.js`) uses `csvField` too.
- A list that isn't a table on screen calls `TableExport.attach({ bar, getRows, build })`
  — `build(rows)` returns a detached table and `build([])` its header. Members passes
  `numbers: 'raw-only'`: its CSV import reads the file back and strips non-digits.

### Type-ahead pickers: use `buildRemoteFinder`

`buildRemoteFinder(opts)` in `static/remote-finder.js` (an opt-in module, with its
`.finder-*` styles in `remote-finder.css`) is the shared combobox: instant local
matches as you type, plus a remote lookup behind an **explicit click**. **Every**
player and alliance picker uses it: Recruiting, the Scout Report, External Alliances'
add/edit modal, and VS League's opponent and bracket finders. Don't hand-roll a dropdown.

- `context: () => serverInput.value` when the lookup depends on more than the typed
  query — a response renders only if its query **and** context are still current, and
  no `close()` (Escape, click outside) came since. So a stale answer never overwrites a
  newer one or reopens a dismissed dropdown, and a lookup already in flight isn't sent
  twice (Enter and the action do nothing until it returns).
- `guard` blocks the lookup with a message (e.g. focus the empty server field and say why);
  `searchingText` / `emptyText(q)` word the states; `localHead` / `remoteHead` head the groups.
- VS League's MVP picker is the one exception: two local roster groups and no remote search,
  which the finder's single local group can't express — so it keeps its mechanics but uses
  the `.finder-*` classes.

**Never fire the remote search per keystroke, debounced or otherwise.** Every remote
source is the volunteer-run LastRank API behind the shared 1 req/sec limiter, so
searching has to stay a deliberate act — one officer typing a name must not become a
burst of upstream calls.

> `--color-text-muted` (used throughout `.finder-*`) is canonical and defined in
> `:root` and both `[data-theme]` blocks. An earlier version of this note claimed it
> was undefined and told you to "fix" it to `--text-muted` / `--text-primary` /
> `--bg-primary`; that is backwards — those are the deprecated names
> (docs/DESIGN_STANDARD.md → Legacy tokens). Migrate *to* the `--color-*` names,
> never away from them.

## Demo seed (`internal/demo`, `cmd/demo-seed`)

The fictional demo alliance (docs/DEMO.md). Rules that must hold:

- **The import points app → demo, never back.** `internal/demo` must not import `internal/app`
  (same rule as `internal/lastrank`). What both need lives in a leaf package: the game clock and
  the VS-week Monday rule in `internal/gametime` — the app's `gameNow`,
  `normalizeToGameWeekMonday` and `sqliteTimeLayout` are one-line wrappers over it — and the
  OOXML writer in `internal/ooxml`.
- **Insert through explicit column lists.** A migration that renames or drops a column must
  fail the generator and `internal/demo`'s tests, not produce a stale database. A new table
  with a page of its own wants rows in the seed and an entry in `seededTables`.
- **The generator bypasses the validators, so it must obey them by construction.**
  `TestDemoScheduleObeysTheValidator` (`internal/app`) runs `validateEventRules` and the level
  rule over every generated schedule row; a change to a game rule shows up there.
- **Two anchors, one dataset.** `Options.Today` zero means now (the demo); a fixed date
  freezes the dates (tests, `--today`). Names and numbers never depend on the anchor, which is
  also what lets `demo.Manifest()` be a pure function the fixtures service calls without a
  database. Seeded tables are filled in one fixed order from empty, so ids are stable.
- **Determinism.** Every random draw comes from `stream(area)` (one seeded PCG per area) —
  never `math/rand`'s global source, and never a `range` over a map, whose order is random.
  `TestSeedIsDeterministic` seeds twice and compares every table.
- **No `.pptx` sample file.** Nothing writes one; the sample set is `.docx`, `.xlsx`, `.csv`,
  `.png`.
- **Real data supplies shape only.** `params.go` holds rounded aggregates with their queries;
  never commit a row, a name or a single player's figure from the dev database.

## Demo mode (`DEMO_MODE=true`, `demo_mode.go`)

The public demo (docs/DEMO.md): the ordinary image, seeded at boot. Every visitor is an admin.

- **The block list is applied at route registration** — `demoBlock(...)` around the handler in
  `buildRouter`, writes only. A new route that writes something a visitor must not (an
  account, a credential, the disk, anything reaching LastRank or another upstream) gets the
  wrapper **and a row in `demoBlocked`** (`demo_mode_test.go`), which asserts each route both
  ways.
- **`/api/demo/*` exists only in demo mode** (registered inside `if demoMode()`).
- **`demoSecurityHeaders` mirrors `deploy/Caddyfile`'s app-site header block**, compared by
  `TestDemoHeadersMatchTheCaddyfile` — a Caddyfile header change fails that test until the list
  follows it.
- `trackLogin` and the LastRank scheduler tick return early in demo mode; `login_message` is
  neither shown nor stored.

## Session Key Requirement

`SESSION_KEY` is resolved **once, at the top of `Main()`** (`session_key.go`), before the
database is opened. With `PRODUCTION=true` an unset key, or one shorter than
`MinSessionKeyLen` (32 chars), makes the app log `Refusing to start` and exit 1; a short key is
refused in development too. Without `PRODUCTION` an unset key gets an ephemeral one, so every
restart logs everyone out.

The resolved `sessionKeys` carries two forms, and nothing else reads the variable:
- `store` — the 32 bytes for the cookie store (a 64-char hex key decoded, otherwise the raw
  bytes truncated). filippo.io/csrf ignores its key, so it is passed the same bytes.
- `raw` (via `tokenSecret()`) — the string verbatim, the HMAC secret of the mobile and WOPI
  JWTs. **Keep it the raw string**: switching to the decoded bytes would invalidate every
  outstanding scanner/collector token and open Collabora session on upgrade.

## Documentation

**`docs/FEATURES.md` is the feature log.** Keep it up to date whenever a user-facing feature is
added, changed, or removed: add or amend an entry under the appropriate `###` section, in the same
style as the existing ones (bullet, bolded lead phrase, plain-English description of what it does and
its permission model). Do not document internal implementation details — it is written for end users
and operators, not for us.

**`README.md` is the front page, not the feature list.** It carries one line per capability area and
links to `docs/FEATURES.md` for the detail. Touch it only when a whole capability area appears or
disappears — never for an individual feature. This deliberately trades a front page that goes slowly
stale for one that does not grow a bullet per feature: the previous rule mandated a README bullet per
user-facing feature, was followed faithfully, and produced 149 of them across 17 sections.

### `docs/` — design references and API specs

Non-runtime reference material lives in `docs/`, not in `static/`. **Never put a
design mockup or reference document in `static/`**: the catch-all handler in
`main.go` sits on the bare router with no auth middleware, so anything in there is
served unauthenticated to anyone who guesses the URL, and `buildAssetHashes()`
SHA-256s it at every boot for nothing.

Third-party API references (e.g. the LastRank API notes) are **not kept in this repo at all** —
they are not ours to publish and this repo is public. They live in the private
`lastwar-private-docs` repo as `reference-*.md`, where they are actually version-controlled and
backed up. The `.gitignore` entry for the old `docs/` path is retained deliberately, as a guard
against one being re-added here. See `docs/README.md`.

## What belongs in `global.js`

`global.js` (and `styles.css`) load on **every** page, and both are content-hashed (below): any
edit re-downloads the whole file for every user on every page. So code earns a place there by
being needed everywhere, not by being shared. Count consumers **by page** (template), not by
script: two scripts on one page are one consumer.

- **Layout chrome and primitives most pages use** stay: the nav, logout, theme and Numbers
  options, tab-strip scroll cues, the LastRank review nudge, admin preview, the demo banner;
  `svgIcon`, `showToast`, `showConfirm`, the field-error helpers, the `noTranslate` family,
  `foldSearch`, the game clock, `formatCompact`, `UserPrefs`, `rowActionBtn`,
  `buildPlayerAvatar` (the layout's own sidebar photo uses it).
- **Code one page uses lives in that page's own script and CSS** — a widget or a bare helper.
  (The join-date field is `members.js`'s; Season Hub's button-loading helpers are its own.)
- **A bare helper two pages use stays** — a few lines, no CSS, no dependency (`getVSTheme`,
  `copyToClipboard`, `desertStormDayError`). Moving one churns two templates for nothing.
- **A widget a few pages use is an opt-in module**: `static/<name>.js` + `static/<name>.css`,
  its CSS moving with it. Today: `table-utils` (QuickSearch + export), `remote-finder`,
  `order-buttons`, `filter-panel`, `tabs`, `member-picker`, `job-progress`, `color-picker`.
- **Things that depend on each other stay together** — QuickSearch and the export that reads
  its markers are one module; the game clock's helpers share its private shifted `Date`, so
  `gameClock` (Storm only) stays with it.
- A page using a module links its CSS **first** in `head_tags` (before page CSS, so page CSS
  can adjust it) and loads its script **before** the page script. `build-check.yml`'s
  **"Opt-in module dependency check"** enforces both; add a row there for a new module.

## Static asset cache busting

Every same-origin `.js` / `.css` reference in a template goes through the `{{asset}}`
template function, which appends a content-hash query token:

```html
<link rel="stylesheet" href="{{asset "/feature.css"}}">
<script src="{{asset "/feature.js"}}"></script>
<!-- renders as /feature.css?v=a1b2c3d4 -->
```

**Never write a bare `src="/foo.js"` or `href="/foo.css"`** — `build-check.yml`'s "Versioned
static asset check" fails the PR, and it also fails an `{{asset}}` naming a file that isn't in
`static/`.

The token is the first 8 hex of the file's SHA-256, built once at boot by `buildAssetHashes()`
(`assets.go`) into a map that is **written before any request-serving goroutine exists and
read-only thereafter** — that ordering is its only synchronisation, so a runtime rebuild
(SIGHUP, file watcher) would need an `atomic.Pointer` first.

Because the token follows the *bytes*, the URL changes if and only if the content changes: a
restart busts nothing, and a deploy that touches one file re-downloads one file. This is
deliberately not a single global token stamped at startup — a restart is not a new file
version, and a boot timestamp would re-download all 70 files on every crash-loop and
`docker compose restart`.

**New template parse sites must use `parseTemplates()` (`assets.go`), never
`template.ParseFiles`.** `html/template` rejects an unknown function at *parse* time, so a
site that misses the FuncMap 500s on its first request. `parseTemplates` names the template
after `filepath.Base(files[0])`, which is what keeps both `t.ExecuteTemplate(w, "layout.html",
data)` and the standalone pages' `t.Execute(w, data)` working.

**Rendered HTML is `Cache-Control: no-store`** via `noStoreHTML()`, called *before*
`w.WriteHeader` (a header set afterwards is silently dropped — that is why 403 and 404 go
through `renderTemplateStatus`). Without it a cached page would carry stale `?v=` tokens and
defeat the whole scheme.

**Failing to version something is safe, just slower.** The static handler grants
`max-age=31536000, immutable` only when the request's `?v=` matches the file's current hash;
anything else gets `no-cache` plus an `ETag`, i.e. a revalidation round-trip and a 304 — never
a stale file. Verifying the token is also what makes `immutable` safe to promise: a naive "any
`?v=` means immutable" would pin new bytes under an old token for a year mid-rollout.

**`icons.svg` is deliberately NOT versioned.** `svgIcon()` (`static/global.js`) builds its
`<use href="/icons.svg#icon-…">` in JS, so versioning the 266 template refs without also
plumbing a token into that function would make the two disagree and fetch the 27 KB sprite
twice per page. It rides the `no-cache` + `ETag` fallback instead: one ~200-byte 304 per page,
body never re-downloaded.

Nothing here needs a `Caddyfile`, `Dockerfile`, or CI build-arg change — Caddy only adds its
named security headers and passes `Cache-Control` / `ETag` through untouched.

## Icons

All icons are **Tabler Icons** (outline set), delivered as a sprite at `static/icons.svg`.
`static/icons.svg` holds only the icons added so far — it is **not** the set to choose from.
When a feature needs an icon, pick the semantically correct one from the **full** Tabler
library (~5,900 icons, <https://tabler.io/icons>) and add its `<symbol>` to the sprite in the
existing format; don't reuse an approximate icon just because it's already there. Reference by
`<use href="/icons.svg#icon-{slug}">` in templates or `svgIcon('{slug}')` in JS. Full details:
docs/DESIGN_STANDARD.md → Icon System.

## Releases

Versions are cut by hand at the close of a project, as SemVer tags that keep the `v`
(`v1.2.3`). **The level is a promise to the operator, not a size estimate**: a patch or minor
must be installable by pulling a new image alone, so anything reaching outside the image —
`scripts/`, the compose files, `.env.example`, the Caddyfile — is a major, because the host has
to change too. CI enforces exactly that on the tag by classifying every changed path, which
means **a new top-level path in the repo needs adding to one of the three lists** in
`.github/scripts/release_paths.py` (shared by the release-level check and the host-files
manifest check); an unclassified path fails the release. A new **host** file also goes in
`.github/host-files.manifest` or in `NOT_SHIPPED` — Build & Test fails until it does. Dev-only
tooling goes in `scripts/dev/`, which is neutral: anywhere else under `scripts/` is host, and
forces a major. Some changes are a major **by judgement** even when the classifier is silent — a
breaking `/api/mobile/*` change, a migration that cannot be rolled back, anything needing an
operator decision (`docs/RELEASING.md` → Majors by judgement).

`main` publishes `:edge`; a version tag publishes `:vX.Y.Z` and `:vX.Y` plus a **draft** GitHub
Release carrying `host-files.tar.gz`. `:latest` moves only when a human **publishes** that draft
(`release-published.yml`, a manifest re-tag), so the `latest` image and the `releases/latest`
host files always name the same release. A deployed install pins itself with `APP_VERSION` in
`.env` and records its host files' release in `HOST_FILES_VERSION`; both are named on Admin →
Security & API, and the build in the startup log (`internal/app/version.go`).

The cut procedure, the failure remedies and the **never-rebuild rule** are in
`docs/RELEASING.md`. Read it before tagging anything.

## Host scripts (`scripts/`, `deploy/`, compose files)

What an install needs besides the image ships as **`host-files.tar.gz`**, a release asset
built by CI from `.github/host-files.manifest`. A host is no longer a git clone. Three scripts,
three libraries:

| File | Role |
|---|---|
| `scripts/install.sh` | First install, from the unpacked asset, in any directory. Pre-flight, `.env`, firewall, Caddy, stack, registry, backup helper. `--non-interactive` + flags. |
| `scripts/manage.sh` | `update` / `migrate` / `status` / `backup`, and the internal `apply`. |
| `scripts/update.sh` | Retired signpost: forwards to `manage.sh update` once migrated, prints the migration command before. |
| `scripts/lib/common.sh` | `.env` access (grep, **never `source`**), release resolution, asset download/verify/unpack, Caddyfile revision helpers, the nightly backup helper's text. |
| `scripts/lib/registry.sh` | `/etc/alliance-manager/installs.d/<name>.conf`, one `APP_DIR="…"` line each. **Frozen format.** |
| `scripts/lib/preflight.sh` | The check loop: each check blocking/advisory, ignorable or not, with an optional remedy; three passes at most. |
| `scripts/lib/update-agent.sh` | The host update agent's **template**: `ensure_update_agent` (`common.sh`) fills its `@…@` values and writes it root-owned to `/usr/local/bin/alliance-manager-update.sh`, run by a 30-second systemd timer. Its header holds the request state machine. |

Rules that must hold:

- **The two-stage update.** `manage.sh update` (stage 1) is the copy on disk — the previous
  release's. It downloads and unpacks the target into `$APP_DIR/.staging/<tag>/` and `exec`s
  the **staged** `manage.sh apply`, which is the new release's code and does all the work.
  Stage 1 is one release old by construction, so **its contract is frozen**: `apply`'s
  argument list and `resolve_latest_release` / `download_asset` / `unpack_asset`. Add, never
  change; `apply` ignores unknown arguments so a newer stage 1 can drive an older `apply`
  (a rollback).
- **Two anchors.** Operator commands derive `APP_DIR` from their own path; `apply` never does
  (it runs from staging) — it takes `--app-dir`.
- **The marker** is `HOST_FILES_VERSION=<tag>` in `.env`, written after every step that can
  fail and before `up` (compose reads `env_file` at container creation). Its presence is what
  "migrated" means. The Admin page shows it beside the image version.
- **Rollback.** `apply` snapshots every path it may touch (the old and new file sets, `.env`,
  `.host-files.list`) and an EXIT trap restores them on any non-zero exit before the marker.
  Nothing restarts containers until after that point.
- **Pruning is bounded.** An update deletes only `previous − new`, where previous is
  `.host-files.list` (or `git ls-files` on a migrate); a file no release shipped is never a
  candidate. `docker-compose.override.yml` and `.env` are never removed.
- **The Caddyfile is one template with a revision on its first line.** Bump it with any change
  to `deploy/Caddyfile`, or no install re-renders. A rollback never lowers it.
- **The nightly backup helper is root-owned and self-contained** — it runs from root's cron,
  so it must execute nothing from an install directory (operator-writable). Its text lives in
  `backup_helper_text`; don't make it call `manage.sh`. It skips an install whose update lock
  is held (below), and every update refreshes its text where it is installed.
- **One updater per install.** Stage 1 takes `flock -n` on `$APP_DIR/.update.lock` and holds it
  through the `exec` into `apply`; a second run dies with one line. The host update agent holds
  the lock for its whole transaction and hands the descriptor down as `AM_UPDATE_LOCK_FD`, which
  stage 1 reuses. The file is created owned by the install's owner and **never deleted** (a new
  inode would be a second lock).
- **Root only for the agent.** `check_not_root` refuses root unless `AM_ALLOW_ROOT=1`, which only
  the agent sets; `AM_NO_REMEDY=1` (also the agent's) makes the preflight run no remedy, so no
  `apt-get` runs from a button. Under root, `normalise_ownership` hands everything root created
  under `$APP_DIR` back to the directory's owner — `data/`, `uploads/` and `.git` pruned,
  anchored at `$APP_DIR` — on every way out of stage 1 and `apply`, the post-marker trap
  included.
- **The agent's hooks in `apply`**, all optional and frozen with the argument list:
  `--receipt FILE` (`receipt-<id>`) names this run's backups after the request (`db_<ts>-<id>.db`),
  hardlinks the database backup into `$AM_BACKUP_DIR/pinned/<id>.db` before the pull, and
  rewrites the receipt atomically at each phase — `backed-up`, `armed`, `marker`, `up`;
  `--offline` refuses unless every image of the stack is already local, pulls nothing and runs
  `up -d --pull never`. Under `AM_UPDATE_LOCK_FD` the post-`up` image prune is skipped (the
  agent's rollback still needs the previous images). And on every run, before anything changes,
  `check_data_mount` refuses a merged stack whose most specific mount for
  `/app/data/alliance.db` or `/app/data/update` is anything but the `./data` bind. It reads
  compose's JSON with `jq`, which `apply` checks for itself: stage 1 is one release old.
- **The host update agent executes `manage.sh` and nothing else from an install directory** —
  the forward update only, after the trust chain (`$APP_DIR`, `scripts/`, `scripts/lib/`,
  `manage.sh`, every `lib/*.sh`, and every ancestor: owned by root or the recorded
  `OWNER_UID`, not group/world-writable, no symlinks). Recovery runs the previous release's
  `apply` from a root-owned bundle it took first, offline. **Spool I/O runs as the spool's
  owner** (uid 1001, through `setpriv`, on a directory descriptor root opened after refusing
  symlinks, so no ancestor has to be traversable by that uid); reads are bounded, writes are
  temp-then-rename, nothing in the spool is chowned. Each phase is journaled before its step,
  and every phase has a kill-point test (`tests/scripts/update_agent_test.sh`). The spool,
  journal and receipt formats are frozen: additive only, a higher number refuses.
- **Tests:** `bash tests/scripts/run.sh` — plain bash, stubbed system commands, every system
  path redirected into a temp dir. CI runs it with `bash -n` and `shellcheck -x -S warning`
  (**Host scripts check**). The dev box has the same shellcheck as the runner (0.9.0, from apt),
  so `shellcheck -x -S warning <files>` locally matches CI.
- **Rehearsing against a real host:** `.github/scripts/build-host-files.sh <version> <outdir>`
  builds the tarball locally, and `./scripts/manage.sh update --asset <tarball>` (or `migrate
  --asset`) applies it without a published release.

## Running locally

```bash
go run ./cmd/server
```

Migrations run automatically on startup via `initDB()`.

**A fresh database has no account.** The app writes a one-time `setup-key` beside the database
(`./setup-key` when `DATABASE_PATH` is unset — gitignored — or `data/setup-key` in the Docker
stack) and every page redirects to `/setup` until the first administrator exists. The dev
database is a production copy and has users, so this only shows on a scratch database.

**The dev stack's `.env` is `.env.example` plus `deploy/.env.dev.example`.** This is the one
place that says how to build it:

```bash
cp deploy/docker-compose.override.yml.example docker-compose.override.yml   # then set its LAN IPs
{ grep -vE '^(PRODUCTION|HTTPS)=' .env.example; cat deploy/.env.dev.example; } > .env
# then set SESSION_KEY and CREDENTIAL_ENCRYPTION_KEY: openssl rand -hex 32 for each
```

The dev file carries the entries a production `.env` must not have, each with its reason:
`BIND_ADDR=0.0.0.0` (`docker-compose.yml` publishes 8080 and 9980 on `127.0.0.1` only, so without
it the stack is unreachable at the WSL LAN IP from Windows or a phone — and so is Collabora,
which the dev override serves at that IP via `COLLABORA_PORT`), `HOST_FILES_VERSION=dev` (the
Admin page shows it; a checkout is not a release download), and `PRODUCTION` / `HTTPS` off.
It is in `NEUTRAL_FILES`: shipped to nobody.

**Static asset caching:** in non-production (`PRODUCTION != "true"`) the server sends
`Cache-Control: no-store` for `static/` files (see `main.go`), so JS/CSS/SVG edits reload
without stale-cache issues. In production those files are content-hashed and cached
far-future instead — see "Static asset cache busting". Templates and `static/` are served from
disk (dev volume mounts), so `.html`/`.css`/`.js`/`.svg` edits show on refresh with no rebuild;
Go changes still need `docker compose up -d --build` (or restart `go run ./cmd/server`).

Because dev deliberately disables caching, **cache behaviour cannot be tested in dev**. To
exercise the real production headers locally, run with `PRODUCTION=true` against a scratch DB
on a spare port:

```bash
PORT=8099 PRODUCTION=true SESSION_KEY=<32+ chars> DATABASE_PATH=/tmp/scratch.db go run ./cmd/server
curl -sI localhost:8099/styles.css   # inspect Cache-Control / ETag
```
