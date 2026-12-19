/**
 * training-datasets.js — R820/R821/R822 (2026-11-30): панель ДАННЫХ страницы
 * «Обучение»: что лежит в папке датасетов, первые примеры, готовые образцы по
 * целям и поиск открытых датасетов в Hugging Face Hub.
 *
 * ПОЧЕМУ ОТДЕЛЬНЫЙ МОДУЛЬ. training-page.js отвечает за задания (форма, история,
 * ход прогона). Датасеты живут отдельной ручкой (/api/v1/train/datasets) и
 * отдельным сценарием: «посмотреть/поискать/скачать». Держать это в одном файле
 * значило бы смешать два состояния и растить файл-гигант.
 *
 * ГРАНИЦЫ. Модуль только читает и просит скачать. Никаких «ограничений по
 * железу» здесь нет и быть не должно: датасет одинаков на слабой и мощной машине.
 *
 * Все запросы идут через балансер (/api/v1/train/...): браузер токена тренера не
 * знает и не должен знать.
 */
(function () {
    'use strict';

    var PAGE = 'training-page';
    function tr(key, fallback) {
        try {
            if (window.I18N && window.I18N.t) {
                var v = window.I18N.t(key);
                if (v && v !== key) return v;
            }
        } catch (e) { /* без i18n — fallback */ }
        return fallback;
    }
    var state = {
        data: null,
        activeDataset: '',
        hfRepo: '',
        busy: false
    };

    function byId(id) { return document.getElementById(id); }
    function page() { return byId(PAGE); }
    function onPage() { return (window.location.hash || '').replace(/^#\/?/, '') === 'training'; }

    /**
     * trainURL — путь ручки обучения с выбранным тренажёром (R853).
     *
     * ЗАЧЕМ. У страницы появился селектор тренажёров, и модуль данных обязан
     * ходить на ТОТ ЖЕ воркер, что и форма запуска: иначе оператор видел бы
     * датасеты одного тренажёра, а задание уходило на другой — и «датасет не
     * найден» выглядело бы как ошибка пути. Функция делегирует выбор в
     * training-page.js (единственный владелец состояния); когда селектора нет
     * (старая сборка), путь остаётся прежним — env-адрес балансера.
     */
    function trainURL(path) {
        var api = window.TrainingPage;
        if (api && typeof api.trainURL === 'function') return api.trainURL(path);
        return path;
    }

    function headers() {
        if (window.Api && typeof window.Api.getAuthHeaders === 'function') {
            return window.Api.getAuthHeaders();
        }
        return {};
    }

    function escapeHTML(s) {
        return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    }

    function fetchJSON(url, opts) {
        var init = Object.assign({ credentials: 'same-origin', headers: headers() }, opts || {});
        return fetch(url, init).then(function (r) {
            return r.text().then(function (body) {
                var data = null;
                try { data = body ? JSON.parse(body) : null; } catch (e) { data = null; }
                if (!r.ok) {
                    var errObj = data && data.error;
                    var msg = (errObj && (errObj.message || errObj)) || ('HTTP ' + r.status);
                    var err = new Error(msg);
                    err.status = r.status;
                    throw err;
                }
                return data || {};
            });
        });
    }

    function humanBytes(n) {
        var b = Number(n) || 0;
        if (b >= 1024 * 1024 * 1024) return (b / (1024 * 1024 * 1024)).toFixed(1) + ' ' + tr('training.units.gib', 'ГиБ');
        if (b >= 1024 * 1024) return (b / (1024 * 1024)).toFixed(0) + ' ' + tr('training.units.mib', 'МБ');
        if (b >= 1024) return (b / 1024).toFixed(0) + ' ' + tr('training.units.kib', 'КБ');
        return b + ' ' + tr('training.units.bytes', 'Б');
    }

    function setMsg(text, kind) {
        var box = byId('trainingDatasetsMsg');
        if (!box) return;
        box.textContent = text || '';
        box.style.color = kind === 'error' ? '#ffa198' : (kind === 'warn' ? '#f0ad4e' : '');
    }

    // ------------------------------------------------------------ список
    function renderList(payload) {
        var body = byId('trainingDatasetsBody');
        var path = byId('trainingDatasetsPath');
        if (!body) return;
        state.data = payload || {};
        if (path) path.textContent = (payload && payload.dir) || '—';

        var items = (payload && payload.datasets) || [];
        if (!payload || payload.exists === false) {
            body.innerHTML = '<div class="form-hint">' + escapeHTML((payload && payload.note) || 'каталог датасетов недоступен') + '</div>';
            return;
        }
        if (!items.length) {
            body.innerHTML = '<div class="form-hint">Пока пусто: положите <code>.jsonl</code> в папку ' +
                'или нажмите «Установить примеры» — появятся образцы под пять разных целей.</div>';
            return;
        }
        var html = items.map(function (d) {
            var issues = (d.issues || []).length;
            var cls = 'training-dataset-row';
            if (d.name === state.activeDataset) cls += ' is-active';
            if (issues) cls += ' has-issue';
            return '<div class="' + cls + '" data-dataset="' + escapeHTML(d.name) + '">' +
                '<div class="training-dataset-name">' + escapeHTML(d.name) +
                '<small>' + escapeHTML(d.file || '') + '</small></div>' +
                '<div class="training-dataset-cell">' + (d.valid || 0) + ' прим.' +
                (d.badLines ? ' <span class="is-bad">(' + d.badLines + ' битых)</span>' : '') + '</div>' +
                '<div class="training-dataset-cell">' + escapeHTML(d.format || '—') + '</div>' +
                '<div class="training-dataset-cell">' + humanBytes(d.bytes) + '</div>' +
                '</div>';
        }).join('');
        body.innerHTML = html;
        Array.prototype.forEach.call(body.querySelectorAll('.training-dataset-row'), function (row) {
            row.addEventListener('click', function () {
                state.activeDataset = row.getAttribute('data-dataset') || '';
                renderList(state.data);
                renderPreview(state.activeDataset);
            });
        });
    }

    function renderPreview(name) {
        var box = byId('trainingDatasetPreview');
        if (!box) return;
        var item = null;
        ((state.data && state.data.datasets) || []).some(function (d) {
            if (d.name === name) { item = d; return true; }
            return false;
        });
        if (!item) { box.style.display = 'none'; box.innerHTML = ''; return; }
        var parts = ['<h4>' + escapeHTML(item.name) + ' — ' + (item.valid || 0) + ' примеров, формат ' +
            escapeHTML(item.format || 'неизвестен') + '</h4>'];
        (item.preview || []).forEach(function (p, i) {
            parts.push('<pre>' + escapeHTML('#' + (i + 1) + ' (строка ' + p.line + '):\n' + p.text) + '</pre>');
        });
        (item.issues || []).forEach(function (iss) {
            parts.push('<div class="training-issue">⚠ ' + escapeHTML(iss.message) + '</div>');
        });
        (item.badSample || []).forEach(function (s) {
            parts.push('<div class="training-issue">битая строка: ' + escapeHTML(s) + '</div>');
        });
        box.innerHTML = parts.join('');
        box.style.display = '';
    }

    function refresh() {
        if (!onPage()) return Promise.resolve();
        return fetchJSON(trainURL('/api/v1/train/datasets')).then(function (data) {
            renderList(data);
            setMsg('');
            return data;
        }).catch(function (err) {
            setMsg('Список датасетов не получен: ' + err.message, 'error');
            throw err;
        });
    }

    // ------------------------------------------------- примеры по целям
    function installExamples() {
        if (state.busy) return;
        state.busy = true;
        setMsg('Устанавливаю примеры…');
        fetchJSON(trainURL('/api/v1/train/datasets?install=1')).then(function (data) {
            var installed = (data && data.installed) || [];
            renderList(data);
            if (installed.length) {
                setMsg('Установлено: ' + installed.join(', ') + '. Откройте датасет в списке — увидите первые примеры.', 'ok');
            } else {
                setMsg('Примеры уже были в папке (существующие файлы не перезаписываются).');
            }
        }).catch(function (err) {
            setMsg('Не удалось установить примеры: ' + err.message, 'error');
        }).then(function () { state.busy = false; });
    }

    // ------------------------------------------- открытые датасеты (HF)
    function renderHfResults(payload) {
        var box = byId('trainingHfResults');
        if (!box) return;
        var items = (payload && payload.datasets) || [];
        if (!items.length) {
            box.innerHTML = '<div class="form-hint">Ничего не нашлось. Попробуйте другой запрос: язык, задача или домен.</div>';
            return;
        }
        box.innerHTML = items.map(function (d, i) {
            return '<div class="training-hf-row" data-repo="' + escapeHTML(d.repo) + '" data-idx="' + i + '">' +
                '<div><strong>' + escapeHTML(d.repo) + '</strong><br><small>' +
                'скачиваний: ' + (d.downloads || 0) + ' · лайков: ' + (d.likes || 0) +
                (d.updated ? ' · обновлён ' + escapeHTML(d.updated) : '') +
                (d.tasks && d.tasks.length ? ' · ' + escapeHTML(d.tasks.join(', ')) : '') +
                '</small></div>' +
                '<div><button type="button" class="btn btn-sm btn-secondary" data-act="files">' +
                '<i class="fas fa-folder-open"></i> Файлы</button></div>' +
                '</div>';
        }).join('');
        Array.prototype.forEach.call(box.querySelectorAll('[data-act="files"]'), function (btn) {
            btn.addEventListener('click', function (ev) {
                var row = ev.currentTarget.closest('.training-hf-row');
                if (row) loadHfFiles(row.getAttribute('data-repo'), row);
            });
        });
    }

    function searchHf() {
        var q = (byId('trainingHfQuery') || {}).value || '';
        var status = byId('trainingHfStatus');
        if (!q.trim()) { if (status) status.textContent = 'Укажите запрос: тема, язык или задача.'; return; }
        if (status) status.textContent = 'Ищу…';
        fetchJSON(trainURL('/api/v1/train/datasets/search?q=' + encodeURIComponent(q))).then(function (data) {
            if (status) status.textContent = 'Найдено: ' + ((data.datasets || []).length);
            renderHfResults(data);
        }).catch(function (err) {
            if (status) status.textContent = 'Поиск недоступен: ' + err.message;
        });
    }

    function loadHfFiles(repo, row) {
        var old = row.querySelector('.training-hf-files');
        if (old) { old.remove(); return; }
        var status = byId('trainingHfStatus');
        if (status) status.textContent = 'Смотрю файлы ' + repo + '…';
        fetchJSON(trainURL('/api/v1/train/datasets/files?repo=' + encodeURIComponent(repo))).then(function (data) {
            var files = (data && data.files) || [];
            var box = document.createElement('div');
            box.className = 'training-hf-files';
            if (!files.length) {
                box.innerHTML = '<div class="form-hint">Файлов не видно (или репозиторий закрыт).</div>';
            } else {
                box.innerHTML = files.map(function (f) {
                    var blocked = !f.loadable;
                    return '<div class="training-hf-file' + (blocked ? ' is-blocked' : '') + '">' +
                        '<code>' + escapeHTML(f.path) + '</code>' +
                        (blocked
                            ? '<small>' + escapeHTML(f.note || 'не поддерживается') + '</small>'
                            : '<button type="button" class="btn btn-sm btn-primary" data-act="pull">' +
                              '<i class="fas fa-download"></i> Скачать</button>') +
                        '</div>';
                }).join('');
                Array.prototype.forEach.call(box.querySelectorAll('[data-act="pull"]'), function (btn, i) {
                    var target = files.filter(function (f) { return f.loadable; })[i];
                    btn.addEventListener('click', function () {
                        pullFile(repo, target.path, btn);
                    });
                });
            }
            row.appendChild(box);
            if (status) status.textContent = 'Файлов: ' + files.length;
        }).catch(function (err) {
            if (status) status.textContent = 'Файлы не получены: ' + err.message;
        });
    }

    function pullFile(repo, file, btn) {
        if (state.busy) return;
        state.busy = true;
        var status = byId('trainingHfStatus');
        if (btn) { btn.disabled = true; btn.textContent = 'Скачиваю…'; }
        fetchJSON(trainURL('/api/v1/train/datasets/pull'), {
            method: 'POST',
            headers: Object.assign({ 'Content-Type': 'application/json' }, headers()),
            body: JSON.stringify({ repo: repo, file: file })
        }).then(function (data) {
            if (status) {
                status.textContent = 'Скачано: ' + (data.dataset || file) + ' (' + humanBytes(data.bytes) + ') — уже в списке датасетов.';
            }
            return refresh();
        }).catch(function (err) {
            if (status) status.textContent = 'Скачать не удалось: ' + err.message;
        }).then(function () {
            state.busy = false;
            if (btn) { btn.disabled = false; btn.textContent = 'Скачать'; }
        });
    }

    // ------------------------------------------------------------ init
    function toggleHf(force) {
        var panel = byId('trainingHfPanel');
        if (!panel) return;
        var show = typeof force === 'boolean' ? force : panel.style.display === 'none';
        panel.style.display = show ? '' : 'none';
        if (show) {
            var q = byId('trainingHfQuery');
            if (q && !q.value) q.focus();
        }
    }

    function init() {
        var install = byId('trainingInstallExamples');
        if (install) install.addEventListener('click', installExamples);
        var toggle = byId('trainingHfToggle');
        if (toggle) toggle.addEventListener('click', function () { toggleHf(); });
        var search = byId('trainingHfSearch');
        if (search) search.addEventListener('click', searchHf);
        var query = byId('trainingHfQuery');
        if (query) {
            query.addEventListener('keydown', function (ev) {
                if (ev.key === 'Enter') { ev.preventDefault(); searchHf(); }
            });
        }
        // Ссылка «Датасеты» в шапке страницы: не переход по якорю, а фокус на панель.
        var jump = byId('trainingJumpDatasets');
        if (jump) {
            jump.addEventListener('click', function (ev) {
                ev.preventDefault();
                var card = byId('datasets-help');
                if (card) card.scrollIntoView({ behavior: 'smooth', block: 'start' });
                refresh().catch(function () { });
            });
        }
    }

    window.TrainingDatasets = {
        refresh: refresh,
        render: function () { return refresh(); }
    };

    document.addEventListener('DOMContentLoaded', init);
    if (document.readyState !== 'loading') init();
})();
