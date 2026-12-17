// cluster-snapshot-revision-r909.test.js — R909 stage 5: клиент отбрасывает
// поздний ответ старого опроса /api/v1/cluster по snapshotRevision.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
const source = fs.readFileSync(path.join(ROOT, 'webui/js/modules/app-settings.js'), 'utf8');
const apiSource = fs.readFileSync(path.join(ROOT, 'webui/js/modules/api.js'), 'utf8');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('lastClusterSnapshotRevisionR909 объявлен', () => {
    assert.ok(source.indexOf('lastClusterSnapshotRevisionR909') >= 0);
});
check('fetchClusterState читает snapshotRevision', () => {
    assert.ok(source.indexOf('state.snapshotRevision') >= 0);
});
check('старый снимок отбрасывается до обогащения', () => {
    const callAt = source.indexOf('const state = await Api.cluster();');
    const firstCheck = source.indexOf('responseRevision < lastClusterSnapshotRevisionR909', callAt);
    const enrichAt = source.indexOf('enrichBackendsWithConfig(state.backends', callAt);
    assert.ok(callAt > 0 && firstCheck > callAt && enrichAt > firstCheck,
        'проверка ревизии должна идти после ответа и до обогащения');
});
check('старый снимок отбрасывается после обогащения', () => {
    const enrichAt = source.indexOf('enrichBackendsWithConfig(state.backends');
    const afterCheck = source.indexOf('responseRevision < lastClusterSnapshotRevisionR909', enrichAt);
    const assignAt = source.indexOf('lastClusterSnapshotRevisionR909 = responseRevision', enrichAt);
    assert.ok(afterCheck > enrichAt && assignAt > afterCheck,
        'после async-обогащения нужна повторная проверка ревизии');
});
check('ошибка старого опроса не гасит свежий снимок', () => {
    const catchAt = source.indexOf('} catch (e) {', source.indexOf('async function fetchClusterState'));
    assert.ok(catchAt > 0);
    const checkAt = source.indexOf('responseRevision <= lastClusterSnapshotRevisionR909', catchAt);
    assert.ok(checkAt > catchAt, 'в catch нет проверки устаревшего ответа');
});

check('Api.cluster отправляет условный GET с ETag', () => {
    assert.ok(apiSource.indexOf("getJson('/api/v1/cluster', { etag: true })") >= 0,
        'Api.cluster не включает etag-режим');
    assert.ok(apiSource.indexOf('If-None-Match') >= 0, 'нет заголовка If-None-Match');
    assert.ok(apiSource.indexOf('response.status === 304') >= 0, 'нет обработки 304');
    assert.ok(apiSource.indexOf("response.headers.get('ETag')") >= 0, 'ETag не сохраняется');
});

console.log('\ncluster snapshot revision R909: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
