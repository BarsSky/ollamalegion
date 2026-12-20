/**
 * studio2d-page.js — R957 (2026-12-20): прототип страницы «2D-студия».
 *
 * ЧТО ДЕЛАЕТ. Открывает .obonb/.obone в локальном OpenBone-плеере, показывает
 * сводку документа (холст, fps, изображения, звуки, анимации, state machines,
 * события) и журнал событий анимации. Это первый срез 2D-студии: генерация,
 * кадры, звук и экспорт подключаются следующими этапами; imageworker не
 * расширяется, сервис studio2dworker пока не требуется.
 *
 * ГДЕ ЖИВУТ ДАННЫЕ. Выбранный файл читается в браузере (FileReader) и
 * показывается через Blob URL; наружу ничего не отправляется. Демо — локальный
 * webui/js/examples/studio2d/demo.obonb.
 */
(function () {
    'use strict';

    var state = {
        doc: null,
        fileName: '',
        objectUrl: '',
        events: [],
        loaded: false
    };

    function tr(key, fallback, vars) {
        try {
            if (window.I18N && window.I18N.t) {
                var v = window.I18N.t(key, vars);
                if (v && v !== key) return v;
            }
        } catch (e) { /* без i18n — fallback */ }
        var text = String(fallback === undefined || fallback === null ? key : fallback);
        if (vars && typeof vars === 'object') {
            text = text.replace(/\{(\w+)\}/g, function (m, name) {
                return vars[name] !== undefined ? String(vars[name]) : m;
            });
        }
        return text;
    }

    function byId(id) { return document.getElementById(id); }

    // Чистый слой для тестов: сводка по документу OpenBone (после parseDocument).
    function summaryFromDoc(doc) {
        if (!doc || typeof doc !== 'object') return null;
        var animations = Array.isArray(doc.animations) ? doc.animations : [];
        var stateMachines = Array.isArray(doc.stateMachines) ? doc.stateMachines : [];
        var events = Array.isArray(doc.events) ? doc.events : [];
        return {
            name: String(doc.name || ''),
            canvas: (Number(doc.width) || 0) + '×' + (Number(doc.height) || 0),
            fps: Number(doc.fps) || 0,
            images: Array.isArray(doc.images) ? doc.images.length : 0,
            audioAssets: doc.audio && Array.isArray(doc.audio.assets) ? doc.audio.assets.length : 0,
            animations: animations.map(function (a) {
                return String((a && (a.name || a.id)) || '');
            }).filter(Boolean),
            stateMachines: stateMachines.map(function (s) {
                return String((s && (s.name || s.id)) || '');
            }).filter(Boolean),
            events: events.map(function (e) {
                return String((e && (e.name || e.id)) || '');
            }).filter(Boolean)
        };
    }

    function formatEventDetail(detail) {
        if (!detail || typeof detail !== 'object') return '';
        var time = Number(detail.time);
        var prefix = Number.isFinite(time) ? time.toFixed(3) + ' s ' : '';
        var name = String(detail.name || detail.id || '?');
        var payload = '';
        if (detail.string !== undefined && detail.string !== null && detail.string !== '') {
            payload = ' ' + String(detail.string);
        } else if (Number.isFinite(Number(detail.float)) && Number(detail.float) !== 0) {
            payload = ' ' + String(detail.float);
        } else if (Number.isFinite(Number(detail.int)) && Number(detail.int) !== 0) {
            payload = ' ' + String(detail.int);
        }
        return prefix + name + payload;
    }

    function setPlayEnabled(enabled) {
        var play = byId('studio2dPlayBtn');
        var pause = byId('studio2dPauseBtn');
        if (play) play.disabled = !enabled;
        if (pause) pause.disabled = !enabled;
    }

    function setMessage(key, fallback, vars, isError) {
        var node = byId('studio2dMessage');
        if (!node) return;
        node.textContent = tr(key, fallback, vars);
        node.hidden = !node.textContent;
        if (isError) node.classList.add('studio2d-message-error');
        else node.classList.remove('studio2d-message-error');
    }

    function renderSummary(doc) {
        var host = byId('studio2dSummary');
        if (!host) return;
        while (host.firstChild) host.removeChild(host.firstChild);
        var summary = summaryFromDoc(doc);
        if (!summary) {
            var empty = document.createElement('div');
            empty.className = 'studio2d-summary-empty';
            empty.textContent = tr('studio2d.summary.empty', 'Документ не загружен.');
            host.appendChild(empty);
            return;
        }
        var rows = [
            ['studio2d.summary.name', 'Имя', summary.name || '—'],
            ['studio2d.summary.canvas', 'Холст', summary.canvas],
            ['studio2d.summary.fps', 'FPS', String(summary.fps)],
            ['studio2d.summary.images', 'Изображения', String(summary.images)],
            ['studio2d.summary.audio', 'Звуки', String(summary.audioAssets)],
            ['studio2d.summary.animations', 'Анимации', summary.animations.join(', ') || '—'],
            ['studio2d.summary.states', 'State machines', summary.stateMachines.join(', ') || '—'],
            ['studio2d.summary.events', 'События', summary.events.join(', ') || '—']
        ];
        rows.forEach(function (row) {
            var dt = document.createElement('dt');
            dt.textContent = tr(row[0], row[1]);
            var dd = document.createElement('dd');
            dd.textContent = row[2];
            host.appendChild(dt);
            host.appendChild(dd);
        });
    }

    function renderEvents() {
        var node = byId('studio2dEvents');
        if (!node) return;
        if (!state.events.length) {
            node.textContent = tr('studio2d.events.empty', 'Запустите анимацию, чтобы увидеть события.');
            return;
        }
        node.textContent = state.events.join('\n');
    }

    function openBytes(bytes, displayName) {
        if (!window.OpenBone || typeof window.OpenBone.parseDocument !== 'function') {
            setMessage('studio2d.error.player', 'OpenBone-плеер не загрузился.', null, true);
            return false;
        }
        var doc;
        try {
            doc = window.OpenBone.parseDocument(bytes);
        } catch (e) {
            setMessage('studio2d.error.open', 'Не удалось открыть документ: {error}',
                { error: e && e.message ? e.message : String(e) }, true);
            return false;
        }
        var player = byId('studio2dPlayer');
        if (!player) {
            setMessage('studio2d.error.player', 'OpenBone-плеер не загрузился.', null, true);
            return false;
        }
        if (state.objectUrl) {
            try { URL.revokeObjectURL(state.objectUrl); } catch (e) { /* старый URL не критичен */ }
        }
        state.objectUrl = URL.createObjectURL(new Blob([bytes], { type: 'application/octet-stream' }));
        state.doc = doc;
        state.fileName = String(displayName || (doc && doc.name) || '');
        state.events = [];
        state.loaded = false;
        setPlayEnabled(false);
        renderSummary(doc);
        renderEvents();
        var firstAnimation = doc && Array.isArray(doc.animations) && doc.animations[0];
        var firstState = doc && Array.isArray(doc.stateMachines) && doc.stateMachines[0];
        if (firstAnimation) {
            player.setAttribute('animation', String(firstAnimation.name || firstAnimation.id || ''));
            player.removeAttribute('state-machine');
        } else if (firstState) {
            player.removeAttribute('animation');
            player.setAttribute('state-machine', String(firstState.name || firstState.id || ''));
        } else {
            player.removeAttribute('animation');
            player.removeAttribute('state-machine');
        }
        player.setAttribute('src', state.objectUrl);
        setMessage('studio2d.loading', 'Загрузка {name}…', { name: state.fileName || 'документа' }, false);
        return true;
    }

    function readFile(file) {
        if (!file) return;
        setMessage('studio2d.loading', 'Чтение {name}…', { name: file.name || 'файла' }, false);
        var reader = new FileReader();
        reader.onload = function () {
            openBytes(new Uint8Array(reader.result), file.name || 'document.obonb');
        };
        reader.onerror = function () {
            setMessage('studio2d.error.read', 'Не удалось прочитать файл: {error}',
                { error: reader.error && reader.error.message ? reader.error.message : 'unknown error' }, true);
        };
        reader.readAsArrayBuffer(file);
    }

    function loadDemo() {
        setMessage('studio2d.loading', 'Загрузка демо…', null, false);
        fetch('js/examples/studio2d/demo.obonb', { credentials: 'same-origin' })
            .then(function (res) {
                if (!res.ok) throw new Error('HTTP ' + res.status);
                return res.arrayBuffer();
            })
            .then(function (buf) { openBytes(new Uint8Array(buf), 'demo.obonb'); })
            .catch(function (e) {
                setMessage('studio2d.error.demo', 'Не удалось загрузить демо: {error}',
                    { error: e && e.message ? e.message : String(e) }, true);
            });
    }

    function init() {
        var fileInput = byId('studio2dFileInput');
        var demoBtn = byId('studio2dDemoBtn');
        var playBtn = byId('studio2dPlayBtn');
        var pauseBtn = byId('studio2dPauseBtn');
        var player = byId('studio2dPlayer');
        if (!player) return;

        renderSummary(null);
        renderEvents();

        if (fileInput) {
            fileInput.addEventListener('change', function () {
                var file = fileInput.files && fileInput.files[0];
                if (file) readFile(file);
            });
        }
        if (demoBtn) demoBtn.addEventListener('click', loadDemo);
        if (playBtn) {
            playBtn.addEventListener('click', function () {
                try { if (typeof player.play === 'function') player.play(); } catch (e) { setMessage('studio2d.error.play', 'Не удалось запустить анимацию: {error}', { error: e && e.message ? e.message : String(e) }, true); }
            });
        }
        if (pauseBtn) {
            pauseBtn.addEventListener('click', function () {
                try { if (typeof player.pause === 'function') player.pause(); } catch (e) { /* плеер уже остановлен */ }
            });
        }
        player.addEventListener('openbone-load', function () {
            state.loaded = true;
            setPlayEnabled(true);
            setMessage('studio2d.loaded', 'Загружено: {name}', { name: state.fileName || 'документ' }, false);
        });
        player.addEventListener('openbone-event', function (ev) {
            var line = formatEventDetail(ev && ev.detail);
            if (!line) return;
            state.events.push(line);
            if (state.events.length > 100) state.events.shift();
            renderEvents();
        });
        player.addEventListener('openbone-error', function (ev) {
            var detail = ev && ev.detail;
            var message = detail && detail.message ? detail.message : 'OpenBone player error';
            setMessage('studio2d.error.player_runtime', 'Ошибка OpenBone-плеера: {error}', { error: message }, true);
        });
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }

    window.Studio2DPage = {
        _state: state,
        summaryFromDoc: summaryFromDoc,
        formatEventDetail: formatEventDetail,
        openBytes: openBytes,
        loadDemo: loadDemo
    };
})();
