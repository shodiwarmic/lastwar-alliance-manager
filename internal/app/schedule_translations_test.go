package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Migration 092 seeds the game's own names for the five system types it names, in
// fifteen languages, and only where the type still has the English it was sourced from.
func TestScheduleTranslationSeed(t *testing.T) {
	setupTranslationTestDB(t)
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations WHERE kind = 'event_type' AND status = 'confirmed'`).Scan(&n)
	if n != 75 {
		t.Fatalf("seeded %d event-type rows, want 75 (5 types x 15 languages)", n)
	}
	// Every label in every language: the VS titles from the game, the rest ours.
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations WHERE kind = 'label'`).Scan(&n)
	if want := len(scheduleImageLabels) * 15; n != want {
		t.Errorf("seeded %d label rows, want %d (%d labels x 15 languages)", n, want, len(scheduleImageLabels))
	}
	// A fresh install's five default server events all carry the game's names.
	var seRows, seEvents int
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations WHERE kind = 'server_event'`).Scan(&seRows)
	db.QueryRow(`SELECT COUNT(*) FROM server_events`).Scan(&seEvents)
	if seRows != seEvents*15 {
		t.Errorf("seeded %d server-event rows for %d server events, want 15 each", seRows, seEvents)
	}
	// Every seeded row names the English it translates, and keeps its placeholders.
	rows, err := db.Query(`SELECT lang, kind, ref, value, source_text FROM schedule_translations`)
	if err != nil {
		t.Fatal(err)
	}
	type rec struct{ lang, kind, ref, value, src string }
	var recs []rec
	for rows.Next() {
		var r rec
		rows.Scan(&r.lang, &r.kind, &r.ref, &r.value, &r.src)
		recs = append(recs, r)
	}
	rows.Close()
	for _, r := range recs {
		src, ok, err := resolveTranslationSource(db, r.kind, r.ref)
		if err != nil || !ok || src != r.src {
			t.Errorf("%s %s %s: records English %q, current %q", r.lang, r.kind, r.ref, r.src, src)
		}
		if err := checkPlaceholders(r.src, r.value); err != nil {
			t.Errorf("%s %s %s = %q: %v", r.lang, r.kind, r.ref, r.value, err)
		}
		if _, err := imageLangTag(r.lang); err != nil {
			t.Errorf("seeded language %q: %v", r.lang, err)
		}
	}
	var ko string
	db.QueryRow(`SELECT value FROM schedule_translations WHERE lang = 'ko' AND kind = 'event_type' AND ref = ?`,
		strconv.Itoa(typeIDByShort(t, "MG"))).Scan(&ko)
	if ko != "원수 경호대" {
		t.Errorf("MG in ko = %q", ko)
	}

	// Re-run the seed on an install that renamed MG and lost its rows: MG is skipped,
	// the rest are already there, nothing is duplicated.
	src, err := os.ReadFile("migrations/092_schedule_translations.sql")
	if err != nil {
		t.Fatal(err)
	}
	seed := regexp.MustCompile(`(?s)WITH seed.*?DO NOTHING;`).FindString(string(src))
	if seed == "" {
		t.Fatal("seed statement not found in migration 092")
	}
	db.Exec(`DELETE FROM schedule_translations`)
	db.Exec(`UPDATE schedule_event_types SET name = 'Marshal Guard (ours)' WHERE short_name = 'MG'`)
	// (The regexp takes the first seed statement: the event types.)
	for i := 0; i < 2; i++ {
		if _, err := db.Exec(seed); err != nil {
			t.Fatal(err)
		}
	}
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations`).Scan(&n)
	if n != 60 {
		t.Errorf("after a rename and two runs: %d rows, want 60 (MG skipped, no duplicates)", n)
	}
}

func TestImageLangTag(t *testing.T) {
	for in, want := range map[string]string{"es": "es", "pt-BR": "pt", "zh-Hant": "zh-TW", "KO": "ko"} {
		if got, err := imageLangTag(in); err != nil || got != want {
			t.Errorf("imageLangTag(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"en", "en-GB", "ar", "he", "fa-IR", "", "x", "spanish!"} {
		if _, err := imageLangTag(bad); err == nil {
			t.Errorf("imageLangTag(%q) accepted", bad)
		}
	}
}

func TestCheckPlaceholders(t *testing.T) {
	if err := checkPlaceholders("Lv.{level}", "Nv.{level}"); err != nil {
		t.Error(err)
	}
	if err := checkPlaceholders("Lv.{level}", "Nivel"); err == nil {
		t.Error("a dropped {level} was accepted")
	}
	if err := checkPlaceholders("All Day", "Todo {day}"); err == nil {
		t.Error("a stray placeholder was accepted")
	}
	if err := checkPlaceholders("{group} shiny: {servers}", "{servers} — {group}"); err != nil {
		t.Errorf("reordered placeholders refused: %v", err)
	}
}

func putJSON(t *testing.T, c *http.Cookie, path string, body any) (int, string) {
	t.Helper()
	b, _ := json.Marshal(body)
	w := serveRouter(t, "PUT", path, string(b), c)
	return w.Code, w.Body.String()
}

func TestScheduleTranslationsAPI(t *testing.T) {
	setupMobileTestDB(t)
	officer := sessionCookie(t, 2, "") // R4: manage_schedule
	member := sessionCookie(t, 3, "")  // R3: view only
	// Start from the event-type seed only, so the label and server-event rows below are
	// the test's own.
	db.Exec(`DELETE FROM schedule_translations WHERE kind IN ('label', 'server_event')`)
	zs := strconv.Itoa(typeIDByShort(t, "ZS"))

	// Languages: managers only; refused codes say why.
	if code, _ := putJSON(t, member, "/api/schedule/translations/languages", map[string]any{"languages": []string{"es"}}); code != http.StatusForbidden {
		t.Errorf("R3 languages = %d, want 403", code)
	}
	if code, body := putJSON(t, officer, "/api/schedule/translations/languages", map[string]any{"languages": []string{"es", "ar"}}); code != http.StatusBadRequest || !strings.Contains(body, "right-to-left") {
		t.Errorf("ar = %d %s", code, body)
	}
	if code, _ := putJSON(t, officer, "/api/schedule/translations/languages", map[string]any{"languages": []string{"es", "pt-BR"}}); code != http.StatusOK {
		t.Fatalf("es, pt-BR = %d", code)
	}
	if code, body := putJSON(t, officer, "/api/schedule/translations/languages", map[string]any{"languages": []string{"es", "pt", "pt-BR"}}); code != http.StatusBadRequest || !strings.Contains(body, "twice") {
		t.Errorf("duplicate = %d %s", code, body)
	}
	nine := []string{"es", "pt", "ko", "de", "fr", "it", "pl", "ru", "tr"}
	if code, _ := putJSON(t, officer, "/api/schedule/translations/languages", map[string]any{"languages": nine}); code != http.StatusBadRequest {
		t.Errorf("nine languages = %d, want 400", code)
	}

	// Saves: the server writes source_text; refusals fail the whole save.
	if code, _ := putJSON(t, member, "/api/schedule/translations", map[string]any{"entries": []map[string]string{{"lang": "es", "kind": "label", "ref": "all_day", "value": "Todo el día"}}}); code != http.StatusForbidden {
		t.Errorf("R3 save = %d, want 403", code)
	}
	code, body := putJSON(t, officer, "/api/schedule/translations", map[string]any{"entries": []map[string]string{
		{"lang": "es", "kind": "label", "ref": "all_day", "value": "Todo el día"},
		{"lang": "es", "kind": "label", "ref": "level", "value": "Nivel"},
		{"lang": "es", "kind": "label", "ref": "nope", "value": "x"},
	}})
	if code != http.StatusBadRequest || !strings.Contains(body, "{level}") || !strings.Contains(body, "unknown") {
		t.Fatalf("mixed save = %d %s", code, body)
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations WHERE kind = 'label'`).Scan(&n)
	if n != 0 {
		t.Errorf("a refused save left %d rows", n)
	}
	code, _ = putJSON(t, officer, "/api/schedule/translations", map[string]any{"entries": []map[string]string{
		{"lang": "es", "kind": "label", "ref": "all_day", "value": "Todo el día", "status": "draft"},
		{"lang": "es", "kind": "label", "ref": "level", "value": "Nv.{level}"},
		{"lang": "es", "kind": "event_type", "ref": zs, "value": ""}, // clears the seeded name
	}})
	if code != http.StatusOK {
		t.Fatalf("good save = %d", code)
	}
	var src, status string
	db.QueryRow(`SELECT source_text, status FROM schedule_translations WHERE lang='es' AND ref='level'`).Scan(&src, &status)
	if src != "Lv.{level}" || status != "confirmed" {
		t.Errorf("level row: source %q status %q", src, status)
	}
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations WHERE lang='es' AND kind='event_type' AND ref=?`, zs).Scan(&n)
	if n != 0 {
		t.Error("an empty value did not delete")
	}

	// Reads are view_schedule.
	w := serveRouter(t, "GET", "/api/schedule/translations", "", member)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"languages":["es","pt"]`) || !strings.Contains(w.Body.String(), `"all_day"`) {
		t.Fatalf("GET = %d %s", w.Code, w.Body.String()[:200])
	}

	// Export lists every string, translated or not.
	w = serveRouter(t, "GET", "/api/schedule/translations/export?lang=es", "", member)
	csvText := strings.TrimPrefix(w.Body.String(), "\uFEFF")
	if w.Code != http.StatusOK || !strings.HasPrefix(csvText, "language,kind,ref,english,translation,status") {
		t.Fatalf("export = %d %q", w.Code, csvText[:60])
	}
	if !strings.Contains(csvText, "es,label,all_day,All Day,Todo el día,draft") || !strings.Contains(csvText, "es,label,no_events,No events scheduled,,") {
		t.Errorf("export missing rows:\n%s", csvText[:400])
	}
	if !strings.Contains(csvText, "es,event_type,"+zs+",Zombie Siege,,") {
		t.Error("export does not list the untranslated event type")
	}

	// Deleting a type removes its translations.
	if _, err := db.Exec(`INSERT INTO schedule_event_types (name, short_name, icon, is_system) VALUES ('Custom Thing', 'CT', '', 0)`); err != nil {
		t.Fatal(err)
	}
	ct := strconv.Itoa(typeIDByShort(t, "CT"))
	putJSON(t, officer, "/api/schedule/translations", map[string]any{"entries": []map[string]string{{"lang": "es", "kind": "event_type", "ref": ct, "value": "Cosa"}}})
	if w := serveRouter(t, "DELETE", "/api/schedule/event-types/"+ct, "", officer); w.Code != http.StatusNoContent {
		t.Fatalf("delete type = %d %s", w.Code, w.Body.String())
	}
	db.QueryRow(`SELECT COUNT(*) FROM schedule_translations WHERE kind='event_type' AND ref=?`, ct).Scan(&n)
	if n != 0 {
		t.Error("deleting a type left its translations")
	}
}

func importTranslationsCSV(t *testing.T, c *http.Cookie, csvText string) (int, map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("csv_file", "t.csv")
	fw.Write([]byte(csvText))
	mw.Close()
	req := httptest.NewRequest("POST", "/api/schedule/translations/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(c)
	w := httptest.NewRecorder()
	buildRouter().ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestScheduleTranslationsImport(t *testing.T) {
	setupMobileTestDB(t)
	officer := sessionCookie(t, 2, "")
	putJSON(t, officer, "/api/schedule/translations/languages", map[string]any{"languages": []string{"ko"}})
	// Start from the event-type seed only, so the label and server-event rows below are
	// the test's own.
	db.Exec(`DELETE FROM schedule_translations WHERE kind IN ('label', 'server_event')`)

	code, out := importTranslationsCSV(t, officer, "\uFEFFlanguage,kind,ref,english,translation,status\n"+
		"ko,label,all_day,All Day,종일,\n"+ // applied, confirmed
		"ko,label,no_events,No events scheduled,일정 없음,draft\n"+ // applied as draft
		"ko,label,group,{colour} Group,그룹,\n"+ // missing placeholder
		"ko,label,season_day,S{season} - D{day},시즌,\n"+ // English changed
		"ko,label,tf_full,Task Force {tf},,\n"+ // blank: no change
		"es,label,all_day,All Day,Todo el día,\n"+ // not an image language
		"ko,label,bogus,,x,\n") // unknown
	if code != http.StatusOK {
		t.Fatalf("import = %d %v", code, out)
	}
	if out["applied"].(float64) != 2 || out["unchanged"].(float64) != 1 {
		t.Errorf("applied/unchanged = %v/%v, want 2/1", out["applied"], out["unchanged"])
	}
	skipped := out["skipped"].([]any)
	reasons := map[float64]string{}
	for _, s := range skipped {
		m := s.(map[string]any)
		reasons[m["line"].(float64)] = m["reason"].(string)
	}
	for line, want := range map[float64]string{4: "{colour}", 5: "English changed", 7: "not one of the image languages", 8: "unknown"} {
		if !strings.Contains(reasons[line], want) {
			t.Errorf("line %v reason = %q, want it to mention %q", line, reasons[line], want)
		}
	}
	var status string
	db.QueryRow(`SELECT status FROM schedule_translations WHERE lang='ko' AND ref='no_events'`).Scan(&status)
	if status != "draft" {
		t.Errorf("no_events status = %q, want draft", status)
	}
	// Re-importing the same rows changes nothing and re-attributes nothing.
	db.Exec(`UPDATE schedule_translations SET updated_by = NULL WHERE lang = 'ko' AND ref = 'all_day'`)
	code, out = importTranslationsCSV(t, officer, "language,kind,ref,english,translation,status\nko,label,all_day,All Day,종일,confirmed\n")
	if code != http.StatusOK || out["applied"].(float64) != 0 || out["unchanged"].(float64) != 1 {
		t.Errorf("identical re-import = %d %v, want 0 applied, 1 unchanged", code, out)
	}
	var by sql.NullInt64
	db.QueryRow(`SELECT updated_by FROM schedule_translations WHERE lang = 'ko' AND ref = 'all_day'`).Scan(&by)
	if by.Valid {
		t.Error("an identical re-import re-attributed the row")
	}
	if code, _ := importTranslationsCSV(t, officer, "language,kind\nko,label\n"); code != http.StatusBadRequest {
		t.Errorf("missing columns = %d, want 400", code)
	}
}
