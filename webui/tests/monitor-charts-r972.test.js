// monitor-charts-r972.test.js - R972 (2026-12-20): прямой исполняющий тест
// буферов графиков монитора (последний из пяти ранее непокрытых модулей).
//
// Запуск: node webui/tests/monitor-charts-r972.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const NodeModule = require('module');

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
const SRC = path.join(__dirname, '..', 'js', 'modules', 'monitor-charts.js');
const m = new NodeModule(SRC, module);
m._compile(fs.readFileSync(SRC, 'utf8') + '\nmodule.exports = MonitorCharts;', SRC);
const C = m.exports;
assert.ok(C && typeof C.updateFromMetrics === 'function', 'monitor-charts не экспортирует updateFromMetrics');

check('pushData: 120 точек и сдвиг старых значений', function () {
    for (let i = 0; i < 125; i++) C.pushData('rps', i);
    const rps = C.getData('rps');
    assert.strictEqual(rps.values.length, 120, 'буфер RPS не ограничен 120 точками');
    assert.strictEqual(rps.labels.length, 120, 'метки не синхронны значениям');
    assert.strictEqual(rps.values[0], 5, 'старые точки не вытеснены');
    assert.strictEqual(rps.values[119], 124, 'последняя точка потеряна');
});

check('updateFromMetrics: средние latency/GPU/VRAM по бэкендам', function () {
    const before = C.getData('rps').values.length;
    C.updateFromMetrics({
        rps: 7,
        backends: [
            { ollama: { avgResponseTime: 100 }, gpu: { usagePercent: 40 }, vramUsagePercent: 30 },
            { ollama: { avgResponseTime: 300 }, gpu: { usagePercent: 60 }, vramUsagePercent: 50 },
            { ollama: {}, gpu: null, vramUsagePercent: null }
        ]
    });
    assert.strictEqual(C.getData('rps').values.length, before, 'RPS-буфер не должен расти после заполнения');
    assert.strictEqual(C.getData('rps').values[C.getData('rps').values.length - 1], 7);
    assert.strictEqual(C.getData('latency').values[C.getData('latency').values.length - 1], 200);
    assert.strictEqual(C.getData('gpu').values[C.getData('gpu').values.length - 1], 50);
    assert.strictEqual(C.getData('vram').values[C.getData('vram').values.length - 1], 40);
});

check('updateFromMetrics: null ничего не меняет, пустой объект даёт нули', function () {
    const latBefore = C.getData('latency').values.length;
    const rpsBefore = C.getData('rps').values.slice();
    C.updateFromMetrics(null);
    assert.strictEqual(C.getData('latency').values.length, latBefore, 'null сдвинул latency');
    assert.deepStrictEqual(C.getData('rps').values, rpsBefore, 'null сдвинул RPS');

    C.updateFromMetrics({});
    assert.strictEqual(C.getData('latency').values.length, latBefore + 1, 'пустые метрики не добавили latency');
    assert.strictEqual(C.getData('rps').values[C.getData('rps').values.length - 1], 0, 'RPS не обнулился');
    assert.strictEqual(C.getData('latency').values[C.getData('latency').values.length - 1], 0, 'latency не обнулилась');
});

console.log('\nPASS=' + passed);
