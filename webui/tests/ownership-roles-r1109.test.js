// ownership-roles-r1109.test.js — R1109: shared/exclusive роли в API и мониторе.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const ROOT = path.resolve(__dirname, '..', '..');
const read = (rel) => fs.readFileSync(path.join(ROOT, rel), 'utf8');

let passed = 0;
function check(name, fn) {
    try { fn(); passed++; console.log('  ✓ ' + name); }
    catch (e) { console.error('  ✗ ' + name + ' — ' + (e && e.message)); process.exitCode = 1; }
}

check('R1109: ownership mode/shared plan поддержан в коде', () => {
    const policy = read('internal/balancer/ownership_policy_r1109.go');
    assert.ok(policy.indexOf('modelOwnershipModeSharedR1109') >= 0, 'нет shared-режима');
    assert.ok(policy.indexOf('modelOwnershipModeExclusiveR1109') >= 0, 'нет exclusive-режима');
    assert.ok(policy.indexOf('ownershipChatPrivilegesActiveR910') >= 0, 'нет проверки active lease');
    const ownership = read('internal/balancer/model_ownership.go');
    assert.ok(ownership.indexOf('claimModelOwnershipForLoadR1109') >= 0, 'claim не получает plan/mode');
    assert.ok(ownership.indexOf('ownershipLeaseActiveR910(rec)') >= 0, 'lease не ограничивает touch/owner');
});

check('R1109: API отдаёт роли, монитор показывает общую копию и владельца', () => {
    const sessions = read('internal/api/handlers_sessions.go');
    assert.ok(sessions.indexOf('OwnershipMode') >= 0, 'sessions API не отдаёт ownershipMode');
    assert.ok(sessions.indexOf('ConfigAuthority') >= 0, 'sessions API не отдаёт configAuthority');
    assert.ok(sessions.indexOf('LoadInitiatorChatID') >= 0, 'sessions API не отдаёт loadInitiator');
    const ui = read('webui/js/monitor/ui-renderer.js');
    assert.ok(ui.indexOf('ownershipMode') >= 0, 'монитор не читает ownershipMode');
    assert.ok(ui.indexOf('monitor.sessions.sharedCopy') >= 0, 'нет бейджа общей копии');
    assert.ok(ui.indexOf('monitor.sessions.ownerOther') >= 0, 'не-owner строка не показывает владельца');
    assert.ok(ui.indexOf("ownershipMode !== 'shared'") >= 0, 'shared-копия всё ещё предлагает assign owner');
});

check('R1109: ручной apply/reload снимает chat-owner, R900 partial слои advisory', () => {
    const profiles = read('internal/api/handlers_cppworker_profiles.go');
    assert.ok(profiles.indexOf('ReleaseModelOwnershipR910(backend.ID, modelName)') >= 0,
        'ручной reload не сбрасывает chat-owner');
    const cluster = read('internal/api/handlers_cluster_models_result.go');
    assert.ok(cluster.indexOf('ReleaseModelOwnershipR910') >= 0, 'ручной cluster reload не сбрасывает owner');
    const load = read('internal/balancer/load_plan.go');
    assert.ok(load.indexOf('partialGPULayersForLoadR1109') >= 0, 'нет R900 advisory helper');
    const helper = read('internal/balancer/llamacpp_backend_helpers.go');
    assert.ok(helper.indexOf('partialGPULayersForLoadR1109') >= 0, 'R900 plan всё ещё фиксирует GPU-слои без configured');
});

check('R1109: i18n пары для ролей', () => {
    const ru = read('webui/js/i18n/ru.js');
    const en = read('webui/js/i18n/en.js');
    ['monitor.sessions.sharedCopy', 'monitor.sessions.loadInitiator',
        'monitor.sessions.ownerOther', 'monitor.sessions.configOperator'].forEach((key) => {
        assert.ok(ru.indexOf('"' + key + '"') >= 0, 'нет ru-ключа ' + key);
        assert.ok(en.indexOf('"' + key + '"') >= 0, 'нет en-ключа ' + key);
    });
});

console.log('\nownership roles R1109: ' + passed + ' passed');
if (process.exitCode) process.exit(1);
