// thermal-hosts.test.js — R774r (2026-11-26): карточки обдува ПО ХОСТУ.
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

check('hostRows: несколько воркеров на одном хосте → одна карточка', function () {
    const rows = T.hostRows({ hosts: [{
        host: '10.0.0.5', hasAgent: true, agentPort: 18032,
        backends: [{ id: 'cpp', type: 'llama_cpp' }, { id: 'img', type: 'image_cpp' }],
        thermal: { channels: [{ id: 'hwmon0/pwm1', canSet: true, tempC: 72 }], controllable: 1, controlLocked: false,
            profile: { name: 'default', points: [{ tempC: 40, duty: 30 }], minDuty: 25, maxDuty: 100 } },
    }] });
    assert.strictEqual(rows.length, 1);
    assert.strictEqual(rows[0].backends.length, 2, 'оба воркера на хосте должны быть видны');
    assert.strictEqual(rows[0].maxTemp, 72);
    assert.strictEqual(rows[0].hasAgent, true);
    assert.strictEqual(rows[0].locked, false);
});

check('hostRows: пустой ответ и хост без агента не падают', function () {
    assert.deepStrictEqual(T.hostRows(null), []);
    const rows = T.hostRows({ hosts: [{ host: 'a', hasAgent: false, backends: [{ id: 'x' }] }] });
    assert.strictEqual(rows[0].hasAgent, false);
    assert.strictEqual(rows[0].maxTemp, 0, 'без температур максимум = 0, а не паника');
});

check('parsePoints и curveSvg: кривая строится по точкам, температура отмечена', function () {
    const pts = T.parsePoints('40:30, 85:100');
    assert.strictEqual(pts.length, 2);
    assert.strictEqual(pts[1].duty, 100);
    assert.ok(T.parsePoints('40:xx')[0].error);
    const svg = T.curveSvg(pts, 25, 100, 88);
    assert.ok(svg.indexOf('<svg') === 0 && svg.indexOf('</svg>') > 0);
    const coords = svg.match(/points="([^"]*)"/)[1].split(' ');
    assert.strictEqual(coords.length, 2);
    assert.ok(svg.indexOf('88 °C') >= 0, 'текущая температура хоста должна быть отмечена');
    assert.ok(svg.indexOf('stroke-dasharray') >= 0, 'маркер температуры — пунктир');
});

check('модуль ходит в ручки ХОСТА (не в старые общие)', function () {
    assert.ok(SRC.indexOf("/api/v1/thermal/hosts") >= 0, 'нет хостового API');
    assert.ok(SRC.indexOf("'/apply'") >= 0 || SRC.indexOf("'/apply'") >= 0 || SRC.indexOf('+ \'/apply\'') >= 0, 'нет применения на хосте');
    assert.ok(SRC.indexOf('thermalHostModal') >= 0, 'нет модального окна обдува');
});

check('контейнер и скрипт подключены к странице «Бэкенды»', function () {
    assert.ok(INDEX.indexOf('id="thermalHostsHost"') !== -1, 'нет контейнера #thermalHostsHost в index.html');
    assert.ok(INDEX.indexOf('thermal-hosts.js') !== -1, 'скрипт не подключён в index.html');
});

console.log('\n' + (failures.length ? 'FAILED: ' + failures.length : 'OK: ' + passed + ' checks passed'));
if (failures.length) { failures.forEach(function (f) { console.error(' - ' + f); }); process.exit(1); }
