// collapse-below.js — R774s (2026-11-26): свернуть всё ниже топологии на Monitor.
//
// ЗАЧЕМ. Оператор смотрит на полотно монитора; таблицы, графики и группы ниже
// занимают экран и мешают. Кнопка скрывает все прямые блоки <main>, кроме
// топологии (.topo-section), и запоминает состояние в localStorage. Никакой
// другой логики: страница продолжает обновляться, просто блоки не видны.
(function () {
    'use strict';
    var KEY = 'ollamalegion_monitor_collapsed_below';

    function main() { return document.querySelector('main'); }

    function belowBlocks() {
        var m = main();
        if (!m || !m.children) { return []; }
        var out = [];
        for (var i = 0; i < m.children.length; i++) {
            var el = m.children[i];
            if (el.classList && el.classList.contains('topo-section')) { continue; }
            out.push(el);
        }
        return out;
    }

    function apply(collapsed) {
        belowBlocks().forEach(function (el) {
            el.style.display = collapsed ? 'none' : '';
        });
        var btn = document.getElementById('monitorCollapseToggle');
        if (btn) {
            btn.textContent = collapsed ? '▼ Показать данные' : '▲ Свернуть данные';
            btn.setAttribute('aria-expanded', collapsed ? 'false' : 'true');
        }
        try { localStorage.setItem(KEY, collapsed ? '1' : '0'); } catch (e) { /* приватный режим */ }
    }

    function toggle() {
        var collapsed = '0';
        try { collapsed = localStorage.getItem(KEY) || '0'; } catch (e) { collapsed = '0'; }
        apply(collapsed !== '1');
    }

    function mount() {
        var btn = document.getElementById('monitorCollapseToggle');
        if (btn) { btn.addEventListener('click', toggle); }
        var saved = '0';
        try { saved = localStorage.getItem(KEY) || '0'; } catch (e) { saved = '0'; }
        apply(saved === '1');
    }

    window.MonitorCollapseBelow = { apply: apply, belowBlocks: belowBlocks, toggle: toggle, _key: KEY };
    if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('DOMContentLoaded', mount);
    }
})();
