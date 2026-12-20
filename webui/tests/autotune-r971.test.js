// autotune-r971.test.js - R971 (2026-12-20): прямой исполняющий тест
// AutoTune-бейджей (ранее модуль не имел выделенного теста).
//
// Запуск: node webui/tests/autotune-r971.test.js
'use strict';

const assert = require('assert');

let passed = 0;
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
        throw e;
    }
}

global.window = global;
global.Utils = {
    escapeHtml: function (s) {
        return String(s === null || s === undefined ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }
};
global.AutoTuneHistory = {
    renderHistoryButton: function (id) {
        return '<button class="autotune-history-btn" data-backend="' + id + '">history</button>';
    }
};

require('../js/modules/autotune.js');
const A = global.window.AutoTuneUI;
assert.ok(A, 'autotune.js обязан выставить window.AutoTuneUI');

check('renderBackendAutoTune: пусто без данных и для старого балансера', function () {
    assert.strictEqual(A.renderBackendAutoTune(null), '');
    assert.strictEqual(A.renderBackendAutoTune({ id: 'b1' }), '');
    assert.strictEqual(A.renderBackendAutoTune({ id: 'b1', llamaCpp: {} }), '');
});

check('renderBackendAutoTune: severity, модели, рекомендации и история', function () {
    const html = A.renderBackendAutoTune({
        id: 'b1',
        llamaCpp: {
            autoTune: {
                overallSeverity: 'warning',
                autoTuneEnabled: false,
                overallSummary: 'summary <bad>',
                models: [
                    {
                        modelName: 'model <one>', isSubOptimal: true,
                        recommendations: [
                            { severity: 'warning', category: 'kv_cache', message: 'm1 <x>', suggestion: 's1 & y' },
                            { severity: 'info', category: 'layers', message: 'm2', suggestion: 's2' }
                        ]
                    },
                    { modelName: 'ok-model', isSubOptimal: false, recommendations: [] }
                ]
            }
        }
    });
    assert.ok(html.indexOf('autotune-card') >= 0, 'нет карточки');
    assert.ok(html.indexOf('autotune-severity-warning') >= 0, 'потерян CSS severity');
    assert.ok(html.indexOf('AutoTune: OFF (manual)') >= 0, 'нет статуса manual');
    assert.ok(html.indexOf('summary &lt;bad&gt;') >= 0, 'summary не экранирован');
    assert.ok(html.indexOf('model &lt;one&gt;') >= 0, 'имя модели не экранировано');
    assert.ok(html.indexOf('m1 &lt;x&gt;') >= 0 && html.indexOf('s1 &amp; y') >= 0, 'рекомендация не экранирована');
    assert.ok(html.indexOf('2 rec') >= 0, 'неверный счётчик рекомендаций');
    assert.ok(html.indexOf('ok-model') < 0, 'оптимальная модель не должна попадать в блок');
    assert.ok(html.indexOf('data-backend="b1"') >= 0, 'кнопка истории не получила id');
});

check('renderModelAutoTuneBadge: худшая severity, tooltip и manual', function () {
    assert.strictEqual(A.renderModelAutoTuneBadge(null), '');
    assert.strictEqual(A.renderModelAutoTuneBadge({ isSubOptimal: false }), '');
    assert.strictEqual(A.renderModelAutoTuneBadge({ isSubOptimal: true, recommendations: [] }), '');
    const html = A.renderModelAutoTuneBadge({
        isSubOptimal: true, autoTuneEnabled: false,
        recommendations: [
            { severity: 'info', message: 'low', suggestion: 'low <s>' },
            { severity: 'critical', message: 'high', suggestion: 'high & s' },
            { severity: 'warning', message: 'mid', suggestion: 'mid' }
        ]
    });
    assert.ok(html.indexOf('autotune-severity-critical') >= 0, 'выбрана не худшая severity');
    assert.ok(html.indexOf('high &amp; s') >= 0, 'tooltip не экранирован');
    assert.ok(html.indexOf('low &lt;s&gt;') >= 0, 'tooltip без низкой рекомендации');
    assert.ok(html.indexOf('manual') >= 0, 'manual-плашка потеряна');
    assert.ok(html.indexOf('>3<') >= 0, 'счётчик рекомендаций потерян');
});

check('renderModelAutoTuneBadge: неизвестная severity → info', function () {
    const html = A.renderModelAutoTuneBadge({
        isSubOptimal: true,
        recommendations: [{ severity: 'nope', message: 'm', suggestion: 's' }]
    });
    assert.ok(html.indexOf('autotune-severity-info') >= 0, 'fallback severity не info');
});

console.log('\nPASS=' + passed);
