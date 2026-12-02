// schedule-translations.js — the Schedule page's Translations tab (private-docs 347).
//
// Officers keep the words the schedule PICTURES are drawn in for each extra language:
// the fixed labels (scheduleImageLabels in schedule_translations.go), every event
// type's name and every server event's name. Short codes (MG, ZS) are never
// translated — the picture falls back to the English code when a name doesn't fit.
//
// Loaded after schedule.js, whose globals it reads: `eventTypes`, `serverEvents`,
// `imgTrans` (the GET /api/schedule/translations payload) and
// loadImageTranslations(). Only managers get the tab, and only managers load this
// file's UI; reads for the renderer live in schedule.js.

(function () {
    'use strict';

    const LAYOUT = document.getElementById('layout-config');
    // Fill in missing needs a server backend. On `ondevice` installs it is disabled
    // and says why: typing and the CSV import are the way in.
    const SERVER_MODE = !!LAYOUT && !!LAYOUT.dataset.translationMode && LAYOUT.dataset.translationMode !== 'ondevice';
    const ANNOUNCEMENT_PICTURES = 4;
    const FILL_CHUNK = 100;

    let current = '';           // the language being edited
    let kindFilter = 'all';
    const dirty = new Map();    // "kind\0ref" -> {value, status}
    const sortState = { col: null, asc: true };   // catalogue order until a header is clicked

    function el(tag, props, ...children) {
        const node = document.createElement(tag);
        if (props) {
            Object.entries(props).forEach(([k, v]) => {
                if (k === 'className') node.className = v;
                else if (k === 'textContent') node.textContent = v;
                else if (k === 'style') Object.assign(node.style, v);
                else node.setAttribute(k, v);
            });
        }
        children.forEach(c => {
            if (c == null) return;
            node.appendChild(typeof c === 'string' ? document.createTextNode(c) : c);
        });
        return node;
    }

    let displayNames = null;
    try { displayNames = new Intl.DisplayNames(['en'], { type: 'language' }); } catch { /* optional */ }
    function langName(code) {
        try { return (displayNames && displayNames.of(code)) || code; } catch { return code; }
    }

    const KIND_LABEL = { label: 'Label', event_type: 'Event type', server_event: 'Server event' };

    // Every translatable string, English first, for the editor and for Fill in missing.
    function allStrings() {
        const out = [];
        (imgTrans.labels || []).forEach(l => out.push({ kind: 'label', ref: l.key, english: l.english }));
        eventTypes.forEach(t => out.push({ kind: 'event_type', ref: String(t.id), english: (t.name || '').trim() }));
        serverEvents.forEach(s => out.push({ kind: 'server_event', ref: String(s.id), english: (s.name || '').trim() }));
        return out;
    }

    function entryFor(lang, kind, ref) {
        return imgTransIndex[lang + '\0' + kind + '\0' + ref] || null;
    }

    // ── Languages ────────────────────────────────────────────────────────────

    async function saveLanguages(list) {
        const res = await fetch('/api/schedule/translations/languages', {
            method: 'PUT', headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ languages: list }),
        });
        if (!res.ok) {
            showToast((await res.text()).trim() || 'Could not save the languages.', 'error', 6000);
            return false;
        }
        await loadImageTranslations();
        renderAll();
        return true;
    }

    function renderLanguages() {
        const wrap = document.getElementById('img-lang-list');
        const langs = imgTrans.languages || [];
        wrap.replaceChildren();
        if (!langs.length) {
            wrap.appendChild(el('p', { className: 'empty-state' }, 'No extra languages yet. Pictures are drawn in English only.'));
        }
        langs.forEach((code, i) => {
            const row = el('div', { className: 'img-lang-row' },
                el('span', { className: 'img-lang-pos', textContent: String(i + 2) }),
                el('span', { className: 'img-lang-name', textContent: langName(code) }),
                el('code', { className: 'img-lang-code', textContent: code }));
            const up = el('button', { className: 'btn btn-ghost btn-sm', title: 'Move up', 'aria-label': 'Move ' + langName(code) + ' up' });
            up.appendChild(svgIcon('chevron-up', 14));
            up.disabled = i === 0;
            up.addEventListener('click', () => {
                const next = langs.slice(); [next[i - 1], next[i]] = [next[i], next[i - 1]]; saveLanguages(next);
            });
            const down = el('button', { className: 'btn btn-ghost btn-sm', title: 'Move down', 'aria-label': 'Move ' + langName(code) + ' down' });
            down.appendChild(svgIcon('chevron-down', 14));
            down.disabled = i === langs.length - 1;
            down.addEventListener('click', () => {
                const next = langs.slice(); [next[i + 1], next[i]] = [next[i], next[i + 1]]; saveLanguages(next);
            });
            const rm = el('button', { className: 'btn btn-ghost btn-sm', title: 'Remove', 'aria-label': 'Remove ' + langName(code) });
            rm.appendChild(svgIcon('x', 14));
            rm.addEventListener('click', async () => {
                const ok = await showConfirm('Stop drawing pictures in ' + langName(code) + '? Its translations are kept, so adding it back restores them.', 'Remove');
                if (ok) saveLanguages(langs.filter(l => l !== code));
            });
            row.append(el('span', { className: 'img-lang-actions' }, up, down, rm));
            wrap.appendChild(row);
        });

        const warn = document.getElementById('img-lang-warning');
        const pictures = langs.length + 1;
        warn.textContent = pictures > ANNOUNCEMENT_PICTURES
            ? 'An in-game announcement holds ' + ANNOUNCEMENT_PICTURES + ' pictures: English plus 3 languages. With '
              + langs.length + ' languages you will have ' + pictures + ' pictures to post.'
            : '';
        warn.classList.toggle('hidden', !warn.textContent);

        const sel = document.getElementById('tr-lang');
        sel.replaceChildren();
        langs.forEach(code => sel.appendChild(el('option', { value: code }, langName(code) + ' (' + code + ')')));
        if (!langs.includes(current)) current = langs[0] || '';
        sel.value = current;
        document.getElementById('tr-editor').classList.toggle('hidden', !langs.length);
    }

    async function addLanguage() {
        const input = document.getElementById('img-lang-add');
        const code = input.value.trim();
        if (!code) return;
        const langs = (imgTrans.languages || []).slice();
        langs.push(code);
        if (await saveLanguages(langs)) input.value = '';
    }

    // ── Table ────────────────────────────────────────────────────────────────

    function statusBadge(entry, english) {
        if (!entry) return el('span', { className: 'tr-badge tr-missing', textContent: 'missing' });
        if (entry.source_text !== english) return el('span', { className: 'tr-badge tr-stale', title: 'Translated from: ' + entry.source_text, textContent: 'English changed' });
        return el('span', { className: 'tr-badge tr-' + entry.status, textContent: entry.status });
    }

    function renderTable() {
        const body = document.getElementById('tr-rows');
        body.replaceChildren();
        if (!current) return;
        const rows = allStrings().filter(s => kindFilter === 'all' || s.kind === kindFilter);
        rows.forEach(s => {
            const key = s.kind + '\0' + s.ref;
            const entry = entryFor(current, s.kind, s.ref);
            const pending = dirty.get(key);
            const input = el('input', { type: 'text', className: 'form-input tr-input', 'aria-label': 'Translation of ' + s.english, lang: current });
            input.value = pending ? pending.value : (entry ? entry.value : '');
            input.placeholder = s.english;
            input.addEventListener('input', () => {
                dirty.set(key, { kind: s.kind, ref: s.ref, value: input.value, status: 'confirmed' });
                updateSaveButton();
            });

            const statusCell = el('td', { 'data-sort-value': entry ? (entry.source_text !== s.english ? 'b-stale' : 'c-' + entry.status) : 'a-missing' },
                statusBadge(entry, s.english));
            // A draft can be confirmed without retyping it.
            if (entry && entry.status === 'draft' && entry.source_text === s.english) {
                const ok = el('button', { className: 'btn btn-ghost btn-sm tr-confirm', title: 'Mark as checked' });
                ok.append(svgIcon('check', 12), ' Confirm');
                ok.addEventListener('click', () => {
                    dirty.set(key, { kind: s.kind, ref: s.ref, value: input.value, status: 'confirmed' });
                    ok.remove();
                    updateSaveButton();
                });
                statusCell.appendChild(ok);
            }

            body.appendChild(el('tr', null,
                el('td', { 'data-sort-value': s.kind }, KIND_LABEL[s.kind]),
                el('td', { className: 'tr-english' }, s.english),
                el('td', null, input),
                statusCell,
                el('td', { className: 'tr-updated', 'data-sort-value': entry ? entry.updated_at : '' },
                    entry ? (entry.updated_by_name || 'seed') + ' · ' + entry.updated_at.slice(0, 10) : '—')));
        });
        const handle = TableSort.handleFor(document.getElementById('tr-table'));
        if (handle) handle.apply();
        updateCounts();
    }

    function updateCounts() {
        const all = allStrings();
        const missing = all.filter(s => !entryFor(current, s.kind, s.ref)).length;
        const drafts = all.filter(s => { const e = entryFor(current, s.kind, s.ref); return e && e.status === 'draft'; }).length;
        document.getElementById('tr-counts').textContent = current
            ? missing + ' missing · ' + drafts + ' unchecked drafts · ' + all.length + ' strings'
            : '';
        const fill = document.getElementById('btn-tr-fill');
        fill.disabled = !SERVER_MODE || !missing;
    }

    function updateSaveButton() {
        const btn = document.getElementById('btn-tr-save');
        btn.disabled = !dirty.size;
        btn.lastChild.textContent = dirty.size ? ' Save changes (' + dirty.size + ')' : ' Save changes';
    }

    async function saveEntries(entries) {
        const res = await fetch('/api/schedule/translations', {
            method: 'PUT', headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ entries }),
        });
        if (res.ok) return { ok: true };
        let detail = '';
        try {
            const j = await res.json();
            detail = (j.refused || []).map(r => '“' + r.ref + '”: ' + r.reason).join('; ');
        } catch { /* plain-text error */ }
        return { ok: false, detail: detail || 'Could not save.' };
    }

    async function saveDirty() {
        if (!dirty.size) return;
        const entries = [...dirty.values()].map(d => ({ lang: current, kind: d.kind, ref: d.ref, value: d.value, status: d.status }));
        const r = await saveEntries(entries);
        if (!r.ok) {
            showToast('Nothing was saved — ' + r.detail, 'error', 9000);
            return;
        }
        dirty.clear();
        await loadImageTranslations();
        renderTable();
        updateSaveButton();
        showToast('Translations saved.');
    }

    // Drafts every missing string for the current language through the batch
    // endpoint, English as the stated source, and saves them as drafts.
    async function fillMissing() {
        if (dirty.size && !(await showConfirm('You have unsaved edits. Fill in missing first discards them?', 'Discard and fill'))) return;
        dirty.clear();
        const btn = document.getElementById('btn-tr-fill');
        btn.disabled = true;
        const todo = allStrings().filter(s => !entryFor(current, s.kind, s.ref) && s.english);
        let saved = 0;
        try {
            for (let i = 0; i < todo.length; i += FILL_CHUNK) {
                const chunk = todo.slice(i, i + FILL_CHUNK);
                const res = await fetch('/api/translate/batch', {
                    method: 'POST', headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ texts: chunk.map(s => s.english), target: current, source: 'en' }),
                });
                if (!res.ok) throw new Error((await res.text()).trim() || 'Translation unavailable');
                const data = await res.json();
                const entries = chunk.map((s, j) => ({
                    lang: current, kind: s.kind, ref: s.ref,
                    value: (data.results[j] && data.results[j].translated_text) || '', status: 'draft',
                })).filter(e => e.value);
                // A machine draft that lost a placeholder is skipped, not saved broken;
                // it stays missing for an officer to type.
                const ok = [];
                for (const e of entries) {
                    const src = chunk.find(s => s.ref === e.ref && s.kind === e.kind).english;
                    const want = (src.match(/\{[a-z]+\}/g) || []).sort().join();
                    const got = (e.value.match(/\{[a-z]+\}/g) || []).sort().join();
                    if (want === got) ok.push(e);
                }
                if (ok.length) {
                    const r = await saveEntries(ok);
                    if (!r.ok) throw new Error(r.detail);
                    saved += ok.length;
                }
            }
            showToast(saved + ' drafts added for ' + langName(current) + '. Check them before relying on them.', 'success', 6000);
        } catch (err) {
            showToast('Fill in missing stopped: ' + err.message + (saved ? ' (' + saved + ' saved first)' : ''), 'error', 9000);
        }
        await loadImageTranslations();
        renderTable();
        updateSaveButton();
    }

    async function importFile(file) {
        const fd = new FormData();
        fd.append('csv_file', file);
        const res = await fetch('/api/schedule/translations/import', { method: 'POST', body: fd });
        if (!res.ok) {
            showToast((await res.text()).trim() || 'Import failed.', 'error', 8000);
            return;
        }
        const out = await res.json();
        const status = document.getElementById('tr-import-status');
        status.textContent = 'Imported ' + out.applied + (out.unchanged ? ', ' + out.unchanged + ' unchanged' : '')
            + (out.skipped.length ? '. Skipped: ' + out.skipped.map(s => 'line ' + s.line + ' (' + s.reason + ')').join('; ') : '.');
        await loadImageTranslations();
        renderTable();
    }

    function renderAll() {
        renderLanguages();
        renderTable();
        updateSaveButton();
    }

    function init() {
        if (!document.getElementById('tab-translations')) return;

        const help = document.getElementById('tr-fill-help');
        help.textContent = SERVER_MODE
            ? 'Fill in missing writes a machine draft for every empty row. Drafts stay marked until someone checks them.'
            : 'Machine drafts need the server translation backend (Admin → Security). Type translations here, or use a spreadsheet.';

        document.getElementById('btn-img-lang-add').addEventListener('click', addLanguage);
        document.getElementById('img-lang-add').addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); addLanguage(); } });
        document.getElementById('tr-lang').addEventListener('change', async e => {
            if (dirty.size && !(await showConfirm('Discard unsaved edits for ' + langName(current) + '?', 'Discard'))) {
                e.target.value = current;
                return;
            }
            dirty.clear();
            current = e.target.value;
            renderTable();
            updateSaveButton();
        });
        document.querySelectorAll('#tr-kind-chips .filter-chip').forEach(chip => chip.addEventListener('click', () => {
            document.querySelectorAll('#tr-kind-chips .filter-chip').forEach(c => c.classList.toggle('active', c === chip));
            kindFilter = chip.dataset.kind;
            renderTable();
        }));
        document.getElementById('btn-tr-save').addEventListener('click', saveDirty);
        document.getElementById('btn-tr-fill').addEventListener('click', fillMissing);
        document.getElementById('btn-tr-export').addEventListener('click', () => {
            if (current) window.location.href = '/api/schedule/translations/export?lang=' + encodeURIComponent(current);
        });
        const file = document.getElementById('tr-import-file');
        document.getElementById('btn-tr-import').addEventListener('click', () => file.click());
        file.addEventListener('change', () => { if (file.files[0]) importFile(file.files[0]); file.value = ''; });

        TableSort.attach(document.getElementById('tr-table'), { state: sortState });
        window.addEventListener('beforeunload', e => { if (dirty.size) { e.preventDefault(); e.returnValue = ''; } });

        renderAll();
    }

    window.ScheduleTranslationsTab = { init, refresh: renderAll };
})();
