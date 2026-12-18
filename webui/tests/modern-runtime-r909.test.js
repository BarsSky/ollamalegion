// modern-runtime-r909.test.js — R909: новый WebUI-рантайм и точки его подключения.
//
// Что проверяем:
//   1. runtime.js читает активную страницу из ОПУБЛИКОВАННОГО App.state
//      (window.ui.getCurrentPage не экспортируется — R680), умеет fallback и
//      не включает автоопрос при паузе.
//   2. Страница queue подключена к Preact-рантайму, старый refreshPage её не
//      перерисовывает, app.js объявляет app-ready/page-change, а глобальный
//      fetchQueue/fetchQueueDetails/fetchQueueHistory не дублируют modern-запросы.
//   3. Собранный бандл существует и ссылка на него есть в index.html.
'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const { pathToFileURL } = require('url');

let passed = 0;
const failures = [];
function check(name, fn) {
    try {
        fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}
async function checkAsync(name, fn) {
    try {
        await fn();
        passed++;
        console.log('  \u2713 ' + name);
    } catch (e) {
        failures.push(name + ': ' + (e && e.message));
        console.error('  \u2717 ' + name + ' — ' + (e && e.message));
    }
}

const ROOT = path.join(__dirname, '..', '..');
const WEBUI = path.join(ROOT, 'webui');

function read(rel) {
    return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

(async function main() {
    // runtime.js uses browser globals only inside its exported functions; the
    // QueryClient constructor itself is safe in Node 20+.
    global.window = {
        App: { state: { currentPage: 'queue' } },
        DataRefresh: { isAuto: () => false },
        WEBUI_CONFIG: { REFRESH_INTERVAL: 7000 },
    };
    const runtime = await import(pathToFileURL(path.join(WEBUI, 'src', 'modern', 'runtime.js')).href);

    await checkAsync('runtime: active page comes from App.state', async function () {
        assert.strictEqual(runtime.currentPage(), 'queue');
    });

    await checkAsync('runtime: optional ui.getCurrentPage is a fallback only', async function () {
        global.window.App = {};
        global.window.ui = { getCurrentPage: () => 'agents' };
        assert.strictEqual(runtime.currentPage(), 'agents');
        global.window.App = { state: { currentPage: 'queue' } };
        assert.strictEqual(runtime.currentPage(), 'queue', 'App.state must win over ui getter');
    });

    await checkAsync('runtime: auto-refresh and interval policy', async function () {
        assert.strictEqual(runtime.autoRefreshEnabled(), false);
        assert.strictEqual(runtime.refreshIntervalFor({ active: true, auto: false }), false);
        assert.strictEqual(runtime.refreshIntervalFor({ active: false, auto: true }), false);
        assert.strictEqual(runtime.refreshIntervalFor({ active: true, auto: true }), 7000);
        assert.strictEqual(runtime.pageQueryEnabled({ active: true, authExpired: false }), true);
        assert.strictEqual(runtime.pageQueryEnabled({ active: true, authExpired: true }), false);
        assert.strictEqual(runtime.refreshIntervalFor({ active: true, auto: true, authExpired: true }), false);
        global.window.DataRefresh = { isAuto: () => true, isAuthExpired: () => true };
        assert.strictEqual(runtime.autoRefreshEnabled(), true);
        assert.strictEqual(runtime.authExpiredNow(), true);
        global.window.DataRefresh = { isAuto: () => true, isAuthExpired: () => false };
        assert.strictEqual(runtime.authExpiredNow(), false);
    });

    await checkAsync('runtime: WebSocket event types invalidate agents, queue and sessions', async function () {
        assert.deepStrictEqual(runtime.queryKeysForEvent('status_change'), ['agents', 'queue', 'sessions']);
        assert.deepStrictEqual(runtime.queryKeysForEvent('statusChange'), ['agents', 'queue', 'sessions']);
        assert.deepStrictEqual(runtime.queryKeysForEvent('backend_add'), ['agents', 'queue', 'sessions']);
        assert.deepStrictEqual(runtime.queryKeysForEvent('autotune_reload_succeeded'), ['agents', 'queue', 'sessions']);
        assert.deepStrictEqual(runtime.queryKeysForEvent('metrics'), []);
        assert.deepStrictEqual(runtime.queryKeysForEvent('proxy_log'), []);
        assert.deepStrictEqual(runtime.queryKeysForEvent(''), []);
    });

    await checkAsync('runtime: shared QueryClient is available', async function () {
        const qc = runtime.getQueryClient();
        assert.strictEqual(typeof qc.getQueryCache, 'function');
        assert.strictEqual(typeof qc.invalidateQueries, 'function');
    });

    const uiStateModule = await import(pathToFileURL(
        path.join(WEBUI, 'src', 'modern', 'stores', 'ui-state-store.js')
    ).href);
    const sessionBacking = new Map();
    global.sessionStorage = {
        getItem: (key) => (sessionBacking.has(key) ? sessionBacking.get(key) : null),
        setItem: (key, value) => { sessionBacking.set(key, String(value)); },
        removeItem: (key) => { sessionBacking.delete(key); },
    };

    await checkAsync('ui-state store: persistent sets survive a new store instance', async function () {
        const first = uiStateModule.createPersistentSet('smoke.expanded');
        let notifications = 0;
        const off = first.subscribe(() => { notifications++; });
        first.add('row-a');
        first.add('row-b');
        first.toggle('row-b');
        assert.strictEqual(notifications, 3, 'adds/toggle must notify');
        const second = uiStateModule.createPersistentSet('smoke.expanded');
        assert.ok(second.has('row-a'), 'persisted row-a missing in a new instance');
        assert.ok(!second.has('row-b'), 'toggled-off row-b must stay removed after reload');
        second.remove('row-a');
        assert.ok(!uiStateModule.createPersistentSet('smoke.expanded').has('row-a'), 'remove must persist');
        off();
        first.add('row-c');
        assert.strictEqual(notifications, 3, 'unsubscribe must stop notifications');
    });

    const logsStoreModule = await import(pathToFileURL(
        path.join(WEBUI, 'src', 'modern', 'stores', 'logs-store.js')
    ).href);

    await checkAsync('logs store: snapshot updates notify and copy the array', async function () {
        const store = logsStoreModule.createLogsStore();
        let notified = 0;
        const off = store.subscribe(() => { notified++; });
        const source = [{ message: 'one' }];
        store.setEntries(source);
        assert.strictEqual(notified, 1, 'store must notify subscribers');
        assert.notStrictEqual(store.getEntries(), source, 'store must not expose the legacy array by reference');
        assert.strictEqual(store.getEntries()[0].message, 'one');
        store.setEntries([{ message: 'two' }]);
        assert.strictEqual(notified, 2, 'second update must notify again');
        off();
        store.setEntries([]);
        assert.strictEqual(notified, 2, 'unsubscribe must stop notifications');
    });

    check('queue page is registered as modern and uses a query key prefix', function () {
        const src = read('webui/src/modern/index.jsx');
        assert.ok(/queue:\s*\{/.test(src), 'queue page registration missing');
        assert.ok(/component:\s*QueuePage/.test(src), 'QueuePage not wired');
        assert.ok(/queryKey:\s*\['queue'\]/.test(src), 'queue query key prefix missing');
        assert.ok(/data-queue-tasks/.test(read('webui/src/modern/pages/queue-page.jsx')), 'stable queue test hook missing');
    });

    check('legacy shell exposes page and app-ready events', function () {
        const app = read('webui/js/app.js');
        assert.ok(app.indexOf('ollama:app-ready') > 0, 'app-ready event missing');
        assert.ok(app.indexOf('ollama:page-change') > 0, 'page-change event missing');
    });

    check('legacy renderer skips pages owned by ModernUI', function () {
        const data = read('webui/js/modules/app-data.js');
        assert.ok(data.indexOf('window.ModernUI.ownsPage(page)') > 0, 'refreshPage guard missing');
        assert.ok(data.indexOf('window.ModernUI.refreshPage(page)') > 0, 'refresh button bridge missing');
    });

    check('legacy queue fetches do not duplicate the modern queue query', function () {
        const settings = read('webui/js/modules/app-settings.js');
        assert.ok(settings.indexOf("window.ModernUI.ownsPage('queue')") > 0, 'queue dedup guard missing');
    });

    check('sessions page is Query-owned with a session row helper', function () {
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf("import SessionsTable") > 0, 'SessionsTable not imported');
        assert.ok(index.indexOf("rootId: 'sessionsTableBody'") > 0, 'sessions tbody root not wired');
        const component = read('webui/src/modern/pages/sessions-table.jsx');
        assert.ok(component.indexOf("usePageQuery('sessions')") > 0, 'sessions page is not page-owned');
        assert.ok(component.indexOf("queryKey: ['sessions', 'list']") > 0, 'sessions query key missing');
        assert.ok(component.indexOf('window.Api.sessions') > 0, 'sessions Query does not use Api.sessions');
        assert.ok(component.indexOf('window.Renderers.sessionRow') > 0, 'sessions row helper not reused');
        assert.ok(component.indexOf('sessionSearch') > 0, 'sessions search is not re-applied');
        const settings = read('webui/js/modules/app-settings.js');
        assert.ok(settings.indexOf("ownsPage('sessions')") > 0, 'legacy fetchSessions not suppressed');
        assert.ok(read('webui/js/modules/renderers-pages.js').indexOf('sessionRow: sessionRowData') > 0,
            'Renderers.sessionRow not exported');
    });

    check('models grid is a keyed Preact island re-applying sort/filter/selection', function () {
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf("import ModelsGrid") > 0, 'ModelsGrid not imported');
        assert.ok(index.indexOf('createModelsStore') > 0, 'models store not wired');
        assert.ok(index.indexOf('mountModelsGrid') > 0, 'models grid mount missing');
        assert.ok(index.indexOf('models: {') > 0, 'ModernUI.models bridge missing');
        const component = read('webui/src/modern/pages/models-grid.jsx');
        assert.ok(component.indexOf('modelCardData') > 0, 'shared card helper not reused');
        assert.ok(component.indexOf('applyModelsSort') > 0, 'sort is not re-applied after render');
        assert.ok(component.indexOf('filterModels') > 0, 'search filter is not re-applied after render');
        assert.ok(component.indexOf('renderToolbar') > 0, 'bulk selection toolbar is not re-applied');
        assert.ok(component.indexOf('key={key}') > 0, 'cards must be keyed by backend+model');
        assert.ok(read('webui/js/modules/renderers-pages.js').indexOf('window.ModernUI.models.setModels') > 0,
            'modelsPage does not delegate to the island');
        const data = read('webui/js/modules/app-data.js');
        assert.ok(data.indexOf('!(window.ModernUI && window.ModernUI.models)') > 0,
            'legacy toolbar call is not suppressed while the island is active');
    });

    check('agents page is Query-owned with a tbody root and one stats query', function () {
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf("import AgentsTable") > 0, 'AgentsTable not imported');
        assert.ok(index.indexOf('rootId:') > 0, 'agents tbody root not wired');
        assert.ok(index.indexOf("rootId: 'agentsTableBody'") > 0, 'agents rootId is not agentsTableBody');
        const component = read('webui/src/modern/pages/agents-table.jsx');
        assert.ok(component.indexOf("usePageQuery('agents')") > 0, 'agents page is not page-owned');
        assert.ok(component.indexOf("queryKey: ['agents', 'stats']") > 0, 'agents query key missing');
        assert.ok(component.indexOf('window.Api.agentsStats') > 0, 'agents Query does not use Api.agentsStats');
        assert.ok(component.indexOf('window.Renderers.agentRow') > 0, 'agents row helper not reused');
        const logs = read('webui/js/modules/app-logs.js');
        assert.ok(logs.indexOf("ownsPage('agents')") > 0, 'legacy fetchAgents not suppressed');
        assert.ok(read('webui/js/modules/renderers-pages.js').indexOf('agentRow: agentRowData') > 0,
            'Renderers.agentRow not exported');
    });

    check('backends page is a keyed Preact island with a shared row helper', function () {
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf("import BackendsRows") > 0, 'BackendsRows not imported');
        assert.ok(index.indexOf("createBackendsStore") > 0, 'backends store not wired');
        assert.ok(index.indexOf('mountBackendsTable') > 0, 'backends table mount missing');
        assert.ok(index.indexOf('backends: {') > 0, 'ModernUI.backends bridge missing');
        const pages = read('webui/js/modules/renderers-pages.js');
        assert.ok(pages.indexOf('function backendsRowData') > 0, 'shared row helper missing');
        assert.ok(pages.indexOf('window.ModernUI.backends.setBackends') > 0, 'backends page does not delegate');
        assert.ok(read('webui/js/modules/renderers.js').indexOf('backendsRow,') > 0, 'Renderers.backendsRow not exported');
        const component = read('webui/src/modern/pages/backends-rows.jsx');
        assert.ok(component.indexOf("id + ':main'") > 0, 'backend rows must be keyed by id');
        assert.ok(component.indexOf('expandedIds') > 0, 'expanded backend IDs must live in UI state');
        assert.ok(component.indexOf('dangerouslySetInnerHTML') > 0, 'shared row HTML must be reused');
    });

    check('logs are a keyed Preact island behind renderLogs()', function () {
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf("import LogsList") > 0, 'LogsList not imported');
        assert.ok(index.indexOf("createLogsStore") > 0, 'logs store not wired');
        assert.ok(index.indexOf('mountLogsIsland') > 0, 'logs island mount missing');
        assert.ok(index.indexOf('logs: {') > 0, 'ModernUI.logs bridge missing');
        const renderer = read('webui/js/modules/renderers-logs.js');
        assert.ok(renderer.indexOf('window.ModernUI.logs') > 0, 'legacy logs renderer does not delegate');
        const component = read('webui/src/modern/pages/logs-list.jsx');
        assert.ok(component.indexOf('key={entry.key}') > 0, 'log rows must be keyed by stable id');
        assert.ok(component.indexOf('log-message-expanded') > 0, 'expanded state must be retained');
        assert.ok(component.indexOf('onToggle') > 0, 'fields details state must be retained');
    });

    check('expanded logs/backends use persistent UI-state sets', function () {
        const logs = read('webui/src/modern/pages/logs-list.jsx');
        assert.ok(logs.indexOf('usePersistentSet') > 0, 'logs expanded state is not persistent');
        assert.ok(logs.indexOf("createPersistentSet('logs.expanded')") > 0, 'logs expanded scope missing');
        assert.ok(logs.indexOf("createPersistentSet('logs.fields')") > 0, 'logs fields scope missing');
        const backends = read('webui/src/modern/pages/backends-rows.jsx');
        assert.ok(backends.indexOf('usePersistentSet') > 0, 'backends expanded state is not persistent');
        assert.ok(backends.indexOf("createPersistentSet('backends.expanded')") > 0,
            'backends expanded scope missing');
    });

    check('legacy backends fallback keeps the expanded assessment across auto-refresh', function () {
        const pages = read('webui/js/modules/renderers-pages.js');
        assert.ok(pages.indexOf("BACKENDS_EXPANDED_KEY = 'ollamalegion.ui.v1.backends.expanded'") > 0,
            'legacy fallback must share the modern expanded-state key');
        assert.ok(pages.indexOf('const expandedIds = readBackendsExpanded();') > 0,
            'legacy render must read the expanded set on every page redraw');
        assert.ok(pages.indexOf('backendsRowData(b, backends, isExpanded)') > 0,
            'legacy render must pass expanded state into the row');
        assert.ok(pages.indexOf('writeBackendsExpanded(expanded)') > 0,
            'legacy click must persist the toggled backend id');
    });

    check('modern index invalidates Query keys from ws-message events', function () {
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf('queryKeysForEvent') > 0, 'queryKeysForEvent not wired');
        assert.ok(index.indexOf("addEventListener('ws-message'") > 0, 'ws-message listener missing');
        assert.ok(index.indexOf('invalidateQueries') > 0, 'Query invalidation missing');
        assert.ok(index.indexOf('initWsInvalidation()') > 0, 'WS invalidation init not called');
    });

    check('GGUF detail shell is a persistent keyed island (About, Downloads, HF, Re-export, Models, Loaded, Settings)', function () {
        const renderer = read('webui/js/modules/gguf-renderer-detail-render.js');
        assert.ok(renderer.indexOf('renderAboutSections') > 0, 'About sections not split');
        assert.ok(renderer.indexOf('renderDownloadsSections') > 0, 'Downloads sections not split');
        assert.ok(renderer.indexOf('renderHuggingFaceModernData') > 0, 'HF modern payload missing');
        assert.ok(renderer.indexOf('renderModelsModernData') > 0, 'Models modern payload missing');
        assert.ok(renderer.indexOf('renderLoadedModernData') > 0, 'Loaded modern payload missing');
        assert.ok(renderer.indexOf("pane: 'settings'") > 0, 'Settings modern payload missing');
        assert.ok(renderer.indexOf("pane: 'reexport'") > 0, 'Re-export modern payload missing');
        assert.ok(renderer.indexOf('M.renderDetailModernData = renderDetailModernData') > 0,
            'modern detail data dispatch is not exported');
        const page = read('webui/src/modern/pages/gguf-detail-shell.jsx');
        assert.ok(page.indexOf('data-gguf-detail-key') > 0, 'detail block keys missing');
        assert.ok(page.indexOf('data-gguf-about-key') > 0, 'About section keys missing');
        assert.ok(page.indexOf('id="ggufHfDetailSearch"') > 0, 'HF keyed search input missing');
        assert.ok(page.indexOf('gguf-mp-host') > 0, 'model params host missing');
        assert.ok(page.indexOf('syncLiveModelParams') > 0, 'live model-params sync missing');
        assert.ok(page.indexOf('gguf-local-card') > 0, 'keyed model card missing');
        assert.ok(page.indexOf('gguf-loaded-model-item') > 0, 'keyed loaded model card missing');
        assert.ok(page.indexOf('afterModernSettingsMountR910') > 0, 'settings post-mount hook missing');
        assert.ok(page.indexOf('gguf.modelCardsOpen') > 0, 'model details open-state key missing');
        assert.ok(page.indexOf('id="ggufDetailContent"') > 0, 'stable detail content id missing');
        assert.ok(read('webui/src/modern/stores/gguf-detail-store.js').indexOf('createGgufDetailStore') > 0,
            'detail store missing');
        const index = read('webui/src/modern/index.jsx');
        assert.ok(index.indexOf('ggufDetail: {') > 0, 'ggufDetail ModernUI API missing');
        assert.ok(index.indexOf('mountGgufDetail') > 0 && index.indexOf('unmountGgufDetail') > 0,
            'ggufDetail mount/unmount missing');
        const refresh = read('webui/js/modules/gguf-renderer-refresh.js');
        assert.ok(refresh.indexOf('renderModernDetailR910(panel)') > 0,
            'refreshDetailPanel/Pane bypass the modern detail shell');
        assert.ok(refresh.indexOf('MU.unmount(panel)') > 0,
            'pane switch does not unmount the keyed detail shell');
        assert.ok(refresh.indexOf("st.detailPane === 'reexport'") > 0,
            'Re-export module mount is not wired into the modern shell');
        assert.ok(refresh.indexOf('afterModernSettingsMountR910') > 0,
            'settings post-mount loader missing');
        const detail = read('webui/js/modules/gguf-renderer-detail.js');
        assert.ok(detail.indexOf("closest('#ggufRefreshDetail')") > 0,
            'detail refresh button must use the delegated click handler');
        assert.ok(detail.indexOf('window.ModernUI && window.ModernUI.ggufDetail') > 0,
            'settings tab still starts legacy loaders beside the modern shell');
        const bundle = read('webui/js/modules/modern-ui.js');
        assert.ok(bundle.indexOf('ggufDetail') > 0 && bundle.indexOf('data-gguf-detail-key') > 0,
            'modern-ui bundle was not rebuilt with the detail shell');
        assert.ok(bundle.indexOf('gguf-mp-host') > 0 && bundle.indexOf('gguf-local-card') > 0,
            'modern-ui bundle lacks keyed Models cards/editor hosts');
        assert.ok(bundle.indexOf('gguf-loaded-model-item') > 0 && bundle.indexOf('data-mp-block') > 0,
            'modern-ui bundle lacks keyed Loaded cards or live params sync');
        assert.ok(bundle.indexOf('afterModernSettingsMountR910') > 0,
            'modern-ui bundle lacks settings post-mount hook');
    });

    check('index.html loads the bundled modern runtime', function () {
        const html = read('webui/index.html');
        assert.ok(/js\/modules\/modern-ui\.js\?v=R909/.test(html), 'modern-ui.js script tag missing');
        assert.ok(fs.existsSync(path.join(WEBUI, 'js', 'modules', 'modern-ui.js')), 'modern-ui.js bundle missing');
    });

    console.log('\nmodern runtime R909: ' + passed + ' passed, ' + failures.length + ' failed');
    if (failures.length) {
        failures.forEach((f) => console.error('FAIL: ' + f));
        process.exit(1);
    }
})();
