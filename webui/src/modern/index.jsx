/**
 * R909 modern WebUI runtime entrypoint.
 *
 * Loaded as a classic script after app.js. It exposes window.ModernUI, which
 * the legacy shell uses for two things:
 *   - ownsPage(page): the legacy renderer must not rebuild this page's DOM;
 *   - refreshPage(page): the header Refresh button invalidates the page's
 *     TanStack Query slices.
 *
 * Pilots are mounted into the existing page containers; the shell, navigation
 * and all unmigrated pages stay untouched. New pages are added to PAGES and
 * replaced incrementally.
 */
import { render } from 'preact';
import { QueryClientProvider } from '@tanstack/preact-query';
import { getQueryClient, queryKeysForEvent } from './runtime.js';
import QueuePage from './pages/queue-page.jsx';
import AgentsTable from './pages/agents-table.jsx';
import SessionsTable from './pages/sessions-table.jsx';
import LogsList from './pages/logs-list.jsx';
import BackendsRows from './pages/backends-rows.jsx';
import ModelsGrid from './pages/models-grid.jsx';
import GgufBackendsList from './pages/gguf-backends-list.jsx';
import HotSettingsPanel from './pages/hot-settings-panel.jsx';
import GgufSettingsForm from './pages/gguf-settings-form.jsx';
import GgufDetailShell from './pages/gguf-detail-shell.jsx';
import CppProfilesList from './pages/cpp-profiles-list.jsx';
import AutotunePerModelList from './pages/autotune-per-model-list.jsx';
import BackendLimitsRows from './pages/backend-limits-rows.jsx';
import { createLogsStore } from './stores/logs-store.js';
import { createBackendsStore } from './stores/backends-store.js';
import { createModelsStore } from './stores/models-store.js';
import { createGgufBackendsStore } from './stores/gguf-backends-store.js';
import { createSettingsRegistryStore } from './stores/settings-registry-store.js';
import { createGgufSettingsFormStore } from './stores/gguf-settings-form-store.js';
import { createGgufDetailStore } from './stores/gguf-detail-store.js';
import { createCppProfilesStore } from './stores/cpp-profiles-store.js';
import { createAutotuneStore } from './stores/autotune-store.js';
import { createBackendLimitsStore } from './stores/backend-limits-store.js';

const PAGES = {
    queue: {
        component: QueuePage,
        queryKey: ['queue'],
    },
    agents: {
        component: AgentsTable,
        queryKey: ['agents'],
        // Каркас страницы (metric-card + table + модалка деталей) остаётся
        // legacy; Preact владеет только tbody и числами карточек.
        rootId: 'agentsTableBody',
    },
    sessions: {
        component: SessionsTable,
        queryKey: ['sessions'],
        // Каркас/поиск остаются legacy; Preact владеет tbody.
        rootId: 'sessionsTableBody',
    },
};

// Логи — не отдельная страница, а остров внутри legacy-страницы: её вкладки,
// фильтры и кнопки экспорта остаются на месте. renderLogs() кладёт снимок сюда.
const logsStore = createLogsStore();

// Бэкенды: keyed-строки внутри legacy-таблицы; фильтры/заголовок остаются
// прежними, backendsPage() передаёт сюда уже отфильтрованный список.
const backendsStore = createBackendsStore();

// Модели: keyed-карточки в legacy-сетке. Сортировка/поиск/выбор остаются
// UI-состоянием legacy-слоя и применяются компонентом после каждого commit.
const modelsStore = createModelsStore();

// GGUF: keyed-карточки левого списка; фильтр showUnhealthy/выбор backend
// остаются в legacy GgufModule, снимок видимых бэкендов кладёт сюда
// updateBackendsList(). При отсутствии ModernUI работает прежний innerHTML.
const ggufBackendsStore = createGgufBackendsStore();

// Горячие настройки: keyed-строки внутри legacy-контейнера. SettingsRegistry
// остаётся владельцем данных/действий и вызывает refresh() из render().
const settingsRegistryStore = createSettingsRegistryStore();

// GGUF: keyed-секции формы настроек backend. Контейнер создаётся динамически
// вместе с detail-панелью, поэтому остров монтируется по требованию.
const ggufSettingsFormStore = createGgufSettingsFormStore();

// GGUF detail shell: постоянно смонтированные keyed detail panes (About,
// Downloads и следующие). Корень #ggufDetailPanel один; legacy-слой отдаёт сюда
// chrome и payload, а при переключении на неперенесённую вкладку снимает
// остров перед собственной перерисовкой.
const ggufDetailStore = createGgufDetailStore();
let ggufDetailRoot = null;

// Per-model профили в Settings/GGUF: контейнер пересоздаётся вместе с панелью.
const cppProfilesStore = createCppProfilesStore();

// AutoTune: keyed-список per-model override; данные/сохранение — в legacy.
const autotuneStore = createAutotuneStore();

// Лимиты бэкендов: keyed-строки таблицы настроек; сохранение — в AppModels.
const backendLimitsStore = createBackendLimitsStore();

let booted = false;

function mount(page) {
    const entry = PAGES[page];
    const rootId = entry && entry.rootId ? entry.rootId : page + '-page';
    const root = document.getElementById(rootId);
    if (!entry || !root || root.dataset.modernPage === '1') return;
    root.dataset.modernPage = '1';
    root.innerHTML = '';
    render(
        <QueryClientProvider client={getQueryClient()}>
            <entry.component />
        </QueryClientProvider>,
        root
    );
}

function mountLogsIsland() {
    const root = document.getElementById('logsContainer');
    if (!root || root.dataset.modernLogs === '1') return;
    root.dataset.modernLogs = '1';
    root.innerHTML = '';
    render(<LogsList store={logsStore} />, root);
}

function mountBackendsTable() {
    const root = document.getElementById('backendsManageBody');
    if (!root || root.dataset.modernBackends === '1') return;
    root.dataset.modernBackends = '1';
    root.innerHTML = '';
    render(<BackendsRows store={backendsStore} />, root);
}

function mountModelsGrid() {
    const root = document.getElementById('modelsGrid');
    if (!root || root.dataset.modernModels === '1') return;
    root.dataset.modernModels = '1';
    root.innerHTML = '';
    render(<ModelsGrid store={modelsStore} />, root);
}

function mountGgufBackendsList() {
    const root = document.getElementById('ggufBackendList');
    if (!root) return false;
    if (root.dataset.modernGgufBackends === '1') return true;
    root.dataset.modernGgufBackends = '1';
    root.innerHTML = '';
    render(<GgufBackendsList store={ggufBackendsStore} />, root);
    return true;
}

function mountHotSettingsPanel() {
    const root = document.getElementById('hotSettingsPanel');
    if (!root) return false;
    if (root.dataset.modernHotSettings === '1') return true;
    root.dataset.modernHotSettings = '1';
    root.innerHTML = '';
    render(<HotSettingsPanel store={settingsRegistryStore} />, root);
    return true;
}

function mountGgufSettingsForm(container) {
    const root = (container && container.nodeType === 1)
        ? container : document.getElementById('ggufBackendOptionsContainer');
    if (!root) return false;
    if (root.dataset.modernGgufSettingsForm !== '1') {
        root.dataset.modernGgufSettingsForm = '1';
        root.innerHTML = '';
    }
    render(<GgufSettingsForm store={ggufSettingsFormStore} />, root);
    return true;
}

function mountGgufDetail(container, data) {
    const root = (container && container.nodeType === 1)
        ? container : document.getElementById('ggufDetailPanel');
    if (!root) return false;
    if (ggufDetailRoot && ggufDetailRoot !== root) {
        render(null, ggufDetailRoot);
        ggufDetailRoot = null;
    }
    if (ggufDetailRoot !== root) {
        ggufDetailRoot = root;
        root.innerHTML = '';
        ggufDetailStore.setState(data);
        render(<GgufDetailShell store={ggufDetailStore} />, root);
        return true;
    }
    ggufDetailStore.setState(data);
    return true;
}

function unmountGgufDetail(container) {
    if (!ggufDetailRoot) return false;
    const root = (container && container.nodeType === 1)
        ? container : document.getElementById('ggufDetailPanel');
    if (root && root !== ggufDetailRoot) return false;
    const mounted = ggufDetailRoot;
    ggufDetailRoot = null;
    render(null, mounted);
    ggufDetailStore.setState(null);
    return true;
}

function mountCppProfilesList(container) {
    const root = (container && container.nodeType === 1)
        ? container : document.getElementById('cppProfilesList');
    if (!root) return false;
    if (root.dataset.modernCppProfiles === '1') return true;
    root.dataset.modernCppProfiles = '1';
    root.innerHTML = '';
    render(<CppProfilesList store={cppProfilesStore} />, root);
    return true;
}

function mountAutotuneList(container) {
    const root = (container && container.nodeType === 1)
        ? container : document.getElementById('autotune-per-model-list');
    if (!root) return false;
    if (root.dataset.modernAutotune === '1') return true;
    root.dataset.modernAutotune = '1';
    root.innerHTML = '';
    render(<AutotunePerModelList store={autotuneStore} />, root);
    return true;
}

function mountBackendLimits(container) {
    const root = (container && container.nodeType === 1)
        ? container : document.getElementById('backendLimitsBody');
    if (!root) return false;
    if (root.dataset.modernBackendLimits === '1') return true;
    root.dataset.modernBackendLimits = '1';
    root.innerHTML = '';
    render(<BackendLimitsRows store={backendLimitsStore} />, root);
    return true;
}

function boot() {
    if (booted) return;
    booted = true;
    Object.keys(PAGES).forEach(mount);
    mountLogsIsland();
    mountBackendsTable();
    mountModelsGrid();
    mountGgufBackendsList();
    mountHotSettingsPanel();
    // Контейнер формы настроек GGUF появляется только после detail-панели.
    // Если страница уже отрисована к моменту boot — поднимаем остров сейчас.
    const settingsForm = document.getElementById('ggufBackendOptionsContainer');
    if (settingsForm) mountGgufSettingsForm(settingsForm);
    const profiles = document.getElementById('cppProfilesList');
    if (profiles) mountCppProfilesList(profiles);
    const autotune = document.getElementById('autotune-per-model-list');
    if (autotune) mountAutotuneList(autotune);
}

function initAutoBridge() {
    if (window.__modernUiAutoBridge) return;
    if (!window.DataRefresh || typeof window.DataRefresh.onAutoChange !== 'function') return;
    window.__modernUiAutoBridge = true;
    window.DataRefresh.onAutoChange(function (enabled) {
        window.dispatchEvent(new CustomEvent('ollama:auto-change', { detail: { auto: !!enabled } }));
    });
}

function initWsInvalidation() {
    if (window.__modernUiWsInvalidation) return;
    if (typeof window.addEventListener !== 'function') return;
    window.__modernUiWsInvalidation = true;
    const pending = new Set();
    let timer = null;

    function flush() {
        timer = null;
        if (!pending.size) return;
        const keys = Array.from(pending);
        pending.clear();
        keys.forEach(function (key) {
            getQueryClient().invalidateQueries({
                queryKey: [key],
                refetchType: 'active',
            });
        });
    }

    window.addEventListener('ws-message', function (ev) {
        const payload = (ev && ev.detail) || {};
        const keys = queryKeysForEvent(payload.eventType || payload.type);
        if (!keys.length) return;
        keys.forEach(function (key) { pending.add(key); });
        if (!timer) timer = setTimeout(flush, 150);
    });
}

function ownsPage(page) {
    return Object.prototype.hasOwnProperty.call(PAGES, page);
}

function refreshPage(page) {
    const entry = PAGES[page];
    if (!entry) return Promise.resolve(false);
    // The query component marks DataRefresh fresh when the refetch succeeds.
    return getQueryClient().invalidateQueries({ queryKey: entry.queryKey, refetchType: 'active' })
        .then(function () { return true; });
}

window.ModernUI = {
    ownsPage: ownsPage,
    refreshPage: refreshPage,
    pages: Object.keys(PAGES),
    queryClient: getQueryClient(),
    // R909: мост legacy renderLogs() → Preact-остров системных логов.
    logs: {
        setEntries: function (entries) { logsStore.setEntries(entries); },
        getEntries: function () { return logsStore.getEntries(); },
    },
    backends: {
        setBackends: function (backends) { backendsStore.setBackends(backends); },
        getBackends: function () { return backendsStore.getBackends(); },
    },
    models: {
        setModels: function (payload) { modelsStore.setModels(payload); },
        getModels: function () { return modelsStore.getModels(); },
    },
    ggufBackends: {
        setBackends: function (backends) { ggufBackendsStore.setBackends(backends); },
        getBackends: function () { return ggufBackendsStore.getBackends(); },
        mount: function () { return mountGgufBackendsList(); },
    },
    settingsRegistry: {
        refresh: function () { settingsRegistryStore.refresh(); },
        getRevision: function () { return settingsRegistryStore.getRevision(); },
        mount: function () { return mountHotSettingsPanel(); },
    },
    ggufSettingsForm: {
        mount: function (container) { return mountGgufSettingsForm(container); },
        begin: function (backendId, statusHtml) { ggufSettingsFormStore.begin(backendId, statusHtml); },
        setStatus: function (statusHtml) { ggufSettingsFormStore.setStatus(statusHtml); },
        setForm: function (backendId, formHtml) { ggufSettingsFormStore.setForm(backendId, formHtml); },
        clear: function () { ggufSettingsFormStore.clear(); },
        getState: function () { return ggufSettingsFormStore.getState(); },
    },
    ggufDetail: {
        mount: function (container, data) { return mountGgufDetail(container, data); },
        unmount: function (container) { return unmountGgufDetail(container); },
    },
    cppProfiles: {
        mount: function (container) { return mountCppProfilesList(container); },
        setModels: function (models) { cppProfilesStore.setModels(models); },
        getModels: function () { return cppProfilesStore.getModels(); },
    },
    autotune: {
        mount: function (container) { return mountAutotuneList(container); },
        setSnapshot: function (models, config) { autotuneStore.setSnapshot(models, config); },
        getSnapshot: function () { return autotuneStore.getSnapshot(); },
        resetDrafts: function () { autotuneStore.resetDrafts(); },
    },
    backendLimits: {
        mount: function (container) { return mountBackendLimits(container); },
        setBackends: function (backends) { backendLimitsStore.setBackends(backends); },
        getBackends: function () { return backendLimitsStore.getBackends(); },
        resetDrafts: function () { backendLimitsStore.resetDrafts(); },
    },
};

initAutoBridge();
initWsInvalidation();

window.addEventListener('ollama:page-change', function () {
    // GGUF-страница строится лениво при первом заходе: монтируем остров,
    // когда #ggufBackendList появляется в DOM.
    mountGgufBackendsList();
});

window.addEventListener('ollama:app-ready', function () {
    initAutoBridge();
    boot();
});

// Fallback for the rare case where this bundle is loaded after app init
// (e.g. an old cached HTML and a fresh script). app.js still dispatches
// app-ready, but if that event already happened we must not leave the page blank.
if (window.__olAppInitialized) {
    setTimeout(function () {
        initAutoBridge();
        boot();
    }, 0);
}
