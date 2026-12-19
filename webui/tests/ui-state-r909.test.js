// ui-state-r909.test.js — R909 follow-up: общее UI-состояние legacy-страниц.
//
// Проверяет:
//   1. window.UIState читает/пишет строки и JSON в sessionStorage с общим
//      namespace ollamalegion.ui.v1. (его же использует modern-остров);
//   2. повреждённый JSON возвращает fallback, а не ломает страницу;
//   3. при недоступном sessionStorage остаётся in-memory fallback;
//   4. фильтры логов и выбранная вкладка действительно подключены к UIState
//      в app.js/app-listeners.js и скрипт загружается до них.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');

const ROOT = path.resolve(__dirname, '..', '..');
function read(rel) { return fs.readFileSync(path.join(ROOT, rel), 'utf8'); }

const backing = new Map();
global.window = global;
global.sessionStorage = {
    getItem(key) { return backing.has(key) ? backing.get(key) : null; },
    setItem(key, value) { backing.set(key, String(value)); },
    removeItem(key) { backing.delete(key); },
};

require('../js/modules/ui-state.js');
const UIState = global.UIState;

let passed = 0;
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  ✓ ' + name);
    } catch (e) {
        console.error('  ✗ ' + name + ' — ' + (e && e.message));
        process.exitCode = 1;
    }
}

check('UIState: общий namespace ollamalegion.ui.v1.', () => {
    assert.ok(UIState, 'window.UIState не определён');
    assert.strictEqual(UIState.key('logs.tab'), 'ollamalegion.ui.v1.logs.tab');
    assert.strictEqual(UIState.prefix, 'ollamalegion.ui.v1.');
});

check('UIState: строки сохраняются и читаются', () => {
    UIState.setString('logs.tab', 'proxy');
    assert.strictEqual(backing.get('ollamalegion.ui.v1.logs.tab'), 'proxy');
    assert.strictEqual(UIState.getString('logs.tab', 'system'), 'proxy');
    assert.strictEqual(UIState.getString('missing.key', 'fallback'), 'fallback');
});

check('UIState: JSON-фильтры сохраняются, битый JSON даёт fallback', () => {
    UIState.setJSON('logs.filters', { level: 'error', search: 'timeout' });
    assert.deepStrictEqual(UIState.getJSON('logs.filters', null), { level: 'error', search: 'timeout' });
    backing.set('ollamalegion.ui.v1.logs.filters', '{bad');
    assert.deepStrictEqual(UIState.getJSON('logs.filters', { level: 'all', search: '' }),
        { level: 'all', search: '' });
});

check('UIState: без sessionStorage остаётся in-memory fallback', () => {
    delete global.sessionStorage;
    UIState.setString('memory.only', 'value');
    UIState.setJSON('memory.json', { ok: true });
    assert.strictEqual(UIState.getString('memory.only', ''), 'value');
    assert.deepStrictEqual(UIState.getJSON('memory.json', null), { ok: true });
});

check('UIState: подключён к фильтрам и активной вкладке логов', () => {
    const index = read('webui/index.html');
    const app = read('webui/js/app.js');
    const listeners = read('webui/js/app-listeners.js');
    const uiScript = index.indexOf('js/modules/ui-state.js');
    assert.ok(uiScript > 0, 'ui-state.js не подключён в index.html');
    assert.ok(uiScript < index.indexOf('js/app-listeners.js'), 'ui-state.js обязан грузиться до app-listeners.js');
    assert.ok(uiScript < index.indexOf('js/app.js?v='), 'ui-state.js обязан грузиться до app.js');
    assert.ok(app.indexOf("getJSON('logs.filters'") > 0, 'app.js не читает сохранённые фильтры');
    assert.ok(app.indexOf("setJSON('logs.filters'") > 0, 'app.js не сохраняет фильтры');
    assert.ok(app.indexOf('saveLogUiFilters()') > 0, 'обработчики поиска/уровня не вызывают сохранение');
    assert.ok(listeners.indexOf("getString('logs.tab'") > 0, 'app-listeners.js не восстанавливает вкладку');
    assert.ok(listeners.indexOf("setString('logs.tab'") > 0, 'app-listeners.js не сохраняет вкладку');
});

check('UIState: поиск сессий сохраняется и переживает render/F5', () => {
    const app = read('webui/js/app.js');
    const data = read('webui/js/modules/app-data.js');
    assert.ok(app.indexOf("readSavedSearchR909('sessions')") > 0, 'поиск сессий не восстанавливается');
    assert.ok(app.indexOf("saveSearchR909('sessions'") > 0, 'ввод поиска сессий не сохраняется');
    assert.ok(data.indexOf('sessionSearchEl.value') > 0,
        'после render поиск сессий не применяется повторно');
});

check('UIState: черновик основной формы настроек сохраняется и сбрасывается', () => {
    const drafts = read('webui/js/modules/settings-form-drafts.js');
    const settings = read('webui/js/modules/app-settings.js');
    assert.ok(drafts.indexOf("settings.formDraft") > 0, 'нет ключа settings.formDraft');
    assert.ok(drafts.indexOf('setJSON(DRAFT_KEY') > 0, 'ввод не сохраняется');
    assert.ok(drafts.indexOf("'gpuMaxTemp'") > 0 && drafts.indexOf("'userNewName'") === -1,
        'в черновик должны попадать только поля saveSettings, без формы пользователей');
    assert.ok(settings.indexOf('restoreSettingsFormDraftOnceR909()') > 0,
        'черновик не восстанавливается после загрузки конфигурации');
    assert.ok(settings.indexOf('clearSettingsFormDraftR909()') > 0,
        'черновик не очищается после сохранения/сброса');
    const index = read('webui/index.html');
    assert.ok(index.indexOf('settings-form-drafts.js') > 0, 'index не подключает settings-form-drafts.js');
    assert.strictEqual(index.indexOf('safe-form.js'), -1, 'legacy safe-form.js всё ещё подключён');
    assert.strictEqual(index.indexOf('form-dirty.js'), -1, 'legacy form-dirty.js всё ещё подключён');
    assert.strictEqual(index.indexOf('refresh-guard.js'), -1, 'legacy refresh-guard.js всё ещё подключён');
});

check('UIState: черновик полей GGUF хранится по backend и очищается сохранением', () => {
    const g = read('webui/js/modules/gguf-form-drafts.js');
    assert.ok(g.indexOf('currentDraft') > 0, 'черновик не читается');
    assert.ok(g.indexOf('persistField') > 0, 'ввод полей не сохраняется');
    assert.ok(g.indexOf("gguf.formDraft") > 0, 'нет ключа gguf.formDraft');
    assert.ok(g.indexOf('clearCurrentDraft') > 0, 'черновик не очищается после сохранения');
    assert.ok(g.indexOf('panel.contains(target)') > 0, 'обработчик должен ограничиваться панелью деталей');
});

check('UIState: вкладка и фильтры «Справки и шаблонов» сохраняются', () => {
    const ref = read('webui/js/modules/reference-page.js');
    assert.ok(ref.indexOf("getJSON('reference.filters'") > 0, 'фильтры не восстанавливаются');
    assert.ok(ref.indexOf("setJSON('reference.filters'") > 0, 'фильтры не сохраняются');
    assert.ok(ref.indexOf("setString('reference.tab'") > 0, 'вкладка не сохраняется');
    assert.ok(ref.indexOf('restoreReferenceUiR909()') > 0, 'нет вызова восстановления при mount');
});

check('UIState: черновики редакторов «Справки и шаблонов» сохраняются', () => {
    const ref = read('webui/js/modules/reference-page.js');
    assert.ok(ref.indexOf("'reference.editorDraft'") > 0, 'нет черновика редактора рекомендации');
    assert.ok(ref.indexOf("'reference.tplEditorDraft'") > 0, 'нет черновика редактора шаблона');
    assert.ok(ref.indexOf('saveReferenceEditorDraftsR909()') > 0, 'черновики не сохраняются');
    assert.ok(ref.indexOf('restoreReferenceEditorDraftsR909()') > 0, 'черновики не восстанавливаются');
    assert.ok(ref.indexOf("'reference.tplDraft'") > 0, 'нет черновика выбранного шаблона/режима');
    assert.ok(ref.indexOf('saveReferenceTplDraftR909()') > 0, 'выбор шаблона не сохраняется');
});

check('UIState: вкладка Image-моделей и черновик HF-поиска сохраняются', () => {
    const page = read('webui/js/modules/image-models-page.js');
    assert.ok(page.indexOf("'imageModels.tab'") > 0, 'таб Image-моделей не хранится в UIState');
    assert.ok(page.indexOf('UIState.getString') > 0, 'таб не читается из UIState');
    assert.ok(page.indexOf('UIState.setString') > 0, 'таб не пишется в UIState');
    const hf = read('webui/js/modules/image-models-hf.js');
    assert.ok(hf.indexOf("'imageModels.hfQuery'") > 0, 'HF-поиск не хранится в UIState');
    assert.ok(hf.indexOf('restoreHfQueryDraftR909()') > 0, 'HF-поиск не восстанавливается при mount');
    assert.ok(hf.indexOf('saveHfQueryDraftR909') > 0, 'HF-поиск не сохраняется при вводе/поиске');
    assert.ok(hf.indexOf("'imageModels.hfTask'") > 0, 'фильтр задачи HF не хранится в UIState');
    assert.ok(hf.indexOf('restoreHfTaskDraftR909()') > 0, 'фильтр задачи HF не восстанавливается при mount');
    assert.ok(hf.indexOf('saveHfTaskDraftR909') > 0, 'фильтр задачи HF не сохраняется при change/search');
});

check('UIState: секции «Настроек» и свёрнутые блоки диагностики сохраняются', () => {
    const settings = read('webui/js/modules/settings-ui.js');
    assert.ok(settings.indexOf("'settings.sections'") > 0, 'секции настроек не хранятся в UIState');
    assert.ok(settings.indexOf('ui.getJSON') > 0, 'секции настроек не читаются из UIState');
    assert.ok(settings.indexOf('ui.setJSON') > 0, 'секции настроек не пишутся в UIState');
    assert.ok(settings.indexOf('readAccordionState') > 0, 'нет чтения состояния аккордеонов');
    const diag = read('webui/js/modules/diagnostics.js');
    assert.ok(diag.indexOf('diag.collapsed.') > 0, 'ключ свёрнутых блоков диагностики потерян');
    assert.ok(diag.indexOf('window.UIState.getString') > 0, 'свёрнутые блоки не читаются из UIState');
    assert.ok(diag.indexOf('window.UIState.setString') > 0, 'свёрнутые блоки не пишутся в UIState');
});

check('UIState: черновик формы Image-теста сохраняется и восстанавливается', () => {
    const test = read('webui/js/modules/image-test-page.js');
    assert.ok(test.indexOf("'imageTest.formDraft'") > 0, 'черновик Image-теста не хранится в UIState');
    assert.ok(test.indexOf('saveFormDraft()') > 0, 'ввод формы Image-теста не сохраняется');
    assert.ok(test.indexOf('restoreFormDraft()') > 0, 'черновик Image-теста не восстанавливается');
    assert.ok(test.indexOf('restoreFormDraft();') > 0, 'нет вызова восстановления при mount/renderCaps');
    assert.ok(test.indexOf('saveFormDraft();') > 0, 'нет вызова сохранения после действий истории/профиля');
});

check('UIState: черновик мастера per-model профиля сохраняется по ключу сущности', () => {
    const cpp = read('webui/js/modules/cppworker-params.js');
    assert.ok(cpp.indexOf("'cppWorker.profileWizardDraft.'") > 0, 'префикс черновика мастера профиля потерян');
    assert.ok(cpp.indexOf('wizardDraftKey(isNew, modelName)') > 0, 'ключ черновика не привязан к модели/new');
    assert.ok(cpp.indexOf('restoreWizardDraft(overlay, draftKey)') > 0, 'черновик не восстанавливается при открытии');
    assert.ok(cpp.indexOf('saveWizardDraft(overlay, draftKey)') > 0, 'ввод мастера не сохраняется');
    assert.ok(cpp.indexOf('clearWizardDraft(wizardDraftKey(isNew, name))') > 0, 'сохранение не очищает черновик');
    assert.ok(cpp.indexOf('clearWizardDraft(draftKey)') > 0, 'отмена не очищает черновик');
});

check('UIState: черновик редактора image-профиля сохраняется по ключу сущности', () => {
    const imgp = read('webui/js/modules/image-profiles.js');
    assert.ok(imgp.indexOf("'imageProfile.draft.'") > 0, 'нет префикса черновика image-профиля');
    assert.ok(imgp.indexOf('new.') > 0, 'нет отдельного пространства ключей для нового профиля');
    assert.ok(imgp.indexOf('restoreEditorDraft(doc, draftKey)') > 0, 'черновик не восстанавливается при открытии');
    assert.ok(imgp.indexOf('saveEditorDraft(doc, draftKey)') > 0, 'ввод не сохраняется в черновик');
    assert.ok(imgp.indexOf('clearEditorDraft(draftKey)') > 0, 'отмена не очищает черновик');
    assert.ok(imgp.indexOf('clearEditorDraft(editorDraftKey(false, name))') > 0, 'сохранение не очищает черновик');
});

check('UIState: черновик формы image-бэкенда сохраняется по ключу сущности', () => {
    const page = read('webui/js/modules/image-backends-page.js');
    assert.ok(page.indexOf("'imageBackends.editorDraft.'") > 0, 'нет префикса черновика image-бэкенда');
    assert.ok(page.indexOf('backendEditorDraftKey(isNew, state.editingId)') > 0, 'ключ не привязан к id/new');
    assert.ok(page.indexOf('restoreBackendDraft(activeEditorDraftKey)') > 0, 'черновик не восстанавливается при открытии');
    assert.ok(page.indexOf('saveBackendDraft') > 0, 'ввод не сохраняется в черновик');
    assert.ok(page.indexOf("body.addEventListener('input', saveBackendDraft)") > 0,
        'bubbling-обработчик ввода не подключён к телу редактора');
    assert.ok(page.indexOf('clearBackendDraft(activeEditorDraftKey)') > 0, 'закрытие не очищает черновик');
});

check('UIState: черновик политики image-ресурсов сохраняется и очищается', () => {
    const page = read('webui/js/modules/image-resources-policy.js');
    assert.ok(page.indexOf("'imagePolicy.formDraft'") > 0, 'нет ключа черновика политики');
    assert.ok(page.indexOf('restorePolicyDraft()') > 0, 'черновик не восстанавливается в render');
    assert.ok(page.indexOf('savePolicyDraft()') > 0, 'ввод политики не сохраняется');
    assert.ok(page.indexOf('clearPolicyDraft()') > 0, 'сохранение/сброс не очищают черновик');
});

check('UIState: черновик формы Media сохраняется и восстанавливается', () => {
    const media = read('webui/js/modules/media-page.js');
    assert.ok(media.indexOf("'media.formDraft'") > 0, 'нет ключа черновика Media');
    assert.ok(media.indexOf('restoreMediaDraft();') > 0, 'черновик Media не восстанавливается в init');
    assert.ok(media.indexOf("form.addEventListener('input', saveMediaDraft)") > 0,
        'ввод формы Media не сохраняется');
    assert.ok(media.indexOf('applyPendingMediaModel(caps)') > 0 &&
        media.indexOf('applyPendingMediaFormat(caps)') > 0,
        'model/format не восстанавливаются после capabilities');
});

check('UIState: черновик формы GGUF re-export сохраняется и восстанавливается', () => {
    const draft = read('webui/js/modules/gguf-reexport-draft.js');
    assert.ok(draft.indexOf("'gguf.reexportDraft'") > 0, 'нет ключа черновика re-export');
    assert.ok(draft.indexOf('function collect(') > 0, 'нет сборщика полей re-export');
    assert.ok(draft.indexOf('function save(') > 0 && draft.indexOf('function restore(') > 0,
        'черновик re-export не сохраняется/не восстанавливается');
    assert.ok(draft.indexOf('function wire(') > 0, 'нет bubbling-wire для формы re-export');
    const rx = read('webui/js/modules/gguf-reexport.js');
    assert.ok(rx.indexOf('GgufReexportDraft.restore(el, state)') > 0,
        'черновик не восстанавливается в renderBlock');
    assert.ok(rx.indexOf('GgufReexportDraft.wire(el, state)') > 0,
        'ввод re-export не подключён к draft-слою');
    const index = read('webui/index.html');
    const draftScript = index.indexOf('js/modules/gguf-reexport-draft.js');
    const mainScript = index.indexOf('js/modules/gguf-reexport.js');
    assert.ok(draftScript > 0 && mainScript > draftScript,
        'gguf-reexport-draft.js обязан грузиться до gguf-reexport.js');
});

check('UIState: сортировка и фильтр Monitor сохраняются', () => {
    const mb = read('webui/js/modules/monitor-backends.js');
    assert.ok(mb.indexOf("'monitor.backendsSort'") > 0, 'нет ключа сортировки Monitor');
    assert.ok(mb.indexOf("'monitor.backendsFilter'") > 0, 'нет ключа фильтра Monitor');
    assert.ok(mb.indexOf('saveSortState()') > 0 && mb.indexOf('saveFilterState()') > 0,
        'сортировка/фильтр Monitor не сохраняются');
    const html = read('webui/monitor.html');
    assert.ok(html.indexOf('js/modules/ui-state.js') > 0, 'monitor.html не подключает UIState');
});

check('UIState: черновик ModelShare сохраняется по источнику', () => {
    const share = read('webui/js/modules/model-share.js');
    assert.ok(share.indexOf("'modelShare.formDraft.'") > 0, 'нет ключа черновика ModelShare');
    assert.ok(share.indexOf('restoreShareDraft(box, state.opts)') > 0, 'черновик не восстанавливается в target picker');
    assert.ok(share.indexOf('saveShareDraft(box, state.opts)') > 0, 'выбор целей не сохраняется');
    assert.ok(share.indexOf('clearShareDraft(opts)') > 0, 'успешный запуск не очищает черновик');
});

check('UIState: выбранный бэкенд и фильтры «Тестов» сохраняются', () => {
    const tests = read('webui/js/modules/tests-page.js');
    assert.ok(tests.indexOf("'tests.selectedBackend'") > 0, 'нет выбранного бэкенда Тестов');
    assert.ok(tests.indexOf("'tests.historyProblems'") > 0, 'нет фильтра problems Тестов');
    assert.ok(tests.indexOf("'tests.historySession'") > 0, 'нет фильтра session Тестов');
    assert.ok(tests.indexOf('saveTestsSelectedBackend()') > 0, 'выбор бэкенда Тестов не сохраняется');
    assert.ok(tests.indexOf('writeTestsBool(f.key') > 0, 'фильтры Тестов не сохраняются');
});

check('UIState: выбранные backend/model/asset UniMate сохраняются', () => {
    const un = read('webui/js/modules/unimate-page.js');
    assert.ok(un.indexOf("'unimate.selectedBackend'") > 0, 'нет backend UniMate');
    assert.ok(un.indexOf("'unimate.selectedModel'") > 0, 'нет model UniMate');
    assert.ok(un.indexOf("'unimate.selectedAsset'") > 0, 'нет asset UniMate');
    assert.ok(un.indexOf('saveUnimateSelections()') > 0, 'выбор UniMate не сохраняется');
    assert.ok(un.indexOf('_saveUIState: saveUnimateSelections') > 0, 'нет тестового шва состояния UniMate');
});

check('UIState: загружается до backend-merge и gguf-renderer-state', () => {
    const index = read('webui/index.html');
    const uiScript = index.indexOf('js/modules/ui-state.js');
    assert.ok(uiScript > 0, 'ui-state.js не подключён в index.html');
    assert.strictEqual((index.match(/js\/modules\/ui-state\.js/g) || []).length, 1,
        'ui-state.js должен быть подключён ровно один раз');
    assert.ok(uiScript < index.indexOf('js/modules/backend-merge.js?v='),
        'ui-state.js обязан грузиться до backend-merge.js (тот читает его при загрузке)');
    assert.ok(uiScript < index.indexOf('js/modules/gguf-renderer-state.js?v='),
        'ui-state.js обязан грузиться до gguf-renderer-state.js (тот читает его при загрузке)');
    assert.ok(uiScript < index.indexOf('js/modules/settings-registry.js?v='),
        'ui-state.js обязан грузиться до settings-registry.js (черновики читаются при загрузке)');
    assert.ok(uiScript < index.indexOf('js/modules/settings-ui.js?v='),
        'ui-state.js обязан грузиться до settings-ui.js (состояние секций читается при загрузке)');
    assert.ok(uiScript < index.indexOf('js/modules/diagnostics.js?v='),
        'ui-state.js обязан грузиться до diagnostics.js (свёрнутые блоки читаются при загрузке)');
});

console.log('\nui-state R909: ' + passed + ' passed, ' + (process.exitCode ? 1 : 0) + ' failed');
if (process.exitCode) process.exit(1);
