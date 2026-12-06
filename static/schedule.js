// schedule.js — Alliance Schedule (calendar-based revamp)

'use strict';

// VS_THEMES + getVSTheme moved to static/global.js (single source of truth, shared with
// the VS Duel League page). global.js loads before this script, so both are in scope here.

// ── State ─────────────────────────────────────────────────────────────────────
const cfg = document.getElementById('page-config') ? document.getElementById('page-config').dataset : {};
const CAN_MANAGE = cfg.canManage === 'true';
// Participation (#13): recording is its own permission, independent of managing the
// schedule, so a recorder who cannot edit events still gets the Record link.
const CAN_RECORD = cfg.canRecord === 'true';
const CAN_VIEW_PARTICIPATION = cfg.canViewParticipation === 'true';

let currentWeekStart = '';   // "YYYY-MM-DD" of the Monday being shown

let eventTypes   = [];
let serverEvents = [];
let weekEvents   = [];

// What the week's text, image and day card may carry: they are posted to members, so like the
// announcement they leave out cancelled rows and rows taken off the main schedule (both shown
// to managers on the grid only) and leadership-only plans, whoever generates them.
function shareableEvents() {
    return weekEvents.filter(e => e.status !== 'cancelled' && !e.leadership_only && e.show_on_main !== false);
}
let settings     = {};

// Tracks the last canvas draw call so themechange can redraw it.
let lastDraw = null;

function getCanvasPalette() {
    const cs = getComputedStyle(document.documentElement);
    const t = n => cs.getPropertyValue(n).trim();
    return {
        pageBg1:    t('--color-bg'),
        pageBg2:    t('--color-surface'),
        cardBg:     t('--color-card'),
        cardBorder: t('--color-border'),
        hdrBg1:     t('--color-accent'),
        hdrBg2:     t('--color-accent'),
        hdrText:    '#ffffff',        // white text on accent header — intentional
        dateText:   '#ffffff',
        seasonText: 'rgba(255,255,255,0.75)', // overlay on accent header — intentional
        vsText:     'rgba(255,255,255,0.65)',
        evtName:    t('--color-text'),
        evtTime:    t('--color-text-muted'),
        notesText:  t('--color-text-muted'),
        divider:    t('--color-border'),
        bannerBg:   t('--color-accent-bg'),
        bannerText: t('--color-text'),
        stormBg:    t('--color-warning-bg'),
        stormText:  t('--color-warning'),
        stormBorder: t('--color-warning'),
        grp1:       t('--color-info'),
        grp2:       t('--color-success'),
        grp3:       t('--color-warning'),
        grp1Bg:     t('--color-info-bg'),
        grp2Bg:     t('--color-success-bg'),
        grp3Bg:     t('--color-warning-bg'),
    };
}

// The day tag sits on the accent header, which is the SAME purple in light and
// dark — so its colours are fixed rather than themed, for the same reason the
// header's text is hardcoded white above. A white pill reads against that purple
// in both themes, and these saturated tones read against the white pill.
const STARRED_PILL_INK = { 1: '#1d4ed8', 2: '#15803d', 3: '#b45309' };

// ── Date helpers ──────────────────────────────────────────────────────────────

function todayGameDate() {
    // Shared game-time (UTC-2) date helper from global.js.
    return gameDateStr();
}

function currentGameMonday() {
    const today = todayGameDate();
    return weekMonday(today);
}

function weekMonday(dateStr) {
    const d = new Date(dateStr + 'T12:00:00Z');
    const dow = (d.getUTCDay() + 6) % 7; // Mon=0…Sun=6
    d.setUTCDate(d.getUTCDate() - dow);
    return d.toISOString().slice(0, 10);
}

function addDays(dateStr, n) {
    const d = new Date(dateStr + 'T12:00:00Z');
    d.setUTCDate(d.getUTCDate() + n);
    return d.toISOString().slice(0, 10);
}

function weekDates(mon) {
    return Array.from({ length: 7 }, (_, i) => addDays(mon, i));
}

function formatDateShort(dateStr) {
    const d = new Date(dateStr + 'T12:00:00Z');
    const days = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'];
    const months = ['Jan','Feb','Mar','Apr','May','Jun','Jul','Aug','Sep','Oct','Nov','Dec'];
    return days[d.getUTCDay()] + ' ' + months[d.getUTCMonth()] + ' ' + d.getUTCDate();
}

// Desert Storm is fought on game-day Fridays only. On any other date Save is
// disabled and the reason sits under the date field, in the same words the server
// would reject it with (desertStormDayError, global.js). A legacy battle being edited
// keeps its own date without complaint — the server leaves an unchanged date alone.
function checkEventDayRule() {
    const input = document.getElementById('event-date-input');
    const saveBtn = document.querySelector('#event-form button[type="submit"]');
    const et = eventTypes.find(e => e.id === parseInt(document.getElementById('event-type-select').value, 10));
    const editing = document.getElementById('event-modal-id').value;
    const unchangedLegacy = editing && input.value === input.dataset.originalDate;
    const msg = et && et.short_name === 'DS' && !unchangedLegacy ? desertStormDayError(input.value) : '';
    if (msg) setFieldError(input, msg);
    else clearFieldError(input);
    if (saveBtn) saveBtn.disabled = !!msg;
    return !msg;
}

function formatDateRange(mon) {
    const sun = addDays(mon, 6);
    const d0 = new Date(mon  + 'T12:00:00Z');
    const d1 = new Date(sun  + 'T12:00:00Z');
    const months = ['Jan','Feb','Mar','Apr','May','Jun','Jul','Aug','Sep','Oct','Nov','Dec'];
    const m0 = months[d0.getUTCMonth()];
    const m1 = months[d1.getUTCMonth()];
    const prefix = m0 === m1 ? m0 + ' ' + d0.getUTCDate() : m0 + ' ' + d0.getUTCDate();
    return prefix + '–' + (m0 !== m1 ? m1 + ' ' : '') + d1.getUTCDate() + ', ' + d1.getUTCFullYear();
}

// Format "HH:MM" → "H:MM" (no leading zero on hour)
function formatTime(hhmm) {
    if (!hhmm) return '';
    return hhmm; // already stored as HH:MM 24-hour
}

function dayOfSeason(dateStr) {
    if (!settings.season_start_date) return null;
    const start = new Date(settings.season_start_date + 'T12:00:00Z');
    const d     = new Date(dateStr + 'T12:00:00Z');
    const days  = Math.floor((d - start) / 86400000) + 1;
    return days >= 1 ? days : null;
}

// ── Status message helper ─────────────────────────────────────────────────────

function showStatus(el, msg, isError, durationMs) {
    el.textContent = msg;
    el.style.color = isError ? 'var(--color-danger)' : 'var(--color-success)';
    if (durationMs !== 0) {
        setTimeout(() => { el.textContent = ''; }, durationMs ?? 3000);
    }
}

// ── Server event recurrence ───────────────────────────────────────────────────

function getServerEventOccurrencesInWeek(evt, dates) {
    // Returns a Set of dateStr values in dates[] where this event is active
    const active = new Set();
    if (!evt.active) return active;

    const duration = evt.duration_days || 1;

    function covers(startStr) {
        for (let i = 0; i < duration; i++) {
            const d = addDays(startStr, i);
            if (dates.includes(d)) active.add(d);
        }
    }

    if (evt.repeat_type === 'none') {
        if (evt.anchor_date) covers(evt.anchor_date);
        return active;
    }

    if (!evt.anchor_date) return active;
    const anchor = new Date(evt.anchor_date + 'T12:00:00Z');
    const weekStart = new Date(dates[0] + 'T12:00:00Z');
    const weekEnd   = new Date(dates[6] + 'T12:00:00Z');

    if (evt.repeat_type === 'every_n_days') {
        const n = evt.repeat_interval || 14;
        // Find first occurrence on or before weekEnd
        const diffMs = weekStart - anchor;
        const diffDays = Math.floor(diffMs / 86400000);
        let step = Math.floor(diffDays / n);
        if (step < 0) step = 0;
        // Walk from step-1 to cover events that start before the week but cover into it
        for (let s = Math.max(0, step - 1); ; s++) {
            const occDate = addDays(evt.anchor_date, s * n);
            const occ = new Date(occDate + 'T12:00:00Z');
            if (occ > weekEnd) break;
            covers(occDate);
        }
        return active;
    }

    // weekly or biweekly
    const step = evt.repeat_type === 'biweekly' ? 14 : 7;
    const targetDow = evt.repeat_weekday ?? 0; // 0=Mon…6=Sun
    // Find first occurrence from anchor matching repeat_weekday
    const anchorDow = (anchor.getUTCDay() + 6) % 7;
    let daysToFirst = (targetDow - anchorDow + 7) % 7;
    const firstStr = addDays(evt.anchor_date, daysToFirst);
    const firstD   = new Date(firstStr + 'T12:00:00Z');

    const diffFromFirst = weekStart - firstD;
    const diffDays2 = Math.floor(diffFromFirst / 86400000);
    let s = Math.floor(diffDays2 / step);
    if (s < 0) s = 0;
    for (let ss = Math.max(0, s - 1); ; ss++) {
        const occDate = addDays(firstStr, ss * step);
        const occ = new Date(occDate + 'T12:00:00Z');
        if (occ > weekEnd) break;
        covers(occDate);
    }
    return active;
}

// ── Week loading ──────────────────────────────────────────────────────────────

async function loadWeek() {
    const dates = weekDates(currentWeekStart);
    const from  = dates[0];
    const to    = dates[6];

    // Update navigator labels
    document.getElementById('week-range-label').textContent = formatDateRange(currentWeekStart);

    // The one day picker, shared by Day Card and Announce (private-docs 129). Rebuilt for
    // the week on screen, it keeps the day that was selected if it is still shown, else
    // TODAY if today is shown, else Monday. Kept-first because this also runs after every
    // event save in the same week, which must not snap a chosen day back; today-second
    // because Announce needs today far more often than Monday, and an announcement for the
    // wrong day still reads as a valid one.
    const picker = document.getElementById('day-picker');
    const previous = picker.value;
    picker.replaceChildren();
    dates.forEach(d => {
        const opt = document.createElement('option');
        opt.value = d;
        opt.textContent = formatDateShort(d);
        picker.appendChild(opt);
    });
    const today = todayGameDate();
    picker.value = dates.includes(previous) ? previous : (dates.includes(today) ? today : dates[0]);

    try {
        // A manager also gets the rows taken off the main schedule, badged, so one can be
        // reopened and put back (private-docs 331); the server ignores hidden=1 for anyone else.
        const res = await fetch('/api/schedule/events?from=' + from + '&to=' + to + (CAN_MANAGE ? '&hidden=1' : ''));
        if (!res.ok) throw new Error('fetch failed');
        weekEvents = await res.json();
    } catch (err) {
        console.error('loadWeek:', err);
        weekEvents = [];
    }

    await loadStarred(from, to);

    renderWeek(dates);
}

// ── Picture translations (private-docs 347) ──────────────────────────────────
//
// The GET /api/schedule/translations payload: the alliance's extra picture languages,
// the label catalogue, and every stored entry. Read by the canvas renderers and by the
// Translations tab (schedule-translations.js). A failed load leaves pictures in English.

let imgTrans = { languages: [], labels: [], entries: [] };
let imgTransIndex = {};   // "lang\0kind\0ref" -> entry

async function loadImageTranslations() {
    try {
        const res = await fetch('/api/schedule/translations');
        if (!res.ok) throw new Error('fetch failed');
        imgTrans = await res.json();
    } catch (err) {
        console.error('loadImageTranslations:', err);
        imgTrans = { languages: [], labels: [], entries: [] };
    }
    imgTransIndex = {};
    (imgTrans.entries || []).forEach(e => { imgTransIndex[e.lang + '\0' + e.kind + '\0' + e.ref] = e; });
    // The type and server-event lists flag what the pictures would draw in English.
    if (eventTypes.length) renderEventTypes();
    if (serverEvents.length) renderServerEvents();
}

// The picture languages a name has no usable translation in: none stored, or one
// made for English the name no longer has.
function missingPictureLangs(kind, ref, english) {
    return (imgTrans.languages || []).filter(lang => {
        const e = imgTransIndex[lang + '\0' + kind + '\0' + ref];
        return !e || !e.value || e.source_text !== (english || '').trim();
    });
}

// Managers only: a small translation icon after a name the pictures would draw in
// English in some language. The tooltip says which; a click opens the Translations tab.
function pictureTranslationFlag(kind, ref, english) {
    if (!CAN_MANAGE) return null;
    const missing = missingPictureLangs(kind, ref, english);
    if (!missing.length) return null;
    const names = missing.map(code => {
        try { return new Intl.DisplayNames(['en'], { type: 'language' }).of(code) || code; } catch { return code; }
    });
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'tr-flag';
    btn.title = 'No picture translation in ' + names.join(', ') + ' — open Translations';
    btn.setAttribute('aria-label', btn.title);
    btn.appendChild(svgIcon('language', 14));
    btn.addEventListener('click', () => document.querySelector('.tab-btn[data-tab="translations"]')?.click());
    return btn;
}

// An image context: every string the two canvas renderers draw goes through one.
// For English it hands back exactly the English, so the English pictures are the
// pictures they always were. For another language it looks each string up in the
// store and falls back to the English — never a blank — recording what it fell back
// on in `missing`, which the preview lists under the picture.
//
// Short codes (MG, ZS, a server event's short name) are never drawn on a picture, in
// any language: a name that does not fit widens its column, then shrinks
// (setFittedFont; owner, 2026-12-02).
//
// The label keys and their English are catalogued in scheduleImageLabels
// (schedule_translations.go). Each X.t(key, English) call below must carry the
// catalogue's English exactly; TestScheduleImageLabelsMatchRenderer reads this file.
function imageContext(lang, notes) {
    const en = !lang || lang === 'en';
    const missing = new Set();
    const look = (kind, ref, english) => {
        if (en || !english) return english;
        const e = imgTransIndex[lang + '\0' + kind + '\0' + ref];
        if (e && e.value) return e.value;
        missing.add(english);
        return english;
    };

    let dateFmt = null;
    if (!en) {
        try {
            dateFmt = new Intl.DateTimeFormat(lang, { timeZone: 'UTC', weekday: 'short', month: 'short', day: 'numeric' });
        } catch { dateFmt = null; }
    }
    const X = {
        lang: en ? 'en' : lang,
        missing,
        t(key, english, vars) {
            let out = look('label', key, english);
            if (vars) Object.keys(vars).forEach(k => { out = out.split('{' + k + '}').join(String(vars[k])); });
            return out;
        },
        typeName: evt => look('event_type', String(evt.event_type_id), evt.type_name),
        seName: se => look('server_event', String(se.id), se.name),
        // English keeps the hand-built "Mon Nov 30"; Intl's English adds a comma.
        date: d => (dateFmt ? dateFmt.format(new Date(d + 'T12:00:00Z')) : formatDateShort(d)),
        vs(d) {
            const th = getVSTheme(d);
            const i = VS_THEMES.indexOf(th);
            return { icon: th.icon, label: look('label', 'vs.' + i, th.label) };
        },
        group: g => X.t('group', '{colour} Group', { colour: look('label', 'colour.' + g, STARRED_GROUP_NAMES[g] || String(g)) }),
        serverList(g) {
            const list = starredServersIn(g);
            return list.length ? list.join(', ') : X.t('starred_none', 'no servers known yet');
        },
        level: lvl => X.t('level', 'Lv.{level}', { level: lvl }),
        allDay: () => X.t('all_day', 'All Day'),
        // Times carry no suffix on a picture: one footnote says they are server time.
        serverTimeNote: () => X.t('server_time_note', 'All dates and times are in server time'),
        seasonDay: (season, day) => X.t('season_day', 'S{season} · D{day}', { season, day }),
        dsReg: () => X.t('ds_reg', '⚡ DS registration closes Thu 00:00'),
        noEvents: () => X.t('no_events', 'No events scheduled'),
        shiny: (group, servers) => X.t('starred_shiny', '{group} shiny: {servers}', { group, servers }),
        tf: tf => X.t('tf_full', 'Task Force {tf}', { tf }),
        // Notes: an officer's override when it was written for these exact notes, else
        // the machine translation prepared before drawing, else the English.
        note(evt) {
            if (en || !evt.notes) return evt.notes;
            const text = notes && notes[evt.id];
            if (text) return text;
            missing.add('notes: ' + evt.notes.slice(0, 30));
            return evt.notes;
        },
    };
    return X;
}

const IMG_EN = imageContext('en');

// Machine translations of notes, per "lang\0text", kept for the page's life so a
// redraw or a theme change asks nothing twice.
const noteTranslationCache = new Map();

// Builds the context for `lang` before drawing: notes need a round trip, drawing must
// not. Notes go to /api/translate/batch WITHOUT a source (they are member prose); a
// refusal (no server backend, budget, rate limit) leaves them in English.
async function prepareImageContext(lang, evts) {
    if (!lang || lang === 'en') return IMG_EN;
    const notes = {};
    const want = [];
    evts.forEach(evt => {
        const text = (evt.notes || '').trim();
        if (!text) return;
        const o = imgTransIndex[lang + '\0note\0' + evt.id];
        if (o && o.value && o.source_text === text) { notes[evt.id] = o.value; return; }
        const hit = noteTranslationCache.get(lang + '\0' + text);
        if (hit) { notes[evt.id] = hit; return; }
        want.push({ id: evt.id, text });
    });
    const texts = [...new Set(want.map(w => w.text))].slice(0, 128);
    if (texts.length) {
        try {
            const res = await fetch('/api/translate/batch', {
                method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ texts, target: lang }),
            });
            if (res.ok) {
                const data = await res.json();
                texts.forEach((t, i) => {
                    const r = data.results[i];
                    const value = r && (r.already_target ? t : r.translated_text);
                    if (value) noteTranslationCache.set(lang + '\0' + t, value);
                });
            }
        } catch (err) {
            console.error('prepareImageContext:', err);
        }
        want.forEach(w => {
            const hit = noteTranslationCache.get(lang + '\0' + w.text);
            if (hit) notes[w.id] = hit;
        });
    }
    return imageContext(lang, notes);
}

// ── Starred missions ──────────────────────────────────────────────────────────
//
// `days` is a date → group map computed by the SERVER. The three-day residue is
// deliberately not reimplemented here: one rule, one implementation, and a
// browser copy would be free to drift out of step with the group lists it labels.

let starred = { configured: false, groups: {}, days: {}, unknown: [] };

async function loadStarred(from, to) {
    try {
        const res = await fetch('/api/schedule/starred?from=' + from + '&to=' + to);
        if (!res.ok) throw new Error();
        starred = await res.json();
    } catch (err) {
        console.error('loadStarred:', err);
        starred = { configured: false, groups: {}, days: {}, unknown: [] };
    }
}

// The group starred on a date, or 0 when the sector is not configured.
function starredGroupOn(dateStr) {
    if (!starred.configured) return 0;
    return starred.days?.[dateStr] || 0;
}

function starredServersIn(group) {
    return (starred.groups?.[String(group)] || []);
}

// The group's display label — a colour name, never a number and never a letter.
//
// A number sits beside four-digit server numbers and gets read as one more of
// them. A/B/C is worse than a number rather than better: the lettered calendar
// officers circulate is COMMUNITY-MADE, not an in-game artefact, and its letters
// rotate month to month. So ours would agree with whichever copy someone is
// holding one month and contradict it the next, while looking authoritative
// either way — the false correspondence starred.go refuses to store a mapping
// for. A colour implies no correspondence with those letters at all, and is
// stable like the residue it names.
const STARRED_GROUP_NAMES = { 1: 'Blue', 2: 'Green', 3: 'Amber' };

// Shiny missions carry their OWN icon. The star is already the VS theme icon for
// the Alliance Star day (global.js), so a day that was both showed two stars
// meaning different things.
const STARRED_ICON = '\u2728';

function starredGroupLabel(group) {
    return (STARRED_GROUP_NAMES[group] || group) + ' Group';
}

// "1705, 1706, 1709" — or an explicit note when the group is empty, because a
// blank line reads as "no starred mission today", which is never true.
function starredServerList(group) {
    const list = starredServersIn(group);
    if (!list.length) return 'no servers known yet';
    return list.join(', ');
}

// ── Week rendering ────────────────────────────────────────────────────────────

function renderWeek(dates) {
    renderStarredLegend(dates);
    renderGrid(dates);
}

// The legend lists each group once with its servers. It deliberately does NOT
// repeat the dates: every day card carries its own group tag, so restating the
// dates here is the same fact twice, and the second copy is the one that has to
// be re-read against the grid to be useful.
function renderStarredLegend(dates) {
    const wrap = document.getElementById('starred-legend');
    if (!wrap) return;
    wrap.replaceChildren();
    if (!starred.configured) return;

    for (let group = 1; group <= 3; group++) {
        const days = dates.filter(d => starredGroupOn(d) === group);
        if (!days.length) continue;

        const row = document.createElement('div');
        row.className = 'starred-legend-row starred-grp-' + group;

        const head = document.createElement('span');
        head.className = 'starred-legend-head starred-grp-' + group;
        head.textContent = STARRED_ICON + ' ' + starredGroupLabel(group) + ':';
        row.appendChild(head);

        const list = document.createElement('span');
        list.className = 'starred-legend-list';
        list.textContent = ' ' + starredServerList(group);
        row.appendChild(list);

        wrap.appendChild(row);
    }

    // Named rather than omitted: a group list that is quietly short is
    // indistinguishable from a complete one, which is how the published images
    // went wrong in both directions in the first place.
    if (starred.unknown?.length) {
        const note = document.createElement('div');
        note.className = 'starred-legend-row starred-legend-unknown';
        note.textContent = 'Opening date not yet fetched: ' + starred.unknown.join(', ')
            + ' — run the sweep in Settings to place them.';
        wrap.appendChild(note);
    }
}


function renderGrid(dates) {
    const grid = document.getElementById('week-grid');
    grid.replaceChildren();

    dates.forEach((d, i) => {
        const col = buildDayCol(d, i);
        grid.appendChild(col);
    });
}

function buildDayCol(dateStr, idx) {
    const today = todayGameDate();
    const vs    = getVSTheme(dateStr);
    const seDay = dayOfSeason(dateStr);

    const col = document.createElement('div');
    col.className = 'day-col';
    col.dataset.date = dateStr;
    col.id = 'day-col-' + dateStr;

    // Server event strips (above date in header)
    const seBanners = serverEvents.filter(e =>
        getServerEventOccurrencesInWeek(e, weekDates(currentWeekStart)).has(dateStr));
    seBanners.forEach(evt => {
        const strip = document.createElement('div');
        strip.className = 'server-banner-strip';
        strip.textContent = evt.icon + ' ' + evt.name;
        strip.title = evt.name;
        col.appendChild(strip);
    });

    // Header
    const header = document.createElement('div');
    header.className = 'day-col-header';

    const dateLabel = document.createElement('div');
    dateLabel.className = 'day-col-date';
    dateLabel.textContent = formatDateShort(dateStr);
    header.appendChild(dateLabel);

    if (seDay !== null && settings.current_season) {
        const seLabel = document.createElement('div');
        seLabel.className = 'day-col-season';
        seLabel.textContent = 'S' + settings.current_season + ' D' + seDay;
        header.appendChild(seLabel);
    }

    const vsLabel = document.createElement('div');
    vsLabel.className = 'day-col-vs';
    vsLabel.textContent = vs.icon + ' ' + vs.label;
    header.appendChild(vsLabel);

    // Only the group tag here; the legend carries the server list.
    const group = starredGroupOn(dateStr);
    if (group) {
        const starredLabel = document.createElement('div');
        starredLabel.className = 'day-col-starred starred-grp-' + group;
        starredLabel.textContent = STARRED_ICON + ' ' + starredGroupLabel(group);
        starredLabel.title = 'Starred missions on: ' + starredServerList(group);
        header.appendChild(starredLabel);
    }

    col.appendChild(header);

    // Desert Storm battles are real occurrences now (#142), so they arrive with
    // the day's events; the server already orders all-day first, then by time.
    weekEvents.filter(e => e.event_date === dateStr)
        .forEach(entry => col.appendChild(buildEventCard(entry, dateStr)));

    if (isDSRegMarkerDay(dateStr)) {
        const marker = document.createElement('div');
        marker.className = 'ds-reg-marker';
        marker.textContent = DS_REG_MARKER_TEXT;
        col.appendChild(marker);
    }

    // Add Event button
    if (CAN_MANAGE) {
        const addBtn = document.createElement('button');
        addBtn.className = 'btn btn-ghost btn-sm btn-add-event-day';
        addBtn.append(svgIcon('plus'), document.createTextNode(' Add Event'));
        addBtn.addEventListener('click', () => openAddEventModal(dateStr));
        col.appendChild(addBtn);
    }

    return col;
}


// ── Desert Storm registration marker ──────────────────────────────────────────
//
// Registration closes Thu 00:00 ST. The marker sits on WEDNESDAY — the last day
// an officer can still act on it — and names the instant rather than the day, so
// nobody reads "closes Wednesday" and signs up on Thursday morning.
//
// A constant, matching the pair in storm.js and the schedule's other game rules.
const DS_REG_MARKER_WEEKDAY = 2;  // Mon=0, so 2 = Wednesday
const DS_REG_MARKER_TEXT = '⚡ DS registration closes Thu 00:00 ST';

function isDSRegMarkerDay(dateStr) {
    return (new Date(dateStr + 'T12:00:00Z').getUTCDay() + 6) % 7 === DS_REG_MARKER_WEEKDAY;
}

function buildEventCard(evt, dateStr) {
    const card = document.createElement('div');
    card.className = 'event-card';
    card.dataset.id = evt.id;

    const row = document.createElement('div');
    row.className = 'event-card-row';

    const nameSpan = document.createElement('span');
    nameSpan.className = 'event-card-name';
    nameSpan.textContent = evt.type_icon + ' ' + evt.type_short + (evt.task_force ? ' TF ' + evt.task_force : '');
    if (evt.task_force) nameSpan.title = evt.type_name + ' Task Force ' + evt.task_force;
    row.appendChild(nameSpan);

    const timeSpan = document.createElement('span');
    timeSpan.className = 'event-card-time';
    timeSpan.textContent = evt.all_day ? 'All Day' : formatTime(evt.event_time) + ' ST';
    row.appendChild(timeSpan);

    if (evt.level != null) {
        const lvl = document.createElement('span');
        lvl.className = 'event-card-level';
        lvl.textContent = 'Lv.' + evt.level;
        row.appendChild(lvl);
    }
    // Planning status: a confirmed event needs no badge. Cancelled rows reach schedule
    // managers only, struck through, so a cancellation can be seen and undone.
    if (evt.status && evt.status !== 'confirmed') {
        const st = document.createElement('span');
        st.className = 'event-card-status status-' + evt.status;
        st.textContent = evt.status.charAt(0).toUpperCase() + evt.status.slice(1);
        row.appendChild(st);
        if (evt.status === 'cancelled') card.classList.add('event-cancelled');
    }
    if (evt.leadership_only) {
        const lo = document.createElement('span');
        lo.className = 'event-card-status status-leadership';
        lo.title = 'Leadership only: hidden from members who cannot manage the schedule';
        lo.append(svgIcon('lock', 11), document.createTextNode(' Leadership'));
        row.appendChild(lo);
    }
    if (evt.show_on_main === false) {
        const off = document.createElement('span');
        off.className = 'event-card-status status-off-main';
        off.title = 'Not on the main schedule: only managers see it here; members see it on the season timeline';
        off.textContent = 'Not on main';
        row.appendChild(off);
        card.classList.add('event-off-main');
    }

    // An encounter left outside its parent window — usually because the window's
    // anchor moved after the event was saved. Flagged, never moved: the app does
    // not know which of the two is wrong.
    if (evt.outside_window) {
        const warn = document.createElement('span');
        warn.className = 'event-card-warn';
        warn.textContent = '⚠ outside window';
        warn.title = evt.parent_name
            ? 'This date is not inside any ' + evt.parent_name + ' window.'
            : 'This date is not inside its server event window.';
        row.appendChild(warn);
    }

    card.appendChild(row);

    if (evt.notes) {
        const notes = document.createElement('div');
        notes.className = 'event-card-notes';
        notes.textContent = evt.notes;
        TranslateBlock.attach(notes, evt.notes);
        card.appendChild(notes);
    }
    if (evt.reference_url) {
        const link = document.createElement('a');
        link.className = 'event-card-link';
        link.href = evt.reference_url;
        link.target = '_blank';
        link.rel = 'noopener noreferrer';
        link.append(svgIcon('external-link', 11), document.createTextNode(' Reference'));
        card.appendChild(link);
    }

    const participation = buildParticipationLink(evt);
    if (participation) card.appendChild(participation);

    if (CAN_MANAGE) {
        const actions = document.createElement('div');
        actions.className = 'event-card-actions';

        const editBtn = document.createElement('button');
        editBtn.className = 'btn btn-ghost btn-sm event-card-action-btn';
        const editIcon = svgIcon('pencil');
        const editLabel = document.createElement('span');
        editLabel.className = 'btn-label';
        editLabel.textContent = 'Edit';
        editBtn.appendChild(editIcon);
        editBtn.appendChild(editLabel);
        editBtn.addEventListener('click', () => openEditEventModal(evt));
        actions.appendChild(editBtn);

        const delBtn = document.createElement('button');
        delBtn.className = 'btn btn-danger btn-sm event-card-action-btn';
        const delIcon = svgIcon('trash');
        const delLabel = document.createElement('span');
        delLabel.className = 'btn-label';
        delLabel.textContent = 'Delete';
        delBtn.appendChild(delIcon);
        delBtn.appendChild(delLabel);
        delBtn.addEventListener('click', async () => {
            if (!await showConfirm('Delete this event?', 'Delete')) return;
            deleteEvent(evt.id);
        });
        actions.appendChild(delBtn);

        card.appendChild(actions);
    }

    return card;
}

// A tracked event gets a link to its participation board: "Board · N" once one is
// recorded (for anyone who can read participation), "Record" on a past event with
// none (for a recorder). Nothing on a future event, and no nagging about events
// nobody recorded — recording is optional.
function buildParticipationLink(evt) {
    if (!evt.tracks_participation) return null;
    const a = document.createElement('a');
    a.href = '/participation/' + evt.id;
    if (evt.has_board && (CAN_VIEW_PARTICIPATION || CAN_RECORD)) {
        a.className = 'event-card-board';
        a.title = 'Participation board: ' + evt.board_rows + ' row' + (evt.board_rows === 1 ? '' : 's');
        a.append(svgIcon('clipboard-list', 12), document.createTextNode(' Board · ' + evt.board_rows));
    } else if (!evt.has_board && CAN_RECORD && evt.event_date <= todayGameDate()) {
        a.className = 'btn btn-ghost btn-sm event-card-record';
        a.title = 'Record the participation board for this event';
        a.append(svgIcon('clipboard-list'), document.createTextNode(' Record'));
    } else {
        return null;
    }
    const row = document.createElement('div');
    row.className = 'event-card-participation';
    row.appendChild(a);
    return row;
}

// Names for an event on the exports. A Desert Storm battle carries its task force
// — two can share a date — and the canvases draw it in the storm colours.
function isStormEvent(evt) {
    return evt.type_short === 'DS';
}

function eventExportNames(evt, X = IMG_EN) {
    const tfShort = evt.task_force ? ' TF ' + evt.task_force : '';
    const tfFull = evt.task_force ? ' ' + X.tf(evt.task_force) : '';
    const name = X.typeName(evt);
    return {
        full:  evt.type_icon + ' ' + name + tfFull,
        mid:   evt.type_icon + ' ' + name + tfShort,
        short: evt.type_icon + ' ' + evt.type_short + tfShort,
    };
}

// The name a picture draws for an event: always the full one, never the short code
// (see setFittedFont). A Desert Storm battle names its task force in full; anything
// levelled carries its level.
function imageEventName(evt, X = IMG_EN) {
    if (isStormEvent(evt)) return eventExportNames(evt, X).full;
    const lvl = evt.level != null ? ' ' + X.level(evt.level) : '';
    return evt.type_icon + ' ' + X.typeName(evt) + lvl;
}

// ── Event CRUD ────────────────────────────────────────────────────────────────

function setAllDayUI(allDay) {
    const cb = document.getElementById('event-allday-input');
    const timeInput = document.getElementById('event-time-input');
    cb.checked = allDay;
    timeInput.disabled = allDay;
    if (allDay) timeInput.value = '';
}

function openAddEventModal(defaultDate) {
    document.getElementById('event-modal-title').textContent = 'Add Event';
    document.getElementById('event-modal-id').value = '';
    document.getElementById('event-date-input').value = defaultDate || todayGameDate();
    document.getElementById('event-date-input').dataset.originalDate = '';
    document.getElementById('event-time-input').value = '';
    document.getElementById('event-level-input').value = '';
    document.getElementById('event-tf-select').value = '';
    document.getElementById('event-notes-input').value = '';
    document.getElementById('event-form-error').textContent = '';
    setPlanningFields(null);
    setAllDayUI(false);
    populateEventTypeSelect(null);
    document.getElementById('event-modal').style.display = 'flex';
}

function openEditEventModal(evt) {
    document.getElementById('event-modal-title').textContent = 'Edit Event';
    document.getElementById('event-modal-id').value = evt.id;
    document.getElementById('event-date-input').value = evt.event_date;
    document.getElementById('event-date-input').dataset.originalDate = evt.event_date;
    document.getElementById('event-time-input').value = evt.event_time;
    document.getElementById('event-level-input').value = evt.level ?? '';
    document.getElementById('event-tf-select').value = evt.task_force || '';
    document.getElementById('event-notes-input').value = evt.notes || '';
    document.getElementById('event-form-error').textContent = '';
    setPlanningFields(evt);
    setAllDayUI(evt.all_day === true);
    populateEventTypeSelect(evt.event_type_id);
    document.getElementById('event-modal').style.display = 'flex';
}

// The Season Hub planning fields (private-docs 273). A row a Land or War record owns is
// moved and cancelled from the Season Hub; here its date, time and status are locked.
function setPlanningFields(evt) {
    fillSeasonSelect(document.getElementById('event-season-input'), evt ? evt.season_id : null);
    document.getElementById('event-status-input').value = evt ? (evt.status || 'confirmed') : 'confirmed';
    document.getElementById('event-leadership-input').checked = !!(evt && evt.leadership_only);
    document.getElementById('event-showmain-input').checked = evt ? evt.show_on_main !== false : true;
    document.getElementById('event-url-input').value = evt ? (evt.reference_url || '') : '';
    const sourced = !!(evt && evt.source_kind);
    ['event-date-input', 'event-time-input', 'event-status-input', 'event-allday-input'].forEach(id => {
        document.getElementById(id).disabled = sourced;
    });
    const note = document.getElementById('event-source-note');
    note.textContent = sourced ? 'This event follows its ' + evt.source_kind.replace('_', ' ')
        + ' in the Season Hub: move or cancel it there.' : '';
    note.style.display = sourced ? '' : 'none';
}

function populateEventTypeSelect(selectedId) {
    const sel = document.getElementById('event-type-select');
    sel.replaceChildren();
    eventTypes.forEach(et => {
        const opt = document.createElement('option');
        opt.value = et.id;
        opt.textContent = et.icon + ' ' + et.name;
        if (et.id === selectedId) opt.selected = true;
        sel.appendChild(opt);
    });
    updateEventModalForType();
}

// The next `count` windows a server event opens, on or after `fromStr`, as
// ["23–25 Sep", …].
//
// getServerEventOccurrencesInWeek is indexed on dates[0]/dates[6], so it can only
// be asked about one week at a time; this walks a quarter of them and stitches the
// covered days back into runs. Reusing it rather than re-deriving the cadence is
// the point — there is already a second implementation of this arithmetic in Go,
// and a third would be one too many.
function nextServerEventWindows(se, fromStr, count) {
    const covered = new Set();
    let cursor = fromStr;
    for (let w = 0; w < 13; w++) {
        const week = [];
        for (let i = 0; i < 7; i++) week.push(addDays(cursor, i));
        getServerEventOccurrencesInWeek(se, week).forEach(d => covered.add(d));
        cursor = addDays(cursor, 7);
    }
    const days = Array.from(covered).sort();
    const runs = [];
    days.forEach(d => {
        const last = runs[runs.length - 1];
        if (last && addDays(last[last.length - 1], 1) === d) last.push(d);
        else runs.push([d]);
    });
    const fmt = s => new Date(s + 'T12:00:00Z').toLocaleDateString(undefined, { day: 'numeric', month: 'short', timeZone: 'UTC' });
    return runs
        .filter(r => r[r.length - 1] >= fromStr)
        .slice(0, count)
        .map(r => r.length === 1 ? fmt(r[0]) : fmt(r[0]) + ' – ' + fmt(r[r.length - 1]));
}

// A hint under the Date field naming the windows an encounter type may sit in.
// Display only: the server validates the save, so a disagreement shows up as a
// rejection rather than as a silently wrong calendar.
function updateEventWindowHint(et) {
    const hintEl = document.getElementById('event-window-hint');
    if (!hintEl) return;
    const parentId = et && et.server_event_id;
    if (!parentId) { hintEl.textContent = ''; return; }
    const se = serverEvents.find(s => s.id === parentId);
    if (!se) { hintEl.textContent = ''; return; }
    if (!se.active) {
        hintEl.textContent = se.name + ' is not active, so no windows are shown. Reactivate it in Server Events.';
        return;
    }
    if (!se.anchor_date) {
        hintEl.textContent = se.name + ' has no anchor date set, so its windows cannot be worked out. Set one in Server Events.';
        return;
    }
    const today = document.getElementById('event-date-input').value || todayGameDate();
    const windows = nextServerEventWindows(se, today, 3);
    hintEl.textContent = windows.length
        ? se.name + ' windows: ' + windows.join(', ')
        : se.name + ' has no upcoming windows.';
}

function updateEventModalForType() {
    const sel = document.getElementById('event-type-select');
    const typeId = parseInt(sel.value, 10);
    const et = eventTypes.find(e => e.id === typeId);

    updateEventWindowHint(et);

    const lvlGroup = document.getElementById('event-level-group');
    const lvlInput = document.getElementById('event-level-input');
    const lvlLabel = document.getElementById('event-level-label');
    const lvlHelp  = document.getElementById('event-level-help');
    const hint = document.getElementById('event-time-hint');

    const carriesLevel = !!(et && et.has_level);
    lvlGroup.style.display = carriesLevel ? '' : 'none';

    // Task force: Desert Storm only. Cleared on a switch away, like the level, so a
    // hidden value can never ride along onto another type.
    const isDS = !!(et && et.short_name === 'DS');
    document.getElementById('event-tf-group').style.display = isDS ? '' : 'none';
    if (!isDS) document.getElementById('event-tf-select').value = '';
    checkEventDayRule();

    // Clearing the input is load-bearing, not tidiness. The group only HIDES, and
    // saveEvent reads the input's value whether or not it is visible — so before
    // this, switching an MG event to a custom type left "12" in the box and sent
    // it, and the server accepted it. The server now refuses too; this stops the
    // officer being shown an error for a value they never typed.
    if (!carriesLevel) {
        lvlInput.value = '';
        lvlInput.placeholder = '';
        lvlInput.removeAttribute('max');
        hint.textContent = et ? '' : '';
        return;
    }

    if (et.is_system) {
        lvlLabel.textContent = 'Level Override';
        lvlHelp.textContent = '(leave blank to use the baseline)';
        lvlInput.placeholder = et.baseline_level ?? '';
        setEventLevelMax(et.max_level);
    } else {
        lvlLabel.textContent = 'Level';
        lvlHelp.textContent = '(optional)';
        // A custom type has no baseline to fall back on, so the last level used is
        // the only sensible hint — and a blank stays blank rather than being filled
        // in with a number nobody chose.
        lvlInput.placeholder = et.last_level ?? '';
        lvlHelp.textContent = et.last_level != null
            ? '(optional — last ' + et.name + ' was level ' + et.last_level + ')'
            : '(optional)';
        lvlInput.removeAttribute('max');
    }

    if (et.short_name === 'MG' || et.short_name === 'LS') {
        // One slot, two variants: the cadence spans both, so an MG on Monday blocks
        // a Large Sandworm on Tuesday. The server decides which variant a date may
        // carry, from the Season 3 day 58 cutover.
        hint.textContent = 'Must start by 21:59 ST. Alliance Exercise runs every other day — Marshal’s Guard and Large Sandworm share the slot.';
    } else if (et.short_name === 'ZS') {
        hint.textContent = 'Two clear days between sieges (next ZS on D+3 or later, any time).';
    } else {
        hint.textContent = '';
    }
}

// Set the event level input's ceiling, never below the value already in the box.
//
// The input lives inside event-form, so a `max` under the current value fails NATIVE
// constraint validation: the browser blocks submit, saveEvent never runs, and the
// officer cannot edit that event's notes or time either -- with only a native bubble
// to explain it. Widening for the stored value lets the request reach the server,
// which grandfathers an unchanged level and still rejects a newly typed bad one.
function setEventLevelMax(ceiling) {
    const input = document.getElementById('event-level-input');
    if (!ceiling) { input.removeAttribute('max'); return; }
    const current = parseInt(input.value, 10);
    input.max = Number.isFinite(current) ? Math.max(ceiling, current) : ceiling;
}

async function saveEvent(e) {
    e.preventDefault();
    const errEl = document.getElementById('event-form-error');
    errEl.textContent = '';
    if (!checkEventDayRule()) return;  // the reason is already under the date field

    const id     = document.getElementById('event-modal-id').value;
    const allDay = document.getElementById('event-allday-input').checked;
    const body = {
        event_type_id: parseInt(document.getElementById('event-type-select').value, 10),
        event_date:    document.getElementById('event-date-input').value,
        event_time:    allDay ? '00:00' : document.getElementById('event-time-input').value,
        all_day:       allDay,
        notes:         document.getElementById('event-notes-input').value,
        status:          document.getElementById('event-status-input').value,
        leadership_only: document.getElementById('event-leadership-input').checked,
        show_on_main:    document.getElementById('event-showmain-input').checked,
        reference_url:   document.getElementById('event-url-input').value.trim(),
    };
    const seasonId = seasonSelectValue(document.getElementById('event-season-input'));
    if (seasonId !== undefined) body.season_id = seasonId;

    const lvlVal = document.getElementById('event-level-input').value;
    if (lvlVal !== '') body.level = parseInt(lvlVal, 10);
    // Omitted when blank: on a legacy Desert Storm row (no task force) that keeps
    // it as it is; on a new one the server says a task force is needed.
    const tfVal = document.getElementById('event-tf-select').value;
    if (tfVal) body.task_force = tfVal;

    const url    = id ? '/api/schedule/events/' + id : '/api/schedule/events';
    const method = id ? 'PUT' : 'POST';

    // Only the request itself sits in the try, so a bug in the handling below is
    // thrown as itself rather than reported as "Network error" (#133 hid that way).
    let res;
    try {
        res = await fetch(url, {
            method,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
    } catch (err) {
        console.error('saveEvent:', err);
        errEl.textContent = 'Network error';
        return;
    }
    if (!res.ok) {
        const msg = await res.text();
        errEl.textContent = msg || 'Save failed';
        return;
    }

    document.getElementById('event-modal').style.display = '';
    await loadWeek();
}

function setActionBtnContent(btn, icon, label) {
    btn.replaceChildren();
    const iconSpan = document.createElement('span');
    iconSpan.textContent = icon;
    const labelSpan = document.createElement('span');
    labelSpan.className = 'btn-label';
    labelSpan.textContent = label;
    btn.appendChild(iconSpan);
    btn.appendChild(labelSpan);
}


async function deleteEvent(id) {
    try {
        await fetch('/api/schedule/events/' + id, { method: 'DELETE' });
    } catch (err) { console.error('deleteEvent:', err); }  // the reload below shows what is left
    await loadWeek();
}

// ── Event Types tab ───────────────────────────────────────────────────────────

async function loadEventTypes() {
    try {
        const res = await fetch('/api/schedule/event-types');
        if (!res.ok) throw new Error();
        eventTypes = await res.json();
    } catch (err) {
        console.error('loadEventTypes:', err);
        eventTypes = [];
    }
    renderEventTypes();
    // The Schedule → Settings baselines are rendered from the same payload, so
    // they are refreshed here rather than by each caller remembering to.
    renderBaselineInputs();
}

function renderEventTypes() {
    const container = document.getElementById('event-types-list');
    container.replaceChildren();

    if (!eventTypes.length) {
        const p = document.createElement('p');
        p.className = 'empty-state';
        p.textContent = 'No event types.';
        container.appendChild(p);
        return;
    }

    eventTypes.forEach(et => {
        const row = document.createElement('div');
        row.className = 'event-type-row';

        const info = document.createElement('div');
        info.className = 'event-type-row-info';

        const name = document.createElement('div');
        name.className = 'event-type-row-name';
        name.textContent = et.icon + ' ' + et.name + ' (' + et.short_name + ')';
        const etFlag = pictureTranslationFlag('event_type', String(et.id), et.name);
        if (etFlag) name.appendChild(etFlag);
        info.appendChild(name);

        const meta = document.createElement('div');
        meta.className = 'event-type-row-meta';
        const tags = [];
        if (et.is_system) tags.push('System');
        if (!et.active) tags.push('Inactive');
        if (et.has_level) {
            tags.push(et.is_system && et.baseline_level != null && et.max_level != null
                ? 'Lv. ' + et.baseline_level + '/' + et.max_level
                : 'Levelled');
        }
        if (et.server_event_id != null) {
            const parent = serverEvents.find(s => s.id === et.server_event_id);
            tags.push('Inside ' + (parent ? parent.name : 'a server event window'));
        }
        meta.textContent = tags.join(' · ') || 'Custom';
        info.appendChild(meta);

        row.appendChild(info);

        if (CAN_MANAGE) {
            const actions = document.createElement('div');
            actions.className = 'event-type-row-actions';

            // System types are editable now — their baseline level lives on the row.
            // Name and short name stay locked (the Season Hub relinks templates on
            // the stored name); the modal disables those two fields.
            const editBtn = document.createElement('button');
            editBtn.className = 'btn btn-ghost btn-sm';
            editBtn.append(svgIcon('pencil'), document.createTextNode(' Edit'));
            editBtn.addEventListener('click', () => openEditEventTypeModal(et));
            actions.appendChild(editBtn);

            if (!et.is_system) {
                const delBtn = document.createElement('button');
                delBtn.className = 'btn btn-danger btn-sm';
                delBtn.append(svgIcon('trash'), document.createTextNode(' Delete'));
                delBtn.addEventListener('click', async () => {
                    if (!await showConfirm('Delete this event type?', 'Delete')) return;
                    const res = await fetch('/api/schedule/event-types/' + et.id, { method: 'DELETE' });
                    if (!res.ok) {
                        showToast(await res.text() || 'Delete failed.', 'error');
                        return;
                    }
                    await loadEventTypes();
                });
                actions.appendChild(delBtn);
            }

            row.appendChild(actions);
        }

        container.appendChild(row);
    });
}

// Shape the type modal for a system or custom type. The two differ in which level
// fields apply: a system type's has_level is fixed on and it carries a baseline,
// a custom type's is a choice and it carries neither baseline nor ceiling.
function setEventTypeModalMode(et) {
    const isSystem = !!(et && et.is_system);
    document.getElementById('et-name').disabled = isSystem;
    document.getElementById('et-short').disabled = isSystem;
    document.getElementById('et-has-level-group').style.display = isSystem ? 'none' : '';
    document.getElementById('et-baseline-group').style.display = isSystem ? '' : 'none';

    const help = document.getElementById('et-baseline-help');
    help.textContent = isSystem && et.max_level != null
        ? 'Between 1 and ' + et.max_level + '. Raise the ceiling in Settings → Game Limits first if you need more.'
        : '';
}

function openAddEventTypeModal() {
    document.getElementById('event-type-modal-title').textContent = 'Add Event Type';
    document.getElementById('event-type-modal-id').value = '';
    document.getElementById('et-name').value = '';
    document.getElementById('et-short').value = '';
    document.getElementById('et-icon').value = '📅';
    document.getElementById('et-active').checked = true;
    document.getElementById('et-has-level').checked = false;
    document.getElementById('et-announce').checked = true;
    document.getElementById('et-baseline').value = '';
    populateParentWindowSelect(null);
    setEventTypeModalMode(null);
    document.getElementById('event-type-form-error').textContent = '';
    document.getElementById('event-type-modal').style.display = 'flex';
}

// The "inside server event window" picker. Offers every window, active or not —
// an inactive one is still the right answer while the officer sorts it out, and
// the save path says so rather than hiding the option.
function populateParentWindowSelect(selectedId) {
    const sel = document.getElementById('et-parent');
    const none = document.createElement('option');
    none.value = '';
    none.textContent = 'None';
    const opts = [none];
    serverEvents.forEach(se => {
        const opt = document.createElement('option');
        opt.value = se.id;
        opt.textContent = se.icon + ' ' + se.name + (se.active ? '' : ' (inactive)');
        opts.push(opt);
    });
    sel.replaceChildren(...opts);
    sel.value = selectedId == null ? '' : String(selectedId);
}

function openEditEventTypeModal(et) {
    document.getElementById('event-type-modal-title').textContent = 'Edit Event Type';
    document.getElementById('event-type-modal-id').value = et.id;
    document.getElementById('et-name').value = et.name;
    document.getElementById('et-short').value = et.short_name;
    document.getElementById('et-icon').value = et.icon;
    document.getElementById('et-active').checked = et.active;
    document.getElementById('et-has-level').checked = !!et.has_level;
    document.getElementById('et-announce').checked = et.announce !== false;
    document.getElementById('et-baseline').value = et.baseline_level ?? '';
    populateParentWindowSelect(et.server_event_id ?? null);
    setEventTypeModalMode(et);
    document.getElementById('event-type-form-error').textContent = '';
    document.getElementById('event-type-modal').style.display = 'flex';
}

async function saveEventType(e) {
    e.preventDefault();
    const errEl = document.getElementById('event-type-form-error');
    errEl.textContent = '';

    const id   = document.getElementById('event-type-modal-id').value;
    const et   = id ? eventTypes.find(t => String(t.id) === String(id)) : null;
    const body = {
        name:       document.getElementById('et-name').value,
        short_name: document.getElementById('et-short').value,
        icon:       document.getElementById('et-icon').value || '📅',
        active:     document.getElementById('et-active').checked,
    };
    if (et && et.is_system) {
        const bl = document.getElementById('et-baseline').value;
        if (bl !== '') body.baseline_level = parseInt(bl, 10);
    } else {
        // Sent on BOTH the POST and the PUT: a field only the update path accepts
        // is silently lost on create and looks like a broken checkbox.
        body.has_level = document.getElementById('et-has-level').checked;
    }
    // Sent on both paths, and sent even when empty: a JSON null is how the PUT is
    // told to CLEAR the link, and an absent key means "leave it alone".
    const parent = document.getElementById('et-parent').value;
    body.server_event_id = parent === '' ? null : parseInt(parent, 10);
    body.announce = document.getElementById('et-announce').checked;

    const url    = id ? '/api/schedule/event-types/' + id : '/api/schedule/event-types';
    const method = id ? 'PUT' : 'POST';

    let res;
    try {
        res = await fetch(url, {
            method,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
    } catch (err) {
        console.error('saveEventType:', err);
        errEl.textContent = 'Network error';
        return;
    }
    if (!res.ok) {
        errEl.textContent = await res.text() || 'Save failed';
        return;
    }

    document.getElementById('event-type-modal').style.display = '';
    await loadEventTypes();
}


// ── Server Events tab ─────────────────────────────────────────────────────────

async function loadServerEvents() {
    try {
        const res = await fetch('/api/schedule/server-events');
        if (!res.ok) throw new Error();
        serverEvents = await res.json();
    } catch (err) {
        console.error('loadServerEvents:', err);
        serverEvents = [];
    }
    renderServerEvents();
}

function repeatLabel(evt) {
    switch (evt.repeat_type) {
        case 'none':         return 'One-time';
        case 'weekly':       return 'Weekly';
        case 'biweekly':     return 'Biweekly';
        case 'every_n_days': return 'Every ' + evt.repeat_interval + ' days';
        default:             return evt.repeat_type;
    }
}

function renderServerEvents() {
    const container = document.getElementById('server-events-list');
    container.replaceChildren();

    if (!serverEvents.length) {
        const p = document.createElement('p');
        p.className = 'empty-state';
        p.textContent = 'No server events configured.';
        container.appendChild(p);
        return;
    }

    serverEvents.forEach(evt => {
        const row = document.createElement('div');
        row.className = 'server-event-row';

        const info = document.createElement('div');
        info.className = 'server-event-row-info';

        const name = document.createElement('div');
        name.className = 'server-event-row-name';
        name.textContent = evt.icon + ' ' + evt.name + ' (' + evt.short_name + ')';
        const seFlag = pictureTranslationFlag('server_event', String(evt.id), evt.name);
        if (seFlag) name.appendChild(seFlag);
        info.appendChild(name);

        const meta = document.createElement('div');
        meta.className = 'server-event-row-meta';
        const parts = [repeatLabel(evt), evt.duration_days + 'd'];
        if (!evt.active) parts.push('Inactive');
        if (evt.anchor_date) parts.push('Anchor: ' + evt.anchor_date);
        meta.textContent = parts.join(' · ');
        info.appendChild(meta);

        row.appendChild(info);

        if (CAN_MANAGE) {
            const actions = document.createElement('div');
            actions.className = 'server-event-row-actions';

            const editBtn = document.createElement('button');
            editBtn.className = 'btn btn-ghost btn-sm';
            editBtn.append(svgIcon('pencil'), document.createTextNode(' Edit'));
            editBtn.addEventListener('click', () => openEditServerEventModal(evt));
            actions.appendChild(editBtn);

            const delBtn = document.createElement('button');
            delBtn.className = 'btn btn-danger btn-sm';
            delBtn.append(svgIcon('trash'), document.createTextNode(' Delete'));
            delBtn.addEventListener('click', async () => {
                if (!await showConfirm('Delete this server event?', 'Delete')) return;
                // A 409 here means an encounter type still points at this window.
                // Swallowing it would look like a delete that silently did nothing.
                const res = await fetch('/api/schedule/server-events/' + evt.id, { method: 'DELETE' });
                if (!res.ok) {
                    showToast(await res.text() || 'Could not delete that server event.', 'error', 8000);
                    return;
                }
                await loadServerEvents();
                await loadWeek();
            });
            actions.appendChild(delBtn);

            row.appendChild(actions);
        }

        container.appendChild(row);
    });
}

function openAddServerEventModal() {
    document.getElementById('server-event-modal-title').textContent = 'Add Server Event';
    document.getElementById('se-modal-id').value = '';
    document.getElementById('se-name').value = '';
    document.getElementById('se-short').value = '';
    document.getElementById('se-icon').value = '🌐';
    document.getElementById('se-duration').value = '1';
    document.getElementById('se-repeat').value = 'none';
    document.getElementById('se-weekday').value = '0';
    document.getElementById('se-interval').value = '';
    document.getElementById('se-anchor').value = '';
    document.getElementById('se-active').checked = true;
    document.getElementById('server-event-form-error').textContent = '';
    updateServerEventRepeatUI();
    document.getElementById('server-event-modal').style.display = 'flex';
}

function openEditServerEventModal(evt) {
    document.getElementById('server-event-modal-title').textContent = 'Edit Server Event';
    document.getElementById('se-modal-id').value = evt.id;
    document.getElementById('se-name').value = evt.name;
    document.getElementById('se-short').value = evt.short_name;
    document.getElementById('se-icon').value = evt.icon;
    document.getElementById('se-duration').value = evt.duration_days;
    document.getElementById('se-repeat').value = evt.repeat_type;
    document.getElementById('se-weekday').value = evt.repeat_weekday ?? 0;
    document.getElementById('se-interval').value = evt.repeat_interval ?? '';
    document.getElementById('se-anchor').value = evt.anchor_date || '';
    document.getElementById('se-active').checked = evt.active;
    document.getElementById('server-event-form-error').textContent = '';
    updateServerEventRepeatUI();
    document.getElementById('server-event-modal').style.display = 'flex';
}

function updateServerEventRepeatUI() {
    const rt = document.getElementById('se-repeat').value;
    document.getElementById('se-weekday-group').style.display  = (rt === 'weekly' || rt === 'biweekly') ? '' : 'none';
    document.getElementById('se-interval-group').style.display = (rt === 'every_n_days') ? '' : 'none';
    document.getElementById('se-anchor-label').textContent     = (rt === 'none') ? 'Event Date' : 'Anchor Date';
}

async function saveServerEvent(e) {
    e.preventDefault();
    const errEl = document.getElementById('server-event-form-error');
    errEl.textContent = '';

    const id  = document.getElementById('se-modal-id').value;
    const rt  = document.getElementById('se-repeat').value;
    const body = {
        name:          document.getElementById('se-name').value,
        short_name:    document.getElementById('se-short').value,
        icon:          document.getElementById('se-icon').value || '🌐',
        duration_days: parseInt(document.getElementById('se-duration').value, 10),
        repeat_type:   rt,
        active:        document.getElementById('se-active').checked,
        anchor_date:   document.getElementById('se-anchor').value || null,
    };

    if (rt === 'weekly' || rt === 'biweekly') {
        body.repeat_weekday = parseInt(document.getElementById('se-weekday').value, 10);
    }
    if (rt === 'every_n_days') {
        body.repeat_interval = parseInt(document.getElementById('se-interval').value, 10);
    }

    const url    = id ? '/api/schedule/server-events/' + id : '/api/schedule/server-events';
    const method = id ? 'PUT' : 'POST';

    // The #133 site: a bug in the code after the request was reported as "Network
    // error". Only the request is in the try now.
    let res;
    try {
        res = await fetch(url, {
            method,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
    } catch (err) {
        console.error('saveServerEvent:', err);
        errEl.textContent = 'Network error';
        return;
    }
    if (!res.ok) {
        errEl.textContent = await res.text() || 'Save failed';
        return;
    }
    // Moving a window can leave encounters outside it. The server lists them;
    // it never moves them, so the officer is told rather than surprised.
    const resBody = await res.json().catch(() => null);
    const stranded = resBody && resBody.stranded;
    if (stranded && stranded.length) {
        const byType = {};
        stranded.forEach(s => { (byType[s.type] = byType[s.type] || []).push(s.date); });
        const parts = Object.entries(byType).map(([type, dates]) =>
            dates.length + ' ' + type + ' event' + (dates.length === 1 ? '' : 's') +
            ' now fall' + (dates.length === 1 ? 's' : '') + ' outside this window: ' + dates.join(', '));
        showToast(parts.join(' · '), 'info', 8000);
    }

    document.getElementById('server-event-modal').style.display = '';
    await loadServerEvents();
    // Re-render week so banners update
    await loadWeek();
}


// ── Settings tab ──────────────────────────────────────────────────────────────

// One baseline input per levelled system type, built from the types payload.
// There used to be exactly two of these in the markup, wired to two settings
// columns; a third type meant a third column pair and a third hardcoded input.
function renderBaselineInputs() {
    const wrap = document.getElementById('baseline-inputs');
    if (!wrap) return;
    wrap.replaceChildren();

    eventTypes.filter(et => et.is_system && et.has_level).forEach(et => {
        const group = document.createElement('div');
        group.className = 'form-group';

        const label = document.createElement('label');
        label.htmlFor = 'baseline-' + et.id;
        label.textContent = et.name + ' Baseline Level';

        const input = document.createElement('input');
        input.type = 'number';
        input.id = 'baseline-' + et.id;
        input.min = '1';
        input.dataset.typeId = et.id;
        input.className = 'baseline-input';
        input.value = et.baseline_level ?? '';
        // Ceilings come from Settings -> Game Limits; this input only bounds to it.
        if (et.max_level != null) input.max = et.max_level;

        group.append(label, input);
        wrap.appendChild(group);
    });
}

function populateSettingsForm() {
    renderBaselineInputs();
    document.getElementById('set-mg-time').value       = settings.mg_default_time ?? '';
    document.getElementById('set-announce-start').value = settings.announce_window_start ?? '00:00';
    document.getElementById('set-announce-end').value   = settings.announce_window_end ?? '23:59';
    document.getElementById('set-zs-time').value       = settings.zs_default_time ?? '';
    // Generation rule settings
    document.getElementById('gen-mg-anchor').value     = settings.mg_anchor_date ?? '';
    const mode = settings.zs_schedule_mode || 'weekdays';
    document.getElementById('zs-mode-weekdays').checked = mode === 'weekdays';
    document.getElementById('zs-mode-asap').checked    = mode === 'asap';
    updateZSModeUI(mode);

    // ZS weekday checkboxes
    const wds = (settings.zs_weekdays || '1,4').split(',').map(Number);
    document.querySelectorAll('input[name="zs-wd"]').forEach(cb => {
        cb.checked = wds.includes(parseInt(cb.value, 10));
    });

    document.getElementById('gen-zs-anchor').value = settings.zs_anchor_date ?? '';

    // Default generate range: today → today+28
    const today = todayGameDate();
    document.getElementById('gen-from').value = today;
    document.getElementById('gen-to').value   = addDays(today, 28);
}

function updateZSModeUI(mode) {
    document.getElementById('zs-weekdays-config').style.display = (mode === 'weekdays') ? '' : 'none';
    document.getElementById('zs-asap-config').style.display     = (mode === 'asap') ? 'flex' : 'none';
}

// Merge patch fields into the current server settings and PUT the full object.
// This prevents partial saves from zeroing out unrelated settings columns.
async function patchSettings(patch) {
    const currentRes = await fetch('/api/settings');
    if (!currentRes.ok) throw new Error('Could not load current settings');
    const current = await currentRes.json();
    const merged = Object.assign({}, current, patch);
    const res = await fetch('/api/settings', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(merged),
    });
    if (!res.ok) {
        const msg = await res.text();
        throw new Error(msg || 'Save failed');
    }
    // Refresh local settings state from server
    const r2 = await fetch('/api/settings');
    if (r2.ok) settings = await r2.json();
}

// Baselines live on the event type row, so they are saved through the type PUT —
// one request per CHANGED type, not one per type. The rest of this panel is still
// settings columns and goes through patchSettings as before.
async function saveChangedBaselines() {
    const inputs = Array.from(document.querySelectorAll('#baseline-inputs .baseline-input'));
    for (const input of inputs) {
        const et = eventTypes.find(t => String(t.id) === input.dataset.typeId);
        if (!et || input.value === '') continue;
        const value = parseInt(input.value, 10);
        if (!Number.isFinite(value) || value === et.baseline_level) continue;

        const res = await fetch('/api/schedule/event-types/' + et.id, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                name: et.name, short_name: et.short_name, icon: et.icon,
                active: et.active, sort_order: et.sort_order,
                baseline_level: value,
            }),
        });
        if (!res.ok) throw new Error(await res.text() || 'Could not save the ' + et.name + ' baseline');
    }
}

async function saveSettings() {
    const statusEl = document.getElementById('settings-status');

    const patch = {
        mg_default_time:  document.getElementById('set-mg-time').value || settings.mg_default_time || '00:30',
        // Falls back to the stored value, then the default — an empty field must
        // not send "" into a NOT NULL column.
        announce_window_start: document.getElementById('set-announce-start').value || settings.announce_window_start || '00:00',
        announce_window_end:   document.getElementById('set-announce-end').value   || settings.announce_window_end   || '23:59',
        zs_default_time:  document.getElementById('set-zs-time').value || settings.zs_default_time || '23:00',
        mg_anchor_date:   document.getElementById('gen-mg-anchor').value || null,
        zs_schedule_mode: document.querySelector('input[name="zs-mode"]:checked')?.value || 'weekdays',
        zs_weekdays:      Array.from(document.querySelectorAll('input[name="zs-wd"]:checked')).map(cb => cb.value).join(',') || '1,4',
        zs_anchor_date:   document.getElementById('gen-zs-anchor').value || null,
    };

    try {
        await saveChangedBaselines();
        await patchSettings(patch);
        await loadEventTypes();
        showStatus(statusEl, 'Saved', false);
        renderWeek(weekDates(currentWeekStart));
        updateSeasonSubtitle();
    } catch (err) {
        showStatus(statusEl, err.message || 'Network error', true);
    }
}

async function generateEvents() {
    const statusEl = document.getElementById('generate-status');
    const body = {
        from:  document.getElementById('gen-from').value,
        to:    document.getElementById('gen-to').value,
        types: [],
    };
    if (document.getElementById('gen-mg').checked) body.types.push('mg');
    if (document.getElementById('gen-zs').checked) body.types.push('zs');
    if (document.getElementById('gen-ds').checked) body.types.push('ds');

    if (!body.types.length) {
        showStatus(statusEl, 'Select at least one type.', true);
        return;
    }

    // Save anchor / rule settings first (merge into full settings to avoid zeroing other fields)
    const savePatch = {
        mg_anchor_date:   document.getElementById('gen-mg-anchor').value || null,
        zs_schedule_mode: document.querySelector('input[name="zs-mode"]:checked')?.value || 'weekdays',
        zs_weekdays:      Array.from(document.querySelectorAll('input[name="zs-wd"]:checked')).map(cb => cb.value).join(',') || '1,4',
        zs_anchor_date:   document.getElementById('gen-zs-anchor').value || null,
    };
    try { await patchSettings(savePatch); } catch (err) { console.error('generateEvents: saving settings', err); /* non-fatal; generate uses what is in the DB */ }

    showStatus(statusEl, 'Generating…', false, 0);
    let res;
    try {
        res = await fetch('/api/schedule/events/generate', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body),
        });
    } catch (err) {
        console.error('generateEvents:', err);
        showStatus(statusEl, 'Network error', true);
        return;
    }
    if (!res.ok) {
        showStatus(statusEl, await res.text() || 'Generation failed', true);
        return;
    }
    const data = await res.json();
    let msg = 'Created ' + data.mg_created + ' MG, ' + (data.ls_created || 0) + ' Large Sandworm, '
        + data.zs_created + ' ZS, ' + (data.ds_created || 0) + ' Desert Storm events.';
    if (data.skipped_existing > 0) msg += ' ' + data.skipped_existing + ' already existed.';
    if (data.skipped_error > 0) msg += ' ' + data.skipped_error + ' could not be checked and were skipped — see the server log.';
    if (data.switched > 0) {
        // The officer ticked "Alliance Exercise" and got Large Sandworms. Name
        // the rule that decided it, the same way a declined date is named.
        msg += ' ' + data.switched + ' switched to Large Sandworm';
        const sw = (data.switched_detail || []).slice(0, 3)
            .map(s => s.date + ' (' + s.reason + ')').join('; ');
        if (sw) msg += ': ' + sw;
        if ((data.switched_detail || []).length > 3) msg += '; …';
        msg += '.';
    }
    if (data.skipped_invalid > 0) {
        // Name the dates the app declined and why. A smaller number than the
        // officer expected, with no explanation, reads as a broken generator.
        msg += ' ' + data.skipped_invalid + ' skipped as invalid';
        const shown = (data.invalid || []).slice(0, 3)
            .map(iv => iv.date + ' (' + iv.reason + ')').join('; ');
        if (shown) msg += ': ' + shown;
        if ((data.invalid || []).length > 3) msg += '; …';
        msg += '.';
    }
    // Pinned open when there is something to read: a switch or a decline is a
    // result the officer did not ask for and must not scroll past on a timer.
    showStatus(statusEl, msg, false, (data.skipped_invalid > 0 || data.switched > 0 || data.skipped_error > 0) ? 0 : undefined);
    await loadWeek();
}

// ── Season subtitle ───────────────────────────────────────────────────────────

function updateSeasonSubtitle() {
    const el = document.getElementById('season-subtitle');
    if (!el) return;
    if (settings.current_season && settings.season_start_date) {
        const d = todayGameDate();
        const seDay = dayOfSeason(d);
        el.textContent = seDay
            ? 'Season ' + settings.current_season + ' · Day ' + seDay
            : 'Season ' + settings.current_season;
    } else {
        el.textContent = '';
    }
}

// ── Text output ───────────────────────────────────────────────────────────────

function buildTextOutput() {
    const dates = weekDates(currentWeekStart);
    const lines = [];

    // Legend once at the top, pointer per day — the same shape as the page, and
    // what keeps a 64-server list out of all seven day blocks. The dates are not
    // restated: each day block below carries its own group.
    if (starred.configured) {
        for (let group = 1; group <= 3; group++) {
            if (!dates.some(x => starredGroupOn(x) === group)) continue;
            lines.push(STARRED_ICON + ' ' + starredGroupLabel(group) + ': ' + starredServerList(group));
        }
        if (lines.length) lines.push('');
    }

    dates.forEach(d => {
        const vs = getVSTheme(d);
        const seDay = dayOfSeason(d);

        let header = formatDateShort(d) + ' · ' + vs.label + ' ' + vs.icon;
        if (seDay !== null && settings.current_season) {
            header += ' (S' + settings.current_season + ' D' + seDay + ')';
        }
        lines.push(header);

        shareableEvents().filter(e => e.event_date === d).forEach(entry => {
            let line = '  ' + eventExportNames(entry).full + (entry.all_day ? ' — All Day' : ' @ ' + formatTime(entry.event_time) + ' ST');
            if (entry.level != null) line += '  Lv.' + entry.level;
            if (entry.notes) line += '  — ' + entry.notes;
            lines.push(line);
        });

        // Server event banners
        const seBanners = serverEvents.filter(evt => {
            return getServerEventOccurrencesInWeek(evt, dates).has(d);
        });
        seBanners.forEach(evt => {
            lines.push('  ' + evt.icon + ' ' + evt.name);
        });

        const starredGroupToday = starredGroupOn(d);
        if (starredGroupToday) {
            lines.push('  ' + STARRED_ICON + ' Shiny missions: ' + starredGroupLabel(starredGroupToday));
        }

        if (isDSRegMarkerDay(d)) {
            lines.push('  ' + DS_REG_MARKER_TEXT);
        }

        lines.push('');
    });

    return lines.join('\n');
}

// ── Canvas: Week Image ────────────────────────────────────────────────────────

// ── Canvas: fitting text ──────────────────────────────────────────────────────
//
// A picture never swaps a name for its short code (owner, 2026-12-02): MG means
// nothing to a member reading Korean, and not much more to one reading English. A
// name that does not fit first widens its column, a little (each renderer measures
// every string before it lays out, and grows up to a cap). Whatever still does not
// fit is drawn smaller, down to three quarters of its size; fillText's maxWidth
// condenses anything past even that.
const CANVAS_FONT = 'Segoe UI, Tahoma, Verdana, sans-serif';
const TEXT_MIN_SCALE = 0.75;

function canvasFont(weight, px) {
    return (weight ? weight + ' ' : '') + px + 'px ' + CANVAS_FONT;
}

// Sets ctx.font to weight/px, or to the size at which `text` fits maxW, never below
// TEXT_MIN_SCALE of px. Text width scales linearly with font size, so one measurement
// gives the size; it is rounded down to the half pixel.
function setFittedFont(ctx, weight, px, text, maxW) {
    ctx.font = canvasFont(weight, px);
    const w = ctx.measureText(text).width;
    if (w > maxW && w > 0) {
        ctx.font = canvasFont(weight, Math.max(px * TEXT_MIN_SCALE, Math.floor(px * maxW / w * 2) / 2));
    }
}

// The widest a string needs, in pixels, at its nominal size plus `extra` around it.
function textNeed(mctx, weight, px, text, extra) {
    mctx.font = canvasFont(weight, px);
    return mctx.measureText(text).width + extra;
}

function drawWeekImage(X = IMG_EN) {
    lastDraw = { fn: drawWeekImage, args: [X] };

    const dates = weekDates(currentWeekStart);

    // ── Palette — reads current theme tokens at draw time ─────────────────
    const C = getCanvasPalette();

    // ── Layout ─────────────────────────────────────────────────────────────
    const numCols = parseInt(document.getElementById('week-image-cols').value, 10) || 4;
    // 4-col: Mon–Thu top row, Fri–Sun bottom row (3 cols, centred)
    // 2-col: Mon/Tue, Wed/Thu, Fri/Sat, Sun (centred)
    const ROWS = numCols === 2
        ? [[0,1], [2,3], [4,5], [6]]
        : [[0,1,2,3], [4,5,6]];
    // Grown below, once the strings are known (see setFittedFont).
    let colW    = 230;
    const COL_MAX = 290;
    const padX  = 14;
    // The header grows by one line when starred missions are configured, so every
    // day card can carry its own group tag instead of the legend restating dates.
    const hdrH  = starred.configured ? 78 : 62;
    const rowH  = 24;
    const banLineH = 14;   // one line per server event in the banner strip
    const gap   = 8;
    const rowGap = 14;
    // Outer margin, deliberately larger than the inter-card gap. The image is
    // read on a phone, where a camera cutout eats into the top of a fullscreen
    // view — anything drawn hard against the edge loses a slice of itself.
    const edge  = 20;
    const font  = CANVAS_FONT;

    // ── Column width: wide enough for this week's strings, up to COL_MAX ──
    const mctx = document.createElement('canvas').getContext('2d');
    const weekEvts = shareableEvents().filter(e => dates.includes(e.event_date));
    // The time column fits the widest thing drawn in it: a time, or "All Day".
    const timeW = Math.ceil(Math.max(
        textNeed(mctx, '', 12, '00:00', 0),
        weekEvts.some(e => e.all_day) ? textNeed(mctx, '', 12, X.allDay(), 0) : 0)) + 4;
    let needW = colW;
    dates.forEach(d => {
        needW = Math.max(needW,
            textNeed(mctx, 'bold', 15, X.date(d), 12),
            textNeed(mctx, '', 11, X.vs(d).icon + ' ' + X.vs(d).label, 12));
        const seDay = dayOfSeason(d);
        if (seDay !== null && settings.current_season) {
            needW = Math.max(needW, textNeed(mctx, '', 11, X.seasonDay(settings.current_season, seDay), 12));
        }
        const g = starredGroupOn(d);
        if (g) needW = Math.max(needW, textNeed(mctx, 'bold', 11, STARRED_ICON + ' ' + X.group(g), 28));
        serverEvents.filter(e => getServerEventOccurrencesInWeek(e, dates).has(d)).forEach(e => {
            needW = Math.max(needW, textNeed(mctx, '600', 11, e.icon + ' ' + X.seName(e), 10));
        });
    });
    weekEvts.forEach(e => {
        needW = Math.max(needW, textNeed(mctx, '', 12, imageEventName(e, X), padX * 2 + timeW + 6));
    });
    colW = Math.min(COL_MAX, Math.ceil(needW));

    // Size rows by the busiest column
    let maxEvts = 0;
    dates.forEach(d => {
        // Desert Storm battles are ordinary events now, so they are counted here.
        const n = shareableEvents().filter(e => e.event_date === d).length;
        if (n > maxEvts) maxEvts = n;
    });

    // Server-event strip is uniform across the week so cards in a row align;
    // size it to the busiest day (one line per server event). With banLineH=14
    // a 0-or-1-event day keeps the original 22px strip.
    let maxSeLines = 0;
    dates.forEach(d => {
        const n = serverEvents.filter(e => getServerEventOccurrencesInWeek(e, dates).has(d)).length;
        if (n > maxSeLines) maxSeLines = n;
    });
    const banH = Math.max(1, maxSeLines) * banLineH + 8;

    const colH   = banH + gap + hdrH + gap + Math.max(maxEvts, 1) * rowH + gap * 2;
    const totalW = numCols * colW + (numCols - 1) * gap + edge * 2;

    // Starred legend UNDER the grid, one line per group. The week image has no
    // room for a 64-server list in each of seven cells, so the same split the
    // page and the text export use applies here: the legend carries the servers,
    // the day carries the group. The dates are NOT repeated — each day card is
    // tagged, so a second listing is the same fact in a form that has to be
    // cross-referenced against the grid before it means anything.
    //
    // The server numbers WRAP rather than being squeezed into one line. Passing a
    // maxWidth to fillText does not clip, it condenses the glyphs horizontally —
    // and a 23-server list on a two-column image compresses to about a third of
    // its natural width, which is unreadable for the one thing on the image an
    // officer has to copy accurately.
    const legendLineH = 18;
    const starredLegend = [];
    if (starred.configured) {
        const measure = document.createElement('canvas').getContext('2d');
        measure.font = '13px ' + font;
        const listMaxW = totalW - edge * 2 - 20;
        for (let group = 1; group <= 3; group++) {
            if (!dates.some(x => starredGroupOn(x) === group)) continue;
            starredLegend.push({
                group,
                lines: wrapNoteLines(measure, X.serverList(group), listMaxW),
            });
        }
    }
    // One line for the heading plus however many the list wrapped to, and each
    // group gets a tinted box of its own: 12px of padding and 8px of separation.
    const legendBoxPad = 12;
    const legendBoxGap = 8;
    const legendLines = starredLegend.reduce((n, e) => n + 1 + e.lines.length, 0);
    const legendH = legendLines
        ? legendLines * legendLineH + starredLegend.length * (legendBoxPad + legendBoxGap) + gap
        : 0;

    const gridH  = ROWS.length * colH + (ROWS.length - 1) * rowGap;
    // One footnote line under everything: every date and time is server time
    // (owner, 2026-12-06), instead of an "ST" after each time.
    const footH = 20;
    const totalH = edge + gridH + (legendH ? rowGap + legendH : 0) + footH + edge;

    const canvas = document.getElementById('schedule-canvas');
    canvas.width  = totalW;
    canvas.height = totalH;

    const ctx = canvas.getContext('2d');

    // ── Page background ────────────────────────────────────────────────────
    const pageBg = ctx.createLinearGradient(0, 0, 0, totalH);
    pageBg.addColorStop(0, C.pageBg1);
    pageBg.addColorStop(1, C.pageBg2);
    ctx.fillStyle = pageBg;
    ctx.fillRect(0, 0, totalW, totalH);

    // ── Draw one day column ────────────────────────────────────────────────
    function drawDayColumn(d, colIdx, rowIdx) {
        // Centre any row that has fewer columns than numCols
        const rowLen = ROWS[rowIdx].length;
        const missingCols = numCols - rowLen;
        const xOff = missingCols > 0 ? Math.round(missingCols * (colW + gap) / 2) : 0;
        const x = edge + colIdx * (colW + gap) + xOff;
        const y = edge + rowIdx * (colH + rowGap);

        // Card body
        ctx.fillStyle = C.cardBg;
        roundRect(ctx, x, y, colW, colH, 10);
        ctx.fill();
        ctx.strokeStyle = C.cardBorder;
        ctx.lineWidth = 1.5;
        roundRect(ctx, x, y, colW, colH, 10);
        ctx.stroke();

        // Server event strip (above header)
        const seBanners = serverEvents.filter(e =>
            getServerEventOccurrencesInWeek(e, dates).has(d));
        ctx.fillStyle = C.bannerBg;
        roundRect(ctx, x, y, colW, banH, [10, 10, 0, 0]);
        ctx.fill();
        if (seBanners.length) {
            ctx.fillStyle = C.bannerText;
            ctx.textAlign = 'center';
            // One server event per line — full name, dropping to the short name
            // only when that single event overflows the column. The block is
            // vertically centred within the uniform strip.
            const bAvailW = colW - 10;
            const blockH  = seBanners.length * banLineH;
            let by = y + (banH - blockH) / 2 + banLineH - 4;
            seBanners.forEach(e => {
                const name = e.icon + ' ' + X.seName(e);
                setFittedFont(ctx, '600', 11, name, bAvailW);
                ctx.fillText(name, x + colW / 2, by, bAvailW);
                by += banLineH;
            });
        }

        // Header — accent gradient
        const hdrY = y + banH + gap;
        const hdrGrad = ctx.createLinearGradient(x, hdrY, x + colW, hdrY);
        hdrGrad.addColorStop(0, C.hdrBg1);
        hdrGrad.addColorStop(1, C.hdrBg2);
        ctx.fillStyle = hdrGrad;
        roundRect(ctx, x + 4, hdrY, colW - 8, hdrH, 6);
        ctx.fill();

        // Date
        ctx.fillStyle = C.dateText;
        setFittedFont(ctx, 'bold', 15, X.date(d), colW - 12);
        ctx.textAlign = 'center';
        ctx.fillText(X.date(d), x + colW / 2, hdrY + 20, colW - 12);

        // Season day (small, under date)
        const seDay = dayOfSeason(d);
        const hasSeasonInfo = seDay !== null && settings.current_season;
        if (hasSeasonInfo) {
            ctx.fillStyle = C.seasonText;
            setFittedFont(ctx, '', 11, X.seasonDay(settings.current_season, seDay), colW - 12);
            ctx.fillText(X.seasonDay(settings.current_season, seDay), x + colW / 2, hdrY + 36, colW - 12);
        }

        // VS theme, then the starred group tag on the bottom line when there is one.
        const grpToday = starredGroupOn(d);
        const vs = X.vs(d);
        ctx.fillStyle = 'rgba(255,255,255,0.80)';
        const vsText = vs.icon + ' ' + vs.label;
        setFittedFont(ctx, '', 11, vsText, colW - 12);
        const vsBaseY = grpToday
            ? hdrY + (hasSeasonInfo ? 52 : 44)
            : (hasSeasonInfo ? hdrY + hdrH - 10 : hdrY + hdrH - 8);
        ctx.fillText(vsText, x + colW / 2, vsBaseY, colW - 12);

        if (grpToday) {
            // A white pill so the group reads as its colour on the accent header,
            // where coloured text alone is legible in one theme and muddy in the
            // other.
            const tagText = STARRED_ICON + ' ' + X.group(grpToday);
            setFittedFont(ctx, 'bold', 11, tagText, colW - 28);
            const tagW  = Math.min(ctx.measureText(tagText).width, colW - 28);
            const pillH = 16;
            const pillW = tagW + 16;
            const pillY = hdrY + hdrH - pillH - 3;
            ctx.fillStyle = '#ffffff';
            roundRect(ctx, x + (colW - pillW) / 2, pillY, pillW, pillH, pillH / 2);
            ctx.fill();
            ctx.fillStyle = STARRED_PILL_INK[grpToday] || '#333333';
            ctx.textAlign = 'center';
            ctx.fillText(tagText, x + colW / 2, pillY + 12, colW - 28);
        }

        // Divider below header
        const divY = hdrY + hdrH + 4;
        ctx.strokeStyle = C.divider;
        ctx.lineWidth = 1;
        ctx.beginPath();
        ctx.moveTo(x + 8, divY);
        ctx.lineTo(x + colW - 8, divY);
        ctx.stroke();

        // The day's events, Desert Storm battles among them (server order).
        const allImgEntries = shareableEvents().filter(e => e.event_date === d);

        const nameAvailW = colW - padX * 2 - timeW - 6;

        let evtY = divY + rowH - 6;
        allImgEntries.forEach(entry => {
            ctx.font = '12px ' + font;

            // Desert Storm battles in amber, everything else in the event colour.
            const storm = isStormEvent(entry);
            const name  = imageEventName(entry, X);
            ctx.fillStyle = storm ? C.stormText : C.evtName;
            ctx.textAlign = 'left';
            setFittedFont(ctx, '', 12, name, nameAvailW);
            ctx.fillText(name, x + padX, evtY, nameAvailW);
            ctx.font = '12px ' + font;
            ctx.fillStyle = storm ? C.stormText : C.evtTime;
            ctx.textAlign = 'right';
            ctx.fillText(entry.all_day ? X.allDay() : formatTime(entry.event_time), x + colW - padX, evtY);

            evtY += rowH;
        });
    }

    ROWS.forEach((row, rowIdx) => row.forEach((dayIdx, colIdx) => drawDayColumn(dates[dayIdx], colIdx, rowIdx)));

    if (starredLegend.length) {
        ctx.textAlign = 'left';
        const grpColor = { 1: C.grp1, 2: C.grp2, 3: C.grp3 };
        const grpBg    = { 1: C.grp1Bg, 2: C.grp2Bg, 3: C.grp3Bg };
        let boxY = edge + gridH + rowGap;

        starredLegend.forEach(entry => {
            const boxH = (1 + entry.lines.length) * legendLineH + legendBoxPad;

            // A tinted box per group, so a list of bare numbers is tied to its
            // colour by more than a heading four lines up.
            ctx.fillStyle = grpBg[entry.group] || C.cardBg;
            roundRect(ctx, edge, boxY, totalW - edge * 2, boxH, 8);
            ctx.fill();
            ctx.strokeStyle = grpColor[entry.group] || C.divider;
            ctx.lineWidth = 1.5;
            roundRect(ctx, edge, boxY, totalW - edge * 2, boxH, 8);
            ctx.stroke();

            let ly = boxY + legendBoxPad / 2 + 13;
            ctx.font = 'bold 13px ' + font;
            ctx.fillStyle = grpColor[entry.group] || C.evtName;
            ctx.fillText(STARRED_ICON + ' ' + X.group(entry.group), edge + 10, ly);
            ly += legendLineH;

            // Full-strength body text, not the muted tone: these numbers are the
            // one thing on the image that gets copied, so they are the last place
            // to spend contrast. No maxWidth either — see where starredLegend is
            // built.
            ctx.font = '13px ' + font;
            ctx.fillStyle = C.evtName;
            entry.lines.forEach(line => {
                ctx.fillText(line, edge + 10, ly);
                ly += legendLineH;
            });

            boxY += boxH + legendBoxGap;
        });
    }

    drawServerTimeNote(ctx, X, totalW / 2, totalH - edge - 4, totalW - edge * 2, C);
}

// The picture's footnote: dates and times are server time. Small and muted, centred.
function drawServerTimeNote(ctx, X, cx, baseline, maxW, C) {
    const note = X.serverTimeNote();
    ctx.fillStyle = C.evtTime;
    ctx.textAlign = 'center';
    setFittedFont(ctx, 'italic', 11, note, maxW);
    ctx.fillText(note, cx, baseline, maxW);
}

// ── Canvas: Day Card ──────────────────────────────────────────────────────────

function drawDayCard(dateStr, X = IMG_EN) {
    lastDraw = { fn: drawDayCard, args: [dateStr, X] };

    // ── Palette — reads current theme tokens at draw time ─────────────────
    const C = getCanvasPalette();

    const font  = 'Segoe UI, Tahoma, Verdana, sans-serif';
    const pad   = 32;  // horizontal padding inside card
    const vs    = X.vs(dateStr);
    const seDay = dayOfSeason(dateStr);
    const dates     = weekDates(currentWeekStart);
    const seBanners = serverEvents.filter(e => getServerEventOccurrencesInWeek(e, dates).has(dateStr));
    const dayEvts = shareableEvents().filter(e => e.event_date === dateStr);

    // ── Dynamic height ─────────────────────────────────────────────────────
    const hdrH    = 80;
    const banLineH = 18;   // one line per server event in the banner
    const banRectH = seBanners.length * banLineH + 8;
    const banH    = seBanners.length ? banRectH + 6 : 0;
    const evtRowH = 28;
    const noteLineH = 15;
    // ── Card width: 600, grown for this day's strings up to W_MAX ──────────
    const W_MAX = 720;
    const mctx = document.createElement('canvas').getContext('2d');
    const subLine = [vs.icon + ' ' + vs.label]
        .concat(seDay !== null && settings.current_season ? [X.seasonDay(settings.current_season, seDay)] : [])
        .join('   ');
    // The time column fits the widest thing drawn in it.
    const dayTimeW = Math.ceil(Math.max(
        textNeed(mctx, '', 13, '00:00', 0),
        dayEvts.some(e => e.all_day) ? textNeed(mctx, '', 13, X.allDay(), 0) : 0)) + 8;
    let needW = 600;
    needW = Math.max(needW, textNeed(mctx, 'bold', 24, X.date(dateStr), pad * 2), textNeed(mctx, '', 13, subLine, pad * 2));
    dayEvts.forEach(e => { needW = Math.max(needW, textNeed(mctx, '', 14, imageEventName(e, X), pad * 2 + dayTimeW + 8)); });
    seBanners.forEach(e => { needW = Math.max(needW, textNeed(mctx, '600', 12, e.icon + ' ' + X.seName(e), pad * 2 + 10)); });
    if (isDSRegMarkerDay(dateStr)) needW = Math.max(needW, textNeed(mctx, '600', 12, X.dsReg(), pad * 2));
    const W = Math.min(W_MAX, Math.ceil(needW));
    const noteMaxW = W - pad * 2 - 20;

    // Temporary context to measure note line wrapping before drawing
    const _tmpCanvas = document.createElement('canvas');
    const _tmpCtx = _tmpCanvas.getContext('2d');
    _tmpCtx.font = '11px ' + font;
    function countNoteLines(evt) {
        if (!evt.notes) return 0;
        return wrapNoteLines(_tmpCtx, X.note(evt), noteMaxW).length;
    }

    let eventsH = dayEvts.reduce((s, e) => s + evtRowH + countNoteLines(e) * noteLineH, 0);
    if (!dayEvts.length) eventsH = evtRowH; // "No events" placeholder

    // The day card gets the FULL server list — it is one day on a big canvas, so
    // it has room the week image does not. Measured before drawing, because the
    // list wraps and the canvas height has to be known up front.
    const starredGroupToday = starredGroupOn(dateStr);
    const starredLines = starredGroupToday
        ? wrapNoteLines(_tmpCtx, STARRED_ICON + ' ' + X.shiny(X.group(starredGroupToday), X.serverList(starredGroupToday)), noteMaxW)
        : [];
    const starredH = starredLines.length ? starredLines.length * noteLineH + 14 : 0;

    // Not in the WEEK image: seven columns already carry the storm entries, and a
    // line repeated under one of them is noise at that size. The day card has the
    // room, and is the export an officer sends on the day it matters.
    const showRegMarker = isDSRegMarkerDay(dateStr);
    const regMarkerH = showRegMarker ? noteLineH + 10 : 0;

    const noteH = 20;   // the server-time footnote
    const H = 16 + hdrH + 12 + eventsH + starredH + regMarkerH + banH + noteH + 24;
    const canvas = document.getElementById('schedule-canvas');
    canvas.width  = W;
    canvas.height = Math.max(H, 220);

    const ctx = canvas.getContext('2d');

    // ── Background ─────────────────────────────────────────────────────────
    const bgGrad = ctx.createLinearGradient(0, 0, 0, canvas.height);
    bgGrad.addColorStop(0, C.pageBg1);
    bgGrad.addColorStop(1, C.pageBg2);
    ctx.fillStyle = bgGrad;
    ctx.fillRect(0, 0, W, canvas.height);

    // ── Outer card ─────────────────────────────────────────────────────────
    ctx.fillStyle = C.cardBg;
    roundRect(ctx, 12, 12, W - 24, canvas.height - 24, 12);
    ctx.fill();
    ctx.strokeStyle = C.cardBorder;
    ctx.lineWidth = 1.5;
    roundRect(ctx, 12, 12, W - 24, canvas.height - 24, 12);
    ctx.stroke();

    // ── Header band ────────────────────────────────────────────────────────
    const hdrGrad = ctx.createLinearGradient(12, 0, W - 12, 0);
    hdrGrad.addColorStop(0, C.hdrBg1);
    hdrGrad.addColorStop(1, C.hdrBg2);
    ctx.fillStyle = hdrGrad;
    roundRect(ctx, 12, 12, W - 24, hdrH, [12, 12, 0, 0]);
    ctx.fill();

    // Date
    ctx.fillStyle = C.hdrText;
    ctx.font = 'bold 24px ' + font;
    ctx.textAlign = 'center';
    ctx.fillText(X.date(dateStr), W / 2, 12 + 32);

    // Season + VS theme row
    const subParts = [];
    if (seDay !== null && settings.current_season) {
        subParts.push(X.seasonDay(settings.current_season, seDay));
    }
    subParts.unshift(vs.icon + ' ' + vs.label);
    ctx.fillStyle = 'rgba(255,255,255,0.82)';
    setFittedFont(ctx, '', 13, subParts.join('   '), W - pad * 2);
    ctx.fillText(subParts.join('   '), W / 2, 12 + 56, W - pad * 2);

    // ── Divider ────────────────────────────────────────────────────────────
    const divY = 12 + hdrH + 6;
    ctx.strokeStyle = C.divider;
    ctx.lineWidth = 1;
    ctx.beginPath();
    ctx.moveTo(pad, divY);
    ctx.lineTo(W - pad, divY);
    ctx.stroke();

    // ── Events ─────────────────────────────────────────────────────────────
    const nameAvailW = W - pad * 2 - dayTimeW - 8;

    let y = divY + 20;

    if (!dayEvts.length) {
        ctx.fillStyle = C.evtTime;
        ctx.font = '13px ' + font;
        ctx.textAlign = 'center';
        ctx.fillText(X.noEvents(), W / 2, y);
        y += evtRowH;
    }

    dayEvts.forEach(entry => {
        ctx.font = '14px ' + font;

        if (isStormEvent(entry)) {
            // Desert Storm — amber text, same row layout as regular events
            const name = imageEventName(entry, X);
            ctx.fillStyle = C.stormText;
            ctx.textAlign = 'left';
            setFittedFont(ctx, '', 14, name, nameAvailW);
            ctx.fillText(name, pad, y, nameAvailW);
            ctx.font = '13px ' + font;
            ctx.textAlign = 'right';
            ctx.fillText(entry.all_day ? X.allDay() : formatTime(entry.event_time), W - pad, y);
        } else {
            // Regular event
            const name = imageEventName(entry, X);
            ctx.fillStyle = C.evtName;
            ctx.textAlign = 'left';
            setFittedFont(ctx, '', 14, name, nameAvailW);
            ctx.fillText(name, pad, y, nameAvailW);
            ctx.fillStyle = C.evtTime;
            ctx.font = '13px ' + font;
            ctx.textAlign = 'right';
            ctx.fillText(entry.all_day ? X.allDay() : formatTime(entry.event_time), W - pad, y);

            if (entry.notes) {
                y += evtRowH;
                ctx.fillStyle = C.notesText;
                ctx.font = '11px ' + font;
                ctx.textAlign = 'left';
                const noteLines = wrapNoteLines(ctx, X.note(entry), noteMaxW);
                noteLines.forEach((line, li) => {
                    ctx.fillText(line, pad + 20, y - 4 + li * noteLineH);
                });
                y += noteLines.length * noteLineH;
                return;
            }
        }

        y += evtRowH;
    });

    // ── Desert Storm registration marker ───────────────────────────────────
    if (showRegMarker) {
        ctx.fillStyle = C.stormText;
        setFittedFont(ctx, '600', 12, X.dsReg(), W - pad * 2);
        ctx.textAlign = 'left';
        ctx.fillText(X.dsReg(), pad, y + 4, W - pad * 2);
        y += regMarkerH;
    }

    // ── Starred missions ───────────────────────────────────────────────────
    if (starredLines.length) {
        ctx.fillStyle = C.notesText;
        ctx.font = '11px ' + font;
        ctx.textAlign = 'left';
        starredLines.forEach((line, li) => {
            ctx.fillText(line, pad, y + 6 + li * noteLineH);
        });
        y += starredH;
    }

    // ── Server event banner (bottom) ───────────────────────────────────────
    if (seBanners.length) {
        ctx.fillStyle = C.bannerBg;
        roundRect(ctx, pad, y, W - pad * 2, banRectH, 5);
        ctx.fill();
        ctx.fillStyle = C.bannerText;
        ctx.textAlign = 'center';
        // One server event per line, always by its full name (see setFittedFont).
        const bAvailW = W - pad * 2 - 10;
        let by = y + 13;
        seBanners.forEach(e => {
            const full = e.icon + ' ' + X.seName(e);
            setFittedFont(ctx, '600', 12, full, bAvailW);
            ctx.fillText(full, W / 2, by, bAvailW);
            by += banLineH;
        });
    }

    drawServerTimeNote(ctx, X, W / 2, canvas.height - 24, W - pad * 2, C);
}

// ── Canvas helper: rounded rect ───────────────────────────────────────────────

// Split notes text into canvas-renderable lines, respecting \n and maxW.
// ctx must have the desired font set before calling.
function wrapNoteLines(ctx, text, maxW) {
    const lines = [];
    for (const paragraph of text.split('\n')) {
        if (paragraph === '') { lines.push(''); continue; }
        // A "word" wider than the whole line is broken by character. Languages written
        // without spaces (Japanese, Chinese, Thai) are one long word to a split on ' ',
        // and the note lines are drawn without a maxWidth, so they would run off the card.
        const words = [];
        for (const word of paragraph.split(' ')) {
            if (ctx.measureText(word).width <= maxW) { words.push(word); continue; }
            let piece = '';
            for (const ch of word) {
                if (piece && ctx.measureText(piece + ch).width > maxW) { words.push(piece); piece = ''; }
                piece += ch;
            }
            if (piece) words.push(piece);
        }
        let current = '';
        for (const word of words) {
            const test = current ? current + ' ' + word : word;
            if (ctx.measureText(test).width > maxW && current) {
                lines.push(current);
                current = word;
            } else {
                current = test;
            }
        }
        if (current) lines.push(current);
    }
    return lines;
}

// r can be a number (uniform) or [tl, tr, br, bl]
function roundRect(ctx, x, y, w, h, r) {
    let tl, tr, br, bl;
    if (Array.isArray(r)) {
        [tl, tr, br, bl] = r;
    } else {
        tl = tr = br = bl = r;
    }
    ctx.beginPath();
    ctx.moveTo(x + tl, y);
    ctx.lineTo(x + w - tr, y);
    ctx.quadraticCurveTo(x + w, y,     x + w,      y + tr);
    ctx.lineTo(x + w,      y + h - br);
    ctx.quadraticCurveTo(x + w, y + h, x + w - br, y + h);
    ctx.lineTo(x + bl,     y + h);
    ctx.quadraticCurveTo(x,     y + h, x,          y + h - bl);
    ctx.lineTo(x,          y + tr);
    ctx.quadraticCurveTo(x,     y,     x + tl,     y);
    ctx.closePath();
}

// ── Theme adaptation ──────────────────────────────────────────────────────────

window.addEventListener('themechange', () => {
    if (lastDraw) lastDraw.fn(...lastDraw.args);
});

// ── Init ──────────────────────────────────────────────────────────────────────

async function init() {
    // Event Types and Settings are permission-gated in the template; a hash naming an
    // absent tab falls back to Schedule (tabs.js's permission guard).
    Tabs.init({ hash: true, defaultTab: 'schedule' });

    // Parallel fetches
    const [settingsRes, typesRes, serverEventsRes] = await Promise.all([
        fetch('/api/settings').catch(() => null),
        fetch('/api/schedule/event-types').catch(() => null),
        fetch('/api/schedule/server-events').catch(() => null),
    ]);

    try { settings = settingsRes && settingsRes.ok ? await settingsRes.json() : {}; } catch (err) { console.error('init:', err); settings = {}; }
    try { eventTypes     = typesRes && typesRes.ok ? await typesRes.json() : []; } catch (err) { console.error('init:', err); eventTypes = []; }
    try { serverEvents   = serverEventsRes && serverEventsRes.ok ? await serverEventsRes.json() : []; } catch (err) { console.error('init:', err); serverEvents = []; }

    renderEventTypes();
    renderServerEvents();
    updateSeasonSubtitle();

    if (CAN_MANAGE) {
        populateSettingsForm();
    }

    currentWeekStart = currentGameMonday();
    await Promise.all([loadWeek(), loadImageTranslations()]);

    bindEvents();
    if (CAN_MANAGE && window.ScheduleTranslationsTab) window.ScheduleTranslationsTab.init();
}

// ── Picture preview: language, downloads, notes (private-docs 347) ───────────

// What the preview is showing: the week image, or one day's card.
let preview = { mode: 'week', date: '' };
let previewSeq = 0;

// An in-game announcement holds this many pictures.
const ANNOUNCEMENT_PICTURES = 4;

function imageLangName(code) {
    try { return new Intl.DisplayNames(['en'], { type: 'language' }).of(code) || code; } catch { return code; }
}

// English plus the alliance's languages; hidden while there are none.
function populateImageLangSelect() {
    const sel = document.getElementById('image-lang');
    const langs = imgTrans.languages || [];
    const keep = sel.value;
    sel.replaceChildren();
    ['en', ...langs].forEach(code => {
        const opt = document.createElement('option');
        opt.value = code;
        opt.textContent = code === 'en' ? 'English' : imageLangName(code);
        sel.appendChild(opt);
    });
    sel.value = ['en', ...langs].includes(keep) ? keep : 'en';
    document.getElementById('image-lang-row').classList.toggle('hidden', !langs.length);
    const all = document.getElementById('btn-download-all');
    all.classList.toggle('hidden', !langs.length);
    all.lastElementChild.textContent = 'Download all languages (' + (langs.length + 1) + ')';
}

function previewEvents() {
    return preview.mode === 'day' ? shareableEvents().filter(e => e.event_date === preview.date) : [];
}

function drawPreview(X) {
    if (preview.mode === 'day') drawDayCard(preview.date, X);
    else drawWeekImage(X);
}

async function renderPreview() {
    populateImageLangSelect();
    const lang = document.getElementById('image-lang').value || 'en';
    const seq = ++previewSeq;
    const X = await prepareImageContext(lang, previewEvents());
    if (seq !== previewSeq) return;   // a newer render started while notes were fetched
    drawPreview(X);
    renderMissing(X);
    renderNoteOverrides(X);
}

// Says what the picture still shows in English. A picture with three English words in
// it looks finished to everyone who can't read the rest.
function renderMissing(X) {
    const el = document.getElementById('image-missing');
    el.replaceChildren();
    if (X.lang === 'en' || !X.missing.size) { el.classList.add('hidden'); return; }
    const list = [...X.missing];
    el.append('Shown in English (' + imageLangName(X.lang) + ' missing): '
        + list.slice(0, 10).join(', ') + (list.length > 10 ? ' and ' + (list.length - 10) + ' more' : '') + '. ');
    const tab = document.querySelector('.tab-btn[data-tab="translations"]');
    if (tab) {
        const link = document.createElement('button');
        link.type = 'button';
        link.className = 'btn btn-ghost btn-sm';
        link.textContent = 'Add translations';
        link.addEventListener('click', () => tab.click());
        el.appendChild(link);
    }
    el.classList.remove('hidden');
}

// Day Card in another language, for managers: each note with its translation, editable.
// Saving stores an override written for these exact notes; edit the note and the
// override stops applying, rather than captioning the new note with the old words.
function renderNoteOverrides(X) {
    const wrap = document.getElementById('note-overrides');
    wrap.replaceChildren();
    const evts = previewEvents().filter(e => (e.notes || '').trim());
    if (!CAN_MANAGE || X.lang === 'en' || !evts.length) { wrap.classList.add('hidden'); return; }
    const head = document.createElement('h4');
    head.textContent = 'Notes in ' + imageLangName(X.lang);
    wrap.appendChild(head);
    evts.forEach(evt => {
        const row = document.createElement('div');
        row.className = 'note-override-row';
        const label = document.createElement('div');
        label.className = 'note-override-label';
        label.textContent = evt.type_icon + ' ' + evt.type_name + ' — ' + evt.notes;
        const input = document.createElement('textarea');
        input.className = 'form-input';
        input.rows = 2;
        input.lang = X.lang;
        input.value = X.note(evt) === evt.notes ? '' : X.note(evt);
        input.placeholder = 'Translation of the note';
        const save = document.createElement('button');
        save.className = 'btn btn-secondary btn-sm';
        save.replaceChildren(svgIcon('device-floppy', 14), document.createTextNode(' Save'));
        save.addEventListener('click', async () => {
            const res = await fetch('/api/schedule/translations', {
                method: 'PUT', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ entries: [{ lang: X.lang, kind: 'note', ref: String(evt.id), value: input.value, status: 'confirmed' }] }),
            });
            if (!res.ok) { showToast('Could not save the note.', 'error'); return; }
            showToast(input.value.trim() ? 'Note translation saved.' : 'Override cleared; the machine translation is used.');
            await loadImageTranslations();
            renderPreview();
        });
        row.append(label, input, save);
        wrap.appendChild(row);
    });
    wrap.classList.remove('hidden');
}

function downloadCanvas(lang) {
    const canvas = document.getElementById('schedule-canvas');
    const a = document.createElement('a');
    a.download = (preview.mode === 'day' ? 'daycard-' + preview.date : 'schedule-' + currentWeekStart) + '-' + lang + '.png';
    a.href = canvas.toDataURL('image/png');
    a.click();
}

// One picture per language, English first, in the alliance's order. A phone may ask
// once to allow several downloads. Past four pictures it warns — an announcement holds
// four — but downloads them all anyway.
async function downloadAllLanguages() {
    const langs = ['en', ...(imgTrans.languages || [])];
    if (langs.length > ANNOUNCEMENT_PICTURES) {
        showToast('That is ' + langs.length + ' pictures; an in-game announcement holds ' + ANNOUNCEMENT_PICTURES + '.', 'error', 7000);
    }
    const btn = document.getElementById('btn-download-all');
    btn.disabled = true;
    const seq = ++previewSeq;
    try {
        for (const lang of langs) {
            const X = await prepareImageContext(lang, previewEvents());
            drawPreview(X);
            downloadCanvas(lang);
            await new Promise(r => setTimeout(r, 350));
        }
    } finally {
        btn.disabled = false;
        if (seq === previewSeq) renderPreview();
    }
}

// ── Event binding ─────────────────────────────────────────────────────────────

function bindEvents() {
    // Week navigation — prev/next always move by a full week (all 7 days are
    // shown via the fluid reflow grid; there is no single-day mobile mode).
    document.getElementById('btn-prev-week').addEventListener('click', async () => {
        currentWeekStart = addDays(currentWeekStart, -7);
        await loadWeek();
    });
    document.getElementById('btn-next-week').addEventListener('click', async () => {
        currentWeekStart = addDays(currentWeekStart, 7);
        await loadWeek();
    });
    document.getElementById('btn-today').addEventListener('click', async () => {
        currentWeekStart = currentGameMonday();
        await loadWeek();
    });

    // Output buttons
    document.getElementById('btn-text-output').addEventListener('click', () => {
        const sec = document.getElementById('text-output-section');
        const canvasSec = document.getElementById('canvas-section');
        canvasSec.classList.add('hidden');
        sec.classList.toggle('hidden');
        if (!sec.classList.contains('hidden')) {
            document.getElementById('text-output').value = buildTextOutput();
        }
    });

    document.getElementById('btn-copy-text').addEventListener('click', () => {
        const ta = document.getElementById('text-output');
        ta.select();
        document.execCommand('copy');
    });

    document.getElementById('btn-close-text').addEventListener('click', () => {
        document.getElementById('text-output-section').classList.add('hidden');
    });

    function showWeekImage() {
        const sec = document.getElementById('canvas-section');
        const title = document.getElementById('canvas-section-title');
        title.dataset.mode = 'week';
        title.replaceChildren(svgIcon('photo', 16), document.createTextNode(' Week Image'));
        document.getElementById('text-output-section').classList.add('hidden');
        sec.classList.remove('hidden');
        preview = { mode: 'week', date: currentWeekStart };
        renderPreview();
    }

    document.getElementById('btn-week-image').addEventListener('click', showWeekImage);

    document.getElementById('week-image-cols').addEventListener('change', () => {
        if (!document.getElementById('canvas-section').classList.contains('hidden') &&
            document.getElementById('canvas-section-title').dataset.mode === 'week') {
            renderPreview();
        }
    });

    document.getElementById('image-lang').addEventListener('change', renderPreview);
    document.getElementById('btn-download-all').addEventListener('click', downloadAllLanguages);

    initAnnouncement();

    document.getElementById('btn-day-card').addEventListener('click', () => {
        const dateStr = document.getElementById('day-picker').value;
        const sec = document.getElementById('canvas-section');
        const title = document.getElementById('canvas-section-title');
        title.dataset.mode = 'day';
        title.replaceChildren(svgIcon('calendar', 16), document.createTextNode(' Day Card – ' + formatDateShort(dateStr)));
        document.getElementById('text-output-section').classList.add('hidden');
        sec.classList.remove('hidden');
        preview = { mode: 'day', date: dateStr };
        renderPreview();
    });

    document.getElementById('btn-close-canvas').addEventListener('click', () => {
        document.getElementById('canvas-section').classList.add('hidden');
    });

    document.getElementById('btn-download-png').addEventListener('click', () => {
        downloadCanvas(document.getElementById('image-lang').value || 'en');
    });

    // Event modal
    document.getElementById('event-form').addEventListener('submit', saveEvent);
    document.getElementById('btn-close-event-modal').addEventListener('click', () => {
        document.getElementById('event-modal').style.display = '';
    });
    document.getElementById('event-type-select').addEventListener('change', updateEventModalForType);

    // Event type modal
    if (CAN_MANAGE) {
        document.getElementById('btn-add-event-type')?.addEventListener('click', openAddEventTypeModal);
    }
    document.getElementById('event-type-form').addEventListener('submit', saveEventType);
    document.getElementById('btn-close-event-type-modal').addEventListener('click', () => {
        document.getElementById('event-type-modal').style.display = '';
    });

    // Server event modal
    if (CAN_MANAGE) {
        document.getElementById('btn-add-server-event')?.addEventListener('click', openAddServerEventModal);
    }
    document.getElementById('server-event-form').addEventListener('submit', saveServerEvent);
    document.getElementById('se-repeat').addEventListener('change', updateServerEventRepeatUI);
    document.getElementById('btn-close-server-event-modal').addEventListener('click', () => {
        document.getElementById('server-event-modal').style.display = '';
    });

    // Settings tab (manage only)
    if (CAN_MANAGE) {
        document.getElementById('btn-save-settings')?.addEventListener('click', saveSettings);
        document.getElementById('btn-generate')?.addEventListener('click', generateEvents);

        document.querySelectorAll('input[name="zs-mode"]').forEach(radio => {
            radio.addEventListener('change', () => updateZSModeUI(radio.value));
        });
    }

    // Flatpickr: time picker for event time field
    ['input', 'change'].forEach(ev =>
        document.getElementById('event-date-input').addEventListener(ev, checkEventDayRule));

    const timeFp = flatpickr('#event-time-input', {
        enableTime: true,
        noCalendar: true,
        dateFormat: 'H:i',
        time_24hr: true,
        minuteIncrement: 30,
        allowInput: true,
    });

    // Wire All Day toggle to also disable/enable flatpickr
    document.getElementById('event-allday-input').addEventListener('change', e => {
        const timeInput = document.getElementById('event-time-input');
        timeInput.disabled = e.target.checked;
        if (e.target.checked) { timeFp.clear(); }
    });

    // Flatpickr: time pickers for the settings default times
    ['#set-mg-time', '#set-zs-time', '#set-announce-start', '#set-announce-end'].forEach(sel => {
        flatpickr(sel, {
            enableTime: true,
            noCalendar: true,
            dateFormat: 'H:i',
            time_24hr: true,
            minuteIncrement: 30,
            allowInput: true,
        });
    });

    // Flatpickr: season start date — Mondays only
    flatpickr('#set-season-start', {
        dateFormat: 'Y-m-d',
        disable: [d => d.getDay() !== 1],  // 1 = Monday
        allowInput: true,
    });

    // Close modals on backdrop click
    ['event-modal', 'event-type-modal', 'server-event-modal'].forEach(id => {
        const modal = document.getElementById(id);
        if (modal) {
            modal.addEventListener('click', e => {
                if (e.target === modal) modal.style.display = '';
            });
        }
    });
}

// ── Boot ──────────────────────────────────────────────────────────────────────
document.addEventListener('DOMContentLoaded', init);


// ── Announcement ──────────────────────────────────────────────────────────────
//
// One button that prints what the schedule already knows, instead of an officer
// reading the grid and retyping it.
//
// The SELECTION is not done here. The server decides which events fall in the
// window — including the awkward case where the window wraps past midnight and
// reaches into the next game day — and hands back both the events and the ones it
// left out. This function renders lines and fills a template.

// The game caps an announcement at 500 characters. Going over does not fail
// loudly — the tail is simply lost, and the tail is usually the starred server
// list, which is both the longest line and the one nobody can reconstruct from
// memory. So the length is checked and reported BEFORE the copy, while the
// officer can still shorten it, rather than after it is on the clipboard.
const ANNOUNCEMENT_MAX_CHARS = 500;

function announcementLine(ev) {
    let line = '';
    if (ev.level != null) line += 'Lvl ' + ev.level + ' ';
    line += ev.type_name;
    // Two Desert Storm battles can share a date — one per task force.
    if (ev.task_force) line += ' TF ' + ev.task_force;
    line += ev.all_day ? ' — all day' : ' @ ' + formatTime(ev.time) + ' ST';
    return line;
}

// Says which events were left out and why. A post that is quietly missing an
// event is indistinguishable from a correct one, and re-reading the grid to check
// is the work this button exists to remove.
function renderAnnounceDropped(dropped) {
    const el = document.getElementById('announce-status');
    if (!el) return;
    if (!dropped || !dropped.length) { el.textContent = ''; return; }
    el.textContent = 'Not announced: ' + dropped
        .map(d => d.type_name + ' ' + formatTime(d.time) + ' (' + d.reason + ')')
        .join('; ');
}

async function runAnnouncement() {
    const date = document.getElementById('day-picker').value || todayGameDate();
    document.getElementById('announce-status').textContent = '';

    let data;
    try {
        const res = await fetch('/api/schedule/announcement?date=' + encodeURIComponent(date));
        if (!res.ok) throw new Error();
        data = await res.json();
    } catch (err) {
        console.error('runAnnouncement:', err);
        showToast('Could not work out the announcement for that day.', 'error');
        return;
    }

    // The template lives in Comms and its fetch is gated on view_comms, which is a
    // different permission from the one that got the officer onto this page. A
    // 403 here is therefore a real and likely case, and it must not be reported as
    // a missing template — that would send someone hunting for a row that is there.
    let template;
    try {
        const res = await fetch('/api/comms/templates/slug/nightly_events');
        if (res.status === 403) {
            showToast('Announcing needs permission to view Comms templates — ask an admin.', 'error', 8000);
            return;
        }
        if (!res.ok) throw new Error();
        template = await res.json();
    } catch (err) {
        console.error('runAnnouncement:', err);
        showToast('The "Daily events" template is missing — check Comms → Templates.', 'error');
        return;
    }

    renderAnnounceDropped(data.dropped);

    const events = (data.events || []).map(announcementLine).join('\n');
    // All three are supplied whether or not the template uses them:
    // copyWithVariables skips a prefilled name whose placeholder is absent, so
    // offering all three gives "neither / today / tomorrow / both" for free.
    const vars = {
        events: events || 'Nothing scheduled.',
        starred_today: data.starred_today || '',
        starred_tomorrow: data.starred_tomorrow || '',
    };

    warnIfAnnouncementTooLong(applyTemplate(template.content, vars).length);

    await copyWithVariables(template.content, vars);
}

// Any variable the officer still has to fill in is left as its placeholder by
// applyTemplate, so a template with user variables is measured with those
// unexpanded — the real post is normally longer, never shorter by much. The
// message says the count rather than implying precision the check does not have.
function warnIfAnnouncementTooLong(len) {
    const el = document.getElementById('announce-status');
    if (len <= ANNOUNCEMENT_MAX_CHARS) return;

    const over = len - ANNOUNCEMENT_MAX_CHARS;
    const msg = 'Too long for the game: ' + len + ' characters, limit is '
        + ANNOUNCEMENT_MAX_CHARS + '. Trim about ' + over
        + ' or the end will be cut off in-game.';

    showToast(msg, 'error', 9000);
    if (el) el.textContent = el.textContent ? el.textContent + ' — ' + msg : msg;
}

function initAnnouncement() {
    const btn = document.getElementById('btn-announce');
    if (!btn) return;
    btn.addEventListener('click', runAnnouncement);
    // The status line describes the LAST announcement; once the day changes it would be
    // read as describing the new one.
    document.getElementById('day-picker').addEventListener('change', () => {
        document.getElementById('announce-status').textContent = '';
    });
}
