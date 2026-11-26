/**
 * image-test-help.js — R769 (2026-11-26): справка по параметрам таба «Тест»
 * страницы «Image-модели».
 *
 * ЗАЧЕМ. Живая жалоба владельца проекта: «требуется полная справка и помощь во
 * вкладке Тест здесь же у модели для того чтобы понимать какой параметр за что
 * отвечает». До правки у формы были только подписи: оператор видел «CFG scale»,
 * «Самплер», «Шедулер» и не мог узнать из панели ни диапазон, ни типичное
 * значение, ни последствие. Приходилось читать исходники воркера.
 *
 * ПОЧЕМУ ОТДЕЛЬНЫЙ МОДУЛЬ, А НЕ ТЕКСТ В index.html:
 *   - справка обязана быть ОДНОЙ: значения по умолчанию и лимиты уже приходят
 *     из движка (image-test-page.js → /capabilities), и расхождение «в панели
 *     одно, в справке другое» — это тот же класс дефекта, что R757 у порогов
 *     температуры. Здесь все числа ссылаются на LIMITS/лимиты панели, а не
 *     дублируют их в разметке;
 *   - переводимость: строки живут ключами i18n (ru.js/en.js), а не литералами
 *     в HTML — забытый ключ ловится check_webui_i18n_keys.py и тестом ниже;
 *   - тестируемость: таблица — чистые данные (params()), рендер — строка (html()),
 *     поэтому node-тест проверяет состав и переводы без DOM.
 *
 * ЧЕГО ЗДЕСЬ НЕТ: интерактивных подсказок «нажми и увидишь». Справка статична:
 * она отвечает на вопрос «что значит этот параметр», а не «что случится, если
 * его изменить». Второе проверяется кнопкой «Сгенерировать» и блоком результата.
 *
 * Экспорт: window.ImageTestHelp = { params, html, render, mount }.
 */
(function () {
    'use strict';

    // Куда рендерим: контейнер в index.html внутри <details id="imgTestHelpDetails">.
    var HOST_ID = 'imgTestHelp';

    /**
     * PARAMS — единственный источник состава справки.
     *
     * Порядок совпадает с порядком полей формы (index.html → #imTabTest): оператор
     * читает справку сверху вниз и находит строку там же, где поле. id — стабильный
     * машинный ключ (он же суффикс i18n-ключа imageTest.help.<id> и data-атрибут
     * строки), label — ключ подписи поля (переиспользуем существующие, чтобы не
     * держать два имени одного параметра).
     */
    var PARAMS = [
        { id: 'model', label: 'imageTest.model' },
        { id: 'defaults', label: 'imageTest.apply_defaults' },
        { id: 'prompt', label: 'image.prompt' },
        { id: 'negative', label: 'image.negative' },
        { id: 'size', label: 'image.width' },
        { id: 'steps', label: 'image.steps' },
        { id: 'cfg', label: 'image.cfg' },
        { id: 'sampler', label: 'image.sampler' },
        { id: 'scheduler', label: 'image.scheduler' },
        { id: 'seed', label: 'image.seed' },
        { id: 'batch', label: 'imageTest.batch' },
        { id: 'surface', label: 'imageTest.surface' }
    ];

    /**
     * HINTS — «что делать, если»: короткие сценарии, которые чаще всего
     * спрашивают. Это не параметры, поэтому отдельным списком, а не таблицей.
     */
    var HINTS = ['gate', 'slow', 'black', 'vram', 'engine'];

    function T(key) {
        if (typeof window !== 'undefined' && window.I18N && typeof window.I18N.t === 'function') {
            var v = window.I18N.t(key);
            if (v && v !== key) return v;
        }
        return key;
    }

    function escapeHtml(text) {
        if (text === null || text === undefined) return '';
        return String(text)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    /** params — строки таблицы (label/desc уже переведены; id и ключи — для тестов). */
    function params() {
        return PARAMS.map(function (p) {
            return {
                id: p.id,
                labelKey: p.label,
                descKey: 'imageTest.help.' + p.id,
                label: T(p.label),
                desc: T('imageTest.help.' + p.id)
            };
        });
    }

    /** hints — список «что делать, если» (текст из i18n). */
    function hints() {
        return HINTS.map(function (id) {
            return { id: id, key: 'imageTest.help.hint_' + id, text: T('imageTest.help.hint_' + id) };
        });
    }

    /**
     * html — разметка справки: вводная строка, таблица параметров, список сценариев.
     *
     * Возвращает строку (а не вставляет в DOM), чтобы node-тест мог проверить
     * состав и переводы без браузера.
     */
    function html() {
        var rows = params().map(function (p) {
            return '<tr data-param="' + escapeHtml(p.id) + '">' +
                '<td style="white-space:nowrap;vertical-align:top;"><strong>' + escapeHtml(p.label) + '</strong></td>' +
                '<td style="vertical-align:top;">' + escapeHtml(p.desc) + '</td>' +
                '</tr>';
        }).join('');
        var items = hints().map(function (h) {
            return '<li data-hint="' + escapeHtml(h.id) + '">' + escapeHtml(h.text) + '</li>';
        }).join('');
        return '' +
            '<p style="margin:0 0 10px;color:var(--text-muted);font-size:var(--font-size-xs);">' +
            escapeHtml(T('imageTest.help_intro')) + '</p>' +
            '<div class="table-responsive">' +
            '<table class="data-table" id="imgTestHelpTable">' +
            '<thead><tr>' +
            '<th>' + escapeHtml(T('imageTest.help_col_param')) + '</th>' +
            '<th>' + escapeHtml(T('imageTest.help_col_meaning')) + '</th>' +
            '</tr></thead>' +
            '<tbody>' + rows + '</tbody>' +
            '</table>' +
            '</div>' +
            '<div style="margin-top:10px;">' +
            '<div style="font-weight:600;margin-bottom:4px;">' + escapeHtml(T('imageTest.help_hints_title')) + '</div>' +
            '<ul style="margin:0;padding-left:18px;font-size:var(--font-size-xs);color:var(--text-muted);">' + items + '</ul>' +
            '</div>';
    }

    function host() {
        if (typeof document === 'undefined' || !document.getElementById) return null;
        return document.getElementById(HOST_ID);
    }

    function render() {
        var box = host();
        if (!box) return false;
        box.innerHTML = html();
        return true;
    }

    /**
     * open — раскрыть блок справки и подкрутить к нему страницу.
     *
     * Зачем кнопка: справка длинная, и держать её раскрытой поверх формы каждый
     * раз — шум. <details> закрыт по умолчанию; кнопка «Справка» рядом с моделью
     * раскрывает нужный блок, не уводя оператора со страницы.
     */
    function open() {
        var details = (typeof document !== 'undefined' && document.getElementById)
            ? document.getElementById('imgTestHelpDetails') : null;
        if (details) {
            details.open = true;
            if (typeof details.scrollIntoView === 'function') {
                try { details.scrollIntoView({ block: 'nearest' }); } catch (e) { /* старый браузер */ }
            }
        }
        render();
        return !!details;
    }

    function mount() {
        render();
        if (typeof window !== 'undefined' && window.addEventListener) {
            // Смена языка перерисовывает статику через data-i18n, но таблица
            // собрана в JS — её надо пересобрать самим.
            window.addEventListener('i18n:changed', render);
        }
        return true;
    }

    window.ImageTestHelp = {
        params: params,
        hints: hints,
        html: html,
        render: render,
        open: open,
        mount: mount,
        // Для тестов: список машинных id без переводов.
        _ids: PARAMS.map(function (p) { return p.id; }),
        _hintIds: HINTS.slice()
    };

    // Самодостаточный монтаж: файл подключается defer-скриптом до image-test-page.js,
    // а рендер идемпотентен (повторный вызов просто перерисовывает строку).
    if (typeof window !== 'undefined') {
        if (typeof document !== 'undefined' && document.addEventListener) {
            document.addEventListener('DOMContentLoaded', mount);
        }
        mount();
    }
})();
