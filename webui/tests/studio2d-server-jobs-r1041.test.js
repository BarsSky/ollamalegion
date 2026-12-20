// studio2d-server-jobs-r1041.test.js - R1041 (2026-12-20): export history
// renderer/loader for studio2dworker is not a dead UI path.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); throw e; }
}

function makeNode(tag, cls) {
    return {
        tagName: String(tag || 'div').toUpperCase(),
        className: cls || '',
        textContent: '',
        children: [],
        get firstChild() { return this.children.length ? this.children[0] : null; },
        appendChild(c) { this.children.push(c); return c; },
        removeChild(c) {
            const i = this.children.indexOf(c);
            if (i >= 0) this.children.splice(i, 1);
            return c;
        },
        addEventListener() {}
    };
}

const host = makeNode('div', 'studio2d-server-jobs');
global.window = global;
global.window.location = { origin: 'http://studio.test' };
global.document = {
    readyState: 'complete',
    addEventListener() {},
    getElementById(id) { return id === 'studio2dServerJobs' ? host : null; },
    createElement(tag) { return makeNode(tag); }
};
require(path.join(__dirname, '..', 'js', 'modules', 'studio2d-page.js'));
const S = global.window.Studio2DPage;

check('renderServerJobs: renders id/state/progress/engine', function () {
    S.renderServerJobs([
        { id: 'job-1', state: 'completed', progress: 100, params: { engine: 'godot' } }
    ]);
    assert.strictEqual(host.children.length, 1);
    const text = host.children[0].textContent;
    assert.ok(text.indexOf('job-1') >= 0 && text.indexOf('completed') >= 0 &&
        text.indexOf('100%') >= 0 && text.indexOf('godot') >= 0, text);
});

check('renderServerJobs: empty state is explicit', function () {
    S.renderServerJobs([]);
    assert.strictEqual(host.children.length, 1);
    assert.ok(host.children[0].textContent.indexOf('Заданий экспорта пока нет') >= 0,
        host.children[0].textContent);
});

const calls = [];
global.fetch = function (url, opts) {
    calls.push({ url: String(url), opts: opts || {} });
    return Promise.resolve({
        ok: true, status: 200,
        json() { return Promise.resolve({ jobs: [{ id: 'job-2', state: 'running', progress: 40, params: { engine: 'unity' } }] }); }
    });
};

(async function () {
    const jobs = await S.loadServerJobs();
    assert.ok(calls.length === 1 && calls[0].url.indexOf('/api/v1/studio2d/jobs') >= 0,
        'GET ушёл не на jobs API: ' + (calls[0] && calls[0].url));
    assert.strictEqual(jobs.length, 1);
    assert.ok(host.children[0].textContent.indexOf('job-2') >= 0);
    console.log('  ✓ loadServerJobs: GET /api/v1/studio2d/jobs');
    console.log('\nPASS=' + (passed + 1));
})();
