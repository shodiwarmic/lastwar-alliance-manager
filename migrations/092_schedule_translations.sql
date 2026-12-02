-- +goose Up
-- +goose StatementBegin

-- Schedule images in other languages (private-docs 347).
--
-- The weekly schedule image and the Day Card are drawn on a canvas in English. The
-- game translates chat and announcement text by itself, but nothing inside a picture,
-- so members who read another language see a block of English. These two tables let
-- officers give the images other languages.

-- The alliance's image languages, in the order their images are produced. A table
-- rather than a settings column: settings carries ~50-entry positional
-- SELECT/Scan/UPDATE lists that a new column has to be threaded through.
-- `lang` is canonicalLangTag's form: a lower-case base subtag ('es', 'ko'), except
-- Chinese, which keeps its script ('zh-CN', 'zh-TW').
CREATE TABLE IF NOT EXISTS schedule_image_languages (
    lang     TEXT PRIMARY KEY,
    position INTEGER NOT NULL
);

-- Every string the images draw, per language.
--   kind = 'label'        ref = a key of scheduleImageLabels (schedule_translations.go)
--   kind = 'event_type'   ref = schedule_event_types.id, as text
--   kind = 'server_event' ref = server_events.id, as text
--   kind = 'note'         ref = schedule_events.id, as text (an officer's override of
--                         the machine translation of that event's notes)
-- source_text is the English the value was translated from, written by the server on
-- every save. A renamed type or an edited note no longer matches it, so the editor
-- can say "English changed" instead of the image quietly carrying a translation of
-- something else. A note override is used ONLY while it still matches.
-- status: 'draft' (machine-written, nobody has checked it) or 'confirmed'.
-- All three referenced tables use AUTOINCREMENT, so a ref is never reused by a later
-- row; an orphan (an event deleted by a season purge) is unreachable, not wrong.
CREATE TABLE IF NOT EXISTS schedule_translations (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    lang        TEXT NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('label', 'event_type', 'server_event', 'note')),
    ref         TEXT NOT NULL,
    value       TEXT NOT NULL,
    status      TEXT NOT NULL CHECK (status IN ('draft', 'confirmed')),
    source_text TEXT NOT NULL,
    updated_by  INTEGER,
    updated_at  TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (lang, kind, ref)
);

-- The official names of the game's own events, sourced from the game, for every
-- left-to-right language it offers. Only the system types the game itself names: Land
-- Capture, Land Abandonment and Trade Post Action are actions an alliance plans on the
-- map, not game events, and get a machine draft like everything else.
--
-- Matched by short name AND the English name, so an install that renamed one of these
-- types gets no possibly-wrong name for it. Existing rows win (ON CONFLICT DO NOTHING).
WITH seed(short_name, english, lang, value) AS (VALUES
    ('MG', 'Marshal''s Guard', 'es', 'Guardia de Marshall'),
    ('MG', 'Marshal''s Guard', 'pt', 'Guarda do Marechal'),
    ('MG', 'Marshal''s Guard', 'ko', '원수 경호대'),
    ('MG', 'Marshal''s Guard', 'de', 'Marschalls Wache'),
    ('MG', 'Marshal''s Guard', 'fr', 'Garde du maréchal'),
    ('MG', 'Marshal''s Guard', 'it', 'Guardia del Maresciallo'),
    ('MG', 'Marshal''s Guard', 'pl', 'Straż Marszałka'),
    ('MG', 'Marshal''s Guard', 'ru', 'Страж Маршала'),
    ('MG', 'Marshal''s Guard', 'tr', 'Mareşal Muhafızı'),
    ('MG', 'Marshal''s Guard', 'id', 'Penjaga Marsekal'),
    ('MG', 'Marshal''s Guard', 'vi', 'Vệ Đội Nguyên Soái'),
    ('MG', 'Marshal''s Guard', 'th', 'ทัพ​นายพล'),
    ('MG', 'Marshal''s Guard', 'ja', '元帥親衛隊'),
    ('MG', 'Marshal''s Guard', 'zh-CN', '元帅卫队'),
    ('MG', 'Marshal''s Guard', 'zh-TW', '元帥衛隊'),
    ('ZS', 'Zombie Siege', 'es', 'Asedio Zombi'),
    ('ZS', 'Zombie Siege', 'pt', 'Cerco Zumbi'),
    ('ZS', 'Zombie Siege', 'ko', '좀비 공성전'),
    ('ZS', 'Zombie Siege', 'de', 'Zombie-Belagerung'),
    ('ZS', 'Zombie Siege', 'fr', 'Siège de Zombies'),
    ('ZS', 'Zombie Siege', 'it', 'Assedio degli zombie'),
    ('ZS', 'Zombie Siege', 'pl', 'Oblężenie zombie'),
    ('ZS', 'Zombie Siege', 'ru', 'Осада Зомби'),
    ('ZS', 'Zombie Siege', 'tr', 'Zombi Kuşatması'),
    ('ZS', 'Zombie Siege', 'id', 'Pengepungan Zombie'),
    ('ZS', 'Zombie Siege', 'vi', 'Xác Sống Công Thành'),
    ('ZS', 'Zombie Siege', 'th', 'ฝูง​ซอมบี้​โจมตี​ล้อม​เมือง'),
    ('ZS', 'Zombie Siege', 'ja', 'ゾンビ侵攻'),
    ('ZS', 'Zombie Siege', 'zh-CN', '尸潮攻城'),
    ('ZS', 'Zombie Siege', 'zh-TW', '屍潮攻城'),
    ('SP', 'Sky Predator', 'es', 'Depredador Aéreo'),
    ('SP', 'Sky Predator', 'pt', 'Predador do Céu'),
    ('SP', 'Sky Predator', 'ko', '상어 비행선'),
    ('SP', 'Sky Predator', 'de', 'Himmelsräuber'),
    ('SP', 'Sky Predator', 'fr', 'Prédateur Céleste'),
    ('SP', 'Sky Predator', 'it', 'Sky Predator'),
    ('SP', 'Sky Predator', 'pl', 'Podniebny drapieżnik'),
    ('SP', 'Sky Predator', 'ru', 'Дирижабль «Яростная акула»'),
    ('SP', 'Sky Predator', 'tr', 'Gökyüzü Avcısı'),
    ('SP', 'Sky Predator', 'id', 'Predator Langit'),
    ('SP', 'Sky Predator', 'vi', 'Phi Thuyền Cá Mập Giận Dữ'),
    ('SP', 'Sky Predator', 'th', 'ยาน​นักล่า'),
    ('SP', 'Sky Predator', 'ja', 'シャークマウス号飛行船'),
    ('SP', 'Sky Predator', 'zh-CN', '怒鲨号飞艇'),
    ('SP', 'Sky Predator', 'zh-TW', '怒鯊號飛艇'),
    ('LS', 'Large Sandworm', 'es', 'Gusano de Arena Grande'),
    ('LS', 'Large Sandworm', 'pt', 'Verme da Areia Grande'),
    ('LS', 'Large Sandworm', 'ko', '대형 모래벌레'),
    ('LS', 'Large Sandworm', 'de', 'Großer Sandwurm'),
    ('LS', 'Large Sandworm', 'fr', 'Grand Ver des Sables'),
    ('LS', 'Large Sandworm', 'it', 'Verme della sabbia grande'),
    ('LS', 'Large Sandworm', 'pl', 'Duży czerw piaskowy'),
    ('LS', 'Large Sandworm', 'ru', 'Большой песчаный червь'),
    ('LS', 'Large Sandworm', 'tr', 'Büyük Kum Solucanı'),
    ('LS', 'Large Sandworm', 'id', 'Cacing Pasir Besar'),
    ('LS', 'Large Sandworm', 'vi', 'Sâu Cát To'),
    ('LS', 'Large Sandworm', 'th', 'หนอน​ทราย​ตัว​ใหญ่'),
    ('LS', 'Large Sandworm', 'ja', '大型砂虫'),
    ('LS', 'Large Sandworm', 'zh-CN', '大型沙虫'),
    ('LS', 'Large Sandworm', 'zh-TW', '大型沙蟲'),
    ('DS', 'Desert Storm', 'es', 'Tormenta del Desierto'),
    ('DS', 'Desert Storm', 'pt', 'Tempestade no Deserto'),
    ('DS', 'Desert Storm', 'ko', '사막폭풍 전장'),
    ('DS', 'Desert Storm', 'de', 'Wüstensturm'),
    ('DS', 'Desert Storm', 'fr', 'Tempête du Désert'),
    ('DS', 'Desert Storm', 'it', 'Tempesta del Deserto'),
    ('DS', 'Desert Storm', 'pl', 'Pustynna burza'),
    ('DS', 'Desert Storm', 'ru', 'Буря в пустыне'),
    ('DS', 'Desert Storm', 'tr', 'Çöl Fırtınası'),
    ('DS', 'Desert Storm', 'id', 'Badai Gurun'),
    ('DS', 'Desert Storm', 'vi', 'Bão Sa Mạc'),
    ('DS', 'Desert Storm', 'th', 'พายุ​ทะเลทราย'),
    ('DS', 'Desert Storm', 'ja', '砂漠の戦場'),
    ('DS', 'Desert Storm', 'zh-CN', '沙漠风暴'),
    ('DS', 'Desert Storm', 'zh-TW', '沙漠風暴')
)
INSERT INTO schedule_translations (lang, kind, ref, value, status, source_text)
SELECT s.lang, 'event_type', CAST(t.id AS TEXT), s.value, 'confirmed', t.name
FROM seed s
JOIN schedule_event_types t
  ON t.short_name = s.short_name AND t.is_system = 1 AND t.name = s.english
WHERE 1
ON CONFLICT (lang, kind, ref) DO NOTHING;

-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP TABLE IF EXISTS schedule_translations;
DROP TABLE IF EXISTS schedule_image_languages;
-- +goose StatementEnd
