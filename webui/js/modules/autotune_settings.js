// autotune_settings.js — R54.7 (2026-08-24): WebUI AutoTune Settings page.
//
// Phase 3: Settings integration — global AutoTune switch + per-model overrides.
// Uses /api/v1/admin/autotune/config GET/PUT endpoints.

(function() {
    'use strict';

    const CONFIG_ENDPOINT = '/api/v1/admin/autotune/config';
    const AUTOTUNE_LIST_ENDPOINT = '/api/v1/admin/autotune';
    const GLOBAL_DRAFT_KEY = 'autotune.globalDraft';

    function t(key, fallback, vars) {
        let text = fallback === undefined || fallback === null ? key : fallback;
        if (window.I18N && typeof window.I18N.t === 'function') {
            const v = window.I18N.t(key);
            if (v && v !== key) text = v;
        }
        if (vars && typeof vars === 'object') {
            text = String(text).replace(/\{(\w+)\}/g, function (m, name) {
                return Object.prototype.hasOwnProperty.call(vars, name) ? String(vars[name]) : m;
            });
        }
        return text;
    }

    function readGlobalDraft() {
        try {
            if (window.UIState && typeof window.UIState.getString === 'function') {
                var v = window.UIState.getString(GLOBAL_DRAFT_KEY, '');
                if (v === '1') return true;
                if (v === '0') return false;
            }
        } catch (e) { /* UIState не критичен */ }
        return null;
    }

    function writeGlobalDraft(on) {
        try {
            if (window.UIState && typeof window.UIState.setString === 'function') {
                window.UIState.setString(GLOBAL_DRAFT_KEY, on ? '1' : '0');
            }
        } catch (e) { /* UIState не критичен */ }
    }

    function clearGlobalDraft() {
        try {
            if (window.UIState && typeof window.UIState.remove === 'function') {
                window.UIState.remove(GLOBAL_DRAFT_KEY);
            }
        } catch (e) { /* UIState не критичен */ }
    }

    let currentConfig = { globalEnabled: true, perModel: {} };
    let availableModels = []; // model names from /api/v1/admin/autotune

    async function fetchConfig() {
        try {
            const r = await fetch(CONFIG_ENDPOINT, {
                // R59.5 (2026-09-03): window.Api → window.Api (correct namespace
                // exported from api.js:544). Old code returned undefined →
                // empty headers → 401 from /api/v1/admin/autotune/config.
                headers: window.Api?.getAuthHeaders?.() || {}
            });
            if (!r.ok) throw new Error(`HTTP ${r.status}`);
            const data = await r.json();
            currentConfig = {
                globalEnabled: data.globalEnabled !== false,
                perModel: data.perModel || {}
            };
            return currentConfig;
        } catch (e) {
            console.error('autotune-settings: fetchConfig failed', e);
            showStatus(t('autotune.settings.load_failed', 'Failed to load AutoTune config: {error}', { error: e.message }), 'error');
            return null;
        }
    }

    async function fetchAvailableModels() {
        // Pull model names from /api/v1/admin/autotune (which lists loaded models per backend)
        try {
            const r = await fetch(AUTOTUNE_LIST_ENDPOINT, {
                // R59.5: see comment in fetchConfig above
                headers: window.Api?.getAuthHeaders?.() || {}
            });
            if (!r.ok) return [];
            const data = await r.json();
            const models = new Set();
            (data.backends || []).forEach(b => {
                if (b.plan && b.plan.ModelName) models.add(b.plan.ModelName);
            });
            return Array.from(models).sort();
        } catch (e) {
            console.warn('autotune-settings: could not fetch available models', e);
            return [];
        }
    }

    async function saveConfig() {
        const checkboxes = document.querySelectorAll('.autotune-per-model-override');
        const perModel = {};
        checkboxes.forEach(cb => {
            const modelName = cb.dataset.model;
            if (cb.value === 'null') {
                perModel[modelName] = null; // explicit null = clear override
            } else {
                perModel[modelName] = cb.value === 'true';
            }
        });
        const globalEnabled = document.getElementById('autotune-global-enabled')?.checked ?? true;
        try {
            const r = await fetch(CONFIG_ENDPOINT, {
                method: 'PUT',
                headers: {
                    'Content-Type': 'application/json',
                    ...(window.Api?.getAuthHeaders?.() || {})
                },
                body: JSON.stringify({ globalEnabled, perModel })
            });
            if (!r.ok) {
                const errBody = await r.text();
                throw new Error(`HTTP ${r.status}: ${errBody}`);
            }
            const data = await r.json();
            showStatus(t('autotune.settings.saved', 'AutoTune config saved (in-memory; persisted to data/state.json)'), 'success');
            clearGlobalDraft();
            if (window.ModernUI && window.ModernUI.autotune &&
                typeof window.ModernUI.autotune.resetDrafts === 'function') {
                window.ModernUI.autotune.resetDrafts();
            }
            await render();
        } catch (e) {
            showStatus(t('autotune.settings.save_failed', 'Save failed: {error}', { error: e.message }), 'error');
        }
    }

    function showStatus(msg, type) {
        const el = document.getElementById('autotune-save-status');
        if (!el) return;
        el.textContent = msg;
        el.className = 'autotune-save-status ' + (type || '');
    }

    // R680 обновлён в R909 follow-up: per-model выбор хранит keyed-остров
    // (`autotune.draft`), legacy fallback без ModernUI просто перерисовывает
    // список. Глобальный тумблер хранит черновик `autotune.globalDraft`.
    const PER_MODEL_KEY_ATTR = 'data-model';

    /** overrideLabel — подпись рядом с селектором («наследует глобальное»/«явный выбор»). */
    function overrideLabel(current) {
        if (current === undefined) {
            return t('autotune.settings.inherit', '(inherit global: {state})',
                { state: currentConfig.globalEnabled ? t('autotune.settings.on', 'ON') : t('autotune.settings.off', 'OFF') });
        }
        return t('autotune.settings.explicit', '(explicit: {state})',
            { state: current ? t('autotune.settings.on', 'ON') : t('autotune.settings.off', 'OFF') });
    }

    /**
     * buildPerModelItem — строка списка для одной модели.
     *
     * Собирается из createElement, а не из строки innerHTML: имя модели приходит
     * из ответа сервера (внешние данные), и в разметку оно попадает textContent'ом,
     * то есть HTML-исходником стать не может.
     */
    function buildPerModelItem(name) {
        const current = currentConfig.perModel[name];

        const item = document.createElement('div');
        item.className = 'autotune-per-model-item';

        const nameEl = document.createElement('span');
        nameEl.className = 'model-name';
        nameEl.textContent = name;
        item.appendChild(nameEl);

        const toggle = document.createElement('div');
        toggle.className = 'override-toggle';

        const hint = document.createElement('span');
        hint.className = 'hint';
        hint.textContent = overrideLabel(current);
        toggle.appendChild(hint);

        const select = document.createElement('select');
        select.className = 'autotune-per-model-override';
        // Ключ, по которому saveConfig() находит модель (cb.dataset.model).
        select.setAttribute(PER_MODEL_KEY_ATTR, name);
        // Значения те же, что читает saveConfig(): 'null' — наследовать
        // глобальный тумблер, 'true'/'false' — явный выбор.
        [['null', 'inherit'], ['true', 'ON'], ['false', 'OFF']].forEach(function (opt) {
            const option = document.createElement('option');
            option.value = opt[0];
            option.textContent = opt[0] === 'null'
                ? t('autotune.settings.inherit_option', 'inherit')
                : t(opt[0] === 'true' ? 'autotune.settings.on' : 'autotune.settings.off', opt[1]);
            select.appendChild(option);
        });
        // Нарисованное состояние — СЕРВЕРНОЕ; выбор оператора вернёт
        // swapPerModelList ниже.
        select.value = current === undefined ? 'null' : String(current);
        toggle.appendChild(select);
        item.appendChild(toggle);

        return item;
    }

    /** replaceChildren — заменить всё содержимое узла одной подготовленной разметкой. */
    function replaceChildren(node, fresh) {
        while (node.firstChild) node.removeChild(node.firstChild);
        node.appendChild(fresh);
    }

    /**
     * swapPerModelList — legacy-fallback без ModernUI (R909 follow-up).
     * Keyed-остров держит строки и UIState-черновик `autotune.draft`; fallback
     * просто заменяет содержимое, без SafeForm/RefreshGuard.
     */
    function swapPerModelList(list, fragment) {
        replaceChildren(list, fragment);
        return false;
    }

    function renderPerModelList() {
        const list = document.getElementById('autotune-per-model-list');
        if (!list) return;
        // R909 stage 3: keyed Preact-остров владеет строками и сохраняет выбор
        // оператора; без ModernUI остаётся прямой fallback ниже.
        if (window.ModernUI && window.ModernUI.autotune &&
            typeof window.ModernUI.autotune.setSnapshot === 'function') {
            if (typeof window.ModernUI.autotune.mount === 'function') {
                window.ModernUI.autotune.mount(list);
            }
            window.ModernUI.autotune.setSnapshot(availableModels, currentConfig);
            return;
        }
        // R909 follow-up: без ModernUI список просто перерисовывается; выбор
        // оператора сохраняет keyed-остров через `autotune.draft`.
        const fragment = document.createDocumentFragment();
        if (availableModels.length === 0) {
            const hint = document.createElement('div');
            hint.className = 'hint';
            hint.textContent = t('autotune.settings.no_models',
                'No models loaded yet. Start a model or wait for metrics poller to refresh.');
            fragment.appendChild(hint);
        } else {
            availableModels.forEach(function (name) {
                fragment.appendChild(buildPerModelItem(name));
            });
        }
        swapPerModelList(list, fragment);
    }

    async function render() {
        const cfg = await fetchConfig();
        if (cfg) {
            const cb = document.getElementById('autotune-global-enabled');
            // R909 follow-up: тумблер «AutoTune включён» владеет UIState-черновиком
            // `autotune.globalDraft`; серверное значение не затирает выбор до save.
            if (cb) {
                var draft = readGlobalDraft();
                cb.checked = draft === null ? cfg.globalEnabled === true : draft;
            }
        }
        availableModels = await fetchAvailableModels();
        renderPerModelList();
    }

    function setupHandlers() {
        // R493 (2026-11-17): кнопки #autotune-refresh-btn больше нет (одна кнопка
        // обновления — в шапке), а «Сохранить» теперь в разметке
        // (#autotune-save-btn, index.html, data-admin-only). Раньше «Сохранить»
        // создавалась кодом и вешалась на parentNode кнопки обновления: удали
        // обновление — и кнопка сохранения исчезла бы вместе с ним.
        const saveBtn = document.getElementById('autotune-save-btn');
        if (saveBtn && !saveBtn.dataset.bound) {
            saveBtn.dataset.bound = '1';
            saveBtn.addEventListener('click', saveConfig);
        }
        const globalCb = document.getElementById('autotune-global-enabled');
        if (globalCb && !globalCb.dataset.globalDraftBound) {
            globalCb.dataset.globalDraftBound = '1';
            globalCb.addEventListener('change', function () {
                writeGlobalDraft(globalCb.checked === true);
            });
        }
        // Провайдер страницы настроек регистрируется ВНЕ setupHandlers (ниже, при
        // загрузке модуля): setupHandlers зовётся из init, а init — на каждый
        // показ страницы, поэтому регистрация здесь плодила дубликаты, и тик
        // авто-обновления дёргал render() несколько раз.
    }

    // R493 (2026-11-17): общая кнопка в шапке перечитывает и AutoTune-конфиг
    // (раньше это делала только своя кнопка, и «Обновить» в шапке не обновляла
    // список моделей AutoTune). Один раз на модуль — см. комментарий выше.
    if (window.DataRefresh && typeof window.DataRefresh.register === 'function') {
        window.DataRefresh.register('settings', function () { return render(); });
    }

    window.AutoTuneSettings = {
        init: async function() {
            setupHandlers();
            await render();
        },
        refresh: render
    };
})();

