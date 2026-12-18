#!/usr/bin/env node
/*
 * scheme-model-policy-r910.test.js — R910 (2026-12-18)
 *
 * ЗАЧЕМ. Третья вкладка «Схема работы» — «Параметры и владение» — описывает
 * поведение, у которого нет одного «главного» файла: источники окна, идентичность
 * чата, владелец копии, reasoning без перезагрузки, ёмкость R71/R501, выбор
 * копии и диагностика разнесены по десяткам функций. Карта без машинной связи с
 * кодом и докой быстро становится художественным текстом.
 *
 * ЧТО ДЕРЖИТ ЭТОТ ТЕСТ:
 *   1. JSON схемы валиден: версия R910, стадии, узлы и рёбра согласованы;
 *   2. каждый якорь «путь: символ» существует, символ есть в файле;
 *   3. каждый тест-якорь существует и функция названа;
 *   4. каждый маркер лога встречается в рабочем коде;
 *   5. обе языковые версии документа существуют, ссылки схемы на них живы,
 *      id каждого узла есть в RU и EN, заголовок узла — в RU;
 *   6. scheme.html содержит новую вкладку и сохраняет прежние;
 *   7. в index.html есть ссылка Help → scheme.html#scheme-model-policy и оба
 *      i18n-ключа в ru.js и en.js;
 *   8. Dockerfile копирует JSON схемы и обе версии документа.
 *
 * Запуск: node webui/tests/scheme-model-policy-r910.test.js
 */
'use strict';

const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const WEBUI = path.join(ROOT, 'webui');
const SCHEME = path.join(WEBUI, 'docs', 'scheme-model-policy.json');
const DOC_RU = path.join(ROOT, 'docs', 'architecture', 'model-policy.ru.md');
const DOC_EN = path.join(ROOT, 'docs', 'architecture', 'model-policy.md');
const SCHEME_HTML = path.join(WEBUI, 'scheme.html');
const INDEX_HTML = path.join(WEBUI, 'index.html');
const EN_JS = path.join(WEBUI, 'js', 'i18n', 'en.js');
const RU_JS = path.join(WEBUI, 'js', 'i18n', 'ru.js');
const DOCKERFILE = path.join(ROOT, 'docker', 'webui', 'Dockerfile');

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

function assert(cond, msg) {
    if (!cond) throw new Error(msg);
}

const raw = read(SCHEME);
const scheme = JSON.parse(raw);

check('схема: версия R910, документы, стадии, узлы, рёбра', () => {
    assert(scheme.version === 'R910', 'version = ' + scheme.version + ', ожидалось R910');
    assert(typeof scheme.title === 'string' && scheme.title, 'нет title');
    assert(scheme.docs && scheme.docs.tech === '../docs/architecture/model-policy.md',
        'docs.tech должен вести на model-policy.md');
    assert(scheme.docs.human === '../docs/architecture/model-policy.ru.md',
        'docs.human должен вести на model-policy.ru.md');
    assert(Array.isArray(scheme.stages) && scheme.stages.length >= 6, 'мало стадий (нужно >=6)');
    assert(Array.isArray(scheme.nodes) && scheme.nodes.length >= 15, 'мало узлов (нужно >=15)');
    assert(Array.isArray(scheme.edges) && scheme.edges.length >= 15, 'мало рёбер (нужно >=15)');
});

check('схема: id узлов уникальны, стадии и концы рёбер существуют', () => {
    const stageIds = new Set(scheme.stages.map(s => s.id));
    const nodeIds = new Set();
    scheme.nodes.forEach(n => {
        assert(!nodeIds.has(n.id), 'дублируется id узла ' + n.id);
        nodeIds.add(n.id);
        assert(stageIds.has(n.stage), 'узел ' + n.id + ' → неизвестная стадия ' + n.stage);
    });
    scheme.edges.forEach(e => {
        assert(nodeIds.has(e.from), 'ребро из несуществующего узла ' + e.from);
        assert(nodeIds.has(e.to), 'ребро в несуществующий узел ' + e.to);
    });
});

check('схема: у каждого узла есть заголовок, ожидание, код и раздел документа', () => {
    scheme.nodes.forEach(n => {
        assert(typeof n.title === 'string' && n.title, 'узел ' + n.id + ' без title');
        assert(Array.isArray(n.detail) && n.detail.length > 0, 'узел ' + n.id + ' без detail');
        assert(Array.isArray(n.outputs) && n.outputs.length > 0, 'узел ' + n.id + ' без outputs');
        assert(Array.isArray(n.code) && n.code.length > 0, 'узел ' + n.id + ' без привязки к коду');
        assert(typeof n.doc === 'string' && n.doc, 'узел ' + n.id + ' без раздела документа');
    });
});

check('схема: якоря кода существуют, символы в файлах есть', () => {
    const bad = [];
    scheme.nodes.forEach(n => {
        (n.code || []).forEach(anchor => {
            const idx = anchor.indexOf(':');
            const rel = (idx >= 0 ? anchor.slice(0, idx) : anchor).trim();
            const sym = idx >= 0 ? anchor.slice(idx + 1).trim() : '';
            const abs = path.join(ROOT, rel);
            if (!fs.existsSync(abs)) { bad.push('нет файла: ' + anchor); return; }
            if (!sym) { bad.push('якорь без символа: ' + anchor); return; }
            if (fs.readFileSync(abs, 'utf8').indexOf(sym) < 0) {
                bad.push('нет символа «' + sym + '» в ' + rel);
            }
        });
    });
    assert(bad.length === 0, bad.join('; '));
});

check('схема: тест-якоря существуют и называют функцию', () => {
    const bad = [];
    scheme.nodes.forEach(n => {
        if (!n.test) return;
        const parts = n.test.split('::');
        const rel = parts[0].trim();
        const fn = parts.length > 1 ? parts[1].trim() : '';
        const abs = path.join(ROOT, rel);
        if (!fs.existsSync(abs)) { bad.push('нет тест-файла: ' + rel); return; }
        if (!fn) { bad.push('тест без имени функции: ' + n.test); return; }
        const src = fs.readFileSync(abs, 'utf8');
        const re = new RegExp('\\bfunc\\s+' + fn.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '\\b');
        if (!re.test(src)) bad.push('в ' + rel + ' нет функции ' + fn);
    });
    assert(bad.length === 0, bad.join('; '));
});

check('схема: маркеры лога встречаются в рабочем коде', () => {
    const roots = ['internal', 'pkg', 'cmd', 'c/bridge'];
    const sources = [];
    function walk(dir) {
        if (!fs.existsSync(dir)) return;
        for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
            const p = path.join(dir, entry.name);
            if (entry.isDirectory()) {
                if (entry.name === 'node_modules' || entry.name === 'llama.cpp') continue;
                walk(p);
            } else if (/\.(go|c|js)$/.test(entry.name) && !/_test\.go$/.test(entry.name)) {
                sources.push(fs.readFileSync(p, 'utf8'));
            }
        }
    }
    roots.forEach(r => walk(path.join(ROOT, r)));
    const blob = sources.join('\n');
    const bad = [];
    scheme.nodes.forEach(n => {
        (n.logs || []).forEach(marker => {
            if (blob.indexOf(marker) < 0) bad.push('нет маркера в коде: «' + marker + '»');
        });
    });
    assert(bad.length === 0, bad.join('; '));
});

check('документы: обе версии существуют, ссылки схемы разрешаются', () => {
    assert(fs.existsSync(DOC_EN), 'нет docs/architecture/model-policy.md');
    assert(fs.existsSync(DOC_RU), 'нет docs/architecture/model-policy.ru.md');
    [scheme.docs.tech, scheme.docs.human].forEach(rel => {
        const p = path.resolve(WEBUI, rel);
        assert(fs.existsSync(p), 'нет документа ' + rel + ' (разрешилось в ' + p + ')');
    });
    assert(read(DOC_EN).split(/\r?\n/).length > 20, 'EN-документ слишком короткий');
    assert(read(DOC_RU).split(/\r?\n/).length > 20, 'RU-документ слишком короткий');
});

check('документы: id каждого узла есть в RU и EN, заголовок — в RU', () => {
    const en = read(DOC_EN);
    const ru = read(DOC_RU);
    const bad = [];
    scheme.nodes.forEach(n => {
        if (en.indexOf('`' + n.id + '`') < 0) bad.push('нет id ' + n.id + ' в EN');
        if (ru.indexOf('`' + n.id + '`') < 0) bad.push('нет id ' + n.id + ' в RU');
        if (ru.indexOf(n.title) < 0) bad.push('нет заголовка «' + n.title + '» в RU');
    });
    assert(bad.length === 0, bad.join('; '));
});

check('scheme.html: третья вкладка и сохранены прежние вкладки', () => {
    const html = read(SCHEME_HTML);
    assert(html.indexOf('data-scheme="docs/scheme.json"') >= 0, 'нет вкладки жизненного цикла');
    assert(html.indexOf('data-scheme="docs/scheme-balancer.json"') >= 0, 'нет вкладки действий балансера');
    assert(html.indexOf('data-scheme="docs/scheme-model-policy.json"') >= 0, 'нет вкладки параметров и владения');
    assert(html.indexOf('Параметры и владение') >= 0, 'нет русской подписи третьей вкладки');
    assert(html.indexOf('role="tablist"') >= 0, 'вкладки без role=tablist');
});

check('index.html: ссылка Help → scheme.html#scheme-model-policy', () => {
    const html = read(INDEX_HTML);
    assert(html.indexOf('href="scheme.html#scheme-model-policy"') >= 0,
        'в настройках нет ссылки на scheme.html#scheme-model-policy');
    assert(html.indexOf('data-i18n="help.model_policy"') >= 0, 'у ссылки нет ключа help.model_policy');
    assert(html.indexOf('data-i18n="help.model_policy_desc"') >= 0, 'у ссылки нет ключа help.model_policy_desc');
});

check('i18n: help.model_policy и help.model_policy_desc есть в ru.js и en.js', () => {
    const ru = read(RU_JS);
    const en = read(EN_JS);
    ['help.model_policy', 'help.model_policy_desc'].forEach(k => {
        assert(ru.indexOf('"' + k + '"') >= 0, 'нет ' + k + ' в ru.js');
        assert(en.indexOf('"' + k + '"') >= 0, 'нет ' + k + ' в en.js');
    });
});

check('Dockerfile: JSON схемы и обе версии документа копируются в образ', () => {
    const df = read(DOCKERFILE);
    assert(df.indexOf('COPY webui/docs/') >= 0, 'в образ не копируется webui/docs');
    assert(df.indexOf('model-policy.md') >= 0, 'в образ не копируется model-policy.md');
    assert(df.indexOf('model-policy.ru.md') >= 0, 'в образ не копируется model-policy.ru.md');
});

if (failures.length) {
    console.log('\nR910 scheme: ' + failures.length + ' проверок упало');
    process.exit(1);
}
console.log('\nR910 scheme: OK (' + passed + ' проверок)');
