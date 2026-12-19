// unimate-page-keyed-r911.test.js — R911: списки заданий и ригов на странице
// UniMate обновляются keyed, а не полной перерисовкой innerHTML на каждом poll.
'use strict';

const assert = require('assert');
const path = require('path');

function FakeNode(tag) {
    this.tagName = String(tag || 'div').toUpperCase();
    this.children = [];
    this.parentNode = null;
    this.attributes = {};
    this.className = '';
    this.writes = 0;
    var html = '';
    Object.defineProperty(this, 'innerHTML', {
        get: function () { return html; },
        set: function (v) {
            html = String(v);
            this.writes++;
            if (this.isContainer) {
                this.children = [];
            }
        }
    });
}
FakeNode.prototype.setAttribute = function (k, v) { this.attributes[k] = String(v); };
FakeNode.prototype.getAttribute = function (k) {
    return Object.prototype.hasOwnProperty.call(this.attributes, k) ? this.attributes[k] : null;
};
FakeNode.prototype.appendChild = function (n) {
    if (n.parentNode) n.parentNode.removeChild(n);
    n.parentNode = this;
    this.children.push(n);
    return n;
};
FakeNode.prototype.removeChild = function (n) {
    var i = this.children.indexOf(n);
    if (i >= 0) { this.children.splice(i, 1); n.parentNode = null; }
    return n;
};
FakeNode.prototype.insertBefore = function (n, ref) {
    if (n.parentNode) n.parentNode.removeChild(n);
    var i = ref ? this.children.indexOf(ref) : -1;
    if (i < 0) i = this.children.length;
    this.children.splice(i, 0, n);
    n.parentNode = this;
    return n;
};
FakeNode.prototype.contains = function (n) {
    for (var i = 0; i < this.children.length; i++) {
        if (this.children[i] === n || this.children[i].contains(n)) return true;
    }
    return false;
};

const jobsBox = new FakeNode('div');
jobsBox.id = 'unimateJobs';
jobsBox.isContainer = true;
const assetsBox = new FakeNode('div');
assetsBox.id = 'unimateAssets';
assetsBox.isContainer = true;
const els = { unimateJobs: jobsBox, unimateAssets: assetsBox };

global.window = global;
global.document = {
    readyState: 'loading',
    activeElement: null,
    getElementById: function (id) { return els[id] || null; },
    createElement: function (tag) { return new FakeNode(tag); },
    addEventListener: function () {},
    querySelector: function () { return null; },
    querySelectorAll: function () { return []; }
};
global.UIState = {
    getString: function (k, f) { return f; },
    setString: function () {}
};
global.localStorage = { getItem: function () { return null; }, setItem: function () {} };
global.CustomEvent = function () {};
global.I18N = undefined;

require(path.join(__dirname, '..', 'js', 'modules', 'unimate-page.js'));
const U = global.window.UnimatePage;

function job(id, status, progress) {
    return {
        id: id, status: status, stage: 'animating', progress: progress,
        assetName: 'humanoid', assetId: 'a1', engine: 'mock-unimate', model: 'mock-walk',
        prompt: 'An object walks forward.', artifacts: []
    };
}

U.renderJobs([job('job-a', 'running', 10), job('job-b', 'running', 5)]);
assert.strictEqual(jobsBox.children.length, 2, 'две keyed-карточки');
const a = jobsBox.children[0];
const b = jobsBox.children[1];
assert.strictEqual(a.getAttribute('data-job-id'), 'job-a');
assert.strictEqual(b.getAttribute('data-job-id'), 'job-b');
assert.ok(a.innerHTML.indexOf('unimate-job-head') >= 0);
const aWrites = a.writes;
const bWrites = b.writes;

// Прогресс изменился у A, B не менялся: узлы те же, DOM B не переписан.
U.renderJobs([job('job-a', 'running', 50), job('job-b', 'running', 5)]);
assert.strictEqual(jobsBox.children[0], a, 'узел A потерян');
assert.strictEqual(jobsBox.children[1], b, 'узел B потерян');
assert.ok(a.innerHTML.indexOf('width:50%') >= 0, 'прогресс A не обновлён');
assert.strictEqual(a.writes, aWrites + 1, 'A должен обновиться ровно один раз');
assert.strictEqual(b.writes, bWrites, 'неизменённая карточка B перерисована');

// Перестановка: identity сохраняется, порядок меняется.
U.renderJobs([job('job-b', 'running', 5), job('job-a', 'running', 50)]);
assert.strictEqual(jobsBox.children[0], b);
assert.strictEqual(jobsBox.children[1], a);

// Удаление B и добавление C.
U.renderJobs([job('job-a', 'running', 50), job('job-c', 'queued', 0)]);
assert.strictEqual(jobsBox.children.length, 2);
assert.strictEqual(jobsBox.children[0], a, 'A не должен пересоздаваться');
assert.strictEqual(jobsBox.children[1].getAttribute('data-job-id'), 'job-c');
assert.strictEqual(b.parentNode, null, 'удалённый B остался в DOM');

// Риги: список создаётся один раз, неизменённая карточка не перерисовывается.
function asset(id, status, joints) {
    return { id: id, name: id, format: 'glb', status: status, joints: joints || 20, bytes: 100 };
}
U.renderAssets([asset('rig-a', 'uploaded'), asset('rig-b', 'preprocessed')]);
assert.strictEqual(assetsBox.children.length, 1, 'нужен контейнер unimate-asset-list');
const list = assetsBox.children[0];
assert.strictEqual(list.className, 'unimate-asset-list');
assert.strictEqual(list.children.length, 2);
const ra = list.children[0];
const rb = list.children[1];
const rbWrites = rb.writes;
U.renderAssets([asset('rig-a', 'preprocessing'), asset('rig-b', 'preprocessed')]);
assert.strictEqual(list.children[0], ra, 'узел rig-a потерян');
assert.strictEqual(list.children[1], rb, 'узел rig-b потерян');
assert.ok(ra.innerHTML.indexOf('preprocessing') >= 0, 'статус rig-a не обновлён');
assert.strictEqual(rb.writes, rbWrites, 'неизменённая карточка rig-b перерисована');

// R912: фокус на кнопке отмены не теряется при keyed-обновлении прогресса.
const focusJob = job('job-focus', 'running', 10);
U.renderJobs([focusJob]);
const focusCard = jobsBox.children[0];
const oldCancel = new FakeNode('button');
oldCancel.setAttribute('data-unimate-action', 'cancel-job');
const newCancel = new FakeNode('button');
newCancel.setAttribute('data-unimate-action', 'cancel-job');
newCancel.focus = function () { document.activeElement = this; };
focusCard.contains = function (n) { return n === oldCancel; };
focusCard.querySelector = function (sel) {
    return sel === '[data-unimate-action="cancel-job"]' ? newCancel : null;
};
document.activeElement = oldCancel;
U.renderJobs([Object.assign({}, focusJob, { progress: 20 })]);
assert.strictEqual(document.activeElement, newCancel, 'фокус на кнопке отмены потерян при обновлении прогресса');
document.activeElement = null;

// Пустой список очищает контейнер.
U.renderJobs([]);
assert.strictEqual(jobsBox.children.length, 0);
assert.ok(jobsBox.innerHTML.indexOf('unimate-empty') >= 0);

console.log('unimate keyed render: OK');
