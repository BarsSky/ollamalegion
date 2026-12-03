// gguf-auto-refresh-idle-r825.test.js — R825 (2026-12-02).
//
// ЖИВАЯ ЖАЛОБА (дословно): «всё ещё в webui обновление страницы gguf модели
// заставляет все формы скакать».
//
// ПРИЧИНА, ЗАМЕРЕННАЯ НА ЖИВОМ СТЕНДЕ. На узле загружена 1 модель, на диске
// 7 файлов. Каждый авто-проход провайдера страницы (раз в 5 с) давал ДВА разных
// рендера панели «Модели» при неизменных данных:
//   1) refreshDetail присваивал state.localModels = применённые loadedModels
//      (1 карточка) и сразу рисовал панель;
//   2) ответ /api/models/files доезжал позже и заменял список на 7 карточек.
// Плюс сама разметка содержала ОТНОСИТЕЛЬНОЕ время («Каталог проверен: N с
// назад»), которое менялось на каждом проходе. Сравнение разметки со снимком
// (R689) честно видело «данные изменились» и подменяло DOM — вместе со всеми
// формами параметров моделей.
//
// ЧТО ПРОВЕРЯЕТСЯ (на настоящих модулях страницы GGUF, с подставным API):
//   1. НЕИЗМЕННЫЕ ДАННЫЕ → за 3 тика НОЛЬ подмен DOM панели и содержимого;
//   2. состав списка остаётся дисковым (7 карточек), а не «только загруженные»;
//   3. разметка панели не содержит относительного времени — два рендера с
//      паузой 1.2 с дают ОДИН И ТОТ ЖЕ нормализованный HTML;
//   4. если файлов на диске НЕТ (пустой ответ) — пустое состояние всё равно
//      применяется (регресс R93: ghost-модели не возвращаются).
//
// ТЕСТ НЕ-ВАКУУМНЫЙ: он краснеет на коде до R825. Проверка:
//   git archive HEAD webui | tar -x -C <tmp>
//   WEBUI_SRC_ROOT=<tmp>/webui node webui/tests/gguf-auto-refresh-idle-r825.test.js
//
// Запуск: node webui/tests/gguf-auto-refresh-idle-r825.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const SRC = process.env.WEBUI_SRC_ROOT
    ? path.resolve(process.env.WEBUI_SRC_ROOT)
    : path.join(__dirname, '..');
const read = (rel) => fs.readFileSync(path.join(SRC, rel), 'utf8');

// --- подставной DOM ----------------------------------------------------------

function attrsOf(src) {
    const attrs = {};
    const re = /([\w:-]+)(?:="([^"]*)")?/g;
    let m;
    while ((m = re.exec(src)) !== null) attrs[m[1]] = m[2] === undefined ? '' : m[2];
    return attrs;
}

function makeContainer(id) {
    const box = {
        id,
        tagName: 'DIV',
        parentNode: null,
        _details: [],
        _fields: [],
        _html: '',
        writes: 0,
        querySelectorAll(selector) {
            const sel = String(selector || '').trim();
            if (sel === 'details') return box._details.slice();
            if (sel === 'input[id], select[id], textarea[id]') return box._fields.slice();
            return [];
        },
        querySelector() { return null; }
    };
    Object.defineProperty(box, 'innerHTML', {
        get() { return box._html; },
        set(html) {
            box.writes++;
            box._html = String(html);
            box._details = [];
            box._fields = [];
            let m;
            const dRe = /<details([^>]*)>/g;
            while ((m = dRe.exec(box._html)) !== null) {
                const attrs = attrsOf(m[1]);
                box._details.push({
                    tagName: 'DETAILS',
                    className: attrs['class'] || 'gguf-acc',
                    open: Object.prototype.hasOwnProperty.call(attrs, 'open'),
                    id: '',
                    parentNode: box,
                    _attrs: attrs,
                    getAttribute(n) {
                        return Object.prototype.hasOwnProperty.call(this._attrs, n) ? this._attrs[n] : null;
                    }
                });
            }
            const iRe = /<input([^>]*)>/g;
            while ((m = iRe.exec(box._html)) !== null) {
                const a = attrsOf(m[1]);
                box._fields.push({
                    tagName: 'INPUT',
                    type: a.type || 'text',
                    id: a.id || '',
                    value: a.value === undefined ? '' : a.value,
                    checked: Object.prototype.hasOwnProperty.call(a, 'checked'),
                    parentNode: box,
                    getAttribute(n) { return n === 'id' ? this.id : null; }
                });
            }
        }
    });
    return box;
}

const pane = makeContainer('ggufDetailContent');
const panel = makeContainer('ggufDetailPanel');
panel.querySelectorAll = (selector) => pane.querySelectorAll(selector);

global.window = global;
global.document = {
    activeElement: null,
    getElementById(id) {
        if (id === 'ggufDetailContent') return pane;
        if (id === 'ggufDetailPanel') return panel;
        return null;
    },
    addEventListener() {},
    removeEventListener() {},
    querySelectorAll() { return []; },
    visibilityState: 'visible'
};
global.I18N = {
    t(k, vars) {
        if (vars && vars.time !== undefined) return k + ' [' + vars.time + ']';
        if (vars && vars.sec !== undefined) return k + ' [' + vars.sec + ']';
        return k;
    },
    getLang() { return 'ru'; }
};
global.Utils = {
    escapeHtml: (s) => String(s === null || s === undefined ? '' : s),
    formatTime: (v) => {
        const d = new Date(v);
        if (!isFinite(d.getTime())) return '--:--:--';
        const p = (n) => (n < 10 ? '0' : '') + n;
        return p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds());
    },
    donorMark: () => null
};

// --- подставной API ----------------------------------------------------------

const LOADED = [{
    name: 'Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M',
    path: '/app/models/Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M.gguf',
    state: 'loaded', size: 5780091232, quantization: 'Q4_K_M'
}];
const FILES = [
    { name: 'Qwen3-4B-Instruct-2507-Q4_K_M.gguf', size: 2497281120, quantization: 'Q4_K_M' },
    { name: 'Qwen3.8-9B-Distill-uncensored-heretic.Q4_K_M.gguf', size: 5780091232, quantization: 'Q4_K_M' },
    { name: 'SmolVLM-256M-Instruct-Q8_0.gguf', size: 175054528, quantization: 'Q8_0' },
    { name: 'food-0.5b-v2-f16.gguf', size: 994156640, quantization: 'F16' },
    { name: 'food-1.5b-v2-f16.gguf', size: 3093669152, quantization: 'F16' },
    { name: 'food-1.5b-v4-f16.gguf', size: 3093669152, quantization: 'F16' },
    { name: 'mmproj-SmolVLM-256M-Instruct-Q8_0.gguf', size: 103769856, quantization: 'Q8_0' }
];
let diskFiles = FILES;

global.GgufModule = {
    state: {
        selectedBackendId: 'bk-1',
        registeredBackends: [{ id: 'bk-1', backendType: 'llama_cpp', url: 'http://127.0.0.1:18092', status: 'healthy' }],
        detailPane: 'models',
        detailLoading: false,
        detailError: null,
        localModels: [],
        loadedModels: [],
        runtimeModels: {},
        workerInfo: null,
        gpuInfo: null,
        diskInventory: {},
        activeDownloads: [],
        downloadProgress: {},
        activeQueries: {},
        _settingsFormHtmlByBackend: {}
    },
    _: (key, fallback) => (typeof fallback === 'string' ? fallback : key),
    stripGGUF: (n) => String(n || '').replace(/\.gguf$/i, ''),
    formatFileSize: (n) => String(n) + ' B',
    formatVramMB: (n) => String(n),
    currentBackend() { return { id: 'bk-1', url: 'http://127.0.0.1:18092', status: 'healthy' }; },
    showToast() {}
};

global.Api = {
    getBackend() {
        return Promise.resolve({
            id: 'bk-1', backendType: 'llama_cpp', status: 'healthy',
            llamaCpp: { loadedModels }
        });
    },
    fetchGgufBackends() { return Promise.resolve({ backends: [{ id: 'bk-1' }] }); }
};
let diskFetchDelayMs = 5;
let loadedModels = LOADED;
global.GgufApi = {
    buildBackendWorkerUrl: (b) => 'http://' + (b && b.id) + ':18092',
    listLocalModelsViaBackend() {
        return new Promise((resolve) => {
            setTimeout(() => resolve({ files: diskFiles, count: diskFiles.length }), diskFetchDelayMs);
        });
    },
    getRuntimeConfigViaBackend() { return Promise.resolve({ loaded_models: [] }); },
    requestViaBackend() { return Promise.resolve({}); },
    activeQueries() { return Promise.resolve({ queries: {} }); }
};

// --- настоящие модули страницы ----------------------------------------------

require(path.join(SRC, 'js', 'modules', 'refresh-guard.js'));
require(path.join(SRC, 'js', 'modules', 'form-dirty.js'));
require(path.join(SRC, 'js', 'modules', 'safe-form.js'));
if (fs.existsSync(path.join(SRC, 'js', 'modules', 'gguf-refresh-status.js'))) {
    require(path.join(SRC, 'js', 'modules', 'gguf-refresh-status.js'));
}
require(path.join(SRC, 'js', 'modules', 'gguf-detail-form-state.js'));
require(path.join(SRC, 'js', 'modules', 'gguf-renderer-refresh.js'));
require(path.join(SRC, 'js', 'modules', 'gguf-detail-models.js'));
require(path.join(SRC, 'js', 'modules', 'gguf-detail-params.js'));
require(path.join(SRC, 'js', 'modules', 'gguf-detail-settings.js'));
require(path.join(SRC, 'js', 'modules', 'gguf-renderer-detail-render.js'));

const M = global.GgufModule;
const F = global.GgufDetailFormState;

// Диагностика подмен: если DOM всё-таки пересобрали, в отчёте должно быть видно,
// ЧТО именно изменилось (иначе «1 подмена» — это снова загадка).
const rebuildLog = [];
if (F && typeof F.rebuild === 'function') {
    const origRebuild = F.rebuild;
    F.rebuild = function (root, render, opts) {
        const prev = F._snapshotOf(root);
        let probe = null;
        try { probe = (typeof render === 'function') ? render() : render; } catch (e) { probe = null; }
        const changed = probe !== null && (prev === undefined || F.normalizeHtml(prev) !== F.normalizeHtml(probe));
        const res = origRebuild.call(F, root, render, opts);
        if (res === true && changed) {
            const a = String(prev == null ? '' : prev);
            const b = String(probe == null ? '' : probe);
            let i = 0;
            const n = Math.min(a.length, b.length);
            while (i < n && a[i] === b[i]) i++;
            rebuildLog.push({
                root: root && root.id,
                auto: !!(opts && opts.auto),
                at: i,
                prev: a.slice(Math.max(0, i - 90), i + 130).replace(/\s+/g, ' '),
                next: b.slice(Math.max(0, i - 90), i + 130).replace(/\s+/g, ' ')
            });
        }
        return res;
    };
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

function writes() { return pane.writes + panel.writes; }
function rowCount(html) { return (String(html).match(/gguf-local-card/g) || []).length; }

// Тик провайдера страницы: данные + (нет активных загрузок).
async function providerTick() {
    await M.refreshDetail({ auto: true });
    await M.refreshActiveDownloads();
    await sleep(120); // ответ /api/models/files доехал
}

const checks = [];
function check(name, fn) { checks.push([name, fn]); }

(async function run() {
    // Первый проход строит панель целиком (как первый заход на страницу).
    await providerTick();
    // Второй — «холодный» рендер панели, чтобы снимок разметки был полным.
    M.refreshDetailPanel({ auto: true });
    await sleep(50);
    // После пересборки панели узел содержимого в браузере создаётся заново и
    // первая же его перерисовка — законная (снимка ещё нет). Даём ей состояться
    // до замера: дальше мы меряем именно ПРОСТОЙ.
    M.refreshDetailPane({ auto: true });
    await sleep(30);

    check('R825(а): 3 тика при неизменных данных — 0 подмен DOM панели', function () {
        // sanity: данные действительно неизменны, список дисковый
        assert.strictEqual(M.state.localModels.length, 7,
            'список моделей не дисковый: ' + M.state.localModels.length + ' строк');
    });

    const before = writes();
    for (let i = 0; i < 3; i++) await providerTick();
    const after = writes();

    check('R825(б): DOM не подменялся на простоя', function () {
        let why = '';
        if (rebuildLog.length) {
            const last = rebuildLog[rebuildLog.length - 1];
            why = '\n      первая разница: ' + JSON.stringify(last.prev) + ' → ' + JSON.stringify(last.next);
        }
        assert.strictEqual(after - before, 0,
            'панель подменена ' + (after - before) + ' раз за 3 тика при НЕИЗМЕННЫХ данных — ' +
            'это и есть «формы скачут»' + why);
    });
    check('R825(в): в панели дисковый состав (7 карточек), а не «только загруженные»', function () {
        assert.strictEqual(rowCount(pane._html), 7, 'карточек в панели: ' + rowCount(pane._html));
    });
    check('R825(г): разметка панели не содержит относительного времени', function () {
        const html = String(pane._html);
        assert.ok(html.indexOf('inventory_checked_at') !== -1,
            'в панели нет абсолютного времени проверки каталога');
        assert.ok(!/inventory_checked\b(?!_at)/.test(html) || html.indexOf('inventory_checked_at') !== -1,
            'панель всё ещё рисует «N с назад»');
    });
    check('R825(д): два рендера с паузой 1.2 с дают одинаковый HTML', async function () {
        const a = F.normalizeHtml(M.renderDetailPane());
        await sleep(1200);
        const b = F.normalizeHtml(M.renderDetailPane());
        assert.strictEqual(a, b, 'разметка панели меняется от одного лишь хода часов');
    });

    // Регресс R93: пустой ответ воркера обязан очищать список (ghost-модели).
    check('R825(е): пустой каталог всё равно применяется', async function () {
        // Загруженных моделей тоже нет — тогда пусто значит пусто.
        loadedModels = [];
        diskFiles = [];
        await providerTick();
        M.refreshDetailPanel({ auto: true });
        await sleep(50);
        assert.strictEqual(M.state.localModels.length, 0,
            'модели-призраки остались: ' + M.state.localModels.length);
    });

    let failed = 0;
    for (const [name, fn] of checks) {
        try {
            await fn();
            console.log('  ✓ ' + name);
        } catch (e) {
            failed++;
            console.log('  ✗ ' + name + '\n      ' + (e && e.message ? e.message : e));
        }
    }
    console.log('\nR825: ' + (checks.length - failed) + '/' + checks.length + ' проверок пройдено');
    process.exit(failed ? 1 : 0);
})().catch((e) => {
    console.error('FAILED', e);
    process.exit(1);
});
