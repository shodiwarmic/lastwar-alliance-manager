package app

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The canvas renderers (static/schedule.js) draw each label through X.t(key, English):
// the English literal is what an English picture shows and what any untranslated
// language falls back to. scheduleImageLabels is what the editor lists and what the
// server stamps as source_text. If the two disagree, an officer translates words the
// picture never draws, or the picture draws words nobody can translate.
//
// Two families are looked up with computed keys and checked against their sources:
// vs.N / vs.N.short against VS_THEMES (global.js), colour.N against
// STARRED_GROUP_NAMES (schedule.js).
func TestScheduleImageLabelsMatchRenderer(t *testing.T) {
	js, err := os.ReadFile("static/schedule.js")
	if err != nil {
		t.Fatal(err)
	}
	global, err := os.ReadFile("static/global.js")
	if err != nil {
		t.Fatal(err)
	}
	catalogue := map[string]string{}
	for _, l := range scheduleImageLabels {
		if _, dup := catalogue[l.Key]; dup {
			t.Errorf("catalogue key %q listed twice", l.Key)
		}
		catalogue[l.Key] = l.English
	}
	used := map[string]bool{}

	calls := regexp.MustCompile(`X\.t\('([a-z0-9_.]+)', '([^']*)'`).FindAllStringSubmatch(string(js), -1)
	if len(calls) == 0 {
		t.Fatal("no X.t('key', 'English') calls found in schedule.js")
	}
	for _, c := range calls {
		key, english := c[1], c[2]
		used[key] = true
		want, ok := catalogue[key]
		if !ok {
			t.Errorf("schedule.js draws label %q, which the catalogue lacks", key)
			continue
		}
		if want != english {
			t.Errorf("label %q: schedule.js falls back to %q, catalogue says %q", key, english, want)
		}
	}

	themes := regexp.MustCompile(`\{ label: '([^']+)',\s+short: '([^']+)'`).FindAllStringSubmatch(string(global), -1)
	if len(themes) != 7 {
		t.Fatalf("found %d VS_THEMES in global.js, want 7", len(themes))
	}
	for i, th := range themes {
		for key, want := range map[string]string{"vs." + strconv.Itoa(i): th[1], "vs." + strconv.Itoa(i) + ".short": th[2]} {
			used[key] = true
			if catalogue[key] != want {
				t.Errorf("label %q = %q, VS_THEMES says %q", key, catalogue[key], want)
			}
		}
	}

	names := regexp.MustCompile(`STARRED_GROUP_NAMES = \{ 1: '([^']+)', 2: '([^']+)', 3: '([^']+)' \}`).FindStringSubmatch(string(js))
	if names == nil {
		t.Fatal("STARRED_GROUP_NAMES not found in schedule.js")
	}
	for g := 1; g <= 3; g++ {
		key := "colour." + strconv.Itoa(g)
		used[key] = true
		if catalogue[key] != names[g] {
			t.Errorf("label %q = %q, STARRED_GROUP_NAMES says %q", key, catalogue[key], names[g])
		}
	}

	for key := range catalogue {
		if !used[key] {
			t.Errorf("catalogue label %q is never drawn", key)
		}
	}
	// Every placeholder in the catalogue is one the renderer fills.
	for key, en := range catalogue {
		for _, ph := range placeholderSet(en) {
			if !strings.Contains(string(js), strings.Trim(ph, "{}")+": ") && !strings.Contains(string(js), "{ "+strings.Trim(ph, "{}")+" }") &&
				!strings.Contains(string(js), ", "+strings.Trim(ph, "{}")+" }") && !strings.Contains(string(js), "{ "+strings.Trim(ph, "{}")+",") {
				t.Errorf("label %q: placeholder %s is never filled", key, ph)
			}
		}
	}
}
