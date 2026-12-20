/**
 * reexport-page.js — R1046 (2026-12-20): страница-обёртка «Ре-экспорт GGUF».
 *
 * Пункт меню и страница появляются только при доступном сервисе gguf-reexport
 * (проба GET /api/reexport/capabilities). Сам блок остаётся в
 * gguf-reexport.js; страница лишь монтирует его в собственный хост и не
 * дублирует логику. Вкладка «Ре-экспорт» внутри GGUF сохраняется.
 */
(function () {
    'use strict';

    function byId(id) {
        return (typeof document !== 'undefined' && document.getElementById)
            ? document.getElementById(id) : null;
    }

    function nav() {
        return (typeof document !== 'undefined' && document.querySelector)
            ? document.querySelector('.nav-item[data-page="reexport"]') : null;
    }

    function setVisible(visible) {
        var n = nav();
        if (n) n.style.display = visible ? '' : 'none';
        var p = byId('reexport-page');
        if (p) p.style.display = visible ? '' : 'none';
        if (window.NavGroups && typeof window.NavGroups.sync === 'function') {
            window.NavGroups.sync();
        }
    }

    function pageActive() {
        var p = byId('reexport-page');
        if (p && p.classList && p.classList.contains('active')) return true;
        return !!(window.location && window.location.hash === '#reexport');
    }

    function leavePage() {
        if (!pageActive()) return;
        if (window.App && window.App.ui && typeof window.App.ui.switchPage === 'function') {
            window.App.ui.switchPage('dashboard');
        } else if (window.location) {
            window.location.hash = '#dashboard';
        }
    }

    function mount() {
        var host = byId('ggufReexportPageHost');
        if (!host || !window.GgufReexport || typeof window.GgufReexport.mount !== 'function') {
            return Promise.resolve(false);
        }
        try {
            return Promise.resolve(window.GgufReexport.mount(host));
        } catch (e) {
            return Promise.resolve(false);
        }
    }

    function gate() {
        var Re = window.GgufReexport;
        if (!Re || typeof Re.probe !== 'function') {
            setVisible(false);
            leavePage();
            return Promise.resolve(false);
        }
        return Re.probe().then(function (ok) {
            setVisible(!!ok);
            if (!ok) {
                leavePage();
            } else if (pageActive()) {
                mount();
            }
            return !!ok;
        }).catch(function () {
            setVisible(false);
            leavePage();
            return false;
        });
    }

    function init() {
        gate();
        if (window.setInterval) window.setInterval(gate, 15000);
        if (window.addEventListener) {
            window.addEventListener('hashchange', gate);
            window.addEventListener('popstate', gate);
            window.addEventListener('ollama:page-change', function (ev) {
                if (ev && ev.detail && ev.detail.page === 'reexport') gate();
            });
        }
        if (pageActive()) mount();
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    window.ReexportPage = {
        gate: gate,
        mount: mount,
        setVisible: setVisible
    };
})();
