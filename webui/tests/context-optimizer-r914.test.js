// context-optimizer-r914.test.js — R914 C0/C1: блок «Оптимизатор контекста».
//
// Запуск: node webui/tests/context-optimizer-r914.test.js
//
// Защищает:
//   1. страница «Настройки» содержит секцию и подключает модуль после api.js;
//   2. GET /api/v1/context-optimizer наполняет форму, включая mode=off и все поля;
//   3. в форме есть полный выключатель mode=off и справка по управлению;
//   4. сохранение отправляет собранный полный конфиг (PUT), а не diff/пустоту;
//   5. предупреждения/аудит/этап показываются в блоке;
//   6. русские и английские ключи для всех подписей и справки присутствуют;
//   7. у viewer поля disabled, кнопки помечены data-admin-only.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
const failures = [];
async function check(name, fn) {
    try {
        await fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
    }
}

// --- i18n -------------------------------------------------------------------
global.window = global;
global.addEventListener = function () {};
global.removeEventListener = function () {};
require('../js/i18n/ru.js');
require('../js/i18n/en.js');
const RU = global.I18N_RU;
const EN = global.I18N_EN;
assert.ok(RU && EN, 'ru.js и en.js должны быть загружены');

const missingRu = [];
const missingEn = [];
let currentLang = 'ru';
global.I18N = {
    getLang() { return currentLang; },
    t(key, vars) {
        const pack = currentLang === 'ru' ? RU : EN;
        let s = pack[key];
        if (s === undefined) {
            if (currentLang === 'ru') {
                if (missingRu.indexOf(key) === -1) missingRu.push(key);
            } else if (missingEn.indexOf(key) === -1) {
                missingEn.push(key);
            }
            s = key;
        }
        if (vars) {
            Object.keys(vars).forEach(function (p) {
                s = String(s).split('{' + p + '}').join(String(vars[p]));
            });
        }
        return s;
    },
};

// --- DOM ---------------------------------------------------------------------
const inputValues = {};
function parseValues(html) {
    Object.keys(inputValues).forEach(function (k) { delete inputValues[k]; });
    const inputRe = /data-co-field="([^"]+)"[^>]*value="([^"]*)"/g;
    let m;
    while ((m = inputRe.exec(html)) !== null) inputValues[m[1]] = m[2];
    const selectRe = /<select[^>]*data-co-field="([^"]+)"[^>]*>([\s\S]*?)<\/select>/g;
    while ((m = selectRe.exec(html)) !== null) {
        const selected = /<option value="([^"]+)" selected>/.exec(m[2]);
        if (selected) inputValues[m[1]] = selected[1];
    }
}

const root = {
    innerHTML: '',
    addEventListener() {},
    querySelector(sel) {
        const m = /^\[data-co-field="([^"]+)"\]$/.exec(String(sel));
        if (!m) return null;
        return Object.prototype.hasOwnProperty.call(inputValues, m[1])
            ? { value: inputValues[m[1]] } : null;
    },
    querySelectorAll() { return []; },
};
global.document = {
    getElementById(id) {
        if (id === 'contextOptimizerPanel') return root;
        return null;
    },
};

// --- сеть --------------------------------------------------------------------
const BASE = 'http://balancer.test:18081';
global.WEBUI_CONFIG = { API_BASE: BASE };
const calls = [];
function mkRes(status, body) {
    const text = JSON.stringify(body === undefined ? null : body);
    return {
        ok: status >= 200 && status < 300,
        status: status,
        statusText: status === 200 ? 'OK' : 'Error',
        headers: { get() { return 'application/json'; } },
        text() { return Promise.resolve(text); },
        json() { return Promise.resolve(JSON.parse(text)); },
    };
}

let snapshot = {
    config: {
        mode: 'off', policy: 'trim', summary: 'off', executor: 'same_backend',
        backend: '', model: '', window: 131072, maxPromptTokens: 96000,
        triggerPct: 85, targetPct: 70, reserveTokens: 1024,
        keepRelevancePct: 80, toolTrimChars: 1200, ttlSec: 1800,
        maxSessions: 512, clientsAllow: ['cline'], clientsDeny: [],
        maxCompactionsPerTurn: 0,
    },
    defaults: { mode: 'off' },
    mode: 'off', active: false, stage: 'C3', sessions: 1,
    warnings: ['mode=auto, но clientsAllow пуст: это предупреждение'],
    audit: [{
        time: '2026-12-19T12:00:00Z', actor: 'skyadmin', action: 'update',
        changes: [{ field: 'mode', old: '"off"', new: '"shadow"' }],
    }],
    runtime: {
        calls: 7, changed: 2, applied: 2, shadow: 0,
        tokensBefore: 42000, tokensAfter: 31000,
        plannedTokensSaved: 11000, tokensSaved: 11000,
        messagesRemoved: 4, toolOutputsTrimmed: 1,
        summaryCalls: 2, summarySucceeded: 2, summaryFailed: 0,
        summaryApplied: 1, summaryFallbacks: 1, compactionLimitHits: 1,
        selfCompactionDetected: 2, lastSkipReason: 'header',
    },
    persisted: true,
};

let sessionRows = [{
    id: 'abcdef0123456789', source: 'headers', model: 'qwen',
    client: 'Cline', compactions: 2, tokensBefore: 4200, tokensAfter: 3100,
    summaryState: 'ready', summaryMessages: 3, summaryTokens: 64,
    updatedAt: '2026-12-19T12:00:00Z',
}];

global.fetch = function (url, opts) {
    const method = ((opts && opts.method) || 'GET').toUpperCase();
    const p = String(url).replace(BASE, '');
    const body = (opts && opts.body) ? JSON.parse(opts.body) : null;
    calls.push({ method, path: p, body });
    if (method === 'GET' && p === '/api/v1/context-optimizer') {
        return Promise.resolve(mkRes(200, snapshot));
    }
    if (method === 'GET' && p === '/api/v1/context-optimizer/sessions') {
        return Promise.resolve(mkRes(200, { sessions: sessionRows, count: sessionRows.length }));
    }
    if (method === 'DELETE' && p === '/api/v1/context-optimizer/sessions') {
        const n = sessionRows.length;
        sessionRows = [];
        return Promise.resolve(mkRes(200, { status: 'deleted', deleted: n }));
    }
    if (method === 'DELETE' && p.indexOf('/api/v1/context-optimizer/sessions/') === 0) {
        sessionRows = [];
        return Promise.resolve(mkRes(200, { status: 'deleted' }));
    }
    if (method === 'POST' && p === '/api/v1/context-optimizer/preview') {
        return Promise.resolve(mkRes(200, {
            previewOnly: true, stage: 'C2', path: '/v1/chat/completions',
            configuredMode: 'off', computedWithMode: 'on', clientAllowed: true,
            wouldApply: false, window: 4096,
            plan: { beforeTokens: 100, afterTokens: 50, messagesRemoved: 1, toolOutputsTrimmed: 0 },
            droppedMessages: [{ role: 'user', content: 'old' }],
            resultBody: { model: 'm', messages: [{ role: 'user', content: 'recent' }] },
            summary: { enabled: true, state: 'none', messages: 1, wouldSchedule: true,
                wouldFit: false, wouldApply: false, header: '[сжато балансером]' },
            warnings: ['mode=off: preview only'],
        }));
    }
    if (method === 'PUT' && p === '/api/v1/context-optimizer') {
        snapshot = {
            ...snapshot,
            config: body,
            mode: body.mode,
            audit: [{
                time: '2026-12-19T12:01:00Z', actor: 'api-token', action: 'update',
                changes: [{ field: 'mode', old: '"off"', new: '"shadow"' }],
            }],
        };
        return Promise.resolve(mkRes(200, { status: 'updated', config: snapshot }));
    }
    return Promise.resolve(mkRes(404, { error: 'no route: ' + method + ' ' + p }));
};

// --- модуль ------------------------------------------------------------------
global.Auth = {
    isAdmin() { return true; },
};
require('../js/modules/api.js');
require('../js/modules/context-optimizer.js');
const C = global.ContextOptimizer;
assert.ok(C, 'window.ContextOptimizer должен быть экспортирован');
assert.ok(global.Api.contextOptimizer, 'Api.contextOptimizer должен быть доступен');

const INDEX_HTML = fs.readFileSync(path.join(__dirname, '..', 'index.html'), 'utf8');

(async function run() {
    await check('index.html: секция и порядок модулей', function () {
        assert.ok(INDEX_HTML.indexOf('id="section-context-optimizer"') !== -1,
            'нет секции #section-context-optimizer');
        const tags = [];
        const re = /<script defer src="js\/modules\/([^"?]+)/g;
        let m;
        while ((m = re.exec(INDEX_HTML)) !== null) tags.push(m[1]);
        const apiAt = tags.indexOf('api.js');
        const coAt = tags.indexOf('context-optimizer.js');
        assert.ok(apiAt !== -1 && coAt !== -1, 'api.js/context-optimizer.js не подключены');
        assert.ok(coAt > apiAt, 'context-optimizer.js должен идти после api.js');
    });

    await check('GET наполняет форму, включая mode=off и справку', async function () {
        const ok = await C.load();
        assert.strictEqual(ok, true);
        const html = root.innerHTML;
        assert.ok(html.indexOf('data-co-field="mode"') !== -1, 'нет поля mode');
        assert.ok(/<option value="off" selected>/.test(html), 'mode=off не выбран по умолчанию');
        assert.ok(html.indexOf('data-co-field="maxPromptTokens"') !== -1, 'нет поля maxPromptTokens');
        assert.ok(html.indexOf('value="96000"') !== -1, 'значение maxPromptTokens из GET потеряно');
        assert.ok(html.indexOf('data-co-field="clientsAllow"') !== -1, 'нет поля clientsAllow');
        assert.ok(/value="cline"/.test(html), 'allowlist из GET потерян');
        assert.ok(html.indexOf('contextopt-help') !== -1, 'нет блока справки');
        assert.ok(html.indexOf('contextopt-c3-notice') !== -1, 'нет пометки этапа C3');
        assert.strictEqual(html.indexOf('contextopt-c1-notice'), -1, 'устаревшая пометка C1 осталась');
        assert.ok(html.indexOf('self-compaction') !== -1, 'счётчик self-compaction не показан');
        assert.ok(html.indexOf('последний skip') !== -1, 'последняя причина skip не показана');
        assert.ok(html.indexOf('abcdef0123456789') !== -1, 'список сессий не показан');
        assert.ok(html.indexOf('data-co-action="preview"') !== -1, 'нет кнопки dry-run предпросмотра');
        assert.ok(html.indexOf('id="coPreviewBody"') !== -1, 'нет textarea предпросмотра');
        assert.ok(html.indexOf('contextopt.sessions.title') === -1, 'заголовок сессий не переведён');
        assert.ok(html.indexOf('сводок применено') !== -1, 'статистика сводок не показана');
        assert.ok(html.indexOf('Предупреждения') !== -1, 'предупреждения не показаны');
        assert.ok(html.indexOf('Аудит изменений') !== -1, 'аудит не показан');
        assert.ok(html.indexOf('Статистика') !== -1, 'статистика runtime не показана');
        assert.ok(html.indexOf('сэкономлено токенов') !== -1 || html.indexOf('tokens saved') !== -1,
            'счётчик сэкономленных токенов не показан');
        assert.ok(calls.some(function (c) { return c.method === 'GET' && c.path === '/api/v1/context-optimizer'; }),
            'GET /api/v1/context-optimizer не вызван');
    });

    await check('API preview отправляет POST и возвращает dry-run результат', async function () {
        assert.strictEqual(typeof global.Api.contextOptimizer.preview, 'function',
            'Api.contextOptimizer.preview отсутствует');
        const before = calls.length;
        const resp = await global.Api.contextOptimizer.preview({
            body: { model: 'm', messages: [{ role: 'user', content: 'x' }] }, window: 4096,
        });
        assert.strictEqual(resp.previewOnly, true);
        assert.ok(calls.slice(before).some(function (c) {
            return c.method === 'POST' && c.path === '/api/v1/context-optimizer/preview' && c.body.window === 4096;
        }), 'POST /api/v1/context-optimizer/preview не отправлен');
    });

    await check('сохранение отправляет полный конфиг и перерисовывает форму из ответа', async function () {
        parseValues(root.innerHTML);
        inputValues.mode = 'shadow';
        const before = calls.length;
        const ok = await C.save();
        assert.strictEqual(ok, true);
        const put = calls.slice(before).filter(function (c) { return c.method === 'PUT'; });
        assert.strictEqual(put.length, 1, 'должен уйти один PUT');
        assert.strictEqual(put[0].path, '/api/v1/context-optimizer');
        assert.strictEqual(put[0].body.mode, 'shadow');
        assert.strictEqual(put[0].body.maxPromptTokens, 96000);
        assert.deepStrictEqual(put[0].body.clientsAllow, ['cline']);
        assert.ok(root.innerHTML.indexOf('value="96000"') !== -1, 'после POST форма не обновилась');
        assert.ok(root.innerHTML.indexOf('Настройки сохранены') !== -1, 'нет сообщения об успехе');
    });

    await check('viewer: поля disabled, справка и статус остаются', function () {
        global.Auth = { isAdmin() { return false; } };
        C.render();
        const html = root.innerHTML;
        assert.ok(html.indexOf('data-co-field="mode" disabled') !== -1, 'viewer может редактировать mode');
        assert.ok(html.indexOf('data-co-field="maxPromptTokens" disabled') !== -1, 'viewer может редактировать бюджет');
        assert.ok(html.indexOf('data-admin-only') !== -1, 'кнопки записи не помечены data-admin-only');
        assert.ok(html.indexOf('Только просмотр') !== -1, 'нет пометки read-only');
        assert.ok(html.indexOf('contextopt-help') !== -1, 'справка пропала у viewer');
        assert.strictEqual(html.indexOf('data-co-action="clear-sessions"'), -1,
            'viewer видит кнопку закрытия всех сессий');
        assert.strictEqual(html.indexOf('data-co-session-delete'), -1,
            'viewer видит кнопку закрытия сессии');
        assert.strictEqual(html.indexOf('data-co-action="preview"'), -1,
            'viewer видит dry-run предпросмотр');
        global.Auth = { isAdmin() { return true; } };
    });

    await check('все показанные строки есть в ru.js и en.js', function () {
        currentLang = 'en';
        C.render();
        assert.deepStrictEqual(missingEn, [], 'нет ключей в en.js: ' + missingEn.join(', '));
        currentLang = 'ru';
        C.render();
        assert.deepStrictEqual(missingRu, [], 'нет ключей в ru.js: ' + missingRu.join(', '));
        // Проверяем и полный набор новых ключей, а не только отрисованные сейчас.
        Object.keys(RU).filter(function (k) { return k.indexOf('contextopt.') === 0; })
            .forEach(function (k) {
                assert.notStrictEqual(EN[k], undefined, 'ключ есть в ru.js, но нет в en.js: ' + k);
                assert.notStrictEqual(EN[k], k, 'английский текст равен ключу: ' + k);
            });
        assert.notStrictEqual(RU['settings.section.context_optimizer'], undefined);
        assert.notStrictEqual(EN['settings.section.context_optimizer'], undefined);
    });

    await check('все поля формы присутствуют', function () {
        parseValues(root.innerHTML);
        const want = ['mode', 'policy', 'summary', 'executor', 'backend', 'model', 'window',
            'maxPromptTokens', 'triggerPct', 'targetPct', 'reserveTokens', 'keepRelevancePct',
            'toolTrimChars', 'ttlSec', 'maxSessions', 'maxCompactionsPerTurn',
            'clientsAllow', 'clientsDeny'];
        want.forEach(function (name) {
            assert.ok(Object.prototype.hasOwnProperty.call(inputValues, name),
                'в форме нет поля ' + name);
        });
    });

    console.log('\ncontext-optimizer-r914: ' + passed + ' проверок, ' + failures.length + ' ошибок');
    if (failures.length) {
        failures.forEach(function (f) { console.error('  - ' + f); });
        process.exit(1);
    }
})();
