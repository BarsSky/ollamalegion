// settings-scope-r1103.js — R1103: общие «Настройки» разделены по моменту
// применения и получили поиск.
//
// Зачем: страница «Настройки» была одной длинной лентой, где горячие параметры
// (применяются сразу) и config.json (требует перезапуска контейнеров) лежали
// вместе. Пользователь не понимал, что изменится сразу, а что только после
// рестарта. Здесь только представление: API, id полей и сохранение не меняются.
//
// Группы:
//   runtime — log-language, hot-settings, context-optimizer, backend-limits, autotune;
//   config  — general, limits, agent, llama-cpp, security, users, danger.
// Неизвестные секции считаются config (безопасный default: не притворяются
// горячими).
(function() {
    'use strict';

    var RUNTIME_IDS = {
        'section-log-language': true,
        'section-hot-settings': true,
        'section-context-optimizer': true,
        'section-backend-limits': true,
        'section-autotune': true
    };
    var CONFIG_IDS = {
        'section-general': true,
        'section-limits': true,
        'section-agent': true,
        'section-llama-cpp': true,
        'section-security': true,
        'section-users': true,
        'section-danger': true
    };
    var CONFIG_ONLY = ['#settingsRestartNotice', '#settingsSaveNote'];

    var state = { mode: 'runtime', query: '' };

    function sec(id) {
        return typeof document !== 'undefined' && document.getElementById
            ? document.getElementById(id) : null;
    }

    function sections() {
        if (typeof document === 'undefined' || !document.querySelectorAll) return [];
        return Array.prototype.slice.call(
            document.querySelectorAll('#settingsForm .settings-section')
        );
    }

    function classify(id) {
        if (RUNTIME_IDS[id]) return 'runtime';
        if (CONFIG_IDS[id]) return 'config';
        return 'config';
    }

    function saveMode() {
        try {
            if (typeof window !== 'undefined' && window.UIState &&
                typeof window.UIState.setString === 'function') {
                window.UIState.setString('settings.scope.mode', state.mode);
            }
        } catch (e) { /* UIState не обязателен */ }
    }

    function restoreMode() {
        try {
            if (typeof window !== 'undefined' && window.UIState &&
                typeof window.UIState.getString === 'function') {
                var saved = window.UIState.getString('settings.scope.mode', '');
                if (saved === 'runtime' || saved === 'config') state.mode = saved;
            }
        } catch (e) { /* fallback runtime */ }
    }

    function apply() {
        var list = sections();
        var mode = state.mode === 'config' ? 'config' : 'runtime';
        var query = String(state.query || '').trim().toLowerCase();
        var visible = 0;

        list.forEach(function (section) {
            var id = section && section.id;
            var group = classify(id);
            var text = String((section && section.textContent) || '').toLowerCase();
            var matches = group === mode && (!query || text.indexOf(query) !== -1);
            if (section && section.classList) {
                section.classList.toggle('settings-mode-hidden', !matches);
            }
            if (matches) visible++;
        });

        // Save/restart chrome относится только к config.json. Вкладка runtime
        // не показывает кнопку «Сохранить», чтобы не создать ложное ожидание
        // немедленного применения.
        CONFIG_ONLY.forEach(function (sel) {
            var el = typeof document !== 'undefined' && document.querySelector
                ? document.querySelector(sel) : null;
            if (el && el.classList) el.classList.toggle('settings-mode-hidden', mode !== 'config');
        });
        var saveBtn = sec('saveSettings');
        if (saveBtn && saveBtn.closest) {
            var actions = saveBtn.closest('.form-actions');
            if (actions && actions.classList) {
                actions.classList.toggle('settings-mode-hidden', mode !== 'config');
            } else if (saveBtn.classList) {
                saveBtn.classList.toggle('settings-mode-hidden', mode !== 'config');
            }
        }

        if (typeof document !== 'undefined' && document.querySelectorAll) {
            Array.prototype.forEach.call(document.querySelectorAll('[data-settings-mode]'),
                function (btn) {
                    var active = btn.getAttribute('data-settings-mode') === mode;
                    if (btn.classList) btn.classList.toggle('active', active);
                    btn.setAttribute('aria-selected', active ? 'true' : 'false');
                });
        }

        var empty = sec('settingsScopeEmpty');
        if (empty) empty.hidden = !(query && visible === 0);
    }

    function setMode(mode) {
        state.mode = mode === 'config' ? 'config' : 'runtime';
        saveMode();
        apply();
    }

    function setQuery(query) {
        state.query = String(query || '');
        apply();
    }

    function init() {
        if (typeof document === 'undefined' || !document.getElementById) return;
        if (!document.getElementById('settingsScopeToolbar')) return;
        restoreMode();
        var toolbar = sec('settingsScopeToolbar');
        if (toolbar && toolbar.addEventListener) {
            toolbar.addEventListener('click', function (ev) {
                var btn = ev && ev.target && ev.target.closest
                    ? ev.target.closest('[data-settings-mode]') : null;
                if (btn) setMode(btn.getAttribute('data-settings-mode'));
            });
        }
        var search = sec('settingsSearch');
        if (search && search.addEventListener) {
            search.addEventListener('input', function () {
                setQuery(search.value);
            });
        }
        apply();
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    // Публичный API для тестов/диагностики (и для возможного перехода из
    // других страниц через App.ui).
    if (typeof window !== 'undefined') {
        window.SettingsScopeR1103 = {
            init: init,
            apply: apply,
            setMode: setMode,
            setQuery: setQuery,
            classify: classify,
            getState: function () { return { mode: state.mode, query: state.query }; }
        };
    }
})();
