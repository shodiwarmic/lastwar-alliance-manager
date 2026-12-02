package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// fakeUpstream stands in for the translation backend: it records every call and
// answers "<target>:<text>".
type fakeUpstream struct {
	calls [][]string
	srcs  []string
}

func (f *fakeUpstream) install(t *testing.T) {
	t.Helper()
	prev := translateUpstream
	translateUpstream = func(_ context.Context, _ TranslationBackendMode, texts []string, source, target string) ([]TranslationResult, error) {
		f.calls = append(f.calls, append([]string(nil), texts...))
		f.srcs = append(f.srcs, source)
		out := make([]TranslationResult, len(texts))
		for i, s := range texts {
			out[i] = TranslationResult{TranslatedText: target + ":" + s, SourceLang: "en"}
		}
		return out, nil
	}
	t.Cleanup(func() { translateUpstream = prev })
}

func setTranslationMode(t *testing.T, mode string, charCap int) {
	t.Helper()
	if _, err := db.Exec(`UPDATE settings SET translation_backend_mode = ?, translation_monthly_char_cap = ? WHERE id = 1`, mode, charCap); err != nil {
		t.Fatal(err)
	}
}

// One upstream call carries only the misses, deduplicated, and the results come back
// in input order with hits and misses interleaved.
func TestTranslateBatchOneCallForTheMisses(t *testing.T) {
	setupTranslationTestDB(t)
	setTranslationMode(t, "cloud", 400000)
	f := &fakeUpstream{}
	f.install(t)
	storeTranslation(hashSourceText("All Day"), "es", "en", "Todo el día", 7)

	got, err := TranslateBatch(t.Context(), []string{"Zombie Siege", "All Day", "Zombie Siege", "Lv.{level}"}, "en", "es")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || strings.Join(f.calls[0], "|") != "Zombie Siege|Lv.{level}" {
		t.Fatalf("upstream calls = %q, want one call with the two distinct misses", f.calls)
	}
	if f.srcs[0] != "en" {
		t.Errorf("source passed upstream = %q, want en", f.srcs[0])
	}
	want := []string{"es:Zombie Siege", "Todo el día", "es:Zombie Siege", "es:Lv.{level}"}
	for i, w := range want {
		if got[i].TranslatedText != w {
			t.Errorf("result %d = %q, want %q", i, got[i].TranslatedText, w)
		}
	}
	// The misses are now cached: a second batch makes no call.
	if _, err := TranslateBatch(t.Context(), []string{"Zombie Siege", "Lv.{level}"}, "en", "es"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 {
		t.Errorf("a fully cached batch called upstream again")
	}
}

// The budget is checked on the SUM of the misses, and the batch is refused whole.
func TestTranslateBatchBudgetIsTheSumOfTheMisses(t *testing.T) {
	setupTranslationTestDB(t)
	setTranslationMode(t, "cloud", 10)
	f := &fakeUpstream{}
	f.install(t)

	// 6 + 6 = 12 runes against a cap of 10: each would fit alone, together they don't.
	_, err := TranslateBatch(t.Context(), []string{"abcdef", "ghijkl"}, "en", "es")
	if err != ErrTranslationBudget {
		t.Fatalf("err = %v, want ErrTranslationBudget", err)
	}
	if len(f.calls) != 0 {
		t.Error("a refused batch must not reach upstream")
	}
}

// Without a server backend, a batch that is all cache hits is still answered;
// anything else is refused before upstream.
func TestTranslateBatchOnDevice(t *testing.T) {
	setupTranslationTestDB(t)
	f := &fakeUpstream{}
	f.install(t)
	storeTranslation(hashSourceText("All Day"), "ko", "en", "종일", 7)

	if got, err := TranslateBatch(t.Context(), []string{"All Day"}, "en", "ko"); err != nil || got[0].TranslatedText != "종일" {
		t.Fatalf("all-hit batch = %+v, %v", got, err)
	}
	if _, err := TranslateBatch(t.Context(), []string{"All Day", "No events scheduled"}, "en", "ko"); err == nil {
		t.Fatal("expected a refusal in ondevice mode")
	}
	if len(f.calls) != 0 {
		t.Error("ondevice mode reached upstream")
	}
}

// The real upstream answers a same-language request without spending anything.
func TestUpstreamSameLanguageSpendsNothing(t *testing.T) {
	got, err := upstreamTranslate(t.Context(), TranslationCloud, []string{"All Day"}, "en", "en")
	if err != nil || !got[0].AlreadyTarget || got[0].TranslatedText != "All Day" {
		t.Fatalf("got %+v, %v — want the text back, already in the target", got, err)
	}
}

func TestCanonicalLangTag(t *testing.T) {
	for in, want := range map[string]string{
		"es": "es", "pt-BR": "pt", "PT_br": "pt", "ko": "ko",
		"zh": "zh-CN", "zh-CN": "zh-CN", "zh-Hans": "zh-CN", "zh_tw": "zh-TW", "zh-HK": "zh-TW", "zh-Hant": "zh-TW",
	} {
		if got := canonicalLangTag(in); got != want {
			t.Errorf("canonicalLangTag(%q) = %q, want %q", in, got, want)
		}
	}
}

// The handler: limits, one rate-limit token per call, and 409 without a backend.
func TestTranslateBatchHandler(t *testing.T) {
	setupMobileTestDB(t)
	f := &fakeUpstream{}
	f.install(t)
	member := sessionCookie(t, 3, "")
	post := func(body string) (int, string) {
		w := serveRouter(t, "POST", "/api/translate/batch", body, member)
		return w.Code, w.Body.String()
	}

	if code, _ := post(`{"texts":["All Day"],"target":"es","source":"en"}`); code != http.StatusConflict {
		t.Errorf("ondevice miss = %d, want 409", code)
	}
	setTranslationMode(t, "cloud", 400000)

	if code, _ := post(`{"texts":[],"target":"es"}`); code != http.StatusBadRequest {
		t.Errorf("empty batch = %d, want 400", code)
	}
	many, _ := json.Marshal(map[string]any{"texts": strings.Split(strings.Repeat("x,", 129)[:257], ","), "target": "es"})
	if code, _ := post(string(many)); code != http.StatusBadRequest {
		t.Errorf("129 texts = %d, want 400", code)
	}
	long, _ := json.Marshal(map[string]any{"texts": []string{strings.Repeat("a", 3000), strings.Repeat("b", 2001)}, "target": "es"})
	if code, _ := post(string(long)); code != http.StatusBadRequest {
		t.Errorf("5001 runes in total = %d, want 400", code)
	}

	code, body := post(`{"texts":["All Day","Zombie Siege"],"target":"zh-TW","source":"en"}`)
	if code != http.StatusOK || !strings.Contains(body, `"target":"zh-TW"`) || !strings.Contains(body, "zh-TW:Zombie Siege") {
		t.Fatalf("batch = %d %s", code, body)
	}

	// One token per CALL: after the call above, translateRateMax-1 more misses pass and
	// the next is refused.
	resetRate := func() {
		translateRate.Lock()
		translateRate.seen = map[int]*translateWindow{}
		translateRate.Unlock()
	}
	resetRate()
	t.Cleanup(resetRate)
	for i := 0; i < translateRateMax; i++ {
		b, _ := json.Marshal(map[string]any{"texts": []string{"t" + strings.Repeat("x", i), "u" + strings.Repeat("y", i)}, "target": "fr"})
		if code, body := post(string(b)); code != http.StatusOK {
			t.Fatalf("call %d = %d %s", i+1, code, body)
		}
	}
	if code, _ := post(`{"texts":["fresh"],"target":"fr"}`); code != http.StatusTooManyRequests {
		t.Errorf("call %d = %d, want 429", translateRateMax+1, code)
	}
	// An all-cached batch is answered without a token, even now.
	if code, _ := post(`{"texts":["tx"],"target":"fr"}`); code != http.StatusOK {
		t.Errorf("cached batch while rate-limited = %d, want 200", code)
	}
}
