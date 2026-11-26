// thermal-fans.test.js — R774 (2026-11-26): блок «Обдув» (чистые функции).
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
global.document = { getElementById: function () { return null; }, addEventListener: function () {} };
require('./thermal-fans.js');
const F = global.MonitorThermalFans;
const SRC = fs.readFileSync(path.join(__dirname, 'thermal-fans.js'), 'utf8');
const HTML = fs.readFileSync(path.join(__dirname, '..', '..', 'monitor.html'), 'utf8');

check('модуль экспортирован и разметка подключена', function () {
    assert.ok(F && typeof F.mount === 'function');
    assert.ok(HTML.indexOf('id="thermalFansHost"') !== -1, 'нет контейнера #thermalFansHost в monitor.html');
    assert.ok(HTML.indexOf('thermal-fans.js') !== -1, 'скрипт не подключён в monitor.html');
});

check('statusRows: каналы, обороты, температура, причина', function () {
    const rows = F.statusRows({ channels: [
        { id: 'hwmon0/pwm1', label: 'nct6775', kind: 'hwmon', duty: 50, tempC: 72, canSet: true },
        { id: 'ipmi/FAN1', label: 'FAN1', kind: 'ipmi', duty: -1, tempC: -1, canSet: false, why: 'по зонам' },
    ] });
    assert.strictEqual(rows.length, 2);
    assert.strictEqual(rows[0].duty, '50 %');
    assert.strictEqual(rows[0].temperature, '72 °C');
    assert.strictEqual(rows[0].kind, 'hwmon');
    assert.strictEqual(rows[1].duty, '—');
    assert.strictEqual(rows[1].temperature, '—');
    assert.strictEqual(rows[1].kind, 'BMC');
    assert.ok(rows[1].why.indexOf('зон') >= 0);
});

check('statusRows: пустой ответ не падает', function () {
    assert.deepStrictEqual(F.statusRows(null), []);
    assert.deepStrictEqual(F.statusRows({}), []);
});

check('buildProfile: форма → тело, пустые поля из текущего профиля', function () {
    const cur = { name: 'default', minDuty: 25, maxDuty: 100, stepLimit: 15, hysteresisC: 3,
        points: [{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }] };
    const p = F.buildProfile({ points: [{ tempC: '50', duty: '45' }, { tempC: '80', duty: '95' }] }, cur);
    assert.strictEqual(p.minDuty, 25);
    assert.strictEqual(p.maxDuty, 100);
    assert.strictEqual(p.points[0].tempC, 50);
    assert.strictEqual(p.points[1].duty, 95);
});

check('validateProfile: правила сервера (0 % запрещён, границы, порядок)', function () {
    const good = { minDuty: 25, maxDuty: 100, points: [{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }] };
    assert.strictEqual(F.validateProfile(good), '');
    assert.ok(F.validateProfile({ ...good, minDuty: 0 }).indexOf('minDuty') >= 0, 'minDuty=0 обязан отвергаться');
    assert.ok(F.validateProfile({ ...good, points: [{ tempC: 40, duty: 30 }] }).indexOf('две точки') >= 0);
    assert.ok(F.validateProfile({ ...good, points: [{ tempC: 40, duty: 10 }, { tempC: 85, duty: 100 }] }).indexOf('duty точки') >= 0);
    assert.ok(F.validateProfile({ ...good, points: [{ tempC: 40, duty: 30 }, { tempC: 40, duty: 90 }] }).indexOf('одной температурой') >= 0);
});

check('parsePoints: «40:30, 60:40» → точки, мусор → ошибка', function () {
    const pts = F.parsePoints('40:30, 60:40,  85:100');
    assert.strictEqual(pts.length, 3);
    assert.deepStrictEqual({ tempC: pts[0].tempC, duty: pts[0].duty }, { tempC: 40, duty: 30 });
    assert.ok(F.parsePoints('40->30')[0].error, 'формат «->» тоже принимается как точка');
    const bad = F.parsePoints('40:xx');
    assert.strictEqual(bad.length, 1);
    assert.ok(bad[0].error.indexOf('не разобрана') >= 0);
    assert.deepStrictEqual(F.parsePoints(''), []);
});

check('drawCurve: превью строится по тем же точкам и не пустое', function () {
    const svg = F.drawCurve([{ tempC: 40, duty: 30 }, { tempC: 85, duty: 100 }], 25, 100);
    assert.ok(svg.indexOf('<svg') === 0 && svg.indexOf('</svg>') > 0, 'нет svg');
    assert.ok(svg.indexOf('id="thermalCurveSvg"') >= 0, 'нет id превью');
    const pts = svg.match(/points="([^"]*)"/)[1];
    assert.strictEqual(pts.split(' ').length, 2, 'должно быть две вершины: ' + pts);
    // Холодная точка должна быть НИЖЕ горячей на картинке (y больше).
    const y1 = parseInt(pts.split(' ')[0].split(',')[1], 10);
    const y2 = parseInt(pts.split(' ')[1].split(',')[1], 10);
    assert.ok(y1 > y2, 'кривая должна расти с температурой: ' + pts);
});

check('parseProfileForm: читает форму, сортирует точки и отвергает опасное', function () {
    const form = {
        thermalFansPoints: '85:100, 40:30',
        thermalFansMinDuty: '25', thermalFansMaxDuty: '100',
        thermalFansStepLimit: '15', thermalFansHysteresis: '3',
    };
    const ok = F.parseProfileForm(null, function (id) { return form[id]; });
    assert.strictEqual(ok.error, undefined, 'валидная форма обязана разбираться: ' + ok.error);
    assert.deepStrictEqual(ok.profile.points.map(function (p) { return p.tempC; }), [40, 85], 'точки обязаны сортироваться');
    const bad = F.parseProfileForm(null, function (id) {
        return id === 'thermalFansMinDuty' ? '0' : form[id];
    });
    assert.ok(bad.error && bad.error.indexOf('minDuty') >= 0, 'minDuty=0 обязан отвергаться');
});

check('редактор кривой подключён к PUT /profile и кнопке сохранения', function () {
    assert.ok(SRC.indexOf("req('PUT', API + '/profile'") >= 0, 'нет сохранения профиля');
    assert.ok(SRC.indexOf('thermalFansSaveProfile') >= 0, 'нет кнопки сохранения профиля');
    assert.ok(SRC.indexOf('thermalFansPoints') >= 0, 'нет поля точек кривой');
});
check('модуль не даёт остановить вентилятор и ходит в правильные ручки', function () {
    assert.ok(SRC.indexOf("/apply") >= 0 && SRC.indexOf("/restore") >= 0 && SRC.indexOf("/status") >= 0);
    assert.ok(SRC.indexOf('min="1"') >= 0, 'в поле duty должен быть минимум 1 %');
});

console.log('\n' + (failures.length ? 'FAILED: ' + failures.length : 'OK: ' + passed + ' checks passed'));
if (failures.length) { failures.forEach(function (f) { console.error(' - ' + f); }); process.exit(1); }
