// main.go - Entry point for the Alliance Manager application. Sets up routing, middleware, and starts the HTTP server.

package app

import (
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	csrf "filippo.io/csrf/gorilla"
	"github.com/gorilla/mux"
	"github.com/joho/godotenv"
	"github.com/microcosm-cc/bluemonday"

	"lastwar-alliance/internal/demo"
)

// staticDir is the on-disk directory served at the root URL prefix, so
// static/styles.css is reachable as /styles.css (there is no /static/ prefix).
const staticDir = "static"

// isProduction reports whether the app is running in its production
// deployment. It gates browser-caching policy: dev bind-mounts ./static, so
// edits must always win there, while production caches aggressively.
func isProduction() bool { return os.Getenv("PRODUCTION") == "true" }

// staticFileFor maps a request path onto static/ and reports whether it names a regular
// file there. It is the one definition of "a static asset", shared by the catch-all handler
// that serves them and by setupGate, which lets them through before first-run setup — so the
// two can never disagree about what is exempt. Cleaning first is what keeps a ../ path
// inside static/.
func staticFileFor(urlPath string) (cleanPath, fullPath string, ok bool) {
	cleanPath = filepath.Clean(urlPath)
	fullPath = filepath.Join(staticDir, cleanPath)
	// Note `err != nil`, not `os.IsNotExist(err)`: a stat failure for any other reason
	// (ENAMETOOLONG on an overlong URL segment, ELOOP, EACCES) leaves info nil, and `||`
	// still evaluates info.IsDir() when the left operand is false — which nil-derefs.
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() {
		return cleanPath, fullPath, false
	}
	return cleanPath, fullPath, true
}

// getPageData loads the current user from the database and populates PageData.
// The session cookie is only used to identify the user (user_id); all
// authorization data is sourced live from the DB.
func getPageData(r *http.Request, title, activePage string) PageData {
	data := PageData{
		Title:            title,
		ActivePage:       activePage,
		AppVersion:       appVersion,
		AppCommit:        shortCommit(),
		HostFilesVersion: os.Getenv("HOST_FILES_VERSION"),
		UpdateInProgress: updateGateActive(),
		GameToday:        gameDate(),
	}

	session, _ := store.Get(r, "session")
	{
		user := loadSessionUser(session)
		if user != nil {
			data.IsAuthenticated = true
			data.PreviewRank = user.PreviewRank
			data.CanExitPreview = user.RealIsAdmin && user.PreviewRank != ""
			if user.RealIsAdmin {
				data.PreviewRanks = ValidRanks
			}
			data.Username = user.Username
			data.Rank = user.Rank
			if user.MemberID != nil {
				data.MemberID = *user.MemberID
				db.QueryRow(
					"SELECT COALESCE(lastrank_photo_url, ''), COALESCE(lastrank_photo_failover, '') FROM members WHERE id = ?",
					*user.MemberID,
				).Scan(&data.UserPhotoURL, &data.UserPhotoFailover)
			}
			if user.IsAdmin {
				data.IsAdmin = true
				data.Permissions = allPermissionsTrue()
				data.UpdateAvailable = updateAvailableFor(true)
			} else if user.Rank != "" {
				data.Permissions = getRankPermissions(user.Rank)
			}
		}
	}

	// SPRINT 2 FIX: Inject the CSRF token into the page data so frontend forms/fetch requests can use it
	data.CSRFToken = csrf.TemplateField(r)

	// Check if GCP Vision credentials exist
	var hasGCP bool
	db.QueryRow("SELECT EXISTS(SELECT 1 FROM credentials WHERE service_name = 'gcp_vision')").Scan(&hasGCP)
	data.HasGCPCredentials = hasGCP

	// Load alliance identity for the sidebar brand, plus our server number (used by the NAP tab and
	// to default the external-alliance search filter). Extends this existing query rather than
	// adding another settings round-trip.
	var allianceName, allianceTag string
	var ourServerID int
	db.QueryRow(
		"SELECT COALESCE(alliance_name, ''), COALESCE(alliance_tag, ''), COALESCE(our_server_id, 0) FROM settings WHERE id = 1",
	).Scan(&allianceName, &allianceTag, &ourServerID)
	data.AllianceName = allianceName
	data.AllianceTag = allianceTag
	data.OurServerID = ourServerID

	// NEW: Check if the CV Worker URL is configured + which OCR backend is active
	// One query, not two: db.SetMaxOpenConns(1) means every extra per-render
	// QueryRow is another turn on the single connection.
	var cvWorkerURL, ocrMode, translationMode string
	db.QueryRow(
		`SELECT COALESCE(cv_worker_url, ''), COALESCE(ocr_backend_mode, 'cloud'),
		        COALESCE(translation_backend_mode, 'ondevice')
		 FROM settings WHERE id = 1`,
	).Scan(&cvWorkerURL, &ocrMode, &translationMode)

	if ocrMode != string(OCRBackendLocal) {
		ocrMode = string(OCRBackendCloud)
	}
	data.OCRBackendMode = ocrMode

	if !validTranslationMode(translationMode) {
		translationMode = string(TranslationOnDevice)
	}
	data.TranslationBackendMode = translationMode

	data.OCRPipelineReady = ocrPipelineReady(ocrMode, hasGCP, cvWorkerURL)

	data.SkillLabels = SkillLabels
	if demoMode() {
		data.DemoMode = true
		data.DemoResetHours = strconv.FormatFloat(demoResetHours(), 'f', -1, 64)
	}

	return data
}

// noStoreHTML marks a rendered HTML page as never-cacheable.
//
// Nothing else in this app sets Cache-Control on an HTML response, so without
// this the browser applies RFC 9111 heuristic freshness (roughly 10% of the
// page's age) and can serve a cached copy for days without revalidating. Two
// reasons that is wrong here:
//
//  1. A cached page pins the asset URLs inside it. Once those URLs carry a
//     cache-busting token, a stale page carries stale tokens and defeats the
//     whole scheme.
//  2. These pages are permission-filtered per user and carry a live CSRF
//     token, so a copy left on a shared machine's disk is a genuine leak.
//
// no-store rather than no-cache is deliberate: it also keeps the page out of
// the back/forward cache, so Back re-renders rather than restoring stale
// numbers.
//
// MUST be called before w.WriteHeader — headers set afterwards are dropped.
func noStoreHTML(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
}

// renderTemplate parses the shared layout and the specific page together
func renderTemplate(w http.ResponseWriter, r *http.Request, tmplName string, data PageData) {
	renderTemplateStatus(w, r, tmplName, 0, data)
}

// renderTemplateStatus renders layout.html + tmplName with an explicit status
// code. status == 0 means "let the first Write imply 200", which keeps the
// error paths below able to emit a real 500 rather than a 200 carrying an
// error body.
//
// Callers needing a non-200 status MUST come through here rather than calling
// w.WriteHeader themselves: a header set after WriteHeader is silently
// dropped, which is what left the 403 and 404 pages cacheable.
func renderTemplateStatus(w http.ResponseWriter, r *http.Request, tmplName string, status int, data PageData) {
	noStoreHTML(w) // before the parse, so an error response carries it too

	t, err := parseTemplates("templates/layout.html", "templates/"+tmplName)
	if err != nil {
		slog.Error("Template parsing error", "error", err, "template", tmplName)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	if status != 0 {
		w.WriteHeader(status)
	}

	err = t.ExecuteTemplate(w, "layout.html", data)
	if err != nil {
		slog.Error("Template execution error", "error", err, "template", tmplName)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// Main is the application entry point, invoked by cmd/server. It is exported (rather
// than being func main here) because this package is a library: the binary lives in
// cmd/server so the repository root holds a handful of directories instead of eighty
// Go files.
func Main() {
	// The image's HEALTHCHECK runs the binary as a probe (health.go). It reads nothing
	// and starts nothing: the container's environment already carries PORT.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(runHealthcheck(healthcheckURL(), os.Stderr))
	}

	// 1. Load Environment Variables
	if err := godotenv.Load(); err != nil {
		slog.Info("No .env file found, relying on system environment variables")
	}

	// 2. Set up Structured JSON Logging
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	// Version and commit ride the existing startup line rather than a second
	// one: this is where an operator running `docker compose logs` already
	// looks, and it is the only place outside the Admin page that names the
	// build. See version.go.
	slog.Info("Initializing Alliance Manager server", "version", appVersion, "commit", shortCommit())

	// Resolve SESSION_KEY before anything else starts: a refusal (unset under
	// PRODUCTION=true, or too short) must exit before the database is opened or a
	// migration, the janitor or the scheduler runs.
	if err := loadSessionKey(); err != nil {
		slog.Error("Refusing to start", "error", err)
		os.Exit(1)
	}

	// Hash static/ before anything can serve a request: assetHashes is written
	// here and read-only afterwards, which is what makes it lock-free.
	buildAssetHashes()

	// 3. Initialize Database & Sessions
	initSessionStore()

	if err := initDB(); err != nil {
		slog.Error("Failed to initialize database", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	// The update gate before anything else writes: a container started while the host update
	// agent installs it must boot holding off every change (update_gate.go).
	initUpdateGate()

	// The public demo seeds an empty database before first-run setup is decided, so it
	// never boots unclaimed. A seed failure exits: a failed revision is visible, a setup
	// page whose key nobody can read is not.
	if demoMode() {
		if err := seedDemoAtBoot(); err != nil {
			slog.Error("Demo seed failed", "error", err)
			os.Exit(1)
		}
		startDemoReset()
	}

	// No accounts yet means first-run: issue the setup key and gate every page on /setup.
	if err := initSetupState(); err != nil {
		slog.Error("Failed to initialise first-run setup", "error", err)
		os.Exit(1)
	}

	// Sync the operator's OCR_BACKEND_MODE env choice into settings (replaces the
	// old racy sqlite3 write in install.sh / update.sh). Runs post-migration.
	reconcileOCRBackendFromEnv()

	// Start the local-archive retention janitor (no-op unless OCR_ARCHIVE_DIR set).
	startLocalArchiveJanitor()

	// Any job still marked 'running' belongs to a process that no longer exists.
	// Every flow plans oldest-touched-first, so re-running is resuming.
	reconcileInterruptedJobs()

	// Opt-in scheduled LastRank retrieval. The ticker always runs; it does nothing
	// until an operator enables it in Settings.
	startLastRankScheduler()

	// The daily check for a newer release (release_check.go). Off under UPDATE_CHECK=off
	// and in demo mode, where it makes no request at all.
	startReleaseChecker()

	router := buildRouter()

	// 4. Initialize CSRF Protection. filippo.io/csrf ignores the key (it checks
	// Sec-Fetch-Site / Origin, not tokens); the session store's is passed for form.
	csrfKey := sessionKeys.store

	// Base CSRF options
	csrfOpts := []csrf.Option{
		csrf.Secure(os.Getenv("PRODUCTION") == "true"),
		csrf.Path("/"),
	}

	// Add trusted origins for local testing and reverse proxies
	// Same-origin requests pass without an entry, at any address. An entry without a scheme
	// is trusted as https:// only (filippo.io/csrf/gorilla); to trust a plain-HTTP origin,
	// list it with its scheme, e.g. http://192.168.1.50:8080.
	if trusted := os.Getenv("TRUSTED_ORIGINS"); trusted != "" {
		origins := strings.Split(trusted, ",")
		for i, o := range origins {
			origins[i] = strings.TrimSpace(o)
		}
		csrfOpts = append(csrfOpts, csrf.TrustedOrigins(origins))
		slog.Info("Added trusted origins for CSRF", "origins", origins)
	}

	// How many proxies' worth of X-Forwarded-For to trust — every per-IP rate limit keys
	// on the result. See getClientIP.
	trustedProxyCount = parseTrustedProxyCount(os.Getenv("TRUSTED_PROXY_COUNT"), isProduction())
	slog.Info("Client IP resolution", "trusted_proxy_count", trustedProxyCount)

	csrfMiddleware := csrf.Protect(csrfKey, csrfOpts...)

	// Create the protected router handler
	protectedHandler := csrfMiddleware(router)

	// Create a conditional handler to bypass CSRF for WOPI webhooks
	appHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/wopi/") ||
			strings.HasPrefix(r.URL.Path, "/api/mobile/") {
			// Send WOPI and mobile API traffic directly to the router (bypassing CSRF)
			router.ServeHTTP(w, r)
		} else {
			// Send all other traffic through the CSRF middleware
			protectedHandler.ServeHTTP(w, r)
		}
	})

	// 5. Start Server
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	srv := &http.Server{Addr: ":" + port, Handler: gzipMiddleware(demoHeaders(setupGate(updateGateMiddleware(appHandler))))}

	// Registered before the server starts: a SIGTERM that arrived between "listening" and
	// this line would otherwise kill the process without the graceful shutdown below.
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		slog.Info("Server listening", "port", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("Server error", "error", err)
			os.Exit(1)
		}
	}()

	<-quit

	slog.Info("Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		slog.Error("Server forced to shutdown", "error", err)
	}

	// Stop any running background job before draining archives. Bounded: an
	// in-flight LastRank enrich has its own 25s ceiling and we cannot always
	// outlast it, so reconcileInterruptedJobs on the next boot is the backstop.
	drainJobs(10 * time.Second)

	// Drain in-flight OCR archive goroutines. archiveSem is acquire-by-send /
	// release-by-receive (cap 4): sending cap times blocks until every active
	// goroutine has released. BOUNDED — a hung cloud upload must not wedge exit.
	drained := make(chan struct{})
	go func() {
		for i := 0; i < cap(archiveSem); i++ {
			archiveSem <- struct{}{}
		}
		close(drained)
	}()
	select {
	case <-drained:
		slog.Info("Archive goroutines drained")
	case <-time.After(10 * time.Second):
		slog.Warn("Archive drain timed out; exiting with in-flight archives")
	}
	slog.Info("Server stopped")
}

// buildRouter registers every route. Split out of Main so tests can drive the real
// registrations (the demo block list is asserted route by route against it).
func buildRouter() *mux.Router {
	router := mux.NewRouter()

	// Liveness, unauthenticated and exempt from the setup gate (health.go).
	router.HandleFunc("/api/health", healthHandler).Methods("GET")

	// Auth routes (public)
	router.HandleFunc("/api/login", login).Methods("POST")
	router.HandleFunc("/api/force-change-password", demoBlock(forceChangePassword)).Methods("POST")
	router.HandleFunc("/api/logout", logout).Methods("POST")
	router.HandleFunc("/api/change-password", demoBlock(authMiddleware(changePassword))).Methods("POST")
	router.HandleFunc("/api/members/{id}/invite", demoBlock(authMiddleware(requirePermission("manage_members", generateInvite)))).Methods("POST")
	router.HandleFunc("/setup", showSetupPage).Methods("GET")
	router.HandleFunc("/api/setup", claimSetup).Methods("POST")
	router.HandleFunc("/invite/{token}", showInvitePage).Methods("GET")
	router.HandleFunc("/invite/{token}", demoBlock(claimInvite)).Methods("POST")
	router.HandleFunc("/api/members/{id}/reset-link", demoBlock(authMiddleware(requirePermission("manage_settings", generateMemberResetLink)))).Methods("POST")
	router.HandleFunc("/reset-password/{token}", showResetPasswordPage).Methods("GET")
	router.HandleFunc("/reset-password/{token}", demoBlock(claimPasswordReset)).Methods("POST")

	// Activity log
	router.HandleFunc("/api/activity", authMiddleware(getActivityLog)).Methods("GET")

	// The public demo's own routes (176), registered only in demo mode: the "Try as"
	// sign-in and the address check for setting TRUSTED_PROXY_COUNT.
	if demoMode() {
		router.HandleFunc("/api/demo/login", demoLogin).Methods("POST")
		router.HandleFunc("/api/demo/whoami", demoWhoami).Methods("GET")
	}

	// Admin preview as rank (175). requireRealAdmin, not adminMiddleware: under a preview
	// IsAdmin is false, and the admin must still be able to switch rank or exit.
	router.HandleFunc("/api/preview-rank", authMiddleware(requireRealAdmin(startRankPreview))).Methods("POST")
	router.HandleFunc("/api/preview-rank", authMiddleware(requireRealAdmin(endRankPreview))).Methods("DELETE")

	// Accountability
	router.HandleFunc("/accountability", authMiddleware(handleAccountability)).Methods("GET")
	// Reports page: any one report key opens it; each report's data route has its own.
	router.HandleFunc("/reports", authMiddleware(handleReportsPage)).Methods("GET")
	router.HandleFunc("/api/reports", authMiddleware(handleReportsList)).Methods("GET")
	router.HandleFunc("/api/reports/weekly", authMiddleware(requirePermission("view_report_weekly", handleWeeklySummaryReport))).Methods("GET")
	router.HandleFunc("/api/reports/vs-misses", authMiddleware(requirePermission("view_report_vs_misses", handleVSMissesReport))).Methods("GET")
	router.HandleFunc("/api/reports/donations", authMiddleware(requirePermission("view_report_donations", handleDonationsReport))).Methods("GET")
	router.HandleFunc("/api/reports/participation", authMiddleware(requirePermission("view_report_participation", handleParticipationGridReport))).Methods("GET")
	router.HandleFunc("/api/reports/season-participation", authMiddleware(requirePermission("view_report_season_participation", handleSeasonParticipationReport))).Methods("GET")
	router.HandleFunc("/accountability/report", handleAccountabilityReport).Methods("GET") // 301 → /reports#weekly
	router.HandleFunc("/accountability/{id:[0-9]+}", authMiddleware(handleAccountabilityProfile)).Methods("GET")
	router.HandleFunc("/api/accountability/summary", authMiddleware(handleAccountabilitySummary)).Methods("GET")
	router.HandleFunc("/api/accountability/strikes", authMiddleware(handleAllStrikes)).Methods("GET")
	router.HandleFunc("/api/accountability/strike-types", authMiddleware(handleStrikeTypes)).Methods("GET")
	router.HandleFunc("/api/accountability/members", authMiddleware(handleAccountabilityMembers)).Methods("GET")
	router.HandleFunc("/api/accountability/members/{id:[0-9]+}", authMiddleware(handleAccountabilityMemberProfile)).Methods("GET")
	router.HandleFunc("/api/accountability/strikes", authMiddleware(requirePermission("manage_accountability", handleStrikeCreate))).Methods("POST")
	router.HandleFunc("/api/accountability/strikes/{id:[0-9]+}", authMiddleware(requirePermission("manage_accountability", handleStrikeUpdate))).Methods("PUT")
	router.HandleFunc("/api/accountability/strikes/{id:[0-9]+}", authMiddleware(requirePermission("manage_accountability", handleStrikeDelete))).Methods("DELETE")
	router.HandleFunc("/api/accountability/strike-types", authMiddleware(requirePermission("manage_accountability", handleStrikeTypeCreate))).Methods("POST")
	// Participation (#13). Reads gate inline on view_participation OR
	// manage_participation (canViewParticipation) — manage does not imply view, and
	// the recording screen reads everything it writes. /me needs no permission.
	// "new" is registered before the id route; the id's [0-9]+ keeps them apart.
	router.HandleFunc("/participation/new", authMiddleware(handleParticipationPage)).Methods("GET")
	router.HandleFunc("/participation/{eventID:[0-9]+}", authMiddleware(handleParticipationPage)).Methods("GET")
	router.HandleFunc("/api/participation/types", authMiddleware(handleParticipationTypes)).Methods("GET")
	router.HandleFunc("/api/participation/boards", authMiddleware(handleParticipationBoards)).Methods("GET")
	router.HandleFunc("/api/participation/recent", authMiddleware(handleParticipationRecent)).Methods("GET")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}", authMiddleware(handleParticipationBoard)).Methods("GET")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}", authMiddleware(requirePermission("manage_participation", handleParticipationBoardPut))).Methods("PUT")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}", authMiddleware(requirePermission("manage_participation", handleParticipationBoardDelete))).Methods("DELETE")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}/suggestions", authMiddleware(requirePermission("manage_participation", handleParticipationSuggestions))).Methods("GET")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}/strikes", authMiddleware(requirePermission("manage_participation", handleParticipationStrikes))).Methods("POST")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}/exceptions", authMiddleware(requirePermission("manage_participation", handleParticipationException))).Methods("POST", "DELETE")
	router.HandleFunc("/api/participation/boards/{eventID:[0-9]+}/csv", authMiddleware(requirePermission("manage_participation", handleParticipationCSV))).Methods("POST")
	router.HandleFunc("/api/participation/import", authMiddleware(requirePermission("manage_participation", handleParticipationImport))).Methods("POST")
	router.HandleFunc("/api/participation/occurrences", authMiddleware(requirePermission("manage_participation", handleParticipationOccurrence))).Methods("POST")
	router.HandleFunc("/api/participation/members/{id:[0-9]+}", authMiddleware(handleParticipationMember)).Methods("GET")
	router.HandleFunc("/api/participation/me", authMiddleware(handleParticipationMe)).Methods("GET")
	router.HandleFunc("/api/accountability/strike-types/{id:[0-9]+}", authMiddleware(requirePermission("manage_accountability", handleStrikeTypeUpdate))).Methods("PUT")
	router.HandleFunc("/api/accountability/strike-types/{id:[0-9]+}", authMiddleware(requirePermission("manage_accountability", handleStrikeTypeDelete))).Methods("DELETE")
	router.HandleFunc("/api/train-logs/{id:[0-9]+}/showed-up", authMiddleware(requirePermission("manage_accountability", handleTrainNoShow))).Methods("PUT")

	// Season Hub routes
	router.HandleFunc("/api/season-hub/data", authMiddleware(requirePermission("view_season_hub", handleSeasonHubData))).Methods("GET")
	router.HandleFunc("/api/season-hub/seasons", authMiddleware(requirePermission("view_season_hub", handleSeasonList))).Methods("GET")
	router.HandleFunc("/api/season-hub/seasons", authMiddleware(requirePermission("manage_season_config", handleSeasonCreate))).Methods("POST")
	// Archiving writes the season's file copies to disk (archiveSeason), hence demoBlock.
	router.HandleFunc("/api/season-hub/seasons/{id:[0-9]+}/archive", demoBlock(authMiddleware(requirePermission("manage_season_config", handleSeasonArchive)))).Methods("POST")
	router.HandleFunc("/api/season-hub/seasons/{id:[0-9]+}/layout", authMiddleware(requirePermission("view_season_hub", handleSeasonLayoutGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/seasons/{id:[0-9]+}/layout", authMiddleware(requirePermission("manage_season_config", handleSeasonLayoutPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/seasons/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/seasons/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/seasons/{id:[0-9]+}/template-diff", authMiddleware(requirePermission("view_season_hub", handleSeasonTemplateDiff))).Methods("GET")
	router.HandleFunc("/api/season-hub/factions", authMiddleware(requirePermission("view_season_hub", handleSeasonFactionsList))).Methods("GET")
	router.HandleFunc("/api/season-hub/factions", authMiddleware(requirePermission("manage_season_config", handleSeasonFactionCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/factions/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonFactionUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/factions/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonFactionDelete))).Methods("DELETE")
	// One alliance's row for a season: the Ally modal (manage_allies) and the War tab
	// (manage_season_war) write the same table.
	router.HandleFunc("/api/season-hub/alliances", authMiddleware(requirePermission("view_season_hub", handleSeasonAlliancesList))).Methods("GET")
	router.HandleFunc("/api/season-hub/alliances", authMiddleware(requireAnyPermission([]string{"manage_allies", "manage_season_war"}, handleSeasonAlliancePut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/alliances/{id:[0-9]+}", authMiddleware(requireAnyPermission([]string{"manage_allies", "manage_season_war"}, handleSeasonAllianceDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/ally-seasons", authMiddleware(requireAnyPermission([]string{"view_allies", "manage_allies"}, handleAllySeasons))).Methods("GET")
	// The Hub's Files tab is the Files page's list for one season: it needs both pages' keys.
	// Land (private-docs 274–276): view_season_land reads; manage_season_land writes the plan.
	// The rules and the level table are season setup too, so manage_season_config may edit them.
	router.HandleFunc("/api/season-hub/land", authMiddleware(requirePermission("view_season_land", handleSeasonLandGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/land/lookup", authMiddleware(requirePermission("view_season_land", handleSeasonLandLookup))).Methods("GET")
	router.HandleFunc("/api/season-hub/land/config", authMiddleware(requireAnyPermission([]string{"manage_season_land", "manage_season_config"}, handleSeasonLandConfigPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/land/levels", authMiddleware(requireAnyPermission([]string{"manage_season_land", "manage_season_config"}, handleSeasonLandLevelsPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/land/routes", authMiddleware(requirePermission("manage_season_land", handleSeasonLandRoutePut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/land/routes/{id:[0-9]+}/activate", authMiddleware(requirePermission("manage_season_land", handleSeasonLandRouteActivate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/land/routes/{id:[0-9]+}/revisions", authMiddleware(requirePermission("view_season_land", handleSeasonLandRouteRevisions))).Methods("GET")
	router.HandleFunc("/api/season-hub/land/events", authMiddleware(requirePermission("manage_season_land", handleSeasonLandEventCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/land/events/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_land", handleSeasonLandEventDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/land/drops", authMiddleware(requirePermission("manage_season_land", handleSeasonLandDropCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/land/drops/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_land", handleSeasonLandDropUpdate))).Methods("PUT")
	// War (private-docs 277–280): view_season_war reads; manage_season_war writes.
	// The weekly event detail (private-docs 281), with the participation it belongs to.
	router.HandleFunc("/api/season-hub/participation-events", authMiddleware(requirePermission("manage_season_participation", handleWeekEventCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/participation-events/order", authMiddleware(requirePermission("manage_season_participation", handleWeekEventOrder))).Methods("PUT")
	router.HandleFunc("/api/season-hub/participation-events/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_participation", handleWeekEventUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/participation-events/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_participation", handleWeekEventDelete))).Methods("DELETE")
	// War poll reviews (private-docs 285): Apply needs manage_accountability, Dismiss
	// manage_season_war; the handler checks which.
	router.HandleFunc("/api/season-hub/poll-reviews", authMiddleware(requirePermission("view_season_war", handlePollReviewsGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/poll-reviews", authMiddleware(requireAnyPermission([]string{"manage_accountability", "manage_season_war"}, handlePollReviewDecide))).Methods("POST")
	router.HandleFunc("/api/accountability/season-options", authMiddleware(requirePermission("manage_accountability", handleStrikeSeasonOptions))).Methods("GET")
	router.HandleFunc("/api/season-hub/dashboard", authMiddleware(requirePermission("view_season_hub", handleSeasonDashboard))).Methods("GET")
	router.HandleFunc("/api/season-hub/war", authMiddleware(requirePermission("view_season_war", handleSeasonWarGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/war/config", authMiddleware(requireAnyPermission([]string{"manage_season_war", "manage_season_config"}, handleSeasonWarConfigPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/war/observations", authMiddleware(requirePermission("manage_season_war", handleSeasonWarObservationCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/observations/lastrank", demoBlock(authMiddleware(requirePermission("manage_season_war", handleSeasonWarObservationLastRank)))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/observations/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleSeasonWarObservationDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/war/wars", authMiddleware(requirePermission("manage_season_war", handleSeasonWarCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/wars/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleSeasonWarUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/war/wars/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleSeasonWarDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/war/wars/{id:[0-9]+}/review", authMiddleware(requirePermission("manage_season_war", handleSeasonWarReview))).Methods("PUT")
	router.HandleFunc("/api/season-hub/war/wars/{id:[0-9]+}/snapshot", authMiddleware(requirePermission("manage_season_war", handleSeasonWarSnapshot))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/resources", authMiddleware(requirePermission("manage_season_war", handleSeasonWarResourceCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/resources/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleSeasonWarResourceDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/war/cutoffs", authMiddleware(requirePermission("manage_season_war", handleSeasonWarCutoffCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/cutoffs/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleSeasonWarCutoffDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/war/rank-groups", authMiddleware(requireAnyPermission([]string{"manage_season_war", "manage_season_config"}, handleSeasonWarRankGroupsPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/war/trade-posts", authMiddleware(requirePermission("manage_season_war", handleTradePostCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/trade-posts/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleTradePostUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/war/trade-posts/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleTradePostDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/war/trade-posts/{id:[0-9]+}/observations", authMiddleware(requirePermission("manage_season_war", handleTradePostObservationCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/war/trade-posts/observations/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleTradePostObservationDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/war/faction-battles", authMiddleware(requirePermission("manage_season_war", handleSeasonFactionBattlesPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/war/faction-battles/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_war", handleSeasonFactionBattleDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/land/snapshots", authMiddleware(requirePermission("manage_season_land", handleSeasonLandSnapshotCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/land/snapshots/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_land", handleSeasonLandSnapshotDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/land/snapshots/{id:[0-9]+}/import", authMiddleware(requirePermission("manage_season_land", handleSeasonLandSnapshotImport))).Methods("POST")
	// The Season Hub's CSV imports (decision 27): each kind names the permissions it needs, which
	// the handler checks; the route only needs a signed-in user.
	router.HandleFunc("/api/season-hub/import/preview", authMiddleware(handleSeasonImportPreview)).Methods("POST")
	router.HandleFunc("/api/season-hub/import/confirm", authMiddleware(handleSeasonImportConfirm)).Methods("POST")
	router.HandleFunc("/api/season-hub/files", authMiddleware(requirePermission("view_season_hub", requireAlsoPermission("view_files", "the season's files are listed from the Files page.", handleSeasonHubFiles)))).Methods("GET")
	router.HandleFunc("/api/season-hub/files/{id:[0-9]+}/download", authMiddleware(requirePermission("view_season_hub", requireAlsoPermission("view_files", "the season's files are listed from the Files page.", handleSeasonFileSnapshotDownload)))).Methods("GET")
	router.HandleFunc("/api/season-hub/participation", authMiddleware(requirePermission("view_season_hub", handleParticipationGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/participation", authMiddleware(requirePermission("manage_season_participation", handleParticipationSave))).Methods("PUT")
	router.HandleFunc("/api/season-hub/contributions", authMiddleware(requirePermission("manage_season_contributions", handleContributionsGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/contributions/import", authMiddleware(requirePermission("manage_season_contributions", handleContributionsImport))).Methods("POST")
	router.HandleFunc("/api/season-hub/contributions/manual", authMiddleware(requirePermission("manage_season_contributions", handleContributionsManual))).Methods("POST")
	router.HandleFunc("/api/season-hub/rewards", authMiddleware(requirePermission("view_season_hub", handleRewardsGet))).Methods("GET")
	// Eligibility (private-docs 284): shown beside the reward choice, never assigning.
	router.HandleFunc("/api/season-hub/eligibility", authMiddleware(requirePermission("manage_season_rewards", handleSeasonEligibility))).Methods("GET")
	router.HandleFunc("/api/season-hub/rewards/context", authMiddleware(requirePermission("manage_season_rewards", handleRewardContext))).Methods("GET")
	router.HandleFunc("/api/season-hub/exemptions", authMiddleware(requirePermission("manage_season_config", handleExemptionCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/exemptions/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleExemptionDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/rewards", authMiddleware(requirePermission("manage_season_rewards", handleRewardSave))).Methods("POST")
	router.HandleFunc("/api/season-hub/rewards/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_rewards", handleRewardUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/rewards/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_rewards", handleRewardDelete))).Methods("DELETE")
	router.HandleFunc("/api/comms/templates", authMiddleware(requirePermission("view_comms", handleCommsTemplateList))).Methods("GET")
	router.HandleFunc("/api/comms/templates/slug/{slug}", authMiddleware(requirePermission("view_comms", handleCommsTemplateBySlug))).Methods("GET")
	router.HandleFunc("/api/comms/templates", authMiddleware(requirePermission("manage_comms", handleCommsTemplateCreate))).Methods("POST")
	router.HandleFunc("/api/comms/templates/{id:[0-9]+}", authMiddleware(requirePermission("manage_comms", handleCommsTemplateUpdate))).Methods("PUT")
	router.HandleFunc("/api/comms/templates/{id:[0-9]+}", authMiddleware(requirePermission("manage_comms", handleCommsTemplateDelete))).Methods("DELETE")
	router.HandleFunc("/api/comms/resources", authMiddleware(requirePermission("view_comms", handleCommsResourceList))).Methods("GET")
	router.HandleFunc("/api/comms/resources", authMiddleware(requirePermission("manage_comms", handleCommsResourceCreate))).Methods("POST")
	router.HandleFunc("/api/comms/resources/{id:[0-9]+}", authMiddleware(requirePermission("manage_comms", handleCommsResourceUpdate))).Methods("PUT")
	router.HandleFunc("/api/comms/resources/{id:[0-9]+}", authMiddleware(requirePermission("manage_comms", handleCommsResourceDelete))).Methods("DELETE")
	// Poll templates
	router.HandleFunc("/api/comms/poll-templates", authMiddleware(requirePermission("view_polls", handlePollTemplateList))).Methods("GET")
	router.HandleFunc("/api/comms/poll-templates", authMiddleware(requirePermission("manage_polls", handlePollTemplateCreate))).Methods("POST")
	router.HandleFunc("/api/comms/poll-templates/{id:[0-9]+}", authMiddleware(requirePermission("manage_polls", handlePollTemplateUpdate))).Methods("PUT")
	router.HandleFunc("/api/comms/poll-templates/{id:[0-9]+}", authMiddleware(requirePermission("manage_polls", handlePollTemplateDelete))).Methods("DELETE")
	// Poll instances
	router.HandleFunc("/api/comms/poll-instances", authMiddleware(requirePermission("view_polls", handlePollInstanceList))).Methods("GET")
	router.HandleFunc("/api/comms/poll-instances", authMiddleware(requirePermission("manage_polls", handlePollInstanceCreate))).Methods("POST")
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}", authMiddleware(requirePermission("manage_polls", handlePollInstanceUpdate))).Methods("PUT")
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}", authMiddleware(requirePermission("manage_polls", handlePollInstanceDelete))).Methods("DELETE")
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}/detail", authMiddleware(requirePermission("view_polls", handlePollInstanceDetail))).Methods("GET")
	// Poll responses
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}/responses", authMiddleware(requirePermission("manage_polls", handlePollResponseSet))).Methods("POST")
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}/responses/{memberID:[0-9]+}", authMiddleware(requirePermission("manage_polls", handlePollResponseClear))).Methods("DELETE")
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}/responses/{memberID:[0-9]+}/toggle", authMiddleware(requirePermission("manage_polls", handlePollResponseToggle))).Methods("POST")
	// Anonymous counts
	router.HandleFunc("/api/comms/poll-instances/{id:[0-9]+}/anonymous-counts", authMiddleware(requirePermission("manage_polls", handlePollAnonCountsUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/trackables", authMiddleware(requirePermission("view_season_hub", handleSeasonTrackableList))).Methods("GET")
	router.HandleFunc("/api/season-hub/trackables", authMiddleware(requirePermission("manage_season_config", handleSeasonTrackableCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/trackables/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonTrackableUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/trackables/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonTrackableDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/reward-tiers", authMiddleware(requirePermission("view_season_hub", handleSeasonRewardTierList))).Methods("GET")
	router.HandleFunc("/api/season-hub/reward-tiers", authMiddleware(requirePermission("manage_season_config", handleSeasonRewardTierCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/reward-tiers/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonRewardTierUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/reward-tiers/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", handleSeasonRewardTierDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/season-events", authMiddleware(requirePermission("view_season_hub", handleSeasonEventList))).Methods("GET")
	// Season events are the plan the push writes onto the calendar: they need the
	// schedule's own permission as well as the season's (private-docs 304).
	router.HandleFunc("/api/season-hub/season-events/push", authMiddleware(requirePermission("manage_season_config", requireAlsoPermission("manage_schedule", seasonCalendarWhy, handleSeasonEventPushToSchedule)))).Methods("POST")
	router.HandleFunc("/api/season-hub/season-events", authMiddleware(requirePermission("manage_season_config", requireAlsoPermission("manage_schedule", seasonCalendarWhy, handleSeasonEventCreate)))).Methods("POST")
	router.HandleFunc("/api/season-hub/season-events/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", requireAlsoPermission("manage_schedule", seasonCalendarWhy, handleSeasonEventUpdate)))).Methods("PUT")
	router.HandleFunc("/api/season-hub/season-events/{id:[0-9]+}", authMiddleware(requirePermission("manage_season_config", requireAlsoPermission("manage_schedule", seasonCalendarWhy, handleSeasonEventDelete)))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/templates", authMiddleware(requirePermission("view_season_hub", handleSeasonTemplateList))).Methods("GET")
	router.HandleFunc("/api/season-hub/templates", authMiddleware(requirePermission("manage_settings", handleSeasonTemplateCreate))).Methods("POST")
	router.HandleFunc("/api/season-hub/templates/{id:[0-9]+}", authMiddleware(requirePermission("view_season_hub", handleSeasonTemplateGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/templates/{id:[0-9]+}", authMiddleware(requirePermission("manage_settings", handleSeasonTemplateUpdate))).Methods("PUT")
	router.HandleFunc("/api/season-hub/templates/{id:[0-9]+}", authMiddleware(requirePermission("manage_settings", handleSeasonTemplateDelete))).Methods("DELETE")
	router.HandleFunc("/api/season-hub/templates/{id:[0-9]+}/sync-event-types", authMiddleware(requirePermission("manage_settings", handleSeasonTemplateSyncEventTypes))).Methods("POST")
	router.HandleFunc("/api/season-hub/score-levels-default", authMiddleware(requirePermission("view_season_hub", handleSeasonScoreLevelsDefaultGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/score-levels-default", authMiddleware(requirePermission("manage_settings", handleSeasonScoreLevelsDefaultPut))).Methods("PUT")
	router.HandleFunc("/api/season-hub/reward-tiers-default", authMiddleware(requirePermission("view_season_hub", handleSeasonRewardTiersDefaultGet))).Methods("GET")
	router.HandleFunc("/api/season-hub/reward-tiers-default", authMiddleware(requirePermission("manage_settings", handleSeasonRewardTiersDefaultPut))).Methods("PUT")

	// Admin routes (admin only)
	router.HandleFunc("/api/admin/users", authMiddleware(adminMiddleware(getAdminUsers))).Methods("GET")
	router.HandleFunc("/api/admin/users", demoBlock(authMiddleware(adminMiddleware(createAdminUser)))).Methods("POST")
	router.HandleFunc("/api/admin/users/{id}", demoBlock(authMiddleware(adminMiddleware(updateAdminUser)))).Methods("PUT")
	router.HandleFunc("/api/admin/users/{id}", demoBlock(authMiddleware(adminMiddleware(deleteAdminUser)))).Methods("DELETE")
	router.HandleFunc("/api/admin/users/{id}/reset-link", demoBlock(authMiddleware(adminMiddleware(generateUserResetLink)))).Methods("POST")
	router.HandleFunc("/api/admin/users/{id}/deactivate", demoBlock(authMiddleware(adminMiddleware(deactivateUser)))).Methods("PUT")
	router.HandleFunc("/api/admin/users/{id}/reactivate", demoBlock(authMiddleware(adminMiddleware(reactivateUser)))).Methods("PUT")
	router.HandleFunc("/api/admin/login-history", authMiddleware(adminMiddleware(getLoginHistory))).Methods("GET")
	router.HandleFunc("/api/admin/users/{id}/file-count", authMiddleware(adminMiddleware(getUserFileCount))).Methods("GET")
	router.HandleFunc("/api/admin/users/{id}/transfer-files", demoBlock(authMiddleware(adminMiddleware(transferUserFiles)))).Methods("POST")

	// Add these to the Admin Routes section in main.go
	router.HandleFunc("/api/admin/security/password-policy", demoBlock(authMiddleware(adminMiddleware(updatePasswordPolicy)))).Methods("PUT")
	router.HandleFunc("/api/admin/security/cv-worker", demoBlock(authMiddleware(adminMiddleware(updateCVWorkerURL)))).Methods("PUT")
	router.HandleFunc("/api/admin/ocr-service", authMiddleware(adminMiddleware(getOCRServiceInfo))).Methods("GET")
	router.HandleFunc("/api/admin/update", authMiddleware(adminMiddleware(getUpdateState))).Methods("GET")
	router.HandleFunc("/api/admin/update/check", demoBlock(authMiddleware(adminMiddleware(checkForUpdateNow)))).Methods("POST")
	router.HandleFunc("/api/admin/update", demoBlock(authMiddleware(adminMiddleware(requestUpdate)))).Methods("POST")
	router.HandleFunc("/api/admin/security/ocr-archive", demoBlock(authMiddleware(adminMiddleware(updateOCRArchiveSettings)))).Methods("PUT")
	router.HandleFunc("/api/admin/security/translation", demoBlock(authMiddleware(adminMiddleware(updateTranslationSettings)))).Methods("PUT")
	router.HandleFunc("/api/admin/security/translation/usage", authMiddleware(adminMiddleware(translationUsage))).Methods("GET")
	// Translating is a read affordance over content the user can already see, so
	// it needs no permission beyond being signed in. POST (not GET) so the CSRF
	// middleware covers it and so the source text travels in a body rather than a URL.
	router.HandleFunc("/api/translate", authMiddleware(translateText)).Methods("POST")
	router.HandleFunc("/api/translate/batch", authMiddleware(translateBatch)).Methods("POST")
	router.HandleFunc("/api/admin/credentials", demoBlock(authMiddleware(adminMiddleware(updateExternalCredentials)))).Methods("POST")
	router.HandleFunc("/api/admin/credentials/{service}", demoBlock(authMiddleware(adminMiddleware(deleteExternalCredential)))).Methods("DELETE")

	// Files Implementation API
	router.HandleFunc("/api/files", authMiddleware(requirePermission("view_files", getFilesList))).Methods("GET")
	router.HandleFunc("/api/files/upload", demoBlock(authMiddleware(requirePermission("upload_files", uploadFile)))).Methods("POST")
	router.HandleFunc("/api/files/create", demoBlock(authMiddleware(requirePermission("upload_files", createBlankFile)))).Methods("POST")
	router.HandleFunc("/api/files/{id}", authMiddleware(updateFile)).Methods("PUT")
	router.HandleFunc("/api/files/{id}", demoBlock(authMiddleware(deleteFile))).Methods("DELETE")
	router.HandleFunc("/api/files/download/{id}", authMiddleware(downloadFile)).Methods("GET")
	router.HandleFunc("/api/files/{id}/wopi-token", authMiddleware(generateWOPIToken)).Methods("GET")

	// File tags (labels on files). GET open to any file viewer; writes gated on manage_files.
	router.HandleFunc("/api/file-tags", authMiddleware(requirePermission("view_files", getFileTags))).Methods("GET")
	router.HandleFunc("/api/file-tags", authMiddleware(requirePermission("manage_files", createFileTag))).Methods("POST")
	router.HandleFunc("/api/file-tags/{id}", authMiddleware(requirePermission("manage_files", updateFileTag))).Methods("PUT")
	router.HandleFunc("/api/file-tags/{id}", authMiddleware(requirePermission("manage_files", deleteFileTag))).Methods("DELETE")

	// WOPI Collabora API
	wopiRouter := router.PathPrefix("/wopi").Subrouter()
	wopiRouter.HandleFunc("/files/{id}", wopiAuthMiddleware(wopiCheckFileInfo)).Methods("GET")
	wopiRouter.HandleFunc("/files/{id}/contents", wopiAuthMiddleware(wopiGetFile)).Methods("GET")

	// WOPI POST routes (CSRF exemption is handled at the server level below)
	wopiRouter.HandleFunc("/files/{id}", demoBlock(wopiAuthMiddleware(wopiActionHandler))).Methods("POST")
	wopiRouter.HandleFunc("/files/{id}/contents", demoBlock(wopiAuthMiddleware(wopiPutFile))).Methods("POST")

	// Schedule event types.
	//
	// The ceiling pair is gated manage_settings while everything else here is
	// manage_schedule — the ceiling used to live in Settings → Game Limits and must
	// not change hands by moving onto the type row. requirePermission takes one
	// key, so Game Limits needs its OWN read endpoint: a manage_settings holder
	// without view_schedule calling the general list would get a 403 and an
	// unexplained empty section.
	router.HandleFunc("/api/schedule/event-types/ceilings", authMiddleware(requirePermission("manage_settings", getScheduleEventTypeCeilings))).Methods("GET")
	router.HandleFunc("/api/schedule/event-types/{id:[0-9]+}/ceiling", authMiddleware(requirePermission("manage_settings", updateScheduleEventTypeCeiling))).Methods("PUT")

	router.HandleFunc("/api/schedule/event-types", authMiddleware(requirePermission("view_schedule", getScheduleEventTypes))).Methods("GET")
	router.HandleFunc("/api/schedule/event-types", authMiddleware(requirePermission("manage_schedule", createScheduleEventType))).Methods("POST")
	router.HandleFunc("/api/schedule/event-types/{id:[0-9]+}", authMiddleware(requirePermission("manage_schedule", updateScheduleEventType))).Methods("PUT")
	router.HandleFunc("/api/schedule/event-types/{id:[0-9]+}", authMiddleware(requirePermission("manage_schedule", deleteScheduleEventType))).Methods("DELETE")

	// Calendar events
	router.HandleFunc("/api/schedule/events", authMiddleware(requirePermission("view_schedule", getScheduleEvents))).Methods("GET")
	router.HandleFunc("/api/schedule/conflicts", authMiddleware(requirePermission("view_schedule", handleScheduleConflicts))).Methods("GET")
	router.HandleFunc("/api/schedule/events", authMiddleware(requirePermission("manage_schedule", createScheduleEvent))).Methods("POST")
	router.HandleFunc("/api/schedule/events/{id:[0-9]+}", authMiddleware(requirePermission("manage_schedule", updateScheduleEvent))).Methods("PUT")
	router.HandleFunc("/api/schedule/events/{id:[0-9]+}", authMiddleware(requirePermission("manage_schedule", deleteScheduleEvent))).Methods("DELETE")

	// Event generation (must be registered before the bare /events route; gorilla/mux matches most specific first)
	router.HandleFunc("/api/schedule/events/generate", authMiddleware(requirePermission("manage_schedule", generateScheduleEvents))).Methods("POST")

	// Server events
	router.HandleFunc("/api/schedule/server-events", authMiddleware(requirePermission("view_schedule", getServerEvents))).Methods("GET")
	router.HandleFunc("/api/schedule/server-events", authMiddleware(requirePermission("manage_schedule", createServerEvent))).Methods("POST")
	router.HandleFunc("/api/schedule/server-events/{id:[0-9]+}", authMiddleware(requirePermission("manage_schedule", updateServerEvent))).Methods("PUT")
	router.HandleFunc("/api/schedule/server-events/{id:[0-9]+}", authMiddleware(requirePermission("manage_schedule", deleteServerEvent))).Methods("DELETE")

	router.HandleFunc("/api/schedule/announcement", authMiddleware(requirePermission("view_schedule", getAnnouncement))).Methods("GET")

	// Starred missions. The calendar's read is view_schedule; configuring the
	// sector and correcting an opening date is manage_settings, the same gate as
	// the sweep job that fills the table.
	// Schedule images in other languages (private-docs 347). Reads are view_schedule:
	// anyone who can download an image needs them.
	router.HandleFunc("/api/schedule/translations", authMiddleware(requirePermission("view_schedule", getScheduleTranslations))).Methods("GET")
	router.HandleFunc("/api/schedule/translations", authMiddleware(requirePermission("manage_schedule", putScheduleTranslations))).Methods("PUT")
	router.HandleFunc("/api/schedule/translations/languages", authMiddleware(requirePermission("manage_schedule", putScheduleImageLanguages))).Methods("PUT")
	router.HandleFunc("/api/schedule/translations/export", authMiddleware(requirePermission("view_schedule", exportScheduleTranslations))).Methods("GET")
	router.HandleFunc("/api/schedule/translations/import", authMiddleware(requirePermission("manage_schedule", importScheduleTranslations))).Methods("POST")

	router.HandleFunc("/api/schedule/starred", authMiddleware(requirePermission("view_schedule", getStarredSchedule))).Methods("GET")
	router.HandleFunc("/api/starred/servers", authMiddleware(requirePermission("manage_settings", getStarredServers))).Methods("GET")
	router.HandleFunc("/api/starred/servers/{id:[0-9]+}", authMiddleware(requirePermission("manage_settings", updateStarredServer))).Methods("PUT")
	router.HandleFunc("/api/starred/servers/{id:[0-9]+}", authMiddleware(requirePermission("manage_settings", deleteStarredServer))).Methods("DELETE")

	// Storm slot times (read: all authenticated; write: admin only)
	router.HandleFunc("/api/storm/slot-times", authMiddleware(getAdvancedStormSlots)).Methods("GET")
	router.HandleFunc("/api/admin/advanced/storm-slots", authMiddleware(adminMiddleware(putAdvancedStormSlots))).Methods("PUT")

	// Train Tracker API
	router.HandleFunc("/api/train-allocation", authMiddleware(requirePermission("manage_train", getTrainAllocation))).Methods("GET")
	router.HandleFunc("/api/train-logs", authMiddleware(requirePermission("view_train", getTrainLogs))).Methods("GET")
	router.HandleFunc("/api/train-logs", authMiddleware(requirePermission("manage_train", postTrainLog))).Methods("POST")
	router.HandleFunc("/api/train-logs/{id:[0-9]+}", authMiddleware(requirePermission("manage_train", putTrainLog))).Methods("PUT")
	router.HandleFunc("/api/train-logs/{id:[0-9]+}", authMiddleware(requirePermission("manage_train", deleteTrainLog))).Methods("DELETE")
	router.HandleFunc("/api/eligibility-rules", authMiddleware(requirePermission("view_train", getEligibilityRules))).Methods("GET")
	router.HandleFunc("/api/eligibility-rules", authMiddleware(requirePermission("manage_train", postEligibilityRule))).Methods("POST")
	router.HandleFunc("/api/eligibility-rules/{id:[0-9]+}", authMiddleware(requirePermission("manage_train", putEligibilityRule))).Methods("PUT")
	router.HandleFunc("/api/eligibility-rules/{id:[0-9]+}", authMiddleware(requirePermission("manage_train", deleteEligibilityRule))).Methods("DELETE")
	router.HandleFunc("/api/eligibility-rules/{id:[0-9]+}/run", authMiddleware(requirePermission("manage_train", runEligibilityRule))).Methods("POST")

	// Permission Matrix & Settings routes
	router.HandleFunc("/api/permissions", authMiddleware(requirePermission("manage_settings", getPermissionsMatrix))).Methods("GET")
	router.HandleFunc("/api/permissions", authMiddleware(requirePermission("manage_settings", updatePermissionsMatrix))).Methods("PUT")
	router.HandleFunc("/api/permissions/schema", authMiddleware(requirePermission("manage_settings", getPermissionsSchema))).Methods("GET")
	router.HandleFunc("/api/settings", authMiddleware(getSettings)).Methods("GET")
	router.HandleFunc("/api/settings", authMiddleware(requirePermission("manage_settings", updateSettings))).Methods("PUT")

	// Members API
	router.HandleFunc("/api/members", authMiddleware(getMembers)).Methods("GET")
	router.HandleFunc("/api/members/stats", authMiddleware(getMemberStats)).Methods("GET")
	router.HandleFunc("/api/members", authMiddleware(requirePermission("manage_members", createMember))).Methods("POST")
	router.HandleFunc("/api/members/{id:[0-9]+}", authMiddleware(requirePermission("manage_members", updateMember))).Methods("PUT")
	router.HandleFunc("/api/members/{id:[0-9]+}", demoBlock(authMiddleware(adminMiddleware(deleteMember)))).Methods("DELETE")
	router.HandleFunc("/api/members/{id:[0-9]+}/archive", authMiddleware(requirePermission("manage_members", archiveMember))).Methods("PUT")
	router.HandleFunc("/api/members/{id:[0-9]+}/reactivate", authMiddleware(requirePermission("manage_members", reactivateMember))).Methods("PUT")
	router.HandleFunc("/api/former-members", authMiddleware(requirePermission("manage_members", getFormerMembers))).Methods("GET")
	router.HandleFunc("/api/former-members/{id:[0-9]+}", authMiddleware(requirePermission("manage_members", updateFormerMember))).Methods("PUT")
	router.HandleFunc("/api/members/import", authMiddleware(requirePermission("manage_members", importCSV))).Methods("POST")
	router.HandleFunc("/api/members/import/confirm", authMiddleware(requirePermission("manage_members", confirmMemberUpdates))).Methods("POST")
	router.HandleFunc("/api/skills", authMiddleware(getSkillRegistry)).Methods("GET")
	router.HandleFunc("/api/members/skills", authMiddleware(getMembersWithSkills)).Methods("GET")
	router.HandleFunc("/api/members/{id:[0-9]+}/skills", authMiddleware(requirePermission("manage_members", updateMemberSkills))).Methods("PUT")
	router.HandleFunc("/api/profile/me/skills", authMiddleware(updateProfileSkills)).Methods("PUT")

	// Prospects API
	router.HandleFunc("/api/prospects", authMiddleware(requirePermission("view_recruiting", getProspects))).Methods("GET")
	router.HandleFunc("/api/prospects", authMiddleware(requirePermission("manage_recruiting", createProspect))).Methods("POST")
	router.HandleFunc("/api/prospects/{id:[0-9]+}", authMiddleware(requirePermission("manage_recruiting", updateProspect))).Methods("PUT")
	router.HandleFunc("/api/prospects/{id:[0-9]+}", authMiddleware(requirePermission("manage_recruiting", deleteProspect))).Methods("DELETE")
	router.HandleFunc("/api/prospects/{id:[0-9]+}/convert", authMiddleware(requirePermission("manage_members", convertProspectToMember))).Methods("POST")

	// Allies API
	router.HandleFunc("/api/ally-agreement-types", authMiddleware(getAllyAgreementTypes)).Methods("GET")
	router.HandleFunc("/api/ally-agreement-types", authMiddleware(requirePermission("manage_allies", createAllyAgreementType))).Methods("POST")
	router.HandleFunc("/api/ally-agreement-types/{id:[0-9]+}", authMiddleware(requirePermission("manage_allies", updateAllyAgreementType))).Methods("PUT")
	router.HandleFunc("/api/ally-agreement-types/{id:[0-9]+}", authMiddleware(requirePermission("manage_allies", deleteAllyAgreementType))).Methods("DELETE")
	// NAP tab. The GET is view-gated (matching the page gate and getExternalAlliancesGated); the
	// refresh is manage-gated because it hits the volunteer-run LastRank service.
	router.HandleFunc("/api/allies/nap", authMiddleware(requirePermission("view_allies", getNAP))).Methods("GET")
	// Refresh is a three-phase, browser-driven flow (ladder → member count per alliance → finish),
	// mirroring the LastRank member sync. See handlers_nap.go.
	router.HandleFunc("/api/allies/nap/refresh", demoBlock(authMiddleware(requirePermission("manage_allies", refreshNAP)))).Methods("POST")
	router.HandleFunc("/api/allies/nap/member", demoBlock(authMiddleware(requirePermission("manage_allies", napMemberCount)))).Methods("POST")
	router.HandleFunc("/api/allies/nap/finish", demoBlock(authMiddleware(requirePermission("manage_allies", napFinish)))).Methods("POST")
	router.HandleFunc("/api/allies", authMiddleware(getAllies)).Methods("GET")
	router.HandleFunc("/api/allies", authMiddleware(requirePermission("manage_allies", createAlly))).Methods("POST")
	router.HandleFunc("/api/allies/{id:[0-9]+}", authMiddleware(requirePermission("manage_allies", updateAlly))).Methods("PUT")
	router.HandleFunc("/api/allies/{id:[0-9]+}", authMiddleware(requirePermission("manage_allies", deleteAlly))).Methods("DELETE")
	router.HandleFunc("/api/profile/me", authMiddleware(getMyProfile)).Methods("GET")
	router.HandleFunc("/api/profile/me", authMiddleware(updateMyProfile)).Methods("PUT")

	// Member Aliases API
	router.HandleFunc("/api/members/{id:[0-9]+}/aliases", authMiddleware(getMemberAliases)).Methods("GET")
	router.HandleFunc("/api/members/{id:[0-9]+}/aliases", authMiddleware(addMemberAlias)).Methods("POST")
	router.HandleFunc("/api/aliases/{id:[0-9]+}", authMiddleware(deleteMemberAlias)).Methods("DELETE")

	// VS points
	router.HandleFunc("/api/vs-points", authMiddleware(requirePermission("view_vs_points", getVSPoints))).Methods("GET")
	router.HandleFunc("/api/vs-points", authMiddleware(requirePermission("manage_vs_points", saveVSPoints))).Methods("POST")
	router.HandleFunc("/api/vs-points/{week}", authMiddleware(requirePermission("manage_vs_points", deleteWeekVSPoints))).Methods("DELETE")

	router.HandleFunc("/api/vs-points/import/preview", authMiddleware(requirePermission("manage_members", previewCSVImport))).Methods("POST")
	router.HandleFunc("/api/vs-points/import/commit", authMiddleware(requirePermission("manage_members", commitCSVImport))).Methods("POST")

	// VS Duel League — read = view_vs_points, write = manage_vs_points
	router.HandleFunc("/api/vs-league/current", authMiddleware(requirePermission("view_vs_points", getVSLeagueCurrent))).Methods("GET")
	router.HandleFunc("/api/vs-league/seasons", authMiddleware(requirePermission("view_vs_points", getVSLeagueSeasons))).Methods("GET")
	router.HandleFunc("/api/vs-league/seasons", authMiddleware(requirePermission("manage_vs_points", createVSLeagueSeason))).Methods("POST")
	router.HandleFunc("/api/vs-league/seasons/{id:[0-9]+}", authMiddleware(requirePermission("manage_vs_points", updateVSLeagueSeason))).Methods("PUT")
	router.HandleFunc("/api/vs-league/weeks", authMiddleware(requirePermission("view_vs_points", getVSLeagueWeeks))).Methods("GET")
	router.HandleFunc("/api/vs-league/weeks", authMiddleware(requirePermission("manage_vs_points", createVSLeagueWeek))).Methods("POST")
	router.HandleFunc("/api/vs-league/weeks/{id:[0-9]+}", authMiddleware(requirePermission("manage_vs_points", updateVSLeagueWeek))).Methods("PUT")
	router.HandleFunc("/api/vs-league/weeks/{id:[0-9]+}", authMiddleware(requirePermission("manage_vs_points", deleteVSLeagueWeek))).Methods("DELETE")
	router.HandleFunc("/api/vs-league/weeks/{id:[0-9]+}/days", authMiddleware(requirePermission("manage_vs_points", saveVSLeagueDays))).Methods("POST")
	router.HandleFunc("/api/vs-league/weeks/{id:[0-9]+}/matchups", authMiddleware(requirePermission("view_vs_points", getVSLeagueMatchups))).Methods("GET")
	router.HandleFunc("/api/vs-league/weeks/{id:[0-9]+}/matchups", authMiddleware(requirePermission("manage_vs_points", saveVSLeagueMatchups))).Methods("POST")
	router.HandleFunc("/api/vs-league/participation", authMiddleware(requirePermission("view_vs_points", getVSLeagueParticipation))).Methods("GET")
	router.HandleFunc("/api/vs-league/analytics", authMiddleware(requirePermission("view_vs_points", getVSLeagueAnalytics))).Methods("GET")
	router.HandleFunc("/api/vs-league/opponent-lookup", demoBlock(authMiddleware(requirePermission("manage_vs_points", vsLeagueOpponentLookup)))).Methods("POST")
	router.HandleFunc("/api/vs-league/opponent-roster", demoBlock(authMiddleware(requirePermission("manage_vs_points", vsLeagueOpponentRoster)))).Methods("GET")
	router.HandleFunc("/api/vs-league/our-snapshot", demoBlock(authMiddleware(requirePermission("manage_vs_points", vsLeagueOurSnapshot)))).Methods("GET")
	router.HandleFunc("/api/external-alliances", authMiddleware(getExternalAlliancesGated)).Methods("GET")
	router.HandleFunc("/api/external-alliances", authMiddleware(requireManageExternalAlliances(createExternalAlliance))).Methods("POST")
	router.HandleFunc("/api/external-alliances/{id:[0-9]+}", authMiddleware(requireManageExternalAlliances(updateExternalAlliance))).Methods("PUT")
	router.HandleFunc("/api/external-alliances/{id:[0-9]+}", authMiddleware(requireManageExternalAlliances(deleteExternalAlliance))).Methods("DELETE")
	router.HandleFunc("/api/external-alliances/{id:[0-9]+}/refresh", demoBlock(authMiddleware(requireManageExternalAlliances(refreshExternalAlliance)))).Methods("POST")
	router.HandleFunc("/api/external-alliances/lookup", demoBlock(authMiddleware(requireManageExternalAlliances(lookupExternalAlliance)))).Methods("POST")
	router.HandleFunc("/api/external-alliances/search", demoBlock(authMiddleware(requireManageExternalAlliances(searchExternalAlliancesLastRank)))).Methods("GET")
	// Scout report. POST on the roster fetch because it writes (registry stats + history +
	// activity); the per-player step is a pure read that persists nothing.
	router.HandleFunc("/api/external-alliances/report", demoBlock(authMiddleware(requireManageExternalAlliances(allianceReport)))).Methods("POST")
	router.HandleFunc("/api/external-alliances/report/player", demoBlock(authMiddleware(requireManageExternalAlliances(allianceReportPlayer)))).Methods("GET")

	// LastRank.fun enrichment (manual trigger; client-side rate-limited globally)
	router.HandleFunc("/api/lastrank/preview", demoBlock(authMiddleware(requirePermission("manage_members", lastRankPreview)))).Methods("POST")
	router.HandleFunc("/api/lastrank/commit", demoBlock(authMiddleware(requirePermission("manage_members", lastRankCommit)))).Methods("POST")
	router.HandleFunc("/api/lastrank/player", demoBlock(authMiddleware(requirePermission("manage_members", lastRankSyncPlayer)))).Methods("POST")
	router.HandleFunc("/api/lastrank/finish", demoBlock(authMiddleware(requirePermission("manage_members", lastRankFinish)))).Methods("POST")
	router.HandleFunc("/api/lastrank/prospect", demoBlock(authMiddleware(requirePermission("manage_recruiting", lastRankProspectLookup)))).Methods("POST")
	// Same finish handler, gated for recruiting officers (kind="prospects").
	router.HandleFunc("/api/lastrank/prospect/finish", demoBlock(authMiddleware(requirePermission("manage_recruiting", lastRankFinish)))).Methods("POST")
	// Player name search, so recruiters find a prospect's LastRank id in-app instead
	// of copy-pasting a URL from a browser tab.
	router.HandleFunc("/api/lastrank/player-search", demoBlock(authMiddleware(requirePermission("manage_recruiting", lastRankPlayerSearch)))).Methods("GET")

	// LastRank Phase-1 review queue. The read costs nothing upstream, so an officer
	// can work a backlog without spending a request against the volunteer service.
	router.HandleFunc("/api/lastrank/review", authMiddleware(requirePermission("manage_members", getLastRankReview))).Methods("GET")
	router.HandleFunc("/api/lastrank/review/summary", authMiddleware(requirePermission("manage_members", getLastRankReviewSummary))).Methods("GET")
	router.HandleFunc("/api/lastrank/review/action", authMiddleware(requirePermission("manage_members", lastRankReviewAction))).Methods("POST")

	// Background jobs. No requirePermission wrapper here on purpose: the permission
	// depends on the job KIND in the payload (manage_members / manage_allies /
	// manage_recruiting / manage_external_alliances), so each handler resolves it
	// via resolveJobKind. See jobs.go.
	router.HandleFunc("/api/jobs/start", demoBlock(authMiddleware(startJobHandler))).Methods("POST")
	router.HandleFunc("/api/jobs/current", authMiddleware(currentJobHandler)).Methods("GET")
	router.HandleFunc("/api/jobs/cancel", authMiddleware(cancelJobHandler)).Methods("POST")

	// Mobile API (bearer token auth, CSRF exempt)
	// — every route comes from the store registry (mobile_stores.go), gated live.
	registerMobileRoutes(router)

	// Dyno
	router.HandleFunc("/api/dyno-recommendations", authMiddleware(getDynoRecommendations)).Methods("GET")
	router.HandleFunc("/api/dyno-recommendations", authMiddleware(createDynoRecommendation)).Methods("POST")
	router.HandleFunc("/api/dyno-recommendations/{id}", authMiddleware(deleteDynoRecommendation)).Methods("DELETE")
	router.HandleFunc("/api/dyno-recommendations/{id:[0-9]+}", authMiddleware(updateDynoRecommendation)).Methods("PUT")

	// Rankings & Timelines
	router.HandleFunc("/api/rankings", authMiddleware(requirePermission("view_rankings", getMemberRankings))).Methods("GET")
	router.HandleFunc("/api/donations", authMiddleware(requirePermission("view_rankings", getDonations))).Methods("GET")
	router.HandleFunc("/api/donations/entries", authMiddleware(requirePermission("manage_members", putDonationEntries))).Methods("PUT")
	router.HandleFunc("/api/donations/import/preview", authMiddleware(requirePermission("manage_members", previewDonationImport))).Methods("POST")

	// Storm & Power History
	router.HandleFunc("/api/storm-assignments", authMiddleware(getStormAssignments)).Methods("GET")
	router.HandleFunc("/api/storm-assignments", authMiddleware(requirePermission("manage_storm", saveStormAssignments))).Methods("POST")
	router.HandleFunc("/api/storm-assignments/{taskForce}", authMiddleware(requirePermission("manage_storm", deleteStormAssignments))).Methods("DELETE")

	// Storm TF config
	router.HandleFunc("/api/storm/config",
		authMiddleware(getStormConfig)).Methods("GET")
	router.HandleFunc("/api/storm/config",
		authMiddleware(requirePermission("manage_storm", saveStormConfig))).Methods("PUT")

	// Storm registrations
	router.HandleFunc("/api/storm/registrations",
		authMiddleware(requirePermission("manage_storm", getStormRegistrations))).Methods("GET")
	router.HandleFunc("/api/storm/registrations/me",
		authMiddleware(getMyRegistration)).Methods("GET")
	router.HandleFunc("/api/storm/registrations/me",
		authMiddleware(upsertMyRegistration)).Methods("PUT")
	router.HandleFunc("/api/storm/registrations/{member_id:[0-9]+}",
		authMiddleware(requirePermission("manage_storm", upsertMemberRegistration))).Methods("PUT")
	router.HandleFunc("/api/storm/registrations/{member_id:[0-9]+}",
		authMiddleware(requirePermission("manage_storm", deleteMemberRegistration))).Methods("DELETE")

	// Storm groups
	router.HandleFunc("/api/storm/groups",
		authMiddleware(requirePermission("view_storm", getStormGroups))).Methods("GET")
	router.HandleFunc("/api/storm/groups",
		authMiddleware(requirePermission("manage_storm", createStormGroup))).Methods("POST")
	router.HandleFunc("/api/storm/groups/{id:[0-9]+}",
		authMiddleware(requirePermission("manage_storm", updateStormGroup))).Methods("PUT")
	router.HandleFunc("/api/storm/groups/{id:[0-9]+}",
		authMiddleware(requirePermission("manage_storm", deleteStormGroup))).Methods("DELETE")
	router.HandleFunc("/api/storm/groups/{id:[0-9]+}/buildings",
		authMiddleware(requirePermission("manage_storm", saveGroupBuildings))).Methods("PUT")
	router.HandleFunc("/api/storm/groups/{id:[0-9]+}/members",
		authMiddleware(requirePermission("manage_storm", saveGroupDirectMembers))).Methods("PUT")

	// Officer Command
	router.HandleFunc("/api/officer-command/data", authMiddleware(requirePermission("view_officer_command", getOfficerCommandData))).Methods("GET")
	router.HandleFunc("/api/officer-command/categories", authMiddleware(requirePermission("manage_officer_command", createOCCategory))).Methods("POST")
	router.HandleFunc("/api/officer-command/categories/reorder", authMiddleware(requirePermission("manage_officer_command", reorderOCCategories))).Methods("PUT")
	router.HandleFunc("/api/officer-command/categories/{id:[0-9]+}", authMiddleware(requirePermission("manage_officer_command", updateOCCategory))).Methods("PUT")
	router.HandleFunc("/api/officer-command/categories/{id:[0-9]+}", authMiddleware(requirePermission("manage_officer_command", deleteOCCategory))).Methods("DELETE")
	router.HandleFunc("/api/officer-command/responsibilities", authMiddleware(requirePermission("manage_officer_command", createOCResponsibility))).Methods("POST")
	router.HandleFunc("/api/officer-command/responsibilities/reorder", authMiddleware(requirePermission("manage_officer_command", reorderOCResponsibilities))).Methods("PUT")
	router.HandleFunc("/api/officer-command/responsibilities/{id:[0-9]+}", authMiddleware(requirePermission("manage_officer_command", updateOCResponsibility))).Methods("PUT")
	router.HandleFunc("/api/officer-command/responsibilities/{id:[0-9]+}", authMiddleware(requirePermission("manage_officer_command", deleteOCResponsibility))).Methods("DELETE")
	router.HandleFunc("/api/officer-command/responsibilities/{id:[0-9]+}/assignees", authMiddleware(requirePermission("manage_officer_command", addOCAssignee))).Methods("POST")
	router.HandleFunc("/api/officer-command/responsibilities/{id:[0-9]+}/assignees/{member_id:[0-9]+}", authMiddleware(requirePermission("manage_officer_command", removeOCAssignee))).Methods("DELETE")

	router.HandleFunc("/api/power-history", authMiddleware(getPowerHistory)).Methods("GET")
	router.HandleFunc("/api/power-history", authMiddleware(requirePermission("manage_members", addPowerRecord))).Methods("POST")

	router.HandleFunc("/api/hero-power-history", authMiddleware(getHeroPowerHistory)).Methods("GET")
	router.HandleFunc("/api/hero-power-history", authMiddleware(requirePermission("manage_members", addHeroPowerRecord))).Methods("POST")
	router.HandleFunc("/api/kill-history", authMiddleware(getKillHistory)).Methods("GET")
	router.HandleFunc("/api/kill-history", authMiddleware(requirePermission("manage_members", postKillHistory))).Methods("POST")
	// HQ level + profession level are history-only, current derived from the latest
	// row (like kills). Manual writes go through the member edit modal → updateMember,
	// so these are read-only Tracking-page feeds; no POST endpoint.
	router.HandleFunc("/api/hq-level-history", authMiddleware(getHQLevelHistory)).Methods("GET")
	router.HandleFunc("/api/profession-level-history", authMiddleware(getProfessionLevelHistory)).Methods("GET")

	router.HandleFunc("/api/smart-screenshot", authMiddleware(processSmartScreenshot)).Methods("POST")

	// --- UI Routes ---

	// 1. Custom 404 Handler
	router.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := getPageData(r, "404 Not Found - Alliance Manager", "404")
		renderTemplateStatus(w, r, "404.html", http.StatusNotFound, data)
	})

	router.HandleFunc("/", dashboardHandler).Methods("GET")

	// Dashboard prefs API
	router.HandleFunc("/api/dashboard/prefs", authMiddleware(getDashboardPrefs)).Methods("GET")
	router.HandleFunc("/api/dashboard/prefs", authMiddleware(saveDashboardPrefs)).Methods("POST")

	// Custom Login Route (No Layout)
	router.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) {
		session, _ := store.Get(r, "session")
		if userID, ok := session.Values["user_id"].(int); ok && userID > 0 {
			// Validate against the DB rather than trusting the cookie. A session naming a
			// user who no longer resolves (deactivated or deleted) would otherwise bounce
			// forever: every page redirects here because !IsAuthenticated, and this
			// handler redirected straight back to "/". Clear it and render the form.
			if loadUserFromDB(userID) != nil {
				http.Redirect(w, r, "/", http.StatusTemporaryRedirect)
				return
			}
			delete(session.Values, "user_id")
			delete(session.Values, "authenticated")
			session.Save(r, w)
		}

		// The demo's sign-in page is always the app's own: no admin-set banner, which
		// any visitor (every one an administrator) could otherwise write.
		var rawMessage string
		if !demoMode() {
			if err := db.QueryRow("SELECT COALESCE(login_message, '') FROM settings WHERE id = 1").Scan(&rawMessage); err != nil {
				rawMessage = ""
			}
		}

		p := bluemonday.UGCPolicy()
		safeMessage := p.Sanitize(rawMessage)

		data := struct {
			LoginMessage template.HTML
			CSRFToken    template.HTML
			DemoMode     bool
			DemoAccounts []demo.Account
		}{
			LoginMessage: template.HTML(safeMessage),
			CSRFToken:    csrf.TemplateField(r),
			DemoMode:     demoMode(),
		}
		if data.DemoMode {
			data.DemoAccounts = demo.Manifest().Accounts
		}

		noStoreHTML(w)

		t, err := parseTemplates("templates/login.html")
		if err != nil {
			slog.Error("Template parsing error", "error", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		t.Execute(w, data)
	}).Methods("GET")

	// 2. Updated Page Map (Removed Train, Awards, Recs)
	pages := map[string]string{
		"/members":            "members",
		"/dyno":               "dyno",
		"/rankings":           "rankings",
		"/storm":              "storm",
		"/vs":                 "vs",
		"/upload":             "upload",
		"/settings":           "settings",
		"/admin":              "admin",
		"/profile":            "profile",
		"/files":              "files",
		"/schedule":           "schedule",
		"/officer-command":    "officer-command",
		"/train":              "train",
		"/recruiting":         "recruiting",
		"/allies":             "allies",
		"/external-alliances": "external-alliances",
		"/activity":           "activity",
		"/season-hub":         "season-hub",
		"/comms":              "comms",
	}

	for path, templateName := range pages {
		p := path
		tmpl := templateName
		router.HandleFunc(p, func(w http.ResponseWriter, r *http.Request) {
			data := getPageData(r, strings.Title(tmpl)+" - Alliance Manager", tmpl)

			if !data.IsAuthenticated {
				http.Redirect(w, r, "/login", http.StatusTemporaryRedirect)
				return
			}

			pagePermissions := map[string]bool{
				"dyno":               data.Permissions.ViewDyno,
				"rankings":           data.Permissions.ViewRankings,
				"storm":              data.Permissions.ViewStorm,
				"vs":                 data.Permissions.ViewVSPoints,
				"upload":             data.Permissions.ViewUpload,
				"settings":           data.Permissions.ManageSettings,
				"admin":              data.IsAdmin,
				"schedule":           data.Permissions.ViewSchedule,
				"officer-command":    data.Permissions.ViewOfficerCommand,
				"train":              data.Permissions.ViewTrain,
				"recruiting":         data.Permissions.ViewRecruiting,
				"allies":             data.Permissions.ViewAllies,
				"external-alliances": data.Permissions.ViewAllies,
				"activity":           data.Permissions.ViewActivity || data.IsAdmin,
				"accountability":     data.Permissions.ViewAccountability,
				"season-hub":         data.Permissions.ViewSeasonHub,
				"files":              data.Permissions.ViewFiles,
				"comms":              data.Permissions.ViewComms || data.Permissions.ViewPolls,
			}

			// 3. Custom 403 Handler for Access Denied
			if hasAccess, exists := pagePermissions[tmpl]; exists && !hasAccess {
				data.Title = "403 Access Denied"
				data.ActivePage = "403"
				renderTemplateStatus(w, r, "403.html", http.StatusForbidden, data)
				return
			}

			renderTemplate(w, r, tmpl+".html", data)
		}).Methods("GET")

		router.HandleFunc(p+".html", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, p, http.StatusMovedPermanently)
		}).Methods("GET")
	}

	// --- Serve Static Files (with Custom 404 Catch) ---
	// Hoisted out of the handler: the old code allocated a fresh file handler
	// on every single request.
	staticFiles := http.FileServer(http.Dir(staticDir))
	router.PathPrefix("/").HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleanPath, _, ok := staticFileFor(r.URL.Path)
		if !ok {
			// It's not a real file, so trigger our custom 404 template!
			router.NotFoundHandler.ServeHTTP(w, r)
			return
		}

		if !isProduction() {
			// Dev/test: ./static is bind-mounted, so an edited JS/CSS/SVG must
			// always win — avoids stale assets, especially on mobile.
			w.Header().Set("Cache-Control", "no-store, must-revalidate")
			staticFiles.ServeHTTP(w, r)
			return
		}

		// Production. Before this existed, nothing set Cache-Control here at
		// all, so browsers applied RFC 9111 heuristic freshness (roughly 10% of
		// the file's age) with no revalidation — which is how season-hub.js went
		// out of sync with its HTML for some users after the Quick Search
		// deploy.
		//
		// Note that no-cache does not mean "do not cache"; it means "cache, but
		// revalidate every time". It is the fail-safe, not the failure mode.
		hash, known := assetHashFor(cleanPath)
		switch {
		case known && cleanPath == r.URL.Path && r.URL.Query().Get("v") == hash:
			// The token matches the bytes on disk RIGHT NOW. Verifying it is
			// what makes `immutable` safe to promise: a naive "any ?v= means
			// immutable" would poison caches mid-rollout, pinning new bytes
			// under an old token for a year.
			//
			// The cleanPath == r.URL.Path guard keeps a non-canonical path
			// (/a/../styles.css) out of this branch, since FileServer answers
			// those with a 301 and a year-long immutable redirect is not
			// something to hand out.
			w.Header().Set("ETag", `"`+hash+`"`)
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		case known:
			// No token, or a stale one. Revalidate every time, so a forgotten
			// {{asset}} costs one 304 round-trip and never a stale file.
			w.Header().Set("ETag", `"`+hash+`"`)
			w.Header().Set("Cache-Control", "no-cache")
		default:
			// Not in the manifest: added after boot, or the walk failed. No
			// ETag to offer, but FileServer's Last-Modified still yields 304s.
			w.Header().Set("Cache-Control", "no-cache")
		}
		staticFiles.ServeHTTP(w, r)
	})

	return router
}
