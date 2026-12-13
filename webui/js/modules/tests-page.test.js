// tests-page.test.js — R898: чистые функции вкладки «Тесты».
const assert = require('assert');
const fs = require('fs');
const path = require('path');

const Page = require('./tests-page.js');

function check(name, fn) {
    try {
        fn();
        console.log('✓ ' + name);
    } catch (e) {
        console.error('✗ ' + name + ': ' + e.message);
        process.exitCode = 1;
    }
}

check('effective — минимум по main/donor, не среднее', function () {
    const got = Page.effectiveFromBackends([
        { id: 'm', role: 'main', rpcLinkAuto: { mbps: 9000 } },
        { id: 'd', role: 'donor', rpcLinkAuto: { mbps: 48 } },
        { id: 'other', role: 'image', rpcLinkAuto: { mbps: 1 } }
    ]);
    assert.deepStrictEqual(got, { mbps: 48, backendId: 'd', source: 'auto' });
});

check('effective — нет замеров → null, а не выдуманное число', function () {
    assert.strictEqual(Page.effectiveFromBackends([]), null);
    assert.strictEqual(Page.effectiveFromBackends([{ role: 'main', rpcLinkAuto: {} }]), null);
});

check('mbpsText — не печатает NaN/0 как скорость', function () {
    assert.strictEqual(Page.mbpsText(0), '—');
    assert.strictEqual(Page.mbpsText(null), '—');
    assert.strictEqual(Page.mbpsText('abc'), '—');
    assert.strictEqual(Page.mbpsText(48), '48 Мбит/с');
});

check('api: новый POST-метод ведёт на существующую ручку замера', function () {
    const src = fs.readFileSync(path.join(__dirname, 'api.js'), 'utf8');
    assert.ok(src.indexOf('async measureRpcLink(') !== -1, 'нет Api.measureRpcLink');
    assert.ok(src.indexOf('/api/v1/rpc/link/measure') !== -1, 'неверный endpoint');
    assert.ok(src.indexOf("method: 'POST'") !== -1, 'мера должна быть POST');
});

console.log('tests-page: ' + (process.exitCode ? 'FAIL' : 'PASS'));
