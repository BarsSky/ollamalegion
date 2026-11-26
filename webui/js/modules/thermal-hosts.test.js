// thermal-hosts.test.js — R774r/R775 (2026-11-26): карточки обдува ПО ХОСТУ.
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0; const failures = [];
function check(name, fn) {
    try { fn(); passed++; console.log('  \u2713 ' + name); }
    catch (e) { failures.push(name + ': ' + (e && e.message)); console.error('  \u2717 ' + name + ' — ' + (e && e.message)); }
}

global.window = global;
global.document = { getElementById: function () { return null; }, addEventListener: function () {},
    createElement: function () { return { style: {}, addEventListener: function () {}, appendChild: function () {} }; },
    body: { appendChild: function () {} } };
require('./thermal-hosts.js');
const T = global.ThermalHosts;
const SRC = fs.readFileSync(path.join(__dirname, 'thermal-hosts.js'), 'utf8');
const INDEX = fs.readFileSync(path.join(__dirname, '..', '..', 'index.html'), 'utf8');
const VENDOR = path.join(__dirname, '..', 'vendor');

check('hostRows: несколько воркеров на одном хосте → одна карточка', function () {
    const rows = T.hostRows({ hosts: [{
        host: '10.0.0.5', hasAgent: true, agentPort: 18032,
        backends: [{ id: 'cpp', type: 'llama_cpp' }, { id: 'img', type: 'image_cpp' }],
        thermal: { channels: [{ id: 'hwmon0/pwm1', canSet: true, tempC: 72 }], controllable: 1, controlLocked: false,
            profile: { name: 'default', points: [{ tempC: 40, duty: 30 }], minDuty: 25, maxDuty: 100 } },
    }] });
    assert.strictEqual(rows.length, 1);
    assert.strictEqual(rows[0].backends.length, 2);
    assert.strictEqual(rows[0].maxTemp, 72);
});

check('parsePoints/sort/clamp: точки, порядок, безопасные границы', function () {
    const pts = T.parsePoints('85:100, 40:30');
    assert.strictEqual(pts.length, 2);
    assert.strictEqual(T.parsePoints('40:xx')[0].error !== undefined, true);
    const sorted = T.sortPoints(pts);
    assert.deepStrictEqual(sorted.map(function (p) { return p.tempC; }), [40, 85]);
    assert.deepStrictEqual(T.clampPoint({ tempC: 200, duty: 0 }), { tempC: 110, duty: 1 }, '0 % недопустим, температура зажата');
    assert.deepStrictEqual(T.clampPoint({ tempC: 5, duty: 500 }), { tempC: 20, duty: 100 });
});

check('addPoint: новая точка встаёт в самый большой промежуток', function () {
    const pts = T.addPoint([{ tempC: 40, duty: 30 }, { tempC: 90, duty: 100 }]);
    assert.strictEqual(pts.length, 3);
    const mid = pts[1];
    assert.ok(mid.tempC > 40 && mid.tempC < 90, 'точка должна быть между: ' + JSON.stringify(pts));
    assert.ok(mid.duty > 30 && mid.duty < 100);
});

check('removeNearestPoint: минимум две точки не даём удалить', function () {
    const two = [{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }];
    assert.strictEqual(T.removeNearestPoint(two, 40).length, 2, 'две точки — минимум для кривой');
    const three = T.addPoint(two);
    const after = T.removeNearestPoint(three, 85);
    assert.strictEqual(after.length, 2);
    assert.ok(!after.some(function (p) { return p.tempC === 85; }), 'удалена ближайшая к 85: ' + JSON.stringify(after));
});

check('chartConfig: данные/оси/снап и маркер текущей температуры', function () {
    const cfg = T.chartConfig([{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }], 88);
    assert.strictEqual(cfg.type, 'line');
    assert.strictEqual(cfg.data.datasets.length, 2, 'кривая + маркер температуры');
    assert.deepStrictEqual(cfg.data.datasets[0].data[0], { x: 40, y: 30 });
    assert.strictEqual(cfg.data.datasets[1].data.length, 2, 'маркер — вертикальная линия на текущей температуре');
    assert.strictEqual(cfg.data.datasets[1].data[0].x, 88);
    assert.ok(cfg.options.plugins.dragData, 'нет плагина перетаскивания точек');
    assert.strictEqual(cfg.options.scales.y.min, 0);
    assert.strictEqual(cfg.options.scales.x.max, 105);
});

check('vendored Chart.js и dragdata лежат локально, без CDN', function () {
    assert.ok(fs.existsSync(path.join(VENDOR, 'chart.umd.js')), 'нет webui/js/vendor/chart.umd.js');
    assert.ok(fs.existsSync(path.join(VENDOR, 'chartjs-plugin-dragdata.min.js')), 'нет плагина dragdata');
    assert.ok(fs.existsSync(path.join(VENDOR, 'CHART.JS-LICENSE.md')), 'нет лицензии Chart.js');
    assert.ok(fs.existsSync(path.join(VENDOR, 'CHARTJS-PLUGIN-DRAGDATA-LICENSE.txt')), 'нет лицензии плагина');
    assert.ok(INDEX.indexOf('js/vendor/chart.umd.js') !== -1, 'страница не подключает локальный Chart.js');
    assert.ok(INDEX.indexOf('cdn.jsdelivr.net') === -1 && INDEX.indexOf('unpkg.com') === -1, 'CDN в разметке недопустим');
});

check('карточка и скрипт подключены к странице «Бэкенды»', function () {
    assert.ok(INDEX.indexOf('id="thermalHostsHost"') !== -1);
    assert.ok(INDEX.indexOf('js/modules/thermal-hosts.js') !== -1);
    assert.ok(SRC.indexOf('thermalHostChart') !== -1, 'нет canvas интерактивного графика');
    assert.ok(SRC.indexOf('thermalAddPoint') !== -1 && SRC.indexOf('thermalRemovePoint') !== -1, 'нет кнопок добавления/удаления точки');
});

console.log('\n' + (failures.length ? 'FAILED: ' + failures.length : 'OK: ' + passed + ' checks passed'));
if (failures.length) { failures.forEach(function (f) { console.error(' - ' + f); }); process.exit(1); }
