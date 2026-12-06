package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/api/option"
	translate "google.golang.org/api/translate/v3"
)

// TranslationBackendMode reflects `settings.translation_backend_mode`.
//
// `ondevice` (default) means there is no server backend: the browser's built-in
// Translator is the only path, exactly as shipped. `cloud` routes through Google
// Cloud Translation. `local` is reserved for the LibreTranslate sidecar and is
// not implemented yet.
//
// Deliberately not named `off` -- the on-device path keeps working in every
// mode, so "off" would describe something that isn't true.
type TranslationBackendMode string

const (
	TranslationOnDevice TranslationBackendMode = "ondevice"
	TranslationCloud    TranslationBackendMode = "cloud"
	TranslationLocal    TranslationBackendMode = "local"
)

// translationTimeout bounds one upstream call. Cloud Translation answers a
// note-sized string in well under a second; this exists so a hung connection
// cannot occupy the single DB-free window indefinitely.
const translationTimeout = 15 * time.Second

// validTranslationMode reports whether a mode string is one we store. Used by
// updateSettings so an unknown value is rejected rather than persisted -- an
// unrecognised mode would otherwise fall through to "no server backend" and
// look like the feature had silently switched itself off.
func validTranslationMode(m string) bool {
	switch TranslationBackendMode(m) {
	case TranslationOnDevice, TranslationCloud, TranslationLocal:
		return true
	}
	return false
}

// isServerTranslationMode reports whether the mode has a server backend at all.
// The translate endpoint refuses when this is false: without it, any install
// that holds gcp_vision credentials for OCR could have its Translation quota
// spent by a signed-in user, on a feature the operator never enabled.
func isServerTranslationMode(m TranslationBackendMode) bool {
	return m == TranslationCloud || m == TranslationLocal
}

// LoadTranslationConfig reads the backend mode and the monthly character cap
// from settings. Modelled on LoadOCRBackendConfig; defaults to on-device so an
// install that has never touched the setting behaves exactly as it does today.
func LoadTranslationConfig() (mode TranslationBackendMode, charCap int, err error) {
	var rawMode string
	err = db.QueryRow(
		`SELECT COALESCE(translation_backend_mode, 'ondevice'),
		        COALESCE(translation_monthly_char_cap, 400000)
		 FROM settings WHERE id = 1`,
	).Scan(&rawMode, &charCap)
	if err != nil {
		return TranslationOnDevice, 0, err
	}
	if !validTranslationMode(rawMode) {
		rawMode = string(TranslationOnDevice)
	}
	return TranslationBackendMode(rawMode), charCap, nil
}

// hashSourceText is the cache key for a piece of prose. Hashing server-side is
// deliberate: the obvious alternative -- having the client hash and ask about a
// digest -- needs crypto.subtle, which browsers expose only in a secure context.
// This app is routinely reached over plain HTTP on a LAN (see the clipboard note
// in static/global.js), which is exactly the deployment a server backend exists
// to serve, so a secure-context-only cache lookup would fail where it is needed
// most.
func hashSourceText(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(text)))
	return hex.EncodeToString(sum[:])
}

// TranslationResult is one resolved translation, whether it came from the cache
// or from upstream.
type TranslationResult struct {
	TranslatedText string `json:"translated_text"`
	SourceLang     string `json:"source_lang"`
	// AlreadyTarget means the detected source language matched the target, so
	// there was nothing to translate. Cached like any other answer so the
	// question is asked upstream only once per note.
	AlreadyTarget bool `json:"already_target"`
	FromCache     bool `json:"from_cache"`
}

// lookupTranslationCache returns a cached result, or ok=false on a miss.
//
// Callers must treat this as a plain short read: it opens and closes its own
// row, holding nothing, because db.SetMaxOpenConns(1) means a cursor held across
// an upstream HTTP call would deadlock the whole process.
func lookupTranslationCache(textHash, target string) (TranslationResult, bool) {
	var sourceLang, translated string
	err := db.QueryRow(
		`SELECT source_lang, translated_text FROM translation_cache
		 WHERE text_hash = ? AND target_lang = ?`,
		textHash, target,
	).Scan(&sourceLang, &translated)
	if err != nil {
		return TranslationResult{}, false
	}
	return TranslationResult{
		TranslatedText: translated,
		SourceLang:     sourceLang,
		AlreadyTarget:  sourceLang == target,
		FromCache:      true,
	}, true
}

// storeTranslation records a result. ON CONFLICT DO NOTHING because two viewers
// can miss the cache on the same note simultaneously; the duplicate upstream
// call is spent either way and the cap's headroom absorbs it, but the row must
// not error out the request that lost the race.
func storeTranslation(textHash, target, sourceLang, translated string, charCount int) {
	if _, err := db.Exec(
		`INSERT INTO translation_cache (text_hash, target_lang, source_lang, translated_text, char_count)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT (text_hash, target_lang) DO NOTHING`,
		textHash, target, sourceLang, translated, charCount,
	); err != nil {
		// A cache write failing costs a re-translation later, nothing more.
		slog.Error("translation cache write failed", "error", err)
	}
}

// monthlyCharsUsed sums this month's spend.
//
// The month boundary is computed in SQL rather than in Go: created_at is written
// by CURRENT_TIMESTAMP (UTC, space-separated), and a bound Go time.Time would be
// formatted by the driver with a zone suffix that compares wrong against it --
// the timestamp trap documented in CLAUDE.md.
func monthlyCharsUsed() (int, error) {
	var used int
	err := db.QueryRow(
		`SELECT COALESCE(SUM(char_count), 0) FROM translation_cache
		 WHERE created_at >= datetime('now', 'start of month')`,
	).Scan(&used)
	return used, err
}

// ErrTranslationBudget is returned when this month's cap is already spent.
var ErrTranslationBudget = fmt.Errorf("monthly translation character budget exhausted")

// Translate resolves one piece of text into `target`, consulting the cache
// first and going upstream only on a miss. It is TranslateBatch with one text --
// there is one dispatch point for every backend, and handlers must not
// re-implement the switch.
func Translate(ctx context.Context, text, target string) (TranslationResult, error) {
	results, err := TranslateBatch(ctx, []string{text}, "", target)
	if err != nil {
		return TranslationResult{}, err
	}
	return results[0], nil
}

// TranslateBatch resolves several texts into `target` with at most ONE upstream
// call, carrying only the cache misses (deduplicated). Results come back in input
// order. `source` is optional: empty lets the backend detect it, which is right
// for member prose; the schedule images pass "en" for their own labels and names,
// where a short string ("CAMP", "Doomsday") is too little for detection.
//
// The budget is checked once, on the summed length of the misses, and a batch
// that would cross the cap is refused whole -- a half-translated list is harder to
// reason about than a refusal, and the caller can retry a smaller one.
//
// Shaped read -> fetch -> write throughout: every DB read completes before the
// network call, and the writes happen after it. Holding a cursor across the wire
// would wait forever for the one connection the app has.
func TranslateBatch(ctx context.Context, texts []string, source, target string) ([]TranslationResult, error) {
	results := make([]TranslationResult, len(texts))

	// --- read ---
	type miss struct {
		text, hash string
		at         []int
	}
	var misses []*miss
	byHash := map[string]*miss{}
	for i, text := range texts {
		h := hashSourceText(text)
		if cached, ok := lookupTranslationCache(h, target); ok {
			results[i] = cached
			continue
		}
		if m, ok := byHash[h]; ok {
			m.at = append(m.at, i)
			continue
		}
		m := &miss{text: strings.TrimSpace(text), hash: h, at: []int{i}}
		byHash[h] = m
		misses = append(misses, m)
	}
	if len(misses) == 0 {
		return results, nil
	}

	mode, charCap, err := LoadTranslationConfig()
	if err != nil {
		return nil, fmt.Errorf("load translation config: %w", err)
	}
	if !isServerTranslationMode(mode) {
		return nil, fmt.Errorf("no server translation backend configured")
	}

	counts := make([]int, len(misses))
	total := 0
	for i, m := range misses {
		counts[i] = utf8.RuneCountInString(m.text)
		total += counts[i]
	}
	if charCap > 0 {
		used, err := monthlyCharsUsed()
		if err != nil {
			return nil, fmt.Errorf("budget check: %w", err)
		}
		if used+total > charCap {
			return nil, ErrTranslationBudget
		}
	}

	// --- fetch (no DB handle held across the call) ---
	missTexts := make([]string, len(misses))
	for i, m := range misses {
		missTexts[i] = m.text
	}
	fetched, err := translateUpstream(ctx, mode, missTexts, source, target)
	if err != nil {
		return nil, err
	}
	if len(fetched) != len(misses) {
		return nil, fmt.Errorf("translation backend returned %d results for %d texts", len(fetched), len(misses))
	}

	// --- write ---
	for i, m := range misses {
		r := fetched[i]
		// A same-language answer stores an EMPTY translated_text: writing the
		// original back would put a second copy of member prose in a cache table
		// that deliberately holds only a hash of it.
		stored := r.TranslatedText
		if r.AlreadyTarget {
			stored = ""
		}
		storeTranslation(m.hash, target, r.SourceLang, stored, counts[i])
		for _, at := range m.at {
			results[at] = r
		}
	}
	return results, nil
}

// translateUpstream is the network half of TranslateBatch: one call for all the
// misses. A variable so tests can stand in for the backend; nothing else
// reassigns it.
var translateUpstream = upstreamTranslate

func upstreamTranslate(ctx context.Context, mode TranslationBackendMode, texts []string, source, target string) ([]TranslationResult, error) {
	// Nothing to do when the caller states the text is already in the target
	// language -- and nothing to spend.
	if source != "" && strings.EqualFold(baseLangTag(source), baseLangTag(target)) && !strings.Contains(target, "-") {
		out := make([]TranslationResult, len(texts))
		for i, t := range texts {
			out[i] = TranslationResult{TranslatedText: t, SourceLang: target, AlreadyTarget: true}
		}
		return out, nil
	}
	switch mode {
	case TranslationCloud:
		// A short read, before the network call rather than during it.
		creds, err := getDecryptedGCPKey()
		if err != nil {
			return nil, err
		}
		return translateViaCloud(ctx, creds, texts, source, target)
	case TranslationLocal:
		// The LibreTranslate sidecar is a separate pass; the mode is accepted by
		// the schema so the setting can exist, but nothing serves it yet.
		return nil, fmt.Errorf("local translation backend is not implemented yet")
	}
	return nil, fmt.Errorf("no server translation backend configured")
}

// translateViaCloud calls Google Cloud Translation v3, one request for every text.
//
// It reuses the SAME service-account credential already uploaded for Cloud
// Vision (credentials.service_name = 'gcp_vision'), exactly as the GCS archival
// path does -- there is no second key to manage. The operator's only setup is
// enabling the Translation API and granting roles/cloudtranslate.user on the
// project they already have.
func translateViaCloud(ctx context.Context, creds []byte, texts []string, source, target string) ([]TranslationResult, error) {
	projectID, err := gcpProjectIDFromKey(creds)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, translationTimeout)
	defer cancel()

	svc, err := translate.NewService(ctx, option.WithCredentialsJSON(creds))
	if err != nil {
		return nil, fmt.Errorf("translation client: %w", err)
	}

	parent := fmt.Sprintf("projects/%s/locations/global", projectID)
	resp, err := svc.Projects.TranslateText(parent, &translate.TranslateTextRequest{
		Contents:           texts,
		TargetLanguageCode: target,
		// Empty lets the service detect the source, which is what keeps member
		// prose free of any client-side language detection -- the whole reason
		// this tier works on mobile. Set only for the app's own English strings.
		SourceLanguageCode: source,
		// The v3 default is "text/html", which would escape and mangle the
		// ampersands and angle brackets that turn up in ordinary prose.
		MimeType: "text/plain",
	}).Context(ctx).Do()
	if err != nil {
		return nil, fmt.Errorf("cloud translation request: %w", err)
	}
	if len(resp.Translations) != len(texts) {
		return nil, fmt.Errorf("cloud translation returned %d results for %d texts", len(resp.Translations), len(texts))
	}

	out := make([]TranslationResult, len(texts))
	for i, t := range resp.Translations {
		src := strings.ToLower(baseLangTag(t.DetectedLanguageCode))
		if source != "" {
			src = strings.ToLower(baseLangTag(source))
		}
		out[i] = TranslationResult{
			TranslatedText: t.TranslatedText,
			SourceLang:     src,
			AlreadyTarget:  src == strings.ToLower(baseLangTag(target)) && !strings.Contains(target, "-"),
		}
	}
	return out, nil
}

// gcpProjectIDFromKey pulls project_id out of the service-account JSON. The v3
// API addresses a project in its `parent`, and the key already carries it --
// asking the operator to type it into a second setting would just be a way to
// get it wrong.
func gcpProjectIDFromKey(creds []byte) (string, error) {
	var key struct {
		ProjectID string `json:"project_id"`
	}
	if err := json.Unmarshal(creds, &key); err != nil {
		return "", fmt.Errorf("parse service account key: %w", err)
	}
	if key.ProjectID == "" {
		return "", fmt.Errorf("service account key has no project_id")
	}
	return key.ProjectID, nil
}

// baseLangTag reduces "en-GB" to "en". The engines key on the base subtag and
// regional variants would fragment the cache into near-duplicate rows.
func baseLangTag(tag string) string {
	if i := strings.IndexAny(tag, "-_"); i > 0 {
		return tag[:i]
	}
	return tag
}

// canonicalLangTag is the language a translation is keyed and requested in: the
// base subtag, lower case ("pt-BR" -> "pt"), EXCEPT Chinese, whose two scripts
// are different written languages and must not share a cache row or a store
// entry. "zh", "zh-CN", "zh-Hans" and "zh-SG" are Simplified ("zh-CN"); "zh-TW",
// "zh-HK", "zh-MO" and "zh-Hant" are Traditional ("zh-TW"). The single-note
// endpoint keeps reducing to the base tag, as it always has.
func canonicalLangTag(tag string) string {
	tag = strings.TrimSpace(strings.ReplaceAll(tag, "_", "-"))
	base := strings.ToLower(baseLangTag(tag))
	if base != "zh" {
		return base
	}
	switch rest := strings.ToLower(strings.TrimPrefix(strings.ToLower(tag), "zh")); rest {
	case "-tw", "-hk", "-mo", "-hant", "-hant-tw", "-hant-hk":
		return "zh-TW"
	}
	return "zh-CN"
}
