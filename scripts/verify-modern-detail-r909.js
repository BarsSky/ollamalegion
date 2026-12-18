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
window.__clicks = 0;
const panel = document.getElementById('ggufDetailPanel');
panel.addEventListener('click', function (e) {
  if (e.target.closest && e.target.closest('#ggufRefreshDetail')) window.__clicks++;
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
        console.log('verify-modern-detail-r909: OK (7 checks)');
    } finally {
        await browser.close();
        server.close();
    }
})().catch(function (err) {
    console.error('verify-modern-detail-r909: FAILED');
    console.error(err && err.stack ? err.stack : err);
    process.exit(1);
});
