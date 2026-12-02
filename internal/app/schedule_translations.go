// schedule_translations.go - the store behind the schedule images in other languages
// (private-docs 347). The canvas renderers in static/schedule.js draw every string
// through it; officers maintain it from the Schedule page's Translations tab.
//
// Four kinds of string, one table (migration 092):
//
//   - label: a fixed string of the renderers ("All Day", "Lv.{level}"). The English
//     lives in scheduleImageLabels below AND as the fallback literal at each imgT(...)
//     call in schedule.js; TestScheduleImageLabelsMatchRenderer keeps the two equal.
//   - event_type / server_event: a row's full name. Short codes (MG, ZS) are NOT
//     translated: they show only when a name does not fit, and then the English code
//     is drawn (owner, 2026-12-01).
//   - note: an officer's override of the machine translation of one event's notes.
//
// The server writes source_text (the English a value was translated from) on every
// save. That is why the label catalogue is here and not only in the browser: a value
// whose source no longer matches is shown as "English changed" in the editor, and a
// note override stops being used the moment the note is edited.

package app

import (
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// scheduleImageLabel is one fixed string the renderers draw. {x} placeholders are
// filled by the renderer after lookup; a translation must carry exactly the same set.
type scheduleImageLabel struct {
	Key     string `json:"key"`
	English string `json:"english"`
}

// scheduleImageLabels is the catalogue, in the order the editor lists it. The English
// must equal the fallback literal at the matching imgT('key', '…') call in
// static/schedule.js — the parity test reads that file.
var scheduleImageLabels = []scheduleImageLabel{
	{"all_day", "All Day"},
	{"no_events", "No events scheduled"},
	{"season_day", "S{season} · D{day}"},
	{"level", "Lv.{level}"},
	{"tf_full", "Task Force {tf}"},
	{"tf_short", "TF {tf}"},
	{"time_st", "{time} ST"},
	{"group", "{colour} Group"},
	{"colour.1", "Blue"},
	{"colour.2", "Green"},
	{"colour.3", "Amber"},
	{"starred_none", "no servers known yet"},
	{"starred_shiny", "{group} shiny: {servers}"},
	{"ds_reg", "⚡ DS registration closes Thu 00:00 ST"},
	{"vs.0", "Radar Training"},
	{"vs.1", "Base Expansion"},
	{"vs.2", "Age of Science"},
	{"vs.3", "Train Heroes"},
	{"vs.4", "Total Mobilization"},
	{"vs.5", "Enemy Buster"},
	{"vs.6", "Alliance Star"},
	{"vs.0.short", "Radar"},
	{"vs.1.short", "Expand"},
	{"vs.2.short", "Science"},
	{"vs.3.short", "Heroes"},
	{"vs.4.short", "Mobilize"},
	{"vs.5.short", "Enemy"},
	{"vs.6.short", "Celebrate"},
}

func scheduleImageLabelEnglish(key string) (string, bool) {
	for _, l := range scheduleImageLabels {
		if l.Key == key {
			return l.English, true
		}
	}
	return "", false
}

// maxImageLanguages bounds the language list. Four pictures is the in-game
// announcement's limit (English + 3), and past it the UI only warns; eight is a sanity
// cap on a list somebody has to maintain by hand.
const maxImageLanguages = 8

// rtlBaseTags are refused as image languages for now (owner, 2026-12-01). The canvas
// pins names left and times right; mirroring that has not been designed. Shaping
// itself works, so adding RTL later needs no change to the store.
var rtlBaseTags = map[string]bool{
	"ar": true, "he": true, "iw": true, "fa": true, "ur": true, "yi": true,
	"ps": true, "sd": true, "ug": true, "dv": true, "ckb": true,
}

// imageLangTag validates and canonicalises one image language. The error is the
// sentence the officer sees.
func imageLangTag(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !validLangTag(raw) {
		return "", fmt.Errorf("%q is not a language code (for example es, pt, ko)", raw)
	}
	tag := canonicalLangTag(raw)
	if tag == "en" {
		return "", fmt.Errorf("English is always drawn; it is not an extra language")
	}
	if rtlBaseTags[strings.ToLower(baseLangTag(tag))] {
		return "", fmt.Errorf("right-to-left languages (%s) aren't supported on the schedule images yet", tag)
	}
	return tag, nil
}

var placeholderRe = regexp.MustCompile(`\{[a-z]+\}`)

func placeholderSet(s string) []string {
	found := placeholderRe.FindAllString(s, -1)
	sort.Strings(found)
	out := found[:0]
	for i, p := range found {
		if i == 0 || p != found[i-1] {
			out = append(out, p)
		}
	}
	return out
}

// checkPlaceholders refuses a translation whose {x} placeholders differ from its
// English. A translated "Lv." without {level} would silently drop the level from the
// image; a stray placeholder would be drawn literally.
func checkPlaceholders(english, value string) error {
	want, got := placeholderSet(english), placeholderSet(value)
	if strings.Join(want, "") == strings.Join(got, "") {
		return nil
	}
	if len(want) == 0 {
		return fmt.Errorf("must not contain %s", strings.Join(got, " "))
	}
	return fmt.Errorf("must contain %s exactly (as in the English)", strings.Join(want, " "))
}

// querier is the read half of *sql.DB and *sql.Tx.
type stQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// resolveTranslationSource returns the current English of (kind, ref), or ok=false
// when the ref names nothing a translation can belong to.
func resolveTranslationSource(q stQuerier, kind, ref string) (string, bool, error) {
	if kind == "label" {
		en, ok := scheduleImageLabelEnglish(ref)
		return en, ok, nil
	}
	id, err := strconv.Atoi(ref)
	if err != nil || id <= 0 {
		return "", false, nil
	}
	var query string
	switch kind {
	case "event_type":
		query = `SELECT name FROM schedule_event_types WHERE id = ?`
	case "server_event":
		query = `SELECT name FROM server_events WHERE id = ?`
	case "note":
		query = `SELECT COALESCE(notes, '') FROM schedule_events WHERE id = ?`
	default:
		return "", false, nil
	}
	var src string
	err = q.QueryRow(query, id).Scan(&src)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	src = strings.TrimSpace(src)
	return src, src != "", nil
}

// ScheduleTranslation is one stored entry as the API returns it.
type ScheduleTranslation struct {
	Lang          string `json:"lang"`
	Kind          string `json:"kind"`
	Ref           string `json:"ref"`
	Value         string `json:"value"`
	Status        string `json:"status"`
	SourceText    string `json:"source_text"`
	UpdatedByName string `json:"updated_by_name"`
	UpdatedAt     string `json:"updated_at"`
}

func loadImageLanguages(q interface {
	Query(string, ...any) (*sql.Rows, error)
}) ([]string, error) {
	rows, err := q.Query(`SELECT lang FROM schedule_image_languages ORDER BY position, lang`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	langs := []string{}
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			return nil, err
		}
		langs = append(langs, l)
	}
	return langs, rows.Err()
}

func loadScheduleTranslations(lang string) ([]ScheduleTranslation, error) {
	query := `SELECT t.lang, t.kind, t.ref, t.value, t.status, t.source_text,
	                 COALESCE(u.username, ''), t.updated_at
	          FROM schedule_translations t LEFT JOIN users u ON u.id = t.updated_by`
	var args []any
	if lang != "" {
		query += ` WHERE t.lang = ?`
		args = append(args, lang)
	}
	query += ` ORDER BY t.lang, t.kind, t.ref`
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ScheduleTranslation{}
	for rows.Next() {
		var e ScheduleTranslation
		if err := rows.Scan(&e.Lang, &e.Kind, &e.Ref, &e.Value, &e.Status, &e.SourceText, &e.UpdatedByName, &e.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// translationWrite is one requested change: an empty Value deletes the entry.
type translationWrite struct {
	Lang   string `json:"lang"`
	Kind   string `json:"kind"`
	Ref    string `json:"ref"`
	Value  string `json:"value"`
	Status string `json:"status"`
}

// translationRefusal is a per-entry refusal, reported rather than failing the batch
// for an import, and as a 400 for the editor's save.
type translationRefusal struct {
	Line   int    `json:"line,omitempty"`
	Lang   string `json:"lang"`
	Kind   string `json:"kind"`
	Ref    string `json:"ref"`
	Reason string `json:"reason"`
}

// applyTranslationWritesTx validates and applies writes inside tx. Each write is
// checked against the CURRENT English (resolved through tx, so the check and the
// write see the same rows). expectEnglish, when non-nil, holds the English each row
// was prepared against (the CSV's english column): a mismatch is a refusal, because
// the translation was made for words that are no longer there.
//
// A write identical to what is stored (value, status and English) changes nothing and
// is counted in same: a re-imported sheet must not re-attribute every row it carries to
// whoever imported it.
func applyTranslationWritesTx(tx *sql.Tx, writes []translationWrite, expectEnglish []string,
	lines []int, langs map[string]bool, userID int) (applied, deleted, same int, refused []translationRefusal, err error) {
	for i, w := range writes {
		refuse := func(reason string) {
			r := translationRefusal{Lang: w.Lang, Kind: w.Kind, Ref: w.Ref, Reason: reason}
			if lines != nil {
				r.Line = lines[i]
			}
			refused = append(refused, r)
		}
		lang, lerr := imageLangTag(w.Lang)
		if lerr != nil {
			refuse(lerr.Error())
			continue
		}
		if langs != nil && !langs[lang] {
			refuse(lang + " is not one of the image languages")
			continue
		}
		w.Lang = lang
		src, ok, rerr := resolveTranslationSource(tx, w.Kind, w.Ref)
		if rerr != nil {
			return 0, 0, 0, nil, rerr
		}
		if !ok {
			refuse("nothing to translate there (unknown or empty)")
			continue
		}
		if expectEnglish != nil && expectEnglish[i] != "" && strings.TrimSpace(expectEnglish[i]) != src {
			refuse("English changed since export")
			continue
		}
		value := strings.TrimSpace(w.Value)
		if value == "" {
			res, derr := tx.Exec(`DELETE FROM schedule_translations WHERE lang = ? AND kind = ? AND ref = ?`, w.Lang, w.Kind, w.Ref)
			if derr != nil {
				return 0, 0, 0, nil, derr
			}
			if n, _ := res.RowsAffected(); n > 0 {
				deleted++
			}
			continue
		}
		if perr := checkPlaceholders(src, value); perr != nil {
			refuse(perr.Error())
			continue
		}
		status := w.Status
		if status != "draft" {
			status = "confirmed"
		}
		var oldValue, oldStatus, oldSource string
		if tx.QueryRow(`SELECT value, status, source_text FROM schedule_translations WHERE lang = ? AND kind = ? AND ref = ?`,
			w.Lang, w.Kind, w.Ref).Scan(&oldValue, &oldStatus, &oldSource) == nil &&
			oldValue == value && oldStatus == status && oldSource == src {
			same++
			continue
		}
		if _, err := tx.Exec(`
			INSERT INTO schedule_translations (lang, kind, ref, value, status, source_text, updated_by, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT (lang, kind, ref) DO UPDATE SET
				value = excluded.value, status = excluded.status, source_text = excluded.source_text,
				updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
			w.Lang, w.Kind, w.Ref, value, status, src, userID); err != nil {
			return 0, 0, 0, nil, err
		}
		applied++
	}
	return applied, deleted, same, refused, nil
}

// translationExportRow is one line of the CSV: every translatable string for a
// language, translated or not, so the sheet doubles as a to-do list. Notes are left
// out: they change weekly and are machine-translated at render time.
type translationExportRow struct {
	Kind, Ref, English, Translation, Status string
}

func translationExportRows(lang string) ([]translationExportRow, error) {
	have := map[string]ScheduleTranslation{}
	entries, err := loadScheduleTranslations(lang)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		have[e.Kind+"\x00"+e.Ref] = e
	}
	var out []translationExportRow
	add := func(kind, ref, english string) {
		r := translationExportRow{Kind: kind, Ref: ref, English: english}
		if e, ok := have[kind+"\x00"+ref]; ok {
			r.Translation, r.Status = e.Value, e.Status
		}
		out = append(out, r)
	}
	for _, l := range scheduleImageLabels {
		add("label", l.Key, l.English)
	}
	for _, q := range []struct{ kind, sql string }{
		{"event_type", `SELECT id, name FROM schedule_event_types ORDER BY name COLLATE NOCASE`},
		{"server_event", `SELECT id, name FROM server_events ORDER BY name COLLATE NOCASE, id`},
	} {
		rows, err := db.Query(q.sql)
		if err != nil {
			return nil, err
		}
		type rec struct {
			id   int
			name string
		}
		var recs []rec
		for rows.Next() {
			var r rec
			if err := rows.Scan(&r.id, &r.name); err != nil {
				rows.Close()
				return nil, err
			}
			recs = append(recs, r)
		}
		rows.Close()
		for _, r := range recs {
			add(q.kind, strconv.Itoa(r.id), strings.TrimSpace(r.name))
		}
	}
	return out, nil
}
