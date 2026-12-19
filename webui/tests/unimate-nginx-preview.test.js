// unimate-nginx-preview.test.js — R912: UniMate previews must not be eaten by nginx static regex.
//
// Live defect: the WebUI is served from the same origin as /api/v1/*. The
// static-asset regex `location ~* \.(js|css|png|jpg|...)$` is evaluated after
// prefix locations and overrides a plain `location /api/`, so
// `/api/v1/unimate/assets/<id>/files/preview.png` and
// `/api/v1/unimate/artifacts/<job>/preview.png` were answered by nginx itself
// with 404 text/html. The browser then showed broken images in the rig cards
// and job cards, while the same URLs worked on the balancer directly.
//
// The fix is a `^~` prefix location for /api/v1/unimate/ (the balancer admin
// surface). This test pins the nginx contract and the frontend URL shape.
//
// Run: node webui/tests/unimate-nginx-preview.test.js
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

const ROOT = path.join(__dirname, '..', '..');
const nginx = fs.readFileSync(path.join(ROOT, 'webui', 'nginx.conf'), 'utf8');
const entrypoint = fs.readFileSync(path.join(ROOT, 'docker', 'webui', 'entrypoint.sh'), 'utf8');
const unimatePage = fs.readFileSync(path.join(ROOT, 'webui', 'js', 'modules', 'unimate-page.js'), 'utf8');

check('nginx has a ^~ prefix location for /api/v1/unimate/', function () {
    const m = nginx.match(/location\s+\^~\s+\/api\/v1\/unimate\/\s*\{([\s\S]*?)\n\s{4}\}/);
    assert.ok(m, 'нет location ^~ /api/v1/unimate/ — regex \\.png перехватит превью и артефакты');
});

check('UniMate prefix proxies via the dynamic admin upstream', function () {
    const m = nginx.match(/location\s+\^~\s+\/api\/v1\/unimate\/\s*\{([\s\S]*?)\n\s{4}\}/);
    assert.ok(m, 'блока нет');
    const body = m[1];
    assert.ok(/set \$lb_admin_upstream "\$\{API_HOST\}:\$\{API_PORT\}";/.test(body),
        'upstream не задан переменной (R229: статический upstream ломает панель при пересоздании балансера)');
    assert.ok(/proxy_pass http:\/\/\$lb_admin_upstream\$request_uri;/.test(body),
        'proxy_pass должен идти на admin API с сохранением пути и query');
    assert.ok(/proxy_buffering off;/.test(body),
        'для PNG/больших артефактов буферизация должна быть выключена');
});

check('there is no plain /api/v1/unimate/ location that the static regex can override', function () {
    const plain = nginx.match(/\n\s*location\s+\/api\/v1\/unimate\/\s*\{/g) || [];
    assert.strictEqual(plain.length, 0,
        'найден обычный prefix-location /api/v1/unimate/ без ^~ — его перекроет regex статики');
});

check('entrypoint substitutes API_HOST and API_PORT used by the admin upstream', function () {
    assert.ok(/API_HOST/.test(entrypoint) && /API_PORT/.test(entrypoint),
        'entrypoint не упоминает API_HOST/API_PORT');
});

check('UniMate page builds preview URLs under /api/v1/unimate/assets/.../files/', function () {
    assert.ok(/function assetFileUrl\(id, name\)/.test(unimatePage),
        'assetFileUrl пропал — превью ригов перестанут собираться');
    assert.ok(/['"]\/api\/v1\/unimate\/assets\/['"]/.test(unimatePage),
        'assetFileUrl должен вести на admin-поверхность /api/v1/unimate/assets/');
    assert.ok(/\/files\//.test(unimatePage),
        'assetFileUrl должен вести на .../files/<name>');
});

check('UniMate page builds artifact preview URLs under /api/v1/unimate/artifacts/', function () {
    assert.ok(/function artifactUrl\(jobId, name\)/.test(unimatePage),
        'artifactUrl пропал — превью анимаций перестанут собираться');
    assert.ok(/\/api\/v1\/unimate\/artifacts\//.test(unimatePage),
        'artifactUrl должен вести на /api/v1/unimate/artifacts/');
});

console.log('\nUniMate nginx preview: ' + passed + ' passed, ' + failures.length + ' failed');
if (failures.length) {
    failures.forEach(function (f) { console.error('  - ' + f); });
    process.exit(1);
}
