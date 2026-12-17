// legacy-invalidation-r909.test.js — R909 stage 5: legacy-страницы backends и
// models обновляются по WebSocket-событию, не дожидаясь periodic-таймера.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const source = fs.readFileSync(path.join(ROOT, 'webui/js/app-listeners.js'), 'utf8');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('WS-событие планирует refresh legacy-страницы', () => {
    assert.ok(source.indexOf('scheduleLegacyPageRefresh(ctx.currentPage)') >= 0,
        'updateBackends/statusChange не планируют refresh страницы');
});
check('обновляются только legacy-страницы backends/models', () => {
    assert.ok(source.indexOf("page !== 'backends' && page !== 'models'") >= 0,
        'helper должен ограничивать набор страниц');
});
check('refresh выполняется с проверкой текущей страницы', () => {
    assert.ok(source.indexOf('current.currentPage === page') >= 0,
        'отложенный refresh должен проверить, что оператор всё ещё на странице');
    assert.ok(source.indexOf('current.refreshPage(page)') >= 0,
        'нет вызова refreshPage');
});
check('тумблер автоподписки modern-острова не затронут', () => {
    const runtime = fs.readFileSync(path.join(ROOT, 'webui/src/modern/runtime.js'), 'utf8');
    assert.ok(runtime.indexOf('backendAdd') >= 0 && runtime.indexOf('sessions') >= 0,
        'WS-инвалидация Query-ключей должна остаться');
});

console.log('\nlegacy invalidation R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
