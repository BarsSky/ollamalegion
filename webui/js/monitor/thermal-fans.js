// thermal-fans.js — R774 (2026-11-26): блок «Обдув» на странице Monitor.
//
// ЗАЧЕМ. Серверная часть готова (профиль, кривая, применение, fail-safe,
// автопетля включается LB_THERMAL_AUTO=on), но оператор не мог ни увидеть
// каналы, ни нажать «вернуть автоматику». Живая жалоба: «есть уведомления о
// перегреве, но непонятно, как их обрабатывать».
//
// ЧТО РИСУЕТ: каналы из GET /api/v1/thermal/status (имя, текущие обороты,
// причина «почему нельзя управлять»), поле duty + «Применить», «Вернуть
// автоматику», редактор профиля (точки кривой, minDuty/maxDuty/stepLimit/
// hysteresisC) через GET/PUT /api/v1/thermal/profile.
//
// ЧИСТЫЕ ФУНКЦИИ ОТДЕЛЕНО (buildProfile/validateProfile/statusRows) — их
// проверяет node-тест без DOM; DOM-часть только рисует и зовёт fetch.
(function () {
    'use strict';

    var HOST_ID = 'thermalFansHost';
    var API = '/api/v1/thermal';

    function esc(s) {
        return String(s === undefined || s === null ? '' : s)
            .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    // statusRows — строки таблицы каналов. Отдельная функция: тест проверяет
    // состав и подписи без DOM.
    function statusRows(status) {
        var chans = (status && status.channels) || [];
        return chans.map(function (ch) {
            var duty = (typeof ch.duty === 'number' && ch.duty >= 0) ? ch.duty + ' %' : '—';
            var kind = ch.kind === 'ipmi' ? 'BMC' : (ch.kind === 'hwmon' ? 'hwmon' : ch.kind || '');
            return {
                id: String(ch.id || ''),
                label: String(ch.label || ch.id || ''),
                kind: kind,
                duty: duty,
                temperature: (typeof ch.tempC === 'number' && ch.tempC > 0) ? ch.tempC + ' °C' : '—',
                canSet: !!ch.canSet,
                why: String(ch.why || ''),
            };
        });
    }

    // buildProfile — форма → тело профиля. Пустые поля не выдумываются: берём
    // значения из текущего профиля (b).
    function buildProfile(form, current) {
        var base = current || {};
        var points = (form && form.points) || base.points || [];
        var p = {
            name: String((form && form.name) !== undefined ? form.name : (base.name || 'default')),
            points: points.map(function (pt) {
                return { tempC: parseInt(pt.tempC, 10) || 0, duty: parseInt(pt.duty, 10) || 0 };
            }),
            minDuty: parseInt((form && form.minDuty), 10) || base.minDuty || 25,
            maxDuty: parseInt((form && form.maxDuty), 10) || base.maxDuty || 100,
            stepLimit: parseInt((form && form.stepLimit), 10) || 0,
            hysteresisC: parseInt((form && form.hysteresisC), 10) || 0,
        };
        return p;
    }

    // validateProfile — те же правила, что на сервере (fanctl.Validate): 0 %
    // останавливает вентилятор, поэтому minDuty=0 недопустим.
    function validateProfile(p) {
        if (!p || !Array.isArray(p.points) || p.points.length < 2) {
            return 'нужно минимум две точки кривой';
        }
        if (!(p.minDuty >= 1 && p.minDuty <= 100)) {
            return 'minDuty должен быть 1..100 (0 % останавливает вентилятор)';
        }
        if (!(p.maxDuty >= p.minDuty && p.maxDuty <= 100)) {
            return 'maxDuty должен быть не меньше minDuty и не больше 100';
        }
        for (var i = 0; i < p.points.length; i++) {
            var pt = p.points[i];
            if (!(pt.tempC >= 0 && pt.tempC <= 120)) { return 'температура точки должна быть 0..120 °C'; }
            if (!(pt.duty >= p.minDuty && pt.duty <= p.maxDuty)) { return 'duty точки вне minDuty..maxDuty'; }
            if (i > 0 && p.points[i - 1].tempC === pt.tempC) { return 'две точки с одной температурой'; }
        }
        return '';
    }

    // parsePoints — строка «40:30, 60:40, 85:100» → точки кривой.
    //
    // Формат текстовый, а не «плюс/минус строка»: оператору нужно перенести кривую
    // из заметки или прошлого профиля целиком. Разбор и ошибка — чистые функции,
    // поэтому проверяются node-тестом без DOM.
    function parsePoints(text) {
        var out = [];
        String(text || '').split(/[,;\n]+/).forEach(function (chunk) {
            var s = chunk.trim();
            if (!s) { return; }
            var m = s.match(/^(-?\d+)\s*(?:[:>\u2014-]=?)\s*(-?\d+)$/);
            if (!m) {
                out.push({ error: 'не разобрана точка «' + s + '» (нужно «температура:обороты»)' });
                return;
            }
            out.push({ tempC: parseInt(m[1], 10), duty: parseInt(m[2], 10) });
        });
        return out;
    }

    // drawCurve — SVG-превью кривой по тем же точкам, что уйдут на сервер.
    //
    // Зачем: «40→30, 75→70, 85→100» числами глазами не проверить, а форма кривой —
    // главное, что выбирает оператор. Возвращает строку: тест проверяет состав без
    // браузера.
    function drawCurve(points, minDuty, maxDuty) {
        var w = 320, h = 120, pad = 6;
        var lo = 20, hi = 100;
        (points || []).forEach(function (pt) {
            if (pt.tempC < lo) { lo = pt.tempC; }
            if (pt.tempC > hi) { hi = pt.tempC; }
        });
        if (hi - lo < 10) { hi = lo + 10; }
        var minY = (typeof minDuty === 'number' && minDuty > 0) ? minDuty : 0;
        var maxY = (typeof maxDuty === 'number' && maxDuty > 0) ? maxDuty : 100;
        var coords = (points || []).map(function (pt) {
            var x = pad + (pt.tempC - lo) * (w - 2 * pad) / (hi - lo);
            var y = h - pad - (pt.duty - minY) * (h - 2 * pad) / Math.max(1, maxY - minY);
            return Math.round(x) + ',' + Math.round(y);
        });
        var line = coords.join(' ');
        var first = coords.length ? coords[0].split(',') : null;
        return '<svg id="thermalCurveSvg" width="' + w + '" height="' + h + '" viewBox="0 0 ' + w + ' ' + h + '" ' +
            'style="background:var(--bg-secondary);border:1px solid var(--border-color);border-radius:4px;">' +
            '<polyline fill="none" stroke="var(--primary, #4a9eff)" stroke-width="2" points="' + line + '"></polyline>' +
            (first ? '<circle cx="' + first[0] + '" cy="' + first[1] + '" r="3" fill="var(--primary, #4a9eff)"></circle>' : '') +
            '</svg>';
    }

    // parseProfileForm — форма редактора → профиль (общая для сохранения и теста).
    function parseProfileForm(cur, readValue) {
        var read = readValue || function (id) {
            var el = document.getElementById(id);
            return el ? el.value : '';
        };
        var points = parsePoints(read('thermalFansPoints'));
        var bad = points.filter(function (p) { return p.error; });
        if (bad.length) { return { error: bad[0].error }; }
        var num = function (id, fallback) {
            var v = parseInt(read(id), 10);
            return isNaN(v) ? fallback : v;
        };
        var p = {
            name: (cur && cur.name) || 'default',
            points: points.slice().sort(function (a, b) { return a.tempC - b.tempC; }),
            minDuty: num('thermalFansMinDuty', (cur && cur.minDuty) || 25),
            maxDuty: num('thermalFansMaxDuty', (cur && cur.maxDuty) || 100),
            stepLimit: num('thermalFansStepLimit', (cur && cur.stepLimit) || 0),
            hysteresisC: num('thermalFansHysteresis', (cur && cur.hysteresisC) || 0),
        };
        var err = validateProfile(p);
        if (err) { return { error: err }; }
        return { profile: p };
    }

    function headers() {
        var h = { 'Content-Type': 'application/json' };
        try {
            var cfg = window.WEBUI_CONFIG || {};
            var tk = cfg.API_TOKEN || localStorage.getItem('apiToken') || '';
            if (tk) { h['X-API-Token'] = tk; }
        } catch (e) { /* приватный режим */ }
        return h;
    }

    function apiBase() {
        var cfg = window.WEBUI_CONFIG || {};
        return String(cfg.API_BASE_URL || cfg.API_BASE || (window.location && window.location.origin) || '').replace(/\/+$/, '');
    }

    function req(method, path, body) {
        var init = { method: method, headers: headers() };
        if (body !== undefined) { init.body = JSON.stringify(body); }
        return fetch(apiBase() + path, init).then(function (r) {
            return r.text().then(function (t) {
                var parsed = null;
                try { parsed = t ? JSON.parse(t) : null; } catch (e) { parsed = null; }
                if (!r.ok) {
                    var msg = (parsed && (parsed.error || parsed.message)) || ('HTTP ' + r.status);
                    throw new Error(msg);
                }
                return parsed;
            });
        });
    }

    var state = { status: null, profile: null, hint: '', busy: false };

    function host() { return document.getElementById(HOST_ID); }

    function render() {
        var box = host();
        if (!box) { return; }
        var rows = statusRows(state.status);
        var p = state.profile || {};
        var controllable = rows.filter(function (r) { return r.canSet; }).length;
        var table = rows.length ? rows.map(function (r) {
            return '<tr><td>' + esc(r.label) + '</td><td>' + esc(r.kind) + '</td><td>' + esc(r.temperature) +
                '</td><td>' + esc(r.duty) + '</td><td>' + (r.canSet ? 'да' : 'нет') +
                (r.why ? ' — ' + esc(r.why) : '') + '</td></tr>';
        }).join('') : '<tr><td colspan="5">каналы обдува не найдены (нет hwmon/pwm и нет ipmitool)</td></tr>';
        var pointsText = (p.points || []).map(function (pt) { return pt.tempC + '→' + pt.duty; }).join(', ');
        box.innerHTML = '' +
            '<div class="thermal-fans" style="font-size:var(--font-size-sm);">' +
            '<div style="margin-bottom:6px;color:var(--text-muted);">' +
            'управляемых каналов: ' + controllable + ' из ' + rows.length +
            (state.status && state.status.profileError ? ' · профиль: ' + esc(state.status.profileError) : '') + '</div>' +
            '<table class="data-table" id="thermalFansTable"><thead><tr>' +
            '<th>канал</th><th>источник</th><th>температура</th><th>обороты</th><th>управление</th>' +
            '</tr></thead><tbody>' + table + '</tbody></table>' +
            '<div style="margin-top:8px;display:flex;gap:8px;align-items:center;flex-wrap:wrap;">' +
            '<label>обороты, % <input type="number" id="thermalFansDuty" class="form-control" style="width:90px;" min="1" max="100" value="60"></label>' +
            '<button type="button" class="btn btn-primary" id="thermalFansApply"' + (state.busy ? ' disabled' : '') + '>Применить</button>' +
            '<button type="button" class="btn btn-secondary" id="thermalFansRestore"' + (state.busy ? ' disabled' : '') + '>Вернуть автоматику</button>' +
            '</div>' +
            '<div style="margin-top:10px;border-top:1px solid var(--border-color);padding-top:8px;">' +
            '<strong>Кривая обдува</strong> ' +
            '<span style="color:var(--text-muted);">(точки «температура:обороты»)</span>' +
            '<div style="display:flex;gap:8px;align-items:flex-start;flex-wrap:wrap;margin-top:6px;">' +
            '<div>' +
            '<input type="text" id="thermalFansPoints" class="form-control" style="width:280px;" value="' + esc(pointsText) + '" placeholder="40:30, 60:40, 75:70, 85:100">' +
            '<div style="display:flex;gap:6px;flex-wrap:wrap;margin-top:6px;">' +
            '<label style="font-size:var(--font-size-xs);">min <input type="number" id="thermalFansMinDuty" class="form-control" style="width:70px;" min="1" max="100" value="' + esc(p.minDuty || 25) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">max <input type="number" id="thermalFansMaxDuty" class="form-control" style="width:70px;" min="1" max="100" value="' + esc(p.maxDuty || 100) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">шаг% <input type="number" id="thermalFansStepLimit" class="form-control" style="width:70px;" min="0" max="100" value="' + esc(p.stepLimit || 0) + '"></label>' +
            '<label style="font-size:var(--font-size-xs);">гист.°C <input type="number" id="thermalFansHysteresis" class="form-control" style="width:70px;" min="0" max="30" value="' + esc(p.hysteresisC || 0) + '"></label>' +
            '</div>' +
            '<button type="button" class="btn btn-secondary" id="thermalFansSaveProfile"' + (state.busy ? ' disabled' : '') + ' style="margin-top:6px;">Сохранить профиль</button>' +
            '</div>' +
            '<div>' + drawCurve((p.points || []), p.minDuty, p.maxDuty) + '</div>' +
            '</div>' +
            '</div>' +
            (state.hint ? '<div style="margin-top:6px;color:var(--warning, #e0a030);">' + esc(state.hint) + '</div>' : '') +
            '</div>';
    }

    function load() {
        return Promise.all([
            req('GET', API + '/status').catch(function () { return null; }),
            req('GET', API + '/profile').catch(function () { return null; }),
        ]).then(function (res) {
            state.status = res[0];
            state.profile = (res[1] && res[1].profile) || null;
            render();
        });
    }

    function apply() {
        var input = document.getElementById('thermalFansDuty');
        var duty = parseInt(input && input.value, 10);
        state.busy = true;
        state.hint = '';
        return req('POST', API + '/apply', { duty: duty }).then(function (resp) {
            state.busy = false;
            state.hint = 'применено: ' + ((resp && resp.applied) || []).join(', ');
            return load();
        }).catch(function (err) {
            state.busy = false;
            state.hint = 'не применено: ' + ((err && err.message) || err);
            render();
        });
    }

    function restore() {
        state.busy = true;
        state.hint = '';
        return req('POST', API + '/restore').then(function (resp) {
            state.busy = false;
            state.hint = 'автоматика возвращена: ' + ((resp && resp.restored) || []).join(', ');
            return load();
        }).catch(function (err) {
            state.busy = false;
            state.hint = 'не удалось вернуть автоматику: ' + ((err && err.message) || err);
            render();
        });
    }

    // saveProfile — PUT /api/v1/thermal/profile с валидацией формы.
    function saveProfile() {
        var parsed = parseProfileForm(state.profile);
        if (parsed.error) {
            state.hint = 'профиль не сохранён: ' + parsed.error;
            render();
            return Promise.resolve(false);
        }
        state.busy = true;
        return req('PUT', API + '/profile', parsed.profile).then(function () {
            state.busy = false;
            state.hint = 'профиль сохранён: ' +
                parsed.profile.points.map(function (p) { return p.tempC + '→' + p.duty; }).join(', ');
            return load();
        }).catch(function (err) {
            state.busy = false;
            state.hint = 'профиль не сохранён: ' + ((err && err.message) || err);
            render();
            return false;
        });
    }

    function mount() {
        var box = host();
        if (!box || box.getAttribute('data-mounted') === '1') { return false; }
        box.setAttribute('data-mounted', '1');
        box.addEventListener('click', function (ev) {
            var t = ev.target;
            if (t && t.id === 'thermalFansApply') { apply(); }
            if (t && t.id === 'thermalFansRestore') { restore(); }
            if (t && t.id === 'thermalFansSaveProfile') { saveProfile(); }
        });
        load();
        return true;
    }

    window.MonitorThermalFans = {
        mount: mount, load: load, render: render,
        statusRows: statusRows, buildProfile: buildProfile, validateProfile: validateProfile,
        parsePoints: parsePoints, drawCurve: drawCurve, parseProfileForm: parseProfileForm,
        saveProfile: saveProfile,
        _state: state,
    };

    if (typeof document !== 'undefined' && document.addEventListener) {
        document.addEventListener('DOMContentLoaded', mount);
    }
})();
