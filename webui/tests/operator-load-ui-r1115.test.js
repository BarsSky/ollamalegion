// operator-load-ui-r1115.test.js — R1115 A+: operator-only MoE/MTP block.
'use strict';
const assert = require('assert');
const fs = require('fs');
const path = require('path');
global.window = global;
global.Utils = { escapeHtml: function (s) { return String(s == null ? '' : s); } };
global.I18N = { t: function (key, fallback) { return fallback === undefined ? key : fallback; } };
require(path.join(__dirname, '..', 'js', 'modules', 'gguf-operator-load.js'));
const M = global.GgufModule;

function field(value, type) {
    return {
        value: value,
        getAttribute: function () { return type; }
    };
}
function fakeRoot(profile) {
    const fields = {
        moeCacheMib: field('', 'moeCacheMib'),
        moeCacheCpuShare: field('', 'moeCacheCpuShare'),
        nCpuMoe: field('', 'nCpuMoe'),
        mtp: field('', 'mtp')
    };
    const block = {
        querySelectorAll: function (sel) {
            return sel === '[data-mp-operator]' ? Object.keys(fields).map(function (k) { return fields[k]; }) : [];
        }
    };
    return {
        _fields: fields,
        _block: block,
        querySelector: function (sel) { return sel === '[data-mp-block="operator-load"]' ? block : null; }
    };
}

let passed = 0;
function check(name, fn) { try { fn(); passed++; console.log('  ✓ ' + name); } catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; } }

check('R1115: блок содержит operator-only поля и предупреждение', () => {
    const html = M.operatorLoadBlockHtml({ mtpModel: true });
    assert.ok(html.indexOf('data-mp-operator="moeCacheMib"') !== -1);
    assert.ok(html.indexOf('data-mp-operator="moeCacheCpuShare"') !== -1);
    assert.ok(html.indexOf('data-mp-operator="nCpuMoe"') !== -1);
    assert.ok(html.indexOf('data-mp-operator="mtp"') !== -1);
    assert.ok(html.indexOf('CPPWORKER_ENABLE_MOE_CACHE') !== -1);
    assert.ok(html.indexOf('data-role="moe-help"') !== -1 || html.indexOf('gguf.moe_help_title') !== -1);
});

check('R1135: MTP-поле скрыто для модели без MTP-слоя', () => {
    const html = M.operatorLoadBlockHtml({ mtpModel: false });
    assert.strictEqual(html.indexOf('data-mp-operator="mtp"'), -1);
    assert.ok(html.indexOf('data-mp-mtp-note="unsupported"') !== -1);
    const unknown = M.operatorLoadBlockHtml({});
    assert.strictEqual(unknown.indexOf('data-mp-operator="mtp"'), -1);
});

check('R1154: MTP helper status/acceptance отрисовываются в operator facts', () => {
    const html = M.operatorLoadBlockHtml({
        mtpModel: true,
        loaded: true,
        mtpStats: { active: true, requests: 3, drafted: 10, accepted: 7, generated: 12 }
    });
    assert.ok(html.indexOf('helper=active') !== -1);
    assert.ok(html.indexOf('requests=3') !== -1);
    assert.ok(html.indexOf('drafted=10') !== -1);
    assert.ok(html.indexOf('accepted=7') !== -1);
    assert.ok(html.indexOf('acceptRate=70.0%') !== -1);
});

check('R1141: advisor MoE отрисовывает рекомендацию и ручную подстановку', () => {
    const block = M.operatorLoadBlockHtml({ mtpModel: false, model: 'cascade', contextSize: 8192 });
    assert.ok(block.indexOf('data-mp-advice="cascade"') !== -1);
    const html = M.operatorLoadAdviceHtmlR1141({
        estimatedFit: false,
        rpcRecommended: true,
        reason: 'estimated fit',
        fitReason: 'CPU experts exceed RAM',
        warnings: ['fit is an estimate'],
        recommendedOperatorLoad: { nCpuMoe: 46, moeCacheMib: 0 },
        recommendedLoadMode: 'none'
    });
    assert.ok(html.indexOf('nCpuMoe=46') !== -1);
    assert.ok(html.indexOf('data-mp-advice-apply="1"') !== -1);
    assert.ok(html.indexOf('nCpuMoe=46') !== -1 && html.indexOf('loadMode:') !== -1);
});

check('R1137: загруженная модель показывает requested/planned/applied/capability', () => {
    const html = M.operatorLoadBlockHtml({
        mtpModel: false,
        loaded: true,
        requested: { moeCacheMib: 1024, nCpuMoe: 23 },
        planned: { moeCacheMib: 1024, nCpuMoe: 23 },
        applied: { moeCacheMib: 1024, nCpuMoe: 23 },
        loadCapabilities: { moe: true, mtpModel: false, mode: 'on', reason: 'model has no MTP layer' }
    });
    assert.ok(html.indexOf('data-role="operator-facts"') !== -1);
    assert.ok(html.indexOf('moeCacheMib=1024') !== -1);
    assert.ok(html.indexOf('nCpuMoe=23') !== -1);
    assert.ok(html.indexOf('MoE=✓') !== -1);
    assert.ok(html.indexOf('MTPModel=—') !== -1);
});

check('R1115: fill/read сохраняют значения и различают false', () => {
    const root = fakeRoot();
    M.operatorLoadFill(root, { operatorLoad: { moeCacheMib: 256, moeCacheCpuShare: 0.25, nCpuMoe: 2, mtp: false } });
    const out = M.operatorLoadRead(root);
    assert.strictEqual(out.moeCacheMib, 256);
    assert.strictEqual(out.moeCacheCpuShare, 0.25);
    assert.strictEqual(out.nCpuMoe, 2);
    assert.strictEqual(out.mtp, false);
    assert.strictEqual(root._ggufMpOperatorHadProfile, true);
    assert.strictEqual(root._fields.mtp.value, 'false');
});

check('R1115: пустой блок после профиля читается как очистка', () => {
    const root = fakeRoot();
    M.operatorLoadFill(root, { operatorLoad: { nCpuMoe: 2 } });
    root._fields.nCpuMoe.value = '';
    const out = M.operatorLoadRead(root);
    assert.deepStrictEqual(out, {});
    assert.strictEqual(root._ggufMpOperatorHadProfile, true);
});

check('R1115: params-модуль подключает блок и собирает operatorLoad', () => {
    const p = path.resolve(__dirname, '..', 'js', 'modules', 'gguf-detail-params.js');
    const s = fs.readFileSync(p, 'utf8');
    assert.ok(s.indexOf('operatorLoadBlockHtml') !== -1);
    assert.ok(s.indexOf('operatorLoadRead') !== -1);
    assert.ok(s.indexOf('operatorLoadFill') !== -1);
});

console.log('\noperator load UI R1115: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
