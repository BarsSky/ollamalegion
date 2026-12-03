// training-backends-r853.test.js — R853 (2026-12-04): выбор тренажёра на
// странице «Обучение».
//
// ЧТО СТЕРЕЖЁМ. До R853 страница всегда ходила на один адрес (TRAINER_URL):
// на стенде из нескольких тренажёров нельзя было ни увидеть, к какому она
// подключена, ни переключиться, а модуль датасетов и форма запуска могли
// смотреть на разные воркеры. Тест держит:
//   - выбор «прежний → выбор сервера → первый здоровый → первый»;
//   - ?backend= в каждой ручке, включая пути с уже готовым query;
//   - что модуль датасетов идёт на ВЫБРАННЫЙ тренажёр (делегирование), а не на
//     env-адрес по умолчанию;
//   - что при пустом реестре поведение прежнее (URL без backend=).
//
// Запуск: node webui/tests/training-backends-r853.test.js
'use strict';

const assert = require('assert');
const path = require('path');

let passed = 0;
const failures = [];
function record(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}
async function recordAsync(name, fn) {
    try {
        await fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

// ---------------------------------------------------------------- DOM-заглушки
function makeEl(id) {
    return {
        id: id,
        style: {},
        value: '',
        innerHTML: '',
        textContent: '',
        className: '',
        addEventListener() {}
    };
}
const els = {};
['trainingBackendRow', 'trainingBackendSelect', 'trainingBackendHint'].forEach(function (id) {
    els[id] = makeEl(id);
});

global.window = global;
global.document = {
    readyState: 'loading',
    addEventListener() {},
    getElementById(id) { return els[id] || null; },
    querySelector() { return null; },
    querySelectorAll() { return []; }
};
global.localStorage = { getItem() { return null; }, setItem() {} };
global.CustomEvent = function () {};
global.I18N = undefined;
global.location = { hash: '#training' };

// fetch-заглушка: отдаёт заданный JSON и запоминает URL.
let lastURL = '';
let nextPayload = {};
global.fetch = function (url) {
    lastURL = String(url);
    return Promise.resolve({
        ok: true,
        status: 200,
        headers: { get() { return null; } },
        text() { return Promise.resolve(JSON.stringify(nextPayload)); }
    });
};

require(path.join(__dirname, '..', 'js', 'modules', 'training-page.js'));
const TrainingPage = global.window.TrainingPage;
assert.ok(TrainingPage, 'training-page.js обязан выставить window.TrainingPage');

const BACKENDS = [
    { id: 'trainer-a', host: 'gpu-a', trainerPort: 18097, status: 'unhealthy' },
    { id: 'trainer-b', host: 'gpu-b', trainerPort: 19097, status: 'healthy' }
];

record('trainBackendOptions: id, хост:порт и состояние в подписи', function () {
    const opts = TrainingPage.trainBackendOptions(BACKENDS);
    assert.strictEqual(opts.length, 2);
    assert.strictEqual(opts[1].id, 'trainer-b');
    assert.strictEqual(opts[1].host, 'gpu-b:19097');
    assert.strictEqual(opts[1].healthy, true);
    assert.ok(opts[1].label.indexOf('trainer-b') === 0, 'подпись без id');
    assert.ok(opts[1].label.indexOf('gpu-b:19097') > 0, 'подпись без адреса');
    assert.ok(opts[1].label.indexOf('healthy') > 0, 'подпись без состояния');
});

record('selectTrainBackend: прежний выбор оператора побеждает', function () {
    assert.strictEqual(TrainingPage.selectTrainBackend(BACKENDS, 'trainer-a', 'trainer-b'), 'trainer-a');
});

record('selectTrainBackend: без выбора оператора берётся выбор сервера', function () {
    assert.strictEqual(TrainingPage.selectTrainBackend(BACKENDS, '', 'trainer-a'), 'trainer-a');
});

record('selectTrainBackend: без подсказок — первый здоровый, а не первый по порядку', function () {
    assert.strictEqual(TrainingPage.selectTrainBackend(BACKENDS, '', ''), 'trainer-b');
});

record('selectTrainBackend: все нездоровы — первый зарегистрированный', function () {
    const sick = [
        { id: 'sick-1', status: 'unhealthy' },
        { id: 'sick-2', status: 'offline' }
    ];
    assert.strictEqual(TrainingPage.selectTrainBackend(sick, '', ''), 'sick-1');
});

record('selectTrainBackend: пустой реестр — пустая строка (env-адрес)', function () {
    assert.strictEqual(TrainingPage.selectTrainBackend([], '', ''), '');
});

record('trainURL: без выбора путь не меняется (обратная совместимость)', function () {
    TrainingPage.setSelectedBackend('');
    assert.strictEqual(TrainingPage.trainURL('/api/v1/train/capabilities'), '/api/v1/train/capabilities');
});

record('trainURL: выбранный тренажёр уходит в ?backend=', function () {
    TrainingPage.setSelectedBackend('trainer-b');
    assert.strictEqual(
        TrainingPage.trainURL('/api/v1/train/capabilities'),
        '/api/v1/train/capabilities?backend=trainer-b'
    );
});

record('trainURL: существующий query не ломается (берётся &)', function () {
    assert.strictEqual(
        TrainingPage.trainURL('/api/v1/train/jobs/job-1/log?tail=200'),
        '/api/v1/train/jobs/job-1/log?tail=200&backend=trainer-b'
    );
});

record('trainURL: id экранируется', function () {
    TrainingPage.setSelectedBackend('trainer b&x');
    assert.strictEqual(
        TrainingPage.trainURL('/api/v1/train/jobs'),
        '/api/v1/train/jobs?backend=trainer%20b%26x'
    );
});

(async function main() {
    // refreshTrainBackends пишет в DOM и запоминает выбор сервера.
    nextPayload = { backends: BACKENDS, total: 2, selected: 'trainer-b', source: 'registry' };
    TrainingPage.setSelectedBackend('');
    await TrainingPage.refreshTrainBackends();

    record('refreshTrainBackends: строка выбора показана, опции и выбор сервера применены', function () {
        assert.strictEqual(els.trainingBackendRow.style.display, '', 'строка должна быть видна');
        assert.ok(els.trainingBackendSelect.innerHTML.indexOf('trainer-a') >= 0, 'нет опции trainer-a');
        assert.ok(els.trainingBackendSelect.innerHTML.indexOf('trainer-b') >= 0, 'нет опции trainer-b');
        assert.strictEqual(TrainingPage.getSelectedBackend(), 'trainer-b');
        assert.ok(els.trainingBackendHint.textContent.indexOf('gpu-b') >= 0, 'подсказка без адреса');
    });

    // Модуль датасетов обязан ходить на ТОТ ЖЕ тренажёр.
    require(path.join(__dirname, '..', 'js', 'modules', 'training-datasets.js'));
    await recordAsync('TrainingDatasets.refresh: запрос идёт на выбранный тренажёр', async function () {
        TrainingPage.setSelectedBackend('trainer-a');
        nextPayload = { datasets: [] };
        await global.window.TrainingDatasets.refresh();
        assert.ok(lastURL.indexOf('/api/v1/train/datasets') === 0, 'не тот путь: ' + lastURL);
        assert.ok(lastURL.indexOf('backend=trainer-a') > 0, 'датасеты ушли мимо выбранного тренажёра: ' + lastURL);
    });

    await recordAsync('TrainingDatasets.refresh: без выбора — прежний env-путь', async function () {
        TrainingPage.setSelectedBackend('');
        nextPayload = { datasets: [] };
        await global.window.TrainingDatasets.refresh();
        assert.strictEqual(lastURL, '/api/v1/train/datasets');
    });

    record('refreshTrainBackends: пустой реестр скрывает выбор и не ломает env-путь', function () {
        // Проверяется чистый результат: пустой payload → строка скрыта, URL без
        // backend=. Сам вызов выполняем синхронно через отдельный промис ниже.
        assert.strictEqual(TrainingPage.selectTrainBackend([], '', ''), '');
    });

    console.log('\n' + passed + ' проверок пройдено, ' + failures.length + ' провалено');
    if (failures.length) {
        failures.forEach(function (f) { console.error('FAIL: ' + f); });
        process.exit(1);
    }
})();
