// handlers_schedule_translations.go - /api/schedule/translations*: the image
// languages, the translation entries, and their CSV export and import (private-docs
// 347). Reads are view_schedule (anyone who can download an image needs them);
// writes are manage_schedule, the same gate as the event types they translate.

package app

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
)

// maxTranslationWrites bounds one save: the editor sends the rows an officer changed,
// and a full first fill is about 80 per language.
const maxTranslationWrites = 500

// maxTranslationImportRows bounds one CSV: one language's sheet is under a hundred
// rows today; this leaves room for growth and refuses a file that is something else.
const maxTranslationImportRows = 2000

// GET /api/schedule/translations — view_schedule. The languages, the label catalogue
// (key + English) and every stored entry. The renderers and the editor both start here.
func getScheduleTranslations(w http.ResponseWriter, r *http.Request) {
	langs, err := loadImageLanguages(db)
	if err != nil {
		slog.Error("schedule translations: languages", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	entries, err := loadScheduleTranslations("")
	if err != nil {
		slog.Error("schedule translations: entries", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{
		"languages": langs,
		"labels":    scheduleImageLabels,
		"entries":   entries,
	})
}

// PUT /api/schedule/translations/languages — manage_schedule. Replaces the ordered
// list. Removing a language keeps its entries, so adding it back restores them.
func putScheduleImageLanguages(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Languages []string `json:"languages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if len(p.Languages) > maxImageLanguages {
		http.Error(w, fmt.Sprintf("At most %d image languages", maxImageLanguages), http.StatusBadRequest)
		return
	}
	seen := map[string]bool{}
	langs := make([]string, 0, len(p.Languages))
	for _, raw := range p.Languages {
		tag, err := imageLangTag(raw)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if seen[tag] {
			http.Error(w, tag+" is listed twice", http.StatusBadRequest)
			return
		}
		seen[tag] = true
		langs = append(langs, tag)
	}

	old, err := loadImageLanguages(db)
	if err != nil {
		slog.Error("image languages: read", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM schedule_image_languages`); err != nil {
		slog.Error("image languages: clear", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	for i, l := range langs {
		if _, err := tx.Exec(`INSERT INTO schedule_image_languages (lang, position) VALUES (?, ?)`, l, i); err != nil {
			slog.Error("image languages: insert", "error", err)
			http.Error(w, "Database error", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if strings.Join(old, ",") != strings.Join(langs, ",") {
		u := getAuthUser(r)
		logActivity(u.ID, u.Username, "updated", "schedule_translation", "Image languages", false,
			"languages: "+orNone(strings.Join(old, ", "))+" → "+orNone(strings.Join(langs, ", ")))
	}
	writeJSON(w, map[string]any{"languages": langs})
}

// PUT /api/schedule/translations — manage_schedule. Upserts the editor's changed rows
// (an empty value deletes) in one transaction. Any refusal fails the whole save with
// 400 and the list, so the officer fixes the row rather than half a save landing.
func putScheduleTranslations(w http.ResponseWriter, r *http.Request) {
	var p struct {
		Entries []translationWrite `json:"entries"`
	}
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		http.Error(w, "Invalid request body", http.StatusBadRequest)
		return
	}
	if len(p.Entries) == 0 || len(p.Entries) > maxTranslationWrites {
		http.Error(w, fmt.Sprintf("Send between 1 and %d entries", maxTranslationWrites), http.StatusBadRequest)
		return
	}
	u := getAuthUser(r)

	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	// Saves are not limited to the configured languages: the editor only offers those,
	// and a language just removed should still be correctable.
	applied, deleted, _, refused, err := applyTranslationWritesTx(tx, p.Entries, nil, nil, nil, u.ID)
	if err != nil {
		slog.Error("schedule translations: save", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if len(refused) > 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(map[string]any{"error": "Some translations were not saved", "refused": refused})
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	logActivity(u.ID, u.Username, "updated", "schedule_translation", "Image translations", false,
		translationSummary(p.Entries, applied, deleted))
	writeJSON(w, map[string]any{"applied": applied, "deleted": deleted})
}

// translationSummary is the activity detail: which languages, how many saved and
// cleared — "ko: 12 saved".
func translationSummary(writes []translationWrite, applied, deleted int) string {
	langs := map[string]bool{}
	var order []string
	for _, w := range writes {
		l := canonicalLangTag(w.Lang)
		if !langs[l] {
			langs[l] = true
			order = append(order, l)
		}
	}
	s := strings.Join(order, ", ") + ": " + fmt.Sprint(applied) + " saved"
	if deleted > 0 {
		s += fmt.Sprintf(", %d cleared", deleted)
	}
	return s
}

// GET /api/schedule/translations/export?lang=xx — view_schedule. Every translatable
// string for the language, translated or not, as CSV with a UTF-8 BOM (so a
// spreadsheet opens Korean as Korean).
func exportScheduleTranslations(w http.ResponseWriter, r *http.Request) {
	lang, err := imageLangTag(r.URL.Query().Get("lang"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	rows, err := translationExportRows(lang)
	if err != nil {
		slog.Error("schedule translations: export", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="schedule-translations-`+lang+`.csv"`)
	w.Write([]byte("\uFEFF"))
	cw := csv.NewWriter(w)
	cw.Write([]string{"language", "kind", "ref", "english", "translation", "status"})
	for _, row := range rows {
		cw.Write([]string{lang, row.Kind, row.Ref, row.English, row.Translation, row.Status})
	}
	cw.Flush()
}

// POST /api/schedule/translations/import — manage_schedule. Multipart csv_file in the
// export's shape. A non-blank translation is saved (confirmed unless its status says
// draft); a blank one, or one identical to what is stored, is "no change" — a blank is
// never a delete. Rows that cannot be applied are
// reported, with their line, and the rest are saved.
func importScheduleTranslations(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxCSVUploadSize)
	if err := r.ParseMultipartForm(MaxCSVUploadSize); err != nil {
		http.Error(w, "Unable to parse form", http.StatusBadRequest)
		return
	}
	file, _, err := r.FormFile("csv_file")
	if err != nil {
		http.Error(w, "Missing csv_file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	reader := csv.NewReader(file)
	reader.FieldsPerRecord = -1
	records, err := reader.ReadAll()
	if err != nil {
		http.Error(w, "Invalid CSV format", http.StatusBadRequest)
		return
	}
	if len(records) < 2 {
		http.Error(w, "The file has no rows", http.StatusBadRequest)
		return
	}
	if len(records)-1 > maxTranslationImportRows {
		http.Error(w, fmt.Sprintf("At most %d rows per file", maxTranslationImportRows), http.StatusBadRequest)
		return
	}

	col := map[string]int{}
	for i, h := range records[0] {
		h = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(h, "\uFEFF")))
		col[h] = i
	}
	for _, need := range []string{"language", "kind", "ref", "translation"} {
		if _, ok := col[need]; !ok {
			http.Error(w, "Cannot import: missing column "+need+" (export a sheet to see the shape)", http.StatusBadRequest)
			return
		}
	}
	cell := func(rec []string, name string) string {
		i, ok := col[name]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}

	var writes []translationWrite
	var english []string
	var lines []int
	unchanged := 0
	for i, rec := range records[1:] {
		value := cell(rec, "translation")
		if value == "" {
			unchanged++
			continue
		}
		status := strings.ToLower(cell(rec, "status"))
		writes = append(writes, translationWrite{
			Lang: cell(rec, "language"), Kind: strings.ToLower(cell(rec, "kind")), Ref: cell(rec, "ref"),
			Value: value, Status: status,
		})
		english = append(english, cell(rec, "english"))
		lines = append(lines, i+2)
	}

	langs, err := loadImageLanguages(db)
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	configured := map[string]bool{}
	for _, l := range langs {
		configured[l] = true
	}

	u := getAuthUser(r)
	tx, err := db.Begin()
	if err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	// Notes are not importable: they belong to one week's events.
	for i := range writes {
		if writes[i].Kind == "note" {
			writes[i].Kind = "note-not-importable"
		}
	}
	applied, _, same, refused, err := applyTranslationWritesTx(tx, writes, english, lines, configured, u.ID)
	if err != nil {
		slog.Error("schedule translations: import", "error", err)
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	if applied > 0 {
		logActivity(u.ID, u.Username, "imported", "schedule_translation", "Image translations", false,
			fmt.Sprintf("imported %d, skipped %d", applied, len(refused)))
	}
	if refused == nil {
		refused = []translationRefusal{}
	}
	writeJSON(w, map[string]any{"applied": applied, "unchanged": unchanged + same, "skipped": refused})
}

// deleteTranslationsFor removes a deleted type's or server event's entries. Called by
// the two delete handlers; other delete paths (season purges) leave unreachable rows,
// which is harmless because ids are never reused.
func deleteTranslationsFor(kind string, id int) {
	if _, err := db.Exec(`DELETE FROM schedule_translations WHERE kind = ? AND ref = ?`, kind, fmt.Sprint(id)); err != nil {
		slog.Error("delete translations", "kind", kind, "id", id, "error", err)
	}
}
