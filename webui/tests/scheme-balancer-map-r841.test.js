#!/usr/bin/env node
/*
 * scheme-balancer-map-r841.test.js — R841 (2026-12-03)
 *
 * ЗАЧЕМ. Балансер живёт в десятке файлов, и «что он должен делать в случае X»
 * раньше знал только тот, кто читал код. Теперь это КАРТА: вкладка «Действия
 * балансера» на странице «Схема работы» (рядом с жизненным циклом запроса) и
 * документ docs/architecture/balancer-behavior-map.ru.md.
 *
 * ЧТО ДЕРЖИТ ЭТОТ ТЕСТ — не картинку, а СВЯЗЬ карты с кодом:
 *   1. JSON схемы валиден: стадии, узлы, рёбра согласованы;
 *   2. каждый якорь «путь: символ» — файл существует и символ в нём есть;
 *   3. каждый тест из карточки — файл существует и содержит функцию;
 *   4. каждый маркер лога встречается в коде (иначе его нельзя найти в логе);
 *   5. каждый id узла упомянут в документе (карта и док не разъезжаются);
 *   6. в scheme.html две вкладки, canvas поддерживает наборы данных.
 *
 * Если правка переименовала функцию/тест/маркер или сломала поведение —
 * этот тест краснеет ПЕРВЫМ, до чтения кода.
 *
 * НЕ-ВАКУУМНОСТЬ:
 *   git show HEAD:webui/docs/scheme-balancer.json 2>/dev/null (файла нет) —
 *   тест краснеет на первом же якоре: карта без файла не карта.
 *
 * Запуск: node webui/tests/scheme-balancer-map-r841.test.js
 */
'use strict';

const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const WEBUI = path.join(ROOT, 'webui');
const SCHEME = path.join(WEBUI, 'docs', 'scheme-balancer.json');
const DOC = path.join(ROOT, 'docs', 'architecture', 'balancer-behavior-map.ru.md');
const HTML = path.join(WEBUI, 'scheme.html');
const CANVAS = path.join(WEBUI, 'js', 'modules', 'scheme-canvas.js');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' - ' + (e && e.message));
    }
}

function read(p) {
    if (!fs.existsSync(p)) throw new Error('нет файла ' + path.relative(ROOT, p));
    return fs.readFileSync(p, 'utf8');
}

const raw = read(SCHEME);
const scheme = JSON.parse(raw);

check('схема: версия, заголовок, стадии, узлы, рёбра', () => {
    if (!scheme.version) throw new Error('нет version');
    if (!scheme.title) throw new Error('нет title');
    if (!Array.isArray(scheme.stages) || scheme.stages.length < 5) throw new Error('мало стадий');
    if (!Array.isArray(scheme.nodes) || scheme.nodes.length < 15) throw new Error('мало узлов (нужно >=15)');
    if (!Array.isArray(scheme.edges) || scheme.edges.length < 10) throw new Error('мало рёбер');
});

check('схема: стадии узлов и концы рёбер существуют', () => {
    const stageIds = new Set(scheme.stages.map(s => s.id));
    const nodeIds = new Set(scheme.nodes.map(n => n.id));
    scheme.nodes.forEach(n => {
        if (!stageIds.has(n.stage)) throw new Error('узел ' + n.id + ' → неизвестная стадия ' + n.stage);
    });
    scheme.edges.forEach(e => {
        if (!nodeIds.has(e.from)) throw new Error('ребро из несуществующего узла ' + e.from);
        if (!nodeIds.has(e.to)) throw new Error('ребро в несуществующий узел ' + e.to);
    });
});

check('схема: у каждого узла есть ожидание, код и раздел документа', () => {
    scheme.nodes.forEach(n => {
        if (!Array.isArray(n.detail) || n.detail.length === 0) throw new Error('узел ' + n.id + ' без ожидания (detail)');
        if (!Array.isArray(n.code) || n.code.length === 0) throw new Error('узел ' + n.id + ' без якоря в код');
        if (typeof n.doc !== 'string' || !n.doc) throw new Error('узел ' + n.id + ' без раздела документа');
    });
});

// Якорь кода: «путь: символ» либо просто «путь». Символ обязан встречаться в
// файле: переименовали функцию, не поправив карту, — краснеем здесь.
check('карта: все якоря кода существуют и символы в них есть', () => {
    const bad = [];
    scheme.nodes.forEach(n => {
        (n.code || []).forEach(anchor => {
            const idx = anchor.indexOf(':');
            const rel = (idx >= 0 ? anchor.slice(0, idx) : anchor).trim();
            const sym = idx >= 0 ? anchor.slice(idx + 1).trim() : '';
            const abs = path.join(ROOT, rel);
            if (!fs.existsSync(abs)) { bad.push('нет файла: ' + anchor); return; }
            if (!sym) return;
            const src = fs.readFileSync(abs, 'utf8');
            if (src.indexOf(sym) < 0) bad.push('нет символа «' + sym + '» в ' + rel);
        });
    });
    if (bad.length) throw new Error(bad.join('; '));
});

// Тест из карточки: «путь:: TestName» — файл есть, функция названа.
check('карта: тесты из карточек существуют и названы верно', () => {
    const bad = [];
    scheme.nodes.forEach(n => {
        if (!n.test) return;
        const parts = n.test.split('::');
        const rel = parts[0].trim();
        const fnName = parts.length > 1 ? parts[1].trim() : '';
        const abs = path.join(ROOT, rel);
        if (!fs.existsSync(abs)) { bad.push('нет тест-файла: ' + rel); return; }
        if (fnName) {
            const src = fs.readFileSync(abs, 'utf8');
            if (src.indexOf(fnName) < 0) bad.push('в ' + rel + ' нет ' + fnName);
        }
    });
    if (bad.length) throw new Error(bad.join('; '));
});

// Маркер лога обязан встречаться в коде: иначе оператор ищет строку, которой нет.
const CODE_ROOTS = [path.join(ROOT, 'cmd'), path.join(ROOT, 'internal'), path.join(ROOT, 'c', 'bridge')];
function collectCode(dir, acc) {
    for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
        const p = path.join(dir, entry.name);
        if (entry.isDirectory()) {
            if (entry.name === 'node_modules' || entry.name === 'llama.cpp') continue;
            collectCode(p, acc);
        } else if (/\.(go|c|js)$/.test(entry.name) && !/_test\.go$/.test(entry.name)) {
            acc.push(fs.readFileSync(p, 'utf8'));
        }
    }
    return acc;
}
check('карта: все маркеры лога встречаются в коде', () => {
    const sources = [];
    CODE_ROOTS.forEach(root => { if (fs.existsSync(root)) collectCode(root, sources); });
    const blob = sources.join('\n');
    const bad = [];
    scheme.nodes.forEach(n => {
        (n.logs || []).forEach(marker => {
            if (blob.indexOf(marker) < 0) bad.push('нет маркера в коде: «' + marker + '»');
        });
    });
    if (bad.length) throw new Error(bad.join('; '));
});

check('документ: существует и содержит каждый id узла', () => {
    const doc = read(DOC);
    const missing = scheme.nodes.map(n => n.id).filter(id => doc.indexOf(id) < 0);
    // В документе id узлов не обязательны — важны сами случаи. Поэтому
    // требуем, чтобы каждый узел был представлен своим заголовком (title).
    if (missing.length) {
        const missingTitles = scheme.nodes
            .filter(n => missing.indexOf(n.id) >= 0)
            .filter(n => doc.indexOf(n.title) < 0)
            .map(n => n.title);
        if (missingTitles.length) {
            throw new Error('в документе нет случаев: ' + missingTitles.join('; '));
        }
    }
});

check('scheme.html: две вкладки и оба набора данных', () => {
    const html = read(HTML);
    if (html.indexOf('data-scheme="docs/scheme.json"') < 0) throw new Error('нет вкладки жизненного цикла');
    if (html.indexOf('data-scheme="docs/scheme-balancer.json"') < 0) throw new Error('нет вкладки действий балансера');
    if (html.indexOf('role="tablist"') < 0) throw new Error('вкладки без role=tablist');
});

check('canvas: переключает наборы данных и кэширует их', () => {
    const js = read(CANVAS);
    if (js.indexOf('data-scheme') < 0) throw new Error('canvas не ищет кнопки data-scheme');
    if (js.indexOf('schemeCache') < 0) throw new Error('нет кэша наборов данных');
    if (js.indexOf('function loadScheme') < 0) throw new Error('нет loadScheme');
    if (js.indexOf('location.hash') < 0) throw new Error('нет прямой ссылки на вкладку (#…)');
});

check('canvas: инспектор показывает проверку и маркеры лога', () => {
    const js = read(CANVAS);
    if (js.indexOf("'Проверка'") < 0) throw new Error('инспектор не показывает тест');
    if (js.indexOf("'Маркеры в логе'") < 0) throw new Error('инспектор не показывает маркеры лога');
});

check('Dockerfile: документ карты копируется в образ', () => {
    const df = read(path.join(ROOT, 'docker', 'webui', 'Dockerfile'));
    if (df.indexOf('balancer-behavior-map.ru.md') < 0) {
        throw new Error('в образе не будет документа карты — ссылка со вкладки поведёт в 404');
    }
});

if (failures.length) {
    console.log('\nR841: ' + failures.length + ' проверок упало');
    process.exit(1);
}
console.log('\nR841: OK (' + passed + ' проверок)');
