#!/usr/bin/env node
/**
 * i18n_dead_keys.js — R570 (W7-хвост): какие ключи словарей НЕ ИСПОЛЬЗУЮТСЯ.
 *
 * ЗАЧЕМ ОТДЕЛЬНЫЙ ИНСТРУМЕНТ, А НЕ РЕГЕКС НА КОЛЕНКЕ. Первая попытка (R568) искала
 * только `I18N.t('…')` и `data-i18n="…"` в .html и объявила «мёртвыми» 1783 ключа из
 * 2574. Это были ЛОЖНЫЕ срабатывания: модули зовут локальные обёртки
 * (`diagnostics.js:20` — `function t(key, fallback)` → `t('diag.col_model')`) и
 * собирают `data-i18n` внутри template-строк. Удаление по тому списку вырезало бы
 * живые переводы.
 *
 * ЧТО УМЕЕТ:
 *   1. `data-i18n`, `data-i18n-title`, `data-i18n-placeholder="key"` — в .html И в .js
 *      (template-строки модулей);
 *   2. `I18N.t('key')` / `I18N.t("key")`;
 *   3. локальные обёртки, объявленные в файле, — понимает ЛЮБОЕ объявление вида
 *      `function <name>(key…` и считает вызовы `<name>('key')` в этом же файле
 *      (так ловится `t(`, `tr(`, `_t(` и подобные);
 *   4. `key: 'literal'` в объектах правил (`{ name: 'x', key: 'settings.…' }`) —
 *      встречается в реестрах настроек.
 *
 * ЧЕГО НЕ УМЕЕТ (и поэтому НЕ удаляет ничего сам): динамическую сборку ключей
 * (`'settings.' + name`, шаблоны с ${…}). Такие ключи попадут в отчёт как
 * «возможно мёртвые»; решение по ним — за человеком, с allowlist.
 *
 * ЗАПУСК: node scripts/i18n_dead_keys.js [--json]
 * Код возврата всегда 0: это ИЗМЕРИТЕЛЬ, а не страж (страж появится, когда список
 * неиспользуемых станет пустым и его можно будет зафиксировать).
 */
'use strict';

const fs = require('fs');
const path = require('path');

const ROOT = path.join(__dirname, '..');
const WEBUI = path.join(ROOT, 'webui');

function walk(dir, out, filter) {
    for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, e.name);
        if (e.isDirectory()) {
            if (e.name === 'node_modules' || e.name === 'webfonts') continue;
            walk(full, out, filter);
            continue;
        }
        if (filter(e.name)) out.push(full);
    }
    return out;
}

// --- ключи словаря --------------------------------------------------------
const ruSrc = fs.readFileSync(path.join(WEBUI, 'js/i18n/ru.js'), 'utf8');
const enSrc = fs.readFileSync(path.join(WEBUI, 'js/i18n/en.js'), 'utf8');
const keyRe = /^\s*"([A-Za-z0-9_.]+)"\s*:/gm;
function keysOf(src) {
    const out = new Set();
    let m;
    while ((m = keyRe.exec(src)) !== null) out.add(m[1]);
    return out;
}
const ruKeys = keysOf(ruSrc);
const enKeys = keysOf(enSrc);

// --- потребители ----------------------------------------------------------
const used = new Set();
const dynamicHints = [];

// R642 (2026-11-19): имена обёрток перевода собираются по ВСЕМ боевым файлам,
// а не «в этом же файле».
//
// ЗАЧЕМ. Правило 3 ниже требовало объявления `function <name>(key` в том же файле —
// и разваливалось, как только код разнесли: после выноса состояния и помощников
// страницы «Справка и шаблоны» в `reference-page-helpers.js` функция `t` осталась в
// помощниках, а её вызовы живут в обоих файлах. Измеритель потерял ОДНО обращение
// (2201 → 2200), и храповик справедливо покраснел: «правка потеряла потребителей».
// Снижать границу было бы враньём — потерянных ключей нет, потерян способ их видеть.
//
// НАПРАВЛЕНИЕ ОШИБКИ. Широкий сбор имён может только УВЕЛИЧИТЬ «used» (ключ остаётся
// живым), то есть ошибается в безопасную сторону — как и правило R574 «строка, равная
// ключу». Обратная ошибка (объявить живой ключ мёртвым) при этом невозможна.
const TRANSLATOR_WRAPPERS = new Set();
function collectTranslatorWrappers(src) {
    for (const m of src.matchAll(/function\s+([A-Za-z_$][\w$]*)\s*\(\s*key\b/g)) {
        TRANSLATOR_WRAPPERS.add(m[1]);
    }
}

function collectFromSource(src, rel) {
    // 1. атрибуты data-i18n*
    //
    // R675 (2026-11-21): учитывается ШТАТНАЯ форма `data-i18n="[title]nav.menu"`
    // (ключ в квадратных скобках = «поставить этот атрибут»). Её понимают и
    // I18N.apply, и scripts/check_webui_i18n_keys.py (BRACKET), а измеритель
    // требовал, чтобы значение НАЧИНАЛОСЬ с ключа, — поэтому ключ, использованный
    // только так, попадал в «мёртвые» и краснил храповик R575 (MAX_UNUSED = 0).
    // Найдено на R675: добавленные nav.menu и footer.version объявлены ровно в
    // этой форме (index.html:74,165,2371), чекер ключей их видел, а измеритель
    // объявил мёртвыми — то есть отсутствие потребителя было ЛОЖНЫМ.
    for (const m of src.matchAll(/data-i18n(?:-title|-placeholder|-aria-label)?="(?:\[[a-z-]+\])?([A-Za-z0-9_.]+)"/g)) {
        used.add(m[1]);
    }
    // 2. прямой вызов I18N.t / window.I18N.t
    for (const m of src.matchAll(/(?:window\.)?I18N\.t\(\s*['"]([A-Za-z0-9_.]+)['"]/g)) {
        used.add(m[1]);
    }
    // 3. обёртки перевода: вызовы ЛЮБОГО имени, объявленного как `function <name>(key`
    //    в любом боевом файле (R642: обёртка и её вызовы могут жить в разных файлах).
    for (const name of TRANSLATOR_WRAPPERS) {
        const callRe = new RegExp('(?:^|[^\\w$.])' + name.replace(/\$/g, '\\$') + '\\(\\s*[\'"]([A-Za-z0-9_.]+)[\'"]', 'g');
        for (const m of src.matchAll(callRe)) used.add(m[1]);
    }
    // 4. `key: 'literal'` в объектах правил
    for (const m of src.matchAll(/key:\s*['"]([A-Za-z0-9_.]+\.[A-Za-z0-9_.]+)['"]/g)) {
        used.add(m[1]);
    }
    // 5. динамика: 'prefix.' + … — фиксируем префиксы как «возможно используемые»
    for (const m of src.matchAll(/['"]([A-Za-z0-9_.]+\.)['"]\s*\+/g)) {
        dynamicHints.push({ file: rel, prefix: m[1] });
    }
}


// --- ДОПОЛНИТЕЛЬНОЕ ПРАВИЛО (R574): любая строка, РАВНАЯ ключу словаря ----------
//
// ЗАЧЕМ. Первая версия искала конкретные шаблоны вызова и потому зависела от формы:
// обёртка, объявленная в другом файле, объект-обёртка (`{t: I18N.t}`), локальная
// копия словаря — всё это давало ложные «мёртвые». Для РЕШЕНИЯ ОБ УДАЛЕНИИ ошибка в
// эту сторону опасна (удалим живой перевод), поэтому правило переворачивается:
// ключ считается использованным, если его ТОЧНАЯ строка встречается в любом боевом
// JS/HTML. Переоценка здесь допустима: она оставляет ключ живым, а не убивает живой.
function markLiteralUses(allText) {
    for (const k of ruKeys) {
        if (used.has(k)) continue;
        if (allText.indexOf("'" + k + "'") !== -1 || allText.indexOf('"' + k + '"') !== -1) {
            used.add(k);
        }
    }
}
const htmlFiles = walk(WEBUI, [], (n) => n.endsWith('.html'));
const jsFiles = walk(path.join(WEBUI, 'js'), [], (n) => n.endsWith('.js') && !n.endsWith('.test.js'));

// R642: ПЕРВЫЙ проход — только имена обёрток перевода, по всем файлам. Второй проход
// ниже ищет вызовы уже с полным набором имён, поэтому обёртка и её вызовы могут жить
// в разных файлах (это и была причина потери одного обращения после выноса в R642).
const sourceCache = new Map();
for (const f of htmlFiles.concat(jsFiles)) {
    const src = fs.readFileSync(f, 'utf8');
    sourceCache.set(f, src);
    collectTranslatorWrappers(src);
}

for (const f of htmlFiles.concat(jsFiles)) {
    collectFromSource(sourceCache.get(f), path.relative(ROOT, f).replace(/\\/g, '/'));
}

// R574: любая строка, равная ключу, считается использованием (см. markLiteralUses).
let allText = '';
// ВАЖНО (найдено на живом прогоне): словари ИСКЛЮЧЕНЫ. Иначе каждый ключ
// "находится" в самом файле словаря и правило считает живым всё.
for (const f of htmlFiles.concat(jsFiles)) {
    if (path.relative(WEBUI, f).split(path.sep).indexOf("i18n") !== -1) continue;
    allText += fs.readFileSync(f, 'utf8') + '\\n';
}
// R587: (1) ТЕСТЫ — тоже потребители ключей (найдено в R584: ключ, на который ссылается
// только тест, измеритель считал мёртвым, и удаление рвало проверку словаря);
// (2) динамика проверяется по ВСЕМ сегментам ключа, а не только по первому
// ('image.profiles.' + state — реальный пример, который R584 объявил мёртвым).
const testFiles = walk(path.join(WEBUI, 'js'), [], (n) => n.endsWith('.test.js'));
for (const tf of testFiles) allText += fs.readFileSync(tf, 'utf8') + '\\n';
markLiteralUses(allText);
(function dynamicAllSegments() {
    const BT = String.fromCharCode(96), Q1 = String.fromCharCode(39), Q2 = String.fromCharCode(34);
    const DL = String.fromCharCode(0x24);
    for (const k of ruKeys) {
        // R903: уже использованный ключ незачем искать динамикой — это не меняет
        // результат (used/unused), но убирает ~2947 полных проходов по allText
        // (на 7.5 МБ webui замер: 112 с -> 6 с; иначе тест-раннер с 120 с
        // таймаутом рискует падать по времени после роста словаря).
        if (used.has(k)) continue;
        const parts = k.split('.');
        for (let i = 1; i < parts.length; i++) {
            const pre = parts.slice(0, i).join('.') + '.';
            // R588: граница бывает не только по точке, но и по подчёркиванию:
            // модуль собирает 'image.profiles.state_' + state (найдено тестом
            // image-profiles-dom: три ключа были объявлены мёртвыми и удалены).
            // R588: база может кончаться на подчёркивание в ЛЮБОМ месте ключа:
            // модуль собирает t('image.profiles.state_' + outcome).
            const cands = [pre];
            for (let u = k.indexOf("_"); u !== -1; u = k.indexOf("_", u + 1)) cands.push(k.slice(0, u + 1));
            for (const cand of cands) {
                if (allText.indexOf(Q1 + cand + Q1 + " +") !== -1 ||
                    allText.indexOf(Q2 + cand + Q2 + " +") !== -1 ||
                    allText.indexOf(BT + cand + DL + "{") !== -1) { used.add(k); break; }
            }
            if (allText.indexOf(Q1 + pre + Q1 + ' +') !== -1 ||
                allText.indexOf(Q2 + pre + Q2 + ' +') !== -1 ||
                allText.indexOf(BT + pre + DL + '{') !== -1) { used.add(k); break; }
        }
    }
})();

// Ключ, начинающийся с зафиксированного динамического префикса, считаем используемым.
const prefixes = [...new Set(dynamicHints.map((h) => h.prefix))];
function coveredByPrefix(key) {
    return prefixes.some((p) => key.startsWith(p));
}

const dead = [];
const possibleDynamic = [];
for (const k of ruKeys) {
    if (used.has(k)) continue;
    if (coveredByPrefix(k)) { possibleDynamic.push(k); continue; }
    dead.push(k);
}

const missingRu = [...enKeys].filter((k) => !ruKeys.has(k));
const missingEn = [...ruKeys].filter((k) => !enKeys.has(k));

const report = {
    keys: { ru: ruKeys.size, en: enKeys.size },
    used: used.size,
    unused: dead.length,
    possiblyDynamic: possibleDynamic.length,
    dynamicPrefixes: prefixes.length,
    missingInRu: missingRu.length,
    missingInEn: missingEn.length,
};

if (process.argv.includes('--json')) {
    console.log(JSON.stringify({ ...report, unusedKeys: dead }, null, 2));
    process.exit(0);
}

console.log('i18n: ключи и потребители');
console.log('  ключей: ru=%d en=%d', report.keys.ru, report.keys.en);
console.log('  использований найдено: %d', report.used);
console.log('  НЕ использовано: %d', report.unused);
console.log('  под динамическим префиксом (не считаем мёртвыми): %d (префиксов: %d)',
    report.possiblyDynamic, report.dynamicPrefixes);
console.log('  расхождение словарей: нет в ru=%d, нет в en=%d', report.missingInRu, report.missingInEn);
console.log('\nПервые 20 неиспользуемых (только для разбора человеком, НЕ для удаления):');
dead.slice(0, 20).forEach((k) => console.log('  ' + k));
console.log('\nВывод: список — ГИПОТЕЗА. Динамические ключи и локальные обёртки, объявленные');
console.log('не в том файле, где вызываются, могут попасть сюда ошибочно. Удалять только с allowlist.');
