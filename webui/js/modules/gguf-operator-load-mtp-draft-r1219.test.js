// gguf-operator-load-mtp-draft-r1219.test.js — R1219.
// MTP depth is an explicit operatorLoad field, not a hidden constant.
'use strict';
const assert = require('assert');
global.window = global;
window.GgufModule = { state: {} };
window.Utils = { escapeHtml: function (s) { return String(s == null ? '' : s); } };
require('./gguf-operator-load.js');
const M = window.GgufModule;
const html = M.operatorLoadBlockHtml({ mtpModel: true, loaded: true });
assert.ok(html.indexOf('data-mp-operator="mtpMaxDraft"') !== -1,
    'MTP draft field must be rendered for an MTP model');
const ctx = {
    querySelector: function () {
        return {
            querySelectorAll: function () {
                return [
                    { getAttribute: function () { return 'mtp'; }, value: 'true' },
                    { getAttribute: function () { return 'mtpMaxDraft'; }, value: '4' },
                ];
            },
        };
    },
};
const parsed = M.operatorLoadRead(ctx);
assert.strictEqual(parsed.mtp, true);
assert.strictEqual(parsed.mtpMaxDraft, 4);
console.log('gguf-operator-load-mtp-draft-r1219.test.js: OK');
