// gguf-sampling-warning-r1093.test.js — R1093.
//
// Loading a model must visibly warn when the model profile has no
// recommendedSampling. The warning is advisory and never blocks the load.
const assert = require('assert');

global.window = global;
window.GgufModule = {
    state: {},
    showToast: function () {},
    _: function (k, d) { return d || k; },
    stripGGUF: function (n) { return n; },
};
require('./gguf-renderer-actions.js');
const M = window.GgufModule;

(async function () {
    const toasts = [];
    M.showToast = function (msg, kind) { toasts.push({ msg: msg, kind: kind }); };
    let profiles = { 'model-without': { recommendedSampling: null }, 'model-with': { recommendedSampling: { temperature: 0.6 } } };
    window.Api = {
        cppworkerModelProfiles: {
            get: function (name) {
                return Promise.resolve({ profile: profiles[name] || {} });
            },
        },
    };
    M.warnIfNoSamplingR1093('model-without');
    M.warnIfNoSamplingR1093('model-with');
    await new Promise(function (resolve) { setTimeout(resolve, 0); });
    assert.strictEqual(toasts.length, 1, 'only the model without recommendations should warn');
    assert.strictEqual(toasts[0].kind, 'warning');
    assert.ok(/recommendedSampling|сэмплинг/i.test(toasts[0].msg), 'warning must name the missing sampling recommendation');

    // A missing profile (404) is the same absence.
    M.showToast = function (msg, kind) { toasts.push({ msg: msg, kind: kind }); };
    window.Api.cppworkerModelProfiles.get = function () { return Promise.reject(new Error('HTTP 404 not found')); };
    M.warnIfNoSamplingR1093('no-profile');
    await new Promise(function (resolve) { setTimeout(resolve, 0); });
    assert.strictEqual(toasts.length, 2, '404/no profile must also warn');
    console.log('PASS: sampling recommendation load warning');
})().catch(function (err) {
    console.error('FAIL:', err && err.stack || err);
    process.exitCode = 1;
});
