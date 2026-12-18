// media-page-models.test.js — R-Media (2026-11-27): выбор движка и модели на
// странице «Медиа».
//
// ЗАЧЕМ БЕЗ БРАУЗЕРА. Вся логика «какие модели показать, какие форматы у выбранной
// модели, какое имя файла у результата» — чистые функции. Их ломает не DOM, а
// данные: выключенный движок в каталоге, модель без форматов, запрос формата,
// которого у модели нет. Здесь это и проверяется.
//
// ЖИВОЙ ДЕФЕКТ, КОТОРЫЙ ЭТОТ ТЕСТ СТЕРЕЖЁТ. До правки имя артефакта вычислялось
// как `format === 'glb' ? 'output.glb' : 'output.wav'`, а форматов у ACE-Step три
// (wav/flac/mp3): страница открывала бы несуществующий output.wav и показывала
// 404 вместо скачивания готовой песни.
//
// Запуск: node webui/tests/media-page-models.test.js
'use strict';

const assert = require('assert');
const path = require('path');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

// Окружение модуля. readyState = 'loading' + пустой addEventListener: init() не
// запускается (он лезет в DOM), а чистые помощники наружу выставляются.
global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};
global.localStorage = { getItem() { return null; }, setItem() {} };
global.CustomEvent = function () {};
global.I18N = undefined;

require(path.join(__dirname, '..', 'js', 'modules', 'media-page.js'));
const MediaPage = global.window.MediaPage;
assert.ok(MediaPage, 'media-page.js обязан выставить window.MediaPage');

// Реальный ответ GET /api/media/capabilities (см. docs/features/media-engines.ru.md §6).
const CAPS = {
    source: 'catalog:config/media-engine-catalog.json',
    engines: [
        {
            id: 'mock-audio', kind: 'audio', status: 'ready',
            models: [{ id: 'mock-tone', formats: ['wav'], vramEstimateMb: 512, default: true }]
        },
        {
            id: 'ace-step-1.5', kind: 'audio', status: 'disabled',
            models: [
                { id: 'acestep-v15-turbo', formats: ['wav', 'flac', 'mp3'], vramEstimateMb: 4000, default: true },
                { id: 'acestep-v15-base', formats: ['wav', 'flac'], vramEstimateMb: 4000 }
            ]
        },
        {
            id: 'mock-mesh', kind: 'mesh', status: 'ready',
            models: [{ id: 'mock-cube', formats: ['glb'] }]
        }
    ]
};

check('modelOptions: по одной записи на модель, значение «движок/модель»', function () {
    const opts = MediaPage.modelOptions(CAPS);
    assert.strictEqual(opts.length, 4, 'ожидалось 4 модели, получено ' + opts.length);
    const values = opts.map((o) => o.value);
    assert.ok(values.indexOf('ace-step-1.5/acestep-v15-turbo') >= 0, 'нет связки движок/модель');
    assert.ok(values.indexOf('mock-mesh/mock-cube') >= 0, 'нет mesh-модели');
});

check('modelOptions: выключенный движок помечен disabled, но остаётся в списке', function () {
    const opts = MediaPage.modelOptions(CAPS);
    const ace = opts.filter((o) => o.engine === 'ace-step-1.5');
    assert.strictEqual(ace.length, 2);
    ace.forEach((o) => assert.strictEqual(o.disabled, true,
        'модель выключенного движка обязана быть disabled: ' + o.value));
    const mock = opts.filter((o) => o.engine === 'mock-audio')[0];
    assert.strictEqual(mock.disabled, false, 'включённый движок не должен быть disabled');
    // «Есть, но не поднят» — это информация, а не отсутствие: скрывать нельзя.
    assert.strictEqual(opts.filter((o) => o.disabled).length, 2);
});

check('modelOptions: пустые capabilities → пустой список (форма на дефолте)', function () {
    assert.deepStrictEqual(MediaPage.modelOptions(null), []);
    assert.deepStrictEqual(MediaPage.modelOptions({}), []);
    assert.deepStrictEqual(MediaPage.modelOptions({ engines: [] }), []);
});

check('modelOptions: модель без форматов получает дефолтный набор', function () {
    const caps = { engines: [{ id: 'e', status: 'ready', models: [{ id: 'm' }] }] };
    const opts = MediaPage.modelOptions(caps);
    assert.deepStrictEqual(opts[0].formats, ['wav', 'glb']);
});

check('formatsFor: форматы выбранной модели', function () {
    assert.deepStrictEqual(
        MediaPage.formatsFor(CAPS, 'ace-step-1.5/acestep-v15-turbo'),
        ['wav', 'flac', 'mp3']);
    assert.deepStrictEqual(MediaPage.formatsFor(CAPS, 'ace-step-1.5/acestep-v15-base'), ['wav', 'flac']);
    assert.deepStrictEqual(MediaPage.formatsFor(CAPS, 'mock-mesh/mock-cube'), ['glb']);
});

check('formatsFor: неизвестный/пустой выбор → дефолт (форма ⊥ пустой список)', function () {
    assert.deepStrictEqual(MediaPage.formatsFor(CAPS, 'нет/такой'), ['wav', 'glb']);
    assert.deepStrictEqual(MediaPage.formatsFor(CAPS, ''), ['wav', 'glb']);
    assert.deepStrictEqual(MediaPage.formatsFor(null, 'x'), ['wav', 'glb']);
});

check('capsSignature: меняется при смене статуса и состава моделей', function () {
    const a = MediaPage.capsSignature(CAPS);
    assert.strictEqual(MediaPage.capsSignature(CAPS), a, 'подпись обязана быть стабильной');

    const enabled = JSON.parse(JSON.stringify(CAPS));
    enabled.engines[1].status = 'ready';
    assert.notStrictEqual(MediaPage.capsSignature(enabled), a,
        'включение движка обязано менять подпись — иначе список не перерисуется');

    const fewer = JSON.parse(JSON.stringify(CAPS));
    fewer.engines[1].models.pop();
    assert.notStrictEqual(MediaPage.capsSignature(fewer), a,
        'исчезновение модели обязано менять подпись');
});

check('artifactNameFor: формат → имя файла (главный дефект flac/mp3)', function () {
    assert.strictEqual(MediaPage.artifactNameFor('wav'), 'output.wav');
    assert.strictEqual(MediaPage.artifactNameFor('glb'), 'output.glb');
    assert.strictEqual(MediaPage.artifactNameFor('flac'), 'output.flac');
    assert.strictEqual(MediaPage.artifactNameFor('mp3'), 'output.mp3');
    assert.strictEqual(MediaPage.artifactNameFor('audio'), 'output.wav');
    assert.strictEqual(MediaPage.artifactNameFor('mesh'), 'output.glb');
    assert.strictEqual(MediaPage.artifactNameFor(''), 'output.wav');
});

// --- живая проба движков (GET /api/v1/media/engines) -----------------------
// Форма различает ТРИ состояния: объявлен и выключен (capabilities), включён и
// отвечает, включён и НЕ отвечает (проба). До этой правки третьего не было вовсе.
const HEALTH = {
    engines: [
        { id: 'mock-audio', status: 'ready' },
        { id: 'ace-step-1.5', status: 'unreachable', healthError: 'движок "ace-step-1.5" недоступен: dial tcp' },
        { id: 'hunyuan3d-mini', status: 'disabled' }
    ],
    total: 3
};

check('engineHealthMap: статус и текст ошибки пробы по движку', function () {
    const map = MediaPage.engineHealthMap(HEALTH);
    assert.strictEqual(map['mock-audio'].status, 'ready');
    assert.strictEqual(map['ace-step-1.5'].status, 'unreachable');
    assert.ok(map['ace-step-1.5'].error.indexOf('dial tcp') >= 0,
        'текст ошибки пробы обязан доехать до подсказки оператору');
    assert.strictEqual(map['hunyuan3d-mini'].status, 'disabled');
});

check('engineHealthMap: пустой/битый ответ → пустая карта (форма не падает)', function () {
    assert.deepStrictEqual(MediaPage.engineHealthMap(null), {});
    assert.deepStrictEqual(MediaPage.engineHealthMap({}), {});
    assert.deepStrictEqual(MediaPage.engineHealthMap({ engines: [] }), {});
});

check('healthSignature: меняется при смене статуса пробы', function () {
    const a = MediaPage.healthSignature(HEALTH);
    assert.strictEqual(MediaPage.healthSignature(HEALTH), a, 'подпись пробы обязана быть стабильной');
    const down = JSON.parse(JSON.stringify(HEALTH));
    down.engines[0].status = 'unreachable';
    assert.notStrictEqual(MediaPage.healthSignature(down), a,
        'падение движка обязано менять подпись — иначе пометка не обновится');
});

// --- карточка задания: имя/формат артефакта и движок -----------------------
// Страница больше не угадывает имя файла: движок вправе назвать его иначе, и
// «угадал/не угадал» видно только на живом результате.
const DONE_JOB = {
    id: 'job-1',
    state: 'completed',
    model: 'ace-step-1.5/acestep-v15-turbo',
    params: { engine: 'ace-step-1.5', format: 'flac' },
    artifacts: [{ name: 'song.flac', format: 'flac', size: 1234 }]
};

check('jobArtifactName/Format: берём ФАКТ из карточки, а не догадку формы', function () {
    assert.strictEqual(MediaPage.jobArtifactName(DONE_JOB), 'song.flac');
    assert.strictEqual(MediaPage.jobArtifactFormat(DONE_JOB), 'flac');
});

check('jobArtifactName: незавершённое/пустое задание → пусто (не падаем)', function () {
    assert.strictEqual(MediaPage.jobArtifactName({ id: 'x', state: 'running' }), '');
    assert.strictEqual(MediaPage.jobArtifactName({ artifacts: [] }), '');
    assert.strictEqual(MediaPage.jobArtifactName(null), '');
    assert.strictEqual(MediaPage.jobArtifactFormat(null), '');
});

check('jobEngineName: params.engine, иначе префикс «движок/модель»', function () {
    assert.strictEqual(MediaPage.jobEngineName(DONE_JOB), 'ace-step-1.5');
    assert.strictEqual(MediaPage.jobEngineName({ model: 'ace-step-1.5/acestep-v15-turbo' }), 'ace-step-1.5');
    assert.strictEqual(MediaPage.jobEngineName({ model: 'без-движка' }), '',
        'без разделителя движка не выдумываем');
    assert.strictEqual(MediaPage.jobEngineName(null), '');
});

check('isAudioFormat: что можно слушать в <audio>', function () {
    ['wav', 'flac', 'mp3', 'audio', 'FLAC'].forEach(function (f) {
        assert.strictEqual(MediaPage.isAudioFormat(f), true, f + ' обязан считаться аудио');
    });
    ['glb', 'obj', 'stl', '', null].forEach(function (f) {
        assert.strictEqual(MediaPage.isAudioFormat(f), false, String(f) + ' — не аудио');
    });
});

check('R909: черновик формы Media сохраняется и восстанавливается', function () {
    const prevUI = global.UIState;
    const prevGet = global.document.getElementById;
    const saved = {};
    const els = {};
    ['mediaBackendSelect', 'mediaModel', 'mediaFormat', 'mediaSteps', 'mediaPrompt'].forEach(function (id) {
        els[id] = { value: '' };
    });
    global.UIState = {
        getJSON: function (key, def) { return Object.prototype.hasOwnProperty.call(saved, key) ? saved[key] : def; },
        setJSON: function (key, value) { saved[key] = JSON.parse(JSON.stringify(value)); },
        remove: function (key) { delete saved[key]; }
    };
    global.document.getElementById = function (id) { return els[id] || null; };
    try {
        els.mediaBackendSelect.value = 'mediaworker';
        els.mediaModel.value = 'ace-step-1.5/acestep-v15-turbo';
        els.mediaFormat.value = 'flac';
        els.mediaSteps.value = '8';
        els.mediaPrompt.value = 'lo-fi jazz';
        MediaPage._draft.saveMediaDraft();
        const key = 'media.formDraft';
        assert.ok(saved[key], 'черновик Media не записан');
        assert.strictEqual(saved[key].mediaModel, 'ace-step-1.5/acestep-v15-turbo');
        assert.strictEqual(saved[key].mediaPrompt, 'lo-fi jazz');
        els.mediaPrompt.value = '';
        els.mediaSteps.value = '';
        assert.strictEqual(MediaPage._draft.restoreMediaDraft(), true);
        assert.strictEqual(els.mediaPrompt.value, 'lo-fi jazz', 'промпт не восстановлен');
        assert.strictEqual(els.mediaSteps.value, '8', 'шаги не восстановлены');
    } finally {
        global.UIState = prevUI;
        global.document.getElementById = prevGet;
    }
});

console.log('\nOK: ' + passed + ' проверок (media-page-models)');
if (failures.length) {
    console.error('ПАДЕНИЯ:\n  ' + failures.join('\n  '));
    process.exit(1);
}
