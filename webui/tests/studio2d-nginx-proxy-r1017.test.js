// studio2d-nginx-proxy-r1017.test.js - R1017 (2026-12-20): WebUI проксирует
// /api/v1/studio2d/ к опциональному studio2dworker, контейнер объявлен
// профилем studio2d, пакет собирается отдельным Dockerfile.
//
// Запуск: node webui/tests/studio2d-nginx-proxy-r1017.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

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

const ROOT = path.join(__dirname, '..', '..');
const read = function (p) { return fs.readFileSync(path.join(ROOT, p), 'utf8'); };
const nginx = read('webui/nginx.conf');
const entrypoint = read('docker/webui/entrypoint.sh');
const compose = read('deployments/docker-compose.stack.yml');

check('nginx: location /api/v1/studio2d/ через переменную и 424', function () {
    const m = nginx.match(/location\s+\/api\/v1\/studio2d\/\s*\{([\s\S]*?)\n\s{4}\}/);
    assert.ok(m, 'нет location /api/v1/studio2d/');
    assert.ok(/\$\{STUDIO2D_HOST\}:\$\{STUDIO2D_PORT\}/.test(m[1]), 'upstream не задан переменной');
    assert.ok(/proxy_pass http:\/\/\$studio2d_upstream/.test(m[1]), 'proxy_pass не через переменную');
    assert.ok(/error_page 502 504 = @studio2d_unavailable/.test(m[1]), 'нет обработчика недоступности');
    assert.ok(/location @studio2d_unavailable/.test(nginx), 'нет @studio2d_unavailable');
    assert.ok(/--profile studio2d/.test(nginx), 'в 424 нет способа включить модуль');
});

check('entrypoint: подставляет STUDIO2D_HOST/PORT и экспортирует их', function () {
    assert.ok(/: "\$\{STUDIO2D_HOST:=studio2dworker\}"/.test(entrypoint), 'нет дефолта STUDIO2D_HOST');
    assert.ok(/: "\$\{STUDIO2D_PORT:=18110\}"/.test(entrypoint), 'нет дефолта STUDIO2D_PORT');
    assert.ok(/export REEXPORT_HOST REEXPORT_PORT API_TOKEN STUDIO2D_HOST STUDIO2D_PORT/.test(entrypoint),
        'переменные STUDIO2D не экспортированы');
    assert.ok(entrypoint.indexOf('s|\\${STUDIO2D_HOST}|') >= 0, 'нет sed для STUDIO2D_HOST');
    assert.ok(entrypoint.indexOf('s|\\${STUDIO2D_PORT}|') >= 0, 'нет sed для STUDIO2D_PORT');
});

check('compose: studio2dworker под профилем studio2d, loopback-порт, healthcheck, том', function () {
    const m = compose.match(/\n  studio2dworker:\n([\s\S]*?)\n\n/);
    assert.ok(m, 'нет сервиса studio2dworker');
    assert.ok(/profiles: \["studio2d"\]/.test(m[1]), 'нет профиля studio2d');
    assert.ok(/docker\/studio2dworker\/Dockerfile/.test(m[1]), 'нет Dockerfile');
    assert.ok(/127\.0\.0\.1:\$\{STUDIO2D_PORT_HOST:-18110\}:18110/.test(m[1]), 'порт не loopback');
    assert.ok(/healthcheck:/.test(m[1]), 'нет healthcheck');
    assert.ok(/studio2d_data:\/app\/data/.test(m[1]), 'нет тома /app/data');
    assert.ok(/studio2d_data:\n    name: ol-studio2d-data/.test(compose), 'нет named volume');
    assert.ok(fs.existsSync(path.join(ROOT, 'docker/studio2dworker/Dockerfile')), 'Dockerfile отсутствует');
});

console.log('\nPASS=' + passed);
