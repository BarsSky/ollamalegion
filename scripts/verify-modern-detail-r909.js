#!/usr/bin/env node
// verify-modern-detail-r909.js — R909 follow-up: persistent keyed GGUF detail shell.
//
// Optional browser check (Edge/Chromium required). It loads the committed
// modern-ui.js bundle into a minimal page and verifies the properties that node
// tests cannot: About and Downloads share the persistent shell, keyed section
// DOM nodes survive store updates, the delegated backend-refresh button still
// works after the header is rebuilt, and unmount clears the panel before the
// legacy renderer takes over.
'use strict';

const assert = require('assert');
const http = require('http');
const fs = require('fs');
const path = require('path');
const { chromium } = require(path.join(__dirname, '..', 'node_modules', 'playwright'));
const BUNDLE = fs.readFileSync(path.join(__dirname, '..', 'webui', 'js', 'modules', 'modern-ui.js'));

const HTML = `<!doctype html><html><body>
<div id="ggufDetailPanel" class="gguf-detail-panel"></div>
<script src="/modern-ui.js"></script>
<script>
window.__about1 = {
  pane: 'about',
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">R</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">T</div>',
  about: {
    left: [{key:'gpu', html:'<div class="gpu">GPU1</div>'}],
    right: [{key:'worker', html:'<div class="worker">W1</div>'}],
    accessHtml: '<div class="access">A1</div>'
  }
};
window.__about2 = {
  pane: 'about',
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">R2</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">T2</div>',
  about: {
    left: [{key:'gpu', html:'<div class="gpu">GPU2</div>'}],
    right: [{key:'worker', html:'<div class="worker">W2</div>'}],
    accessHtml: '<div class="access">A2</div>'
  }
};
window.__downloads = {
  pane: 'downloads',
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">D</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">TD</div>',
  sections: [
    {key:'active', html:'<div class="gguf-downloads-section">ACTIVE</div>'},
    {key:'orphans', html:'<div class="gguf-downloads-section">ORPHANS</div>'}
  ]
};
window.__hf1 = {
  pane: 'hf',
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">H</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">TH</div>',
  search: {query:'qwen', placeholder:'Find a model', label:'Search'},
  sections: [
    {key:'results', html:'<div id="ggufHfSearchResults">RESULTS-1</div>'},
    {key:'files', html:'<div id="ggufHfModelFiles">FILES-1</div>'}
  ]
};
window.__hf2 = {
  pane: 'hf',
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">H2</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">TH2</div>',
  search: {query:'qwen2', placeholder:'Find a model', label:'Search'},
  sections: [
    {key:'results', html:'<div id="ggufHfSearchResults">RESULTS-2</div>'},
    {key:'files', html:'<div id="ggufHfModelFiles">FILES-2</div>'}
  ]
};
window.__models1 = {
  pane: 'models',
  backendId: 'b1',
  headerHtml: '<div class="gguf-detail-header">M</div>',
  tabsHtml: '<div class="gguf-detail-tabs">TM</div>',
  noteHtml: '',
  emptyHtml: '',
  cards: [{
    key: 'm.gguf|/models/m.gguf',
    name: 'm.gguf',
    infoHtml: '<div class="gguf-local-name">MODEL-1</div>',
    actionsHtml: '',
    summaryHtml: 'Params',
    editorHtml: '<div class="gguf-mp-editor" data-model="m.gguf"><input id="mpTest" data-field="contextLength" value="1024"></div>'
  }]
};
window.__models2 = {
  pane: 'models',
  backendId: 'b1',
  headerHtml: '<div class="gguf-detail-header">M2</div>',
  tabsHtml: '<div class="gguf-detail-tabs">TM2</div>',
  noteHtml: '',
  emptyHtml: '',
  cards: [{
    key: 'm.gguf|/models/m.gguf',
    name: 'm.gguf',
    infoHtml: '<div class="gguf-local-name">MODEL-2</div>',
    actionsHtml: '',
    summaryHtml: 'Params',
    editorHtml: '<div class="gguf-mp-editor" data-model="m.gguf"><input id="mpTest" data-field="contextLength" value="2048"></div>'
  }]
};
window.__loaded1 = {
  pane: 'loaded',
  backendId: 'b1',
  headerHtml: '<div class="gguf-detail-header">L</div>',
  tabsHtml: '<div class="gguf-detail-tabs">TL</div>',
  unloadingHtml: '',
  loadingHtml: '',
  emptyHtml: '',
  cards: [{
    key: 'gemma|h',
    name: 'gemma',
    bodyHtml: '<div class="gguf-loaded-model-name">LOADED-1</div>',
    summaryHtml: 'Params',
    editorHtml: '<div class="gguf-mp-editor" data-model="gemma"><div class="gguf-mp-block" data-mp-block="active">ACTIVE-1</div><div class="gguf-mp-block" data-mp-block="form"><input id="loadedMpTest" data-field="contextLength" value="1024"></div></div>'
  }]
};
window.__loaded2 = {
  pane: 'loaded',
  backendId: 'b1',
  headerHtml: '<div class="gguf-detail-header">L2</div>',
  tabsHtml: '<div class="gguf-detail-tabs">TL2</div>',
  unloadingHtml: '',
  loadingHtml: '',
  emptyHtml: '',
  cards: [{
    key: 'gemma|h',
    name: 'gemma',
    bodyHtml: '<div class="gguf-loaded-model-name">LOADED-2</div>',
    summaryHtml: 'Params',
    editorHtml: '<div class="gguf-mp-editor" data-model="gemma"><div class="gguf-mp-block" data-mp-block="active">ACTIVE-2</div><div class="gguf-mp-block" data-mp-block="form"><input id="loadedMpTest" data-field="contextLength" value="2048"></div></div>'
  }]
};
window.__settings = {
  pane: 'settings',
  backendId: 'b1',
  headerHtml: '<div class="gguf-detail-header">S</div>',
  tabsHtml: '<div class="gguf-detail-tabs">TS</div>',
  settingsHtml: '<div class="gguf-settings-form"><div id="ggufBackendOptionsContainer">OPTIONS</div></div>'
};
window.__settingsHookCalls = 0;
window.GgufModule = {
  afterModernSettingsMountR910: function () { window.__settingsHookCalls++; }
};
window.__clicks = 0;
window.__searchClicks = 0;
const panel = document.getElementById('ggufDetailPanel');
panel.addEventListener('click', function (e) {
  if (e.target.closest && e.target.closest('#ggufRefreshDetail')) window.__clicks++;
  if (e.target.closest && e.target.closest('#ggufHfDetailSearchBtn')) window.__searchClicks++;
});
window.__mount = function (data) { ModernUI.ggufDetail.mount(panel, data); };
window.__unmount = function () { return ModernUI.ggufDetail.unmount(panel); };
window.__hasApi = !!(window.ModernUI && window.ModernUI.ggufDetail);
</script></body></html>`;

(async function main() {
    const server = http.createServer(function (req, res) {
        if (req.url.indexOf('/modern-ui.js') === 0) {
            res.writeHead(200, { 'Content-Type': 'text/javascript; charset=utf-8' });
            res.end(BUNDLE);
            return;
        }
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
        res.end(HTML);
    });
    await new Promise(function (resolve) { server.listen(0, '127.0.0.1', resolve); });
    const port = server.address().port;
    const browser = await chromium.launch({ channel: 'msedge', headless: true });
    try {
        const page = await browser.newPage();
        await page.goto('http://127.0.0.1:' + port + '/', { waitUntil: 'load' });
        assert.strictEqual(await page.evaluate(function () { return window.__hasApi; }), true,
            'ModernUI.ggufDetail is missing from the bundle');

        await page.evaluate(function () {
            window.__mount(window.__about1);
            window.__gpu = document.querySelector('[data-gguf-about-key="gpu"]');
        });
        await page.waitForTimeout(50);
        const aboutKeys = await page.evaluate(function () {
            return Array.from(document.querySelectorAll('[data-gguf-detail-key]'))
                .map(function (n) { return n.getAttribute('data-gguf-detail-key'); });
        });
        assert.deepStrictEqual(aboutKeys, ['gpu', 'worker', 'access'],
            'About island did not render keyed sections: ' + JSON.stringify(aboutKeys));

        await page.locator('#ggufRefreshDetail').click();
        assert.strictEqual(await page.evaluate(function () { return window.__clicks; }), 1,
            'delegated backend refresh button did not work in the About shell');

        await page.evaluate(function () { window.__mount(window.__about2); });
        await page.waitForTimeout(80);
        const aboutAfter = await page.evaluate(function () {
            const gpu = document.querySelector('[data-gguf-about-key="gpu"]');
            return {
                same: gpu === window.__gpu,
                gpu: gpu ? gpu.innerHTML : '',
                worker: (document.querySelector('[data-gguf-about-key="worker"]') || {}).innerHTML || '',
            };
        });
        assert.strictEqual(aboutAfter.same, true, 'About section DOM node was replaced on store update');
        assert.ok(aboutAfter.gpu.indexOf('GPU2') !== -1 && aboutAfter.worker.indexOf('W2') !== -1,
            'About section content did not update: ' + JSON.stringify(aboutAfter));

        await page.locator('#ggufRefreshDetail').click();
        assert.strictEqual(await page.evaluate(function () { return window.__clicks; }), 2,
            'delegated refresh button stopped working after header rebuild');

        await page.evaluate(function () { window.__mount(window.__downloads); });
        await page.waitForTimeout(80);
        const downloads = await page.evaluate(function () {
            return {
                keys: Array.from(document.querySelectorAll('[data-gguf-detail-key]'))
                    .map(function (n) { return n.getAttribute('data-gguf-detail-key'); }),
                about: document.querySelectorAll('[data-gguf-about-key]').length,
                text: (document.getElementById('ggufDetailContent') || {}).textContent || '',
            };
        });
        assert.deepStrictEqual(downloads.keys, ['active', 'orphans'],
            'Downloads keyed sections did not replace About: ' + JSON.stringify(downloads.keys));
        assert.strictEqual(downloads.about, 0, 'About-only keyed nodes survived the pane switch');
        assert.ok(downloads.text.indexOf('ACTIVE') !== -1 && downloads.text.indexOf('ORPHANS') !== -1,
            'Downloads section content missing');

        await page.evaluate(function () { window.__mount(window.__hf1); });
        await page.waitForTimeout(50);
        await page.evaluate(function () {
            window.__hfInput = document.getElementById('ggufHfDetailSearch');
            window.__hfResults = document.querySelector('[data-gguf-detail-key="results"]');
        });
        const hfStart = await page.evaluate(function () {
            return {
                input: !!window.__hfInput,
                value: (window.__hfInput || {}).value || '',
                results: (window.__hfResults || {}).textContent || '',
            };
        });
        assert.strictEqual(hfStart.input, true, 'HF keyed search input missing');
        assert.strictEqual(hfStart.value, 'qwen', 'HF search input did not receive the query');
        assert.ok(hfStart.results.indexOf('RESULTS-1') !== -1, 'HF results section missing');

        await page.fill('#ggufHfDetailSearch', 'qwen2');
        await page.evaluate(function () { window.__mount(window.__hf2); });
        await page.waitForTimeout(80);
        const hfAfter = await page.evaluate(function () {
            const input = document.getElementById('ggufHfDetailSearch');
            const results = document.querySelector('[data-gguf-detail-key="results"]');
            return {
                sameInput: input === window.__hfInput,
                value: input ? input.value : '',
                sameResults: results === window.__hfResults,
                text: (document.getElementById('ggufDetailContent') || {}).textContent || '',
            };
        });
        assert.strictEqual(hfAfter.sameInput, true, 'HF search input DOM node was replaced on store update');
        assert.strictEqual(hfAfter.value, 'qwen2', 'HF search input value was not preserved/updated');
        assert.strictEqual(hfAfter.sameResults, true, 'HF keyed results wrapper was replaced on store update');
        assert.ok(hfAfter.text.indexOf('RESULTS-2') !== -1 && hfAfter.text.indexOf('FILES-2') !== -1,
            'HF sections did not update: ' + hfAfter.text);
        await page.locator('#ggufHfDetailSearchBtn').click();
        assert.strictEqual(await page.evaluate(function () { return window.__searchClicks; }), 1,
            'delegated HF search button did not work inside the shell');

        await page.evaluate(function () { window.__mount(window.__models1); });
        await page.waitForTimeout(50);
        await page.locator('.gguf-mp-summary').click();
        await page.waitForTimeout(50);
        const modelStart = await page.evaluate(function () {
            window.__modelCard = document.querySelector('.gguf-local-card');
            window.__mpInput = document.getElementById('mpTest');
            return {
                cardName: (document.querySelector('.gguf-local-name') || {}).textContent || '',
                input: !!window.__mpInput,
                editor: !!document.querySelector('.gguf-mp-editor'),
                open: !!document.querySelector('details.gguf-mp-acc[open]'),
            };
        });
        assert.strictEqual(modelStart.cardName, 'MODEL-1', 'model card not rendered');
        assert.strictEqual(modelStart.input, true, 'model params input not injected');
        assert.strictEqual(modelStart.editor, true, 'model params editor missing in card');
        assert.strictEqual(modelStart.open, true, 'model params details did not open');

        await page.fill('#mpTest', '7777');
        await page.evaluate(function () { window.__mount(window.__models2); });
        await page.waitForTimeout(80);
        const modelAfter = await page.evaluate(function () {
            const card = document.querySelector('.gguf-local-card');
            const input = document.getElementById('mpTest');
            return {
                sameCard: card === window.__modelCard,
                sameInput: input === window.__mpInput,
                value: input ? input.value : '',
                name: (document.querySelector('.gguf-local-name') || {}).textContent || '',
                open: !!document.querySelector('details.gguf-mp-acc[open]'),
            };
        });
        assert.strictEqual(modelAfter.sameCard, true, 'model card DOM node was replaced on store update');
        assert.strictEqual(modelAfter.sameInput, true, 'model params input was replaced on store update');
        assert.strictEqual(modelAfter.value, '7777', 'operator input was lost on store update');
        assert.strictEqual(modelAfter.open, true, 'open model params details closed on store update');
        assert.strictEqual(modelAfter.name, 'MODEL-2', 'model card info did not update');

        await page.evaluate(function () { window.__mount(window.__loaded1); });
        await page.waitForTimeout(50);
        await page.locator('details.gguf-mp-acc .gguf-mp-summary').click();
        await page.waitForTimeout(50);
        const loadedStart = await page.evaluate(function () {
            window.__loadedCard = document.querySelector('.gguf-loaded-model-item');
            window.__loadedInput = document.getElementById('loadedMpTest');
            return {
                cardName: (document.querySelector('.gguf-loaded-model-name') || {}).textContent || '',
                input: !!window.__loadedInput,
                active: (document.querySelector('[data-mp-block="active"]') || {}).textContent || '',
                open: !!document.querySelector('details.gguf-mp-acc[open]'),
            };
        });
        assert.strictEqual(loadedStart.cardName, 'LOADED-1', 'loaded card not rendered');
        assert.strictEqual(loadedStart.input, true, 'loaded params input not injected');
        assert.strictEqual(loadedStart.active, 'ACTIVE-1', 'loaded active block missing');
        assert.strictEqual(loadedStart.open, true, 'loaded params details did not open');
        await page.fill('#loadedMpTest', '7777');

        await page.evaluate(function () { window.__mount(window.__loaded2); });
        await page.waitForTimeout(80);
        const loadedAfter = await page.evaluate(function () {
            const card = document.querySelector('.gguf-loaded-model-item');
            const input = document.getElementById('loadedMpTest');
            return {
                sameCard: card === window.__loadedCard,
                sameInput: input === window.__loadedInput,
                value: input ? input.value : '',
                active: (document.querySelector('[data-mp-block="active"]') || {}).textContent || '',
                name: (document.querySelector('.gguf-loaded-model-name') || {}).textContent || '',
                open: !!document.querySelector('details.gguf-mp-acc[open]'),
            };
        });
        assert.strictEqual(loadedAfter.sameCard, true, 'loaded card DOM node was replaced on store update');
        assert.strictEqual(loadedAfter.sameInput, true, 'loaded params input was replaced on store update');
        assert.strictEqual(loadedAfter.value, '7777', 'operator input in loaded editor was lost');
        assert.strictEqual(loadedAfter.active, 'ACTIVE-2', 'loaded active block did not refresh');
        assert.strictEqual(loadedAfter.name, 'LOADED-2', 'loaded card body did not update');
        assert.strictEqual(loadedAfter.open, true, 'open loaded params details closed on store update');

        await page.evaluate(function () { window.__mount(window.__settings); });
        await page.waitForTimeout(80);
        const settings = await page.evaluate(function () {
            return {
                form: !!document.querySelector('.gguf-settings-form'),
                host: !!document.getElementById('ggufBackendOptionsContainer'),
                hooks: window.__settingsHookCalls,
            };
        });
        assert.strictEqual(settings.form, true, 'settings pane was not rendered by the shell');
        assert.strictEqual(settings.host, true, 'settings backend-options host missing');
        assert.ok(settings.hooks >= 1, 'settings post-mount hook was not called');

        assert.strictEqual(await page.evaluate(function () { return window.__unmount(); }), true,
            'unmount returned false');
        const cleared = await page.evaluate(function () {
            return {
                children: document.getElementById('ggufDetailPanel').children.length,
                keyed: document.querySelectorAll('[data-gguf-detail-key]').length,
            };
        });
        assert.strictEqual(cleared.children, 0, 'unmount left children in the panel');
        assert.strictEqual(cleared.keyed, 0, 'unmount left keyed detail nodes behind');
        console.log('verify-modern-detail-r909: OK');
    } finally {
        await browser.close();
        server.close();
    }
})().catch(function (err) {
    console.error('verify-modern-detail-r909: FAILED');
    console.error(err && err.stack ? err.stack : err);
    process.exit(1);
});
