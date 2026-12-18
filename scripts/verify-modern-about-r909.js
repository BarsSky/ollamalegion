#!/usr/bin/env node
// verify-modern-about-r909.js — R909 follow-up: keyed GGUF About pane.
//
// Optional browser check (Edge/Chromium required). It loads the committed
// modern-ui.js bundle into a minimal page and verifies the properties that
// node tests cannot: the persistent shell keeps section DOM nodes across store
// updates, the delegated backend-refresh button still works after the header is
// rebuilt, and unmount clears the panel before the legacy renderer takes over.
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
window.__data1 = {
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">R</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">T</div>',
  left: [{key:'gpu', html:'<div class="gpu">GPU1</div>'}],
  right: [{key:'worker', html:'<div class="worker">W1</div>'}],
  accessHtml: '<div class="access">A1</div>'
};
window.__data2 = {
  headerHtml: '<div class="gguf-detail-header"><button id="ggufRefreshDetail">R2</button></div>',
  tabsHtml: '<div class="gguf-detail-tabs">T2</div>',
  left: [{key:'gpu', html:'<div class="gpu">GPU2</div>'}],
  right: [{key:'worker', html:'<div class="worker">W2</div>'}],
  accessHtml: '<div class="access">A2</div>'
};
window.__clicks = 0;
const panel = document.getElementById('ggufDetailPanel');
panel.addEventListener('click', function (e) {
  if (e.target.closest && e.target.closest('#ggufRefreshDetail')) window.__clicks++;
});
window.__mount1 = function () {
  ModernUI.ggufAbout.mount(panel, window.__data1);
  window.__gpu = panel.querySelector('[data-gguf-about-key="gpu"]');
};
window.__mount2 = function () { ModernUI.ggufAbout.mount(panel, window.__data2); };
window.__unmount = function () { return ModernUI.ggufAbout.unmount(panel); };
window.__hasApi = !!(window.ModernUI && window.ModernUI.ggufAbout);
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
            'ModernUI.ggufAbout is missing from the bundle');

        await page.evaluate(function () { window.__mount1(); });
        await page.waitForTimeout(50);
        const before = await page.evaluate(function () {
            return Array.from(document.querySelectorAll('[data-gguf-about-key]'))
                .map(function (n) { return n.getAttribute('data-gguf-about-key'); });
        });
        assert.deepStrictEqual(before, ['gpu', 'worker', 'access'],
            'About island did not render the keyed sections: ' + JSON.stringify(before));

        await page.locator('#ggufRefreshDetail').click();
        assert.strictEqual(await page.evaluate(function () { return window.__clicks; }), 1,
            'delegated backend refresh button did not survive the shell header');

        await page.evaluate(function () { window.__mount2(); });
        await page.waitForTimeout(80);
        const after = await page.evaluate(function () {
            const gpu = document.querySelector('[data-gguf-about-key="gpu"]');
            return {
                same: gpu === window.__gpu,
                gpu: gpu ? gpu.innerHTML : '',
                worker: (document.querySelector('[data-gguf-about-key="worker"]') || {}).innerHTML || '',
            };
        });
        assert.strictEqual(after.same, true, 'section DOM node was replaced on store update');
        assert.ok(after.gpu.indexOf('GPU2') !== -1 && after.worker.indexOf('W2') !== -1,
            'section content did not update: ' + JSON.stringify(after));

        await page.locator('#ggufRefreshDetail').click();
        assert.strictEqual(await page.evaluate(function () { return window.__clicks; }), 2,
            'delegated refresh button stopped working after header rebuild');

        assert.strictEqual(await page.evaluate(function () { return window.__unmount(); }), true,
            'unmount returned false');
        const cleared = await page.evaluate(function () {
            return {
                children: document.getElementById('ggufDetailPanel').children.length,
                modern: !!document.querySelector('[data-gguf-about-key]'),
            };
        });
        assert.strictEqual(cleared.children, 0, 'unmount left children in the panel');
        assert.strictEqual(cleared.modern, false, 'unmount left keyed About nodes behind');
        console.log('verify-modern-about-r909: OK (5 checks)');
    } finally {
        await browser.close();
        server.close();
    }
})().catch(function (err) {
    console.error('verify-modern-about-r909: FAILED');
    console.error(err && err.stack ? err.stack : err);
    process.exit(1);
});
