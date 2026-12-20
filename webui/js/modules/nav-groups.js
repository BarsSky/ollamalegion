/**
 * nav-groups.js — R1046 (2026-12-20): семантические группы сайдбара.
 *
 * Группы описаны в §9 плана 2D-студии: Обзор / Медиа / Модели / Воркеры /
 * Обучение и экспорт / Система. Заголовки групп — не .nav-item; клик по
 * заголовку сворачивает/разворачивает группу, состояние запоминается.
 * Группа, у которой все пункты скрыты гейтами (image/media/training/unimate/
 * studio2d/gguf), скрывается целиком; активная группа автоматически раскрыта.
 *
 * Гейты модулей продолжают менять style.display у своих .nav-item; наблюдатель
 * за nav и явный NavGroups.sync() приводят состояние групп в порядок.
 */
(function () {
    'use strict';

    var STORAGE_KEY = 'ollamalegion.nav.groups.v1';
    var initialized = false;
    var scheduled = false;

    function nav() {
        if (typeof document === 'undefined' || !document.querySelector) return null;
        return document.querySelector('.nav');
    }

    function groups() {
        if (typeof document === 'undefined' || !document.querySelectorAll) return [];
        var list = document.querySelectorAll('.nav-group');
        return list ? Array.prototype.slice.call(list) : [];
    }

    function readState() {
        try {
            if (typeof localStorage === 'undefined' || !localStorage.getItem) return {};
            var raw = localStorage.getItem(STORAGE_KEY);
            if (!raw) return {};
            var parsed = JSON.parse(raw);
            return parsed && typeof parsed === 'object' ? parsed : {};
        } catch (e) {
            return {};
        }
    }

    function saveState(state) {
        try {
            if (typeof localStorage !== 'undefined' && localStorage.setItem) {
                localStorage.setItem(STORAGE_KEY, JSON.stringify(state));
            }
        } catch (e) { /* localStorage может быть запрещён — работаем без памяти */ }
    }

    function isVisibleItem(item) {
        if (!item) return false;
        if (item.hidden === true) return false;
        if (item.style && item.style.display === 'none') return false;
        return true;
    }

    function groupName(group) {
        if (!group || !group.getAttribute) return '';
        return String(group.getAttribute('data-nav-group') || '');
    }

    function toggleButton(group) {
        if (!group || !group.querySelector) return null;
        return group.querySelector('[data-nav-group-toggle]');
    }

    function setAria(group, collapsed) {
        var btn = toggleButton(group);
        if (!btn || !btn.setAttribute) return;
        btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
    }

    function applyCollapsed(group, collapsed, persist, state) {
        if (!group || !group.classList) return;
        var has = group.classList.contains('collapsed');
        if (collapsed && !has) group.classList.add('collapsed');
        if (!collapsed && has) group.classList.remove('collapsed');
        setAria(group, collapsed);
        if (persist) {
            var name = groupName(group);
            if (name) {
                state[name] = !!collapsed;
                saveState(state);
            }
        }
    }

    function setCollapsed(groupOrName, collapsed) {
        var group = groupOrName;
        if (typeof groupOrName === 'string') {
            group = null;
            var all = groups();
            for (var i = 0; i < all.length; i++) {
                if (groupName(all[i]) === groupOrName) { group = all[i]; break; }
            }
        }
        if (!group) return false;
        var state = readState();
        applyCollapsed(group, !!collapsed, true, state);
        return true;
    }

    function scheduleSync() {
        if (scheduled) return;
        scheduled = true;
        var fn = function () {
            scheduled = false;
            sync();
        };
        if (typeof window !== 'undefined' && typeof window.setTimeout === 'function') {
            window.setTimeout(fn, 0);
        } else if (typeof setTimeout === 'function') {
            setTimeout(fn, 0);
        } else {
            fn();
        }
    }

    function sync() {
        if (typeof document === 'undefined') return;
        var list = groups();
        if (!list.length) return;
        var state = readState();
        var active = document.querySelector ? document.querySelector('.nav-item.active') : null;
        for (var i = 0; i < list.length; i++) {
            var group = list[i];
            var items = group.querySelectorAll ? group.querySelectorAll('.nav-item') : [];
            var anyVisible = false;
            for (var j = 0; j < items.length; j++) {
                if (isVisibleItem(items[j])) { anyVisible = true; break; }
            }
            var hide = !anyVisible;
            if (group.hidden !== hide) group.hidden = hide;
            if (hide) continue;
            var name = groupName(group);
            var activeHere = !!(active && group.contains && group.contains(active));
            // Активная группа раскрыта; остальные помнят выбор оператора.
            var collapsed = activeHere ? false : !!(name && state[name]);
            applyCollapsed(group, collapsed, false, state);
        }
    }

    function init() {
        if (initialized) return;
        initialized = true;
        var root = nav();
        if (root && root.addEventListener) {
            root.addEventListener('click', function (ev) {
                var target = ev && ev.target;
                if (!target || !target.closest) return;
                var btn = target.closest('[data-nav-group-toggle]');
                if (!btn) return;
                var group = btn.closest ? btn.closest('.nav-group') : null;
                if (!group) return;
                ev.preventDefault();
                var collapsed = !(group.classList && group.classList.contains('collapsed'));
                setCollapsed(group, collapsed);
                sync();
            });
            root.addEventListener('click', function (ev) {
                var target = ev && ev.target;
                if (target && target.closest && target.closest('.nav-item')) scheduleSync();
            });
        }
        sync();
        if (typeof MutationObserver !== 'undefined' && root) {
            var observer = new MutationObserver(function () { scheduleSync(); });
            observer.observe(root, {
                subtree: true,
                childList: true,
                attributes: true,
                attributeFilter: ['style', 'hidden', 'class']
            });
        }
        if (typeof window !== 'undefined' && window.addEventListener) {
            window.addEventListener('hashchange', scheduleSync);
            window.addEventListener('popstate', scheduleSync);
        }
        if (typeof document !== 'undefined' && document.addEventListener) {
            document.addEventListener('DOMContentLoaded', sync);
        }
    }

    if (typeof window !== 'undefined') {
        window.NavGroups = {
            init: init,
            sync: sync,
            scheduleSync: scheduleSync,
            setCollapsed: setCollapsed,
            _storageKey: STORAGE_KEY,
            _readState: readState,
            _isVisibleItem: isVisibleItem
        };
    }

    if (typeof document !== 'undefined') {
        if (document.readyState === 'loading') {
            if (document.addEventListener) document.addEventListener('DOMContentLoaded', init);
        } else {
            init();
        }
    }
})();
