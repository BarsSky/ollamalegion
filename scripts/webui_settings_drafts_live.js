// webui_settings_drafts_live.js — R909 follow-up: живая проверка, что поля
// основной формы «Настроек» переживают автообновление без legacy-заслонов.
//
// Запуск: node scripts/webui_settings_drafts_live.js [baseUrl]
// Токен берётся из CPPWORKER_API_TOKEN или deployments/.env; в вывод не печатается.
'use strict';

const { chromium } = require('playwright');
const fs = require('fs');
const path = require('path');

const BASE_URL = process.argv[2] || 'http://127.0.0.1:18083';
const ARTIFACT_DIR = path.join(process.cwd(), 'test-results', 'settings-drafts-' + new Date().toISOString().replace(/[:.]/g, '-'));
fs.mkdirSync(ARTIFACT_DIR, { recursive: true });

let exitCode = 0;
const report = { url: BASE_URL, steps: [] };
function check(name, ok, detail) {
    report.steps.push({ name, ok: !!ok, detail: detail || '' });
    console.log(`  ${ok ? 'PASS' : 'FAIL'} ${name}${detail ? ' — ' + detail : ''}`);
    if (!ok) exitCode = 1;
}

function envValue(key) {
    if (process.env[key]) return process.env[key];
    try {
        const file = path.join(__dirname, '..', 'deployments', '.env');
        const line = fs.readFileSync(file, 'utf8').split(/\r?\n/).find((l) => l.startsWith(key + '='));
        return line ? line.slice(key.length + 1).trim().replace(/^"|"$/g, '') : '';
    } catch (e) { return ''; }
}

async function main() {
    const token = envValue('CPPWORKER_API_TOKEN');
    const browser = await chromium.launch({ channel: 'msedge', headless: true });
    try {
        const context = await browser.newContext({ viewport: { width: 1400, height: 950 } });
        const page = await context.newPage();
        const errors = [];
        page.on('pageerror', (err) => errors.push(String(err && err.message || err)));

        const newModule = await page.request.get(BASE_URL + '/js/modules/settings-form-drafts.js');
        check('образ отдаёт settings-form-drafts.js', newModule.status() === 200 &&
            /SettingsFormDraftsR909/.test(await newModule.text()), 'HTTP ' + newModule.status());
        const oldGuard = await page.request.get(BASE_URL + '/js/modules/refresh-guard.js');
        check('legacy refresh-guard.js удалён', oldGuard.status() === 404, 'HTTP ' + oldGuard.status());

        await page.goto(BASE_URL + '/', { waitUntil: 'domcontentloaded', timeout: 30000 });
        const tokenInput = page.locator('#authToken');
        if (token && await tokenInput.count() > 0 && await tokenInput.isVisible()) {
            await tokenInput.fill(token);
            await page.locator('#authTokenSubmit').click({ timeout: 10000 });
            await page.waitForTimeout(1200);
        }
        await page.goto(BASE_URL + '/?page=settings', { waitUntil: 'domcontentloaded', timeout: 30000 });
        await page.waitForTimeout(1800);

        const state = await page.evaluate(() => ({
            drafts: !!(window.SettingsFormDraftsR909 && typeof window.SettingsFormDraftsR909.writeValue === 'function'),
            guard: !!window.RefreshGuard,
            field: !!document.getElementById('gpuMaxTemp')
        }));
        check('SettingsFormDraftsR909 доступен', state.drafts);
        check('legacy RefreshGuard отсутствует', state.guard === false);
        check('поле gpuMaxTemp присутствует', state.field);

        const field = page.locator('#gpuMaxTemp');
        if (!(await field.isVisible().catch(() => false))) {
            await page.evaluate(() => {
                document.querySelectorAll('#settings-page .settings-section-body').forEach((b) => {
                    b.classList.add('open');
                    b.style.maxHeight = 'none';
                    b.style.opacity = '1';
                });
            });
            await page.waitForTimeout(300);
        }
        await field.scrollIntoViewIfNeeded();
        const oldValue = await field.inputValue();
        const marker = String((parseInt(oldValue, 10) || 2048) + 7);
        await field.click();
        await field.fill(marker);
        await page.waitForTimeout(12000);

        const after = await field.inputValue();
        const afterState = await page.evaluate(() => ({
            activeId: document.activeElement ? document.activeElement.id : '',
            draft: window.SettingsFormDraftsR909 &&
                typeof window.SettingsFormDraftsR909.readDraft === 'function'
                ? window.SettingsFormDraftsR909.readDraft() : null
        }));
        check('ввод в поле пережил два периода автообновления', after === marker,
            'значение=' + JSON.stringify(after) + ', ожидалось=' + JSON.stringify(marker));
        check('фокус в поле сохранён', afterState.activeId === 'gpuMaxTemp', 'activeElement#' + afterState.activeId);
        check('значение записано в UIState-черновик',
            !!(afterState.draft && String(afterState.draft.gpuMaxTemp) === marker));

        await page.evaluate(() => { if (document.activeElement && document.activeElement.blur) document.activeElement.blur(); });
        await page.waitForTimeout(6000);
        const afterBlur = await field.inputValue();
        check('после blur значение не затёрто (черновик живёт до save)', afterBlur === marker,
            'значение=' + JSON.stringify(afterBlur));
        check('нет pageerror', errors.length === 0, errors.join('; '));
        await page.screenshot({ path: path.join(ARTIFACT_DIR, 'settings-drafts.png') });
    } finally {
        await browser.close();
    }
}

main()
    .catch((e) => { check('выполнение', false, String(e && e.stack || e)); })
    .finally(() => {
        fs.writeFileSync(path.join(ARTIFACT_DIR, 'report.json'), JSON.stringify(report, null, 2));
        console.log('\nОтчёт: ' + path.relative(process.cwd(), path.join(ARTIFACT_DIR, 'report.json')));
        console.log('ИТОГ: ' + (exitCode === 0 ? 'все проверки прошли' : 'есть провалы'));
        process.exit(exitCode);
    });
