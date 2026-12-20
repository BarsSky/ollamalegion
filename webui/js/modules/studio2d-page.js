/**
 * studio2d-page.js — R957 (2026-12-20): прототип страницы «2D-студия».
 *
 * ЧТО ДЕЛАЕТ. Открывает .obonb/.obone в локальном OpenBone-плеере, показывает
 * сводку документа (холст, fps, изображения, звуки, анимации, state machines,
 * события) и журнал событий анимации. Дополнительно собирает простой
 * .obonb/.obone из PNG-спрайт-листа по сетке (клиентский прототип,
 * @openbone/core 0.4.21 lite) с предпросмотром, скачиванием и необязательным
 * звуком события на кадре (time = frame / fps) и клиентским JSON-проектом
 * (лист, звук, параметры и форма генерации), а также
 * минимальная T2I-генерация через штатный /v1/images/generations. R1018:
 * серверные проекты и экспортные задания studio2dworker через same-origin
 * /api/v1/studio2d/ (если модуль подключён); imageworker не расширяется.
 *
 * ГДЕ ЖИВУТ ДАННЫЕ. Выбранные файлы читаются в браузере (FileReader) и
 * показываются через Blob URL; наружу ничего не отправляется. Демо — локальный
 * webui/js/examples/studio2d/demo.obonb.
 */
(function () {
    'use strict';

    var state = {
        doc: null,
        fileName: '',
        objectUrl: '',
        events: [],
        loaded: false,
        generated: null,
        genResults: [],
        genHistory: [],
        sheetSource: null,
        sheetFrames: null,
        audioSource: null,
        audioSource2: null,
        serverProjectId: null,
        genBackends: [],
        genBackendId: ''
    };
    var IMAGE_LIMITS = {
        minSide: 64, maxSide: 4096, step: 64,
        minSteps: 1, maxSteps: 100, minCfg: 0, maxCfg: 30, minN: 1, maxN: 8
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

    function setInputValue(id, value) {
        var el = byId(id);
        if (!el) return;
        el.value = value === undefined || value === null ? '' : String(value);
    }

    function apiBase() {
        var cfg = window.WEBUI_CONFIG || {};
        var base = cfg.API_BASE_URL || cfg.API_BASE ||
            (window.location && window.location.origin) || '';
        return String(base).replace(/\/+$/, '');
    }

    function authHeaders(extra) {
        var headers = (window.Api && typeof window.Api.getAuthHeaders === 'function')
            ? window.Api.getAuthHeaders()
            : { 'Content-Type': 'application/json' };
        if (extra) {
            Object.keys(extra).forEach(function (k) { headers[k] = extra[k]; });
        }
        if (!headers['X-API-Token']) {
            var token = (window.WEBUI_CONFIG && window.WEBUI_CONFIG.API_TOKEN) || '';
            if (!token) {
                try { token = localStorage.getItem('apiToken') || ''; } catch (e) { token = ''; }
            }
            if (token) headers['X-API-Token'] = token;
        }
        return headers;
    }

    // R1046: страница и пункт меню существуют только при живом studio2dworker.
    // Health-проба идёт через same-origin nginx-прокси; 424/502/504 и сетевые
    // ошибки считаются отсутствием модуля. Начальное состояние — скрыто.
    function studioNav() {
        return (typeof document !== 'undefined' && document.querySelector)
            ? document.querySelector('.nav-item[data-page="studio2d"]')
            : null;
    }

    function setStudioVisible(visible) {
        var n = studioNav();
        if (n) n.style.display = visible ? '' : 'none';
        var p = byId('studio2d-page');
        if (p) p.style.display = visible ? '' : 'none';
        if (window.NavGroups && typeof window.NavGroups.sync === 'function') {
            window.NavGroups.sync();
        }
    }

    function studioPageActive() {
        var p = byId('studio2d-page');
        if (p && p.classList && p.classList.contains('active')) return true;
        return !!(window.location && window.location.hash === '#studio2d');
    }

    function leaveStudioPage() {
        if (!studioPageActive()) return;
        if (window.App && window.App.ui && typeof window.App.ui.switchPage === 'function') {
            window.App.ui.switchPage('dashboard');
        } else if (window.location) {
            window.location.hash = '#dashboard';
        }
    }

    function gate() {
        return fetch(apiBase() + '/api/v1/studio2d/health', {
            credentials: 'same-origin',
            headers: authHeaders(),
            cache: 'no-store'
        }).then(function (resp) {
            var up = !!resp && resp.ok;
            setStudioVisible(up);
            if (!up) leaveStudioPage();
            return up;
        }).catch(function () {
            setStudioVisible(false);
            leaveStudioPage();
            return false;
        });
    }

    function clampInt(value, min, max, fallback) {
        var n = parseInt(value, 10);
        if (isNaN(n)) return fallback;
        if (n < min) return min;
        if (n > max) return max;
        return n;
    }

    function snapImageSide(value, limits) {
        var lim = limits || IMAGE_LIMITS;
        var n = parseInt(value, 10);
        if (isNaN(n)) n = 512;
        n = Math.round(n / lim.step) * lim.step;
        if (n < lim.minSide) n = lim.minSide;
        if (n > lim.maxSide) n = lim.maxSide;
        return n;
    }

    // Чистый слой: форма генерации T2I → тело /v1/images/generations.
    function buildImageRequest(raw) {
        raw = raw || {};
        var prompt = String(raw.prompt === undefined || raw.prompt === null ? '' : raw.prompt).trim();
        if (!prompt) return { error: 'prompt' };
        var lim = IMAGE_LIMITS;
        var width = snapImageSide(raw.width, lim);
        var height = snapImageSide(raw.height, lim);
        var steps = clampInt(raw.steps, lim.minSteps, lim.maxSteps, 20);
        var cfg = Number(raw.cfg);
        if (!Number.isFinite(cfg)) cfg = 7;
        cfg = Math.min(lim.maxCfg, Math.max(lim.minCfg, cfg));
        var seedRaw = String(raw.seed === undefined || raw.seed === null ? '' : raw.seed).trim();
        var seed = seedRaw === '' ? -1 : parseInt(seedRaw, 10);
        if (!Number.isInteger(seed)) seed = -1;
        var n = clampInt(raw.n, lim.minN, lim.maxN, 1);
        var body = {
            prompt: prompt, size: width + 'x' + height, n: n,
            steps: steps, cfg_scale: cfg, seed: seed
        };
        var negative = String(raw.negative === undefined || raw.negative === null ? '' : raw.negative).trim();
        if (negative) body.negative_prompt = negative;
        var model = String(raw.model === undefined || raw.model === null ? '' : raw.model).trim();
        if (model) body.model = model;
        return { body: body, prompt: prompt, width: width, height: height, steps: steps, cfg: cfg, seed: seed, n: n, model: model };
    }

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

    function setDownloadEnabled(enabled) {
        var bin = byId('studio2dDownloadBinBtn');
        var json = byId('studio2dDownloadJsonBtn');
        if (bin) bin.disabled = !enabled;
        if (json) json.disabled = !enabled;
    }

    function safeBaseName(name) {
        var text = String(name === undefined || name === null ? '' : name).trim();
        if (!text) text = 'sprite';
        text = text.replace(/[\\/:*?"<>|]+/g, '_').replace(/\s+/g, ' ').trim();
        return text || 'sprite';
    }

    var ANIMATION_MODES = { loop: true, once: true, pingPong: true, holdLast: true };

    function normalizeSheetParams(raw) {
        raw = raw || {};
        var cols = Number(raw.cols);
        var rows = Number(raw.rows);
        var fps = Number(raw.fps);
        if (!Number.isInteger(cols) || cols < 1 || cols > 64) return { error: 'cols' };
        if (!Number.isInteger(rows) || rows < 1 || rows > 64) return { error: 'rows' };
        if (cols * rows > 256) return { error: 'frames' };
        if (!Number.isFinite(fps) || fps < 1 || fps > 60) return { error: 'fps' };
        var mode = (raw.mode === undefined || raw.mode === null || raw.mode === '')
            ? 'loop' : String(raw.mode);
        if (!ANIMATION_MODES[mode]) return { error: 'mode' };
        return {
            cols: cols, rows: rows, fps: fps, name: safeBaseName(raw.name || 'sprite'),
            animation: safeBaseName(raw.animation || 'play'), mode: mode
        };
    }

    // Чистый слой: собрать OpenBone-документ из PNG-листа и сетки.
    // audio (необязательно): {dataUrl, duration, name, frame, volume, frames}.
    // framesOverride — кадры из JSON-листа (TexturePacker/Aseprite); если задан,
    // сетка cols/rows не используется.
    function buildSheetDocument(core, image, dataUrl, params, audio, framesOverride, audio2) {
        if (!core || typeof core.createDocument !== 'function' || typeof core.serializeBinary !== 'function' ||
            typeof core.newId !== 'function' || typeof core.gridSheetFrames !== 'function') {
            throw new Error('OpenBone core is not loaded');
        }
        if (!image || !(image.width > 0) || !(image.height > 0)) throw new Error('image has no size');
        var frames;
        if (Array.isArray(framesOverride) && framesOverride.length) {
            frames = framesOverride.map(function (frame) {
                if (!frame || !frame.rect) throw new Error('invalid sheet frame');
                var rect = {
                    x: Number(frame.rect.x), y: Number(frame.rect.y),
                    width: Number(frame.rect.width), height: Number(frame.rect.height)
                };
                if (!(rect.width > 0) || !(rect.height > 0) ||
                    rect.x < 0 || rect.y < 0 ||
                    rect.x + rect.width > image.width || rect.y + rect.height > image.height) {
                    throw new Error('sheet frame is outside the image');
                }
                var out = { name: String(frame.name || ''), rect: rect };
                if (frame.trim) out.trim = frame.trim;
                return out;
            });
        } else {
            if (image.width % params.cols !== 0 || image.height % params.rows !== 0) {
                throw new Error('sprite sheet size is not divisible by the grid');
            }
            frames = core.gridSheetFrames({
                imageWidth: image.width, imageHeight: image.height,
                cols: params.cols, rows: params.rows
            });
        }
        if (!frames.length) throw new Error('no frames');
        var frameW = frames[0].rect.width;
        var frameH = frames[0].rect.height;
        var imageId = core.newId('img');
        var slotId = core.newId('slot');
        var attachmentName = 'sheet_seq';
        var doc = core.createDocument(params.name, {
            width: frameW, height: frameH, originX: frameW / 2, originY: frameH / 2,
            fps: params.fps,
            images: [{
                id: imageId, name: safeBaseName(params.name || 'sheet'), src: dataUrl,
                width: image.width, height: image.height
            }]
        });
        var rootId = doc.skeleton.bones[0].id;
        doc.skeleton.slots = [{
            id: slotId, name: 'body', bone: rootId, color: '#ffffff',
            attachment: attachmentName, blend: 'normal'
        }];
        doc.skeleton.skins[0].attachments[slotId] = {};
        doc.skeleton.skins[0].attachments[slotId][attachmentName] = {
            type: 'sequence', name: attachmentName,
            frames: frames.map(function (frame) {
                var item = { image: imageId, rect: frame.rect };
                if (frame.trim) item.trim = frame.trim;
                return item;
            }),
            x: 0, y: 0, rotation: 0, scaleX: 1, scaleY: 1,
            width: frameW, height: frameH, color: '#ffffff',
            fps: params.fps, mode: params.mode || 'loop', offset: 0
        };
        doc.animations = [{
            id: core.newId('anim'), name: params.animation || 'play', duration: frames.length / params.fps,
            timelines: [], events: []
        }];
        var audioSpecs = [];
        if (audio && audio.dataUrl) audioSpecs.push(audio);
        if (audio2 && audio2.dataUrl) audioSpecs.push(audio2);
        if (audioSpecs.length) {
            doc.audio = {
                master: 1, muted: false, assets: [], sounds: [],
                buses: [
                    { id: 'bus_sfx', name: 'sfx', volume: 1, muted: false },
                    { id: 'bus_music', name: 'music', volume: 1, muted: false },
                    { id: 'bus_ui', name: 'ui', volume: 1, muted: false }
                ]
            };
            audioSpecs.forEach(function (spec) {
                var eventName = String(spec.name || '').trim();
                if (!eventName) throw new Error('event name is required');
                var duration = Number(spec.duration);
                if (!Number.isFinite(duration) || duration <= 0) throw new Error('audio duration is unknown');
                var volume = Number(spec.volume);
                if (!Number.isFinite(volume)) volume = 0.8;
                volume = Math.min(1, Math.max(0, volume));
                var rawFrames = (Array.isArray(spec.frames) && spec.frames.length)
                    ? spec.frames : [spec.frame];
                var eventFrames = [];
                rawFrames.forEach(function (raw) {
                    var f = Number(raw);
                    if (!Number.isInteger(f) || f < 0 || f >= frames.length) {
                        throw new Error('event frame is outside the clip');
                    }
                    if (eventFrames.indexOf(f) === -1) eventFrames.push(f);
                });
                if (!eventFrames.length) throw new Error('event frame is outside the clip');
                eventFrames.sort(function (a, b) { return a - b; });
                var assetId = core.newId('aud');
                var soundId = core.newId('snd');
                doc.audio.assets.push({ id: assetId, name: eventName, src: spec.dataUrl, duration: duration });
                doc.audio.sounds.push({
                    id: soundId, name: eventName, asset: assetId, bus: 'bus_sfx',
                    volume: 1, rate: 1, loop: false, fadeIn: 0, fadeOut: 0
                });
                eventFrames.forEach(function (f) {
                    var eventId = core.newId('evt');
                    doc.events.push({
                        id: eventId, name: eventName, int: 0, float: 0,
                        string: 'frame:' + f, audio: soundId, volume: volume
                    });
                    doc.animations[0].events.push({ time: f / params.fps, event: eventId });
                });
            });
        }
        return {
            doc: doc, bytes: core.serializeBinary(doc), json: core.serialize(doc),
            frames: frames.length
        };
    }

    function readImageFile(file, callback) {
        var reader = new FileReader();
        reader.onload = function () {
            var dataUrl = String(reader.result || '');
            var img = new Image();
            img.onload = function () {
                callback(null, {
                    dataUrl: dataUrl,
                    width: img.naturalWidth || img.width,
                    height: img.naturalHeight || img.height
                });
            };
            img.onerror = function () { callback(new Error('image decode failed')); };
            img.src = dataUrl;
        };
        reader.onerror = function () {
            callback(new Error(reader.error && reader.error.message ? reader.error.message : 'read failed'));
        };
        reader.readAsDataURL(file);
    }

    function normalizeAudioEvent(raw, maxFrames) {
        raw = raw || {};
        var name = String(raw.name === undefined || raw.name === null ? '' : raw.name).trim();
        if (!name) return { error: 'event_name' };
        var frame = parseInt(raw.frame, 10);
        if (!Number.isInteger(frame) || frame < 0 || frame >= maxFrames) return { error: 'event_frame' };
        var volumeRaw = String(raw.volume === undefined || raw.volume === null ? '' : raw.volume).trim();
        var volume = volumeRaw === '' ? 0.8 : Number(volumeRaw);
        if (!Number.isFinite(volume)) volume = 0.8;
        volume = Math.min(1, Math.max(0, volume));
        return { name: name, frame: frame, volume: volume };
    }

    function normalizeExtraEventFrames(raw, maxFrames) {
        var text = String(raw === undefined || raw === null ? '' : raw).trim();
        if (!text) return { frames: [] };
        var parts = text.split(/[\s,;]+/).filter(Boolean);
        var frames = [];
        for (var i = 0; i < parts.length; i++) {
            var n = parseInt(parts[i], 10);
            if (!Number.isInteger(n) || n < 0 || n >= maxFrames) return { error: 'event_frame' };
            if (frames.indexOf(n) === -1) frames.push(n);
        }
        return { frames: frames };
    }

    function readSheetJsonFile(file, callback) {
        var reader = new FileReader();
        reader.onload = function () {
            try {
                if (!window.OpenBoneCore || typeof window.OpenBoneCore.parseSheetJson !== 'function') {
                    throw new Error('OpenBone core JSON parser is not loaded');
                }
                var parsed = window.OpenBoneCore.parseSheetJson(String(reader.result || ''));
                if (!parsed || !Array.isArray(parsed.frames) || !parsed.frames.length) {
                    throw new Error('no frames');
                }
                callback(null, parsed);
            } catch (e) {
                callback(e);
            }
        };
        reader.onerror = function () {
            callback(new Error(reader.error && reader.error.message ? reader.error.message : 'read failed'));
        };
        reader.readAsText(file);
    }

    function readAudioFile(file, callback) {
        var reader = new FileReader();
        reader.onload = function () {
            var dataUrl = String(reader.result || '');
            var audio = new Audio();
            audio.preload = 'metadata';
            audio.onloadedmetadata = function () {
                callback(null, { dataUrl: dataUrl, duration: Number(audio.duration) || 0 });
            };
            audio.onerror = function () { callback(new Error('audio decode failed')); };
            audio.src = dataUrl;
        };
        reader.onerror = function () {
            callback(new Error(reader.error && reader.error.message ? reader.error.message : 'read failed'));
        };
        reader.readAsDataURL(file);
    }

    function setSheetFileName(file) {
        var node = byId('studio2dSheetFileName');
        if (!node) return;
        node.textContent = file && file.name
            ? file.name
            : tr('studio2d.sheet.file_none', 'Файл не выбран');
    }

    function setSheetParamsError(code) {
        var labels = {
            cols: tr('studio2d.sheet.cols', 'Колонки'),
            rows: tr('studio2d.sheet.rows', 'Строки'),
            frames: tr('studio2d.sheet.frames', 'Кадров'),
            fps: tr('studio2d.sheet.fps', 'FPS'),
            mode: tr('studio2d.sheet.mode', 'Режим')
        };
        setMessage('studio2d.sheet.error.' + code, 'Некорректное значение: {field}.',
            { field: labels[code] || code }, true);
    }

    function readSheetForm() {
        return {
            cols: byId('studio2dSheetCols') ? byId('studio2dSheetCols').value : '',
            rows: byId('studio2dSheetRows') ? byId('studio2dSheetRows').value : '',
            fps: byId('studio2dSheetFps') ? byId('studio2dSheetFps').value : '',
            name: byId('studio2dSheetName') ? byId('studio2dSheetName').value : '',
            animation: byId('studio2dSheetAnimName') ? byId('studio2dSheetAnimName').value : '',
            mode: byId('studio2dSheetMode') ? byId('studio2dSheetMode').value : 'loop'
        };
    }

    function readAudioEventForm(second) {
        var suffix = second ? '2' : '';
        return {
            name: byId('studio2dSheetEventName' + suffix) ? byId('studio2dSheetEventName' + suffix).value : '',
            frame: byId('studio2dSheetEventFrame' + suffix) ? byId('studio2dSheetEventFrame' + suffix).value : '',
            extraFrames: byId('studio2dSheetEventFrames' + suffix) ? byId('studio2dSheetEventFrames' + suffix).value : '',
            volume: byId('studio2dSheetEventVolume' + suffix) ? byId('studio2dSheetEventVolume' + suffix).value : ''
        };
    }

    function buildSheet() {
        var input = byId('studio2dSheetFileInput');
        var file = input && input.files && input.files[0];
        if (!file) {
            setMessage('studio2d.sheet.error.file', 'Выберите PNG-спрайт-лист.', null, true);
            return;
        }
        var params = normalizeSheetParams(readSheetForm());
        if (params.error) {
            setSheetParamsError(params.error);
            return;
        }
        if (!window.OpenBoneCore || typeof window.OpenBoneCore.createDocument !== 'function') {
            setMessage('studio2d.sheet.error.core', 'OpenBone core не загрузился.', null, true);
            return;
        }
        var audioInput = byId('studio2dSheetAudioInput');
        var audioFile = audioInput && audioInput.files && audioInput.files[0];
        var audioInput2 = byId('studio2dSheetAudioInput2');
        var audioFile2 = audioInput2 && audioInput2.files && audioInput2.files[0];
        var jsonInput = byId('studio2dSheetJsonInput');
        var jsonFile = jsonInput && jsonInput.files && jsonInput.files[0];
        if (jsonFile && !Array.isArray(state.sheetFrames)) {
            setMessage('studio2d.sheet.error.json', 'Не удалось разобрать JSON-лист: {error}',
                { error: 'JSON sheet is not parsed' }, true);
            return;
        }
        var framesOverride = Array.isArray(state.sheetFrames) ? state.sheetFrames : null;
        var frameCount = framesOverride ? framesOverride.length : params.cols * params.rows;
        var eventSpec = null;
        var eventFrames = null;
        var eventSpec2 = null;
        var eventFrames2 = null;
        if (audioFile) {
            var maxFrame = frameCount - 1;
            var eventForm = readAudioEventForm();
            eventSpec = normalizeAudioEvent(eventForm, frameCount);
            if (eventSpec.error === 'event_name') {
                setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
                return;
            }
            if (eventSpec.error === 'event_frame') {
                setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                    { max: maxFrame }, true);
                return;
            }
            var extra = normalizeExtraEventFrames(eventForm.extraFrames, frameCount);
            if (extra.error) {
                setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                    { max: maxFrame }, true);
                return;
            }
            eventFrames = [eventSpec.frame].concat(extra.frames);
        }
        if (audioFile2) {
            var maxFrame2 = frameCount - 1;
            var eventForm2 = readAudioEventForm(true);
            eventSpec2 = normalizeAudioEvent(eventForm2, frameCount);
            if (eventSpec2.error === 'event_name') {
                setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
                return;
            }
            if (eventSpec2.error === 'event_frame') {
                setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                    { max: maxFrame2 }, true);
                return;
            }
            var extra2 = normalizeExtraEventFrames(eventForm2.extraFrames, frameCount);
            if (extra2.error) {
                setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                    { max: maxFrame2 }, true);
                return;
            }
            eventFrames2 = [eventSpec2.frame].concat(extra2.frames);
        }
        setMessage('studio2d.sheet.building', 'Сборка {name}…', { name: params.name }, false);
        readImageFile(file, function (err, image) {
            if (err) {
                setMessage('studio2d.sheet.error.image', 'Не удалось прочитать изображение: {error}',
                    { error: err.message || String(err) }, true);
                return;
            }
            state.sheetSource = {
                fileName: file.name || '', dataUrl: image.dataUrl,
                width: image.width, height: image.height
            };
            var finish = function (audioInfo, audioInfo2) {
                var audio = null;
                if (audioFile && eventSpec) {
                    audio = {
                        dataUrl: audioInfo.dataUrl, duration: audioInfo.duration,
                        name: eventSpec.name, frame: eventSpec.frame, volume: eventSpec.volume,
                        frames: eventFrames || [eventSpec.frame]
                    };
                }
                var audio2 = null;
                if (audioFile2 && eventSpec2) {
                    audio2 = {
                        dataUrl: audioInfo2.dataUrl, duration: audioInfo2.duration,
                        name: eventSpec2.name, frame: eventSpec2.frame, volume: eventSpec2.volume,
                        frames: eventFrames2 || [eventSpec2.frame]
                    };
                }
                var built;
                try {
                    built = buildSheetDocument(window.OpenBoneCore, image, image.dataUrl, params, audio, framesOverride, audio2);
                } catch (e) {
                    setMessage('studio2d.sheet.error.build', 'Не удалось собрать .obonb: {error}',
                        { error: e && e.message ? e.message : String(e) }, true);
                    return;
                }
                var generated = { bytes: built.bytes, json: built.json, name: params.name, frames: built.frames };
                if (openBytes(built.bytes, params.name + '.obonb', generated)) {
                    setMessage('studio2d.sheet.built', 'Собрано: кадров {frames}. Можно скачать .obonb/.obone.',
                        { frames: built.frames }, false);
                }
            };
            if (!audioFile && !audioFile2) {
                state.audioSource = null;
                state.audioSource2 = null;
                finish(null, null);
                return;
            }
            state.audioSource = null;
            state.audioSource2 = null;
            var audioInfo = null;
            var audioInfo2 = null;
            var audioNeeded = (audioFile ? 1 : 0) + (audioFile2 ? 1 : 0);
            var audioDone = 0;
            var audioFailed = false;
            var afterAudioRead = function () {
                audioDone++;
                if (!audioFailed && audioDone === audioNeeded) finish(audioInfo, audioInfo2);
            };
            if (audioFile) {
                readAudioFile(audioFile, function (audioErr, info) {
                    if (audioErr) {
                        audioFailed = true;
                        setMessage('studio2d.sheet.error.audio', 'Не удалось прочитать звук: {error}',
                            { error: audioErr.message || String(audioErr) }, true);
                        return;
                    }
                    state.audioSource = {
                        fileName: audioFile.name || '', dataUrl: info.dataUrl,
                        duration: info.duration
                    };
                    audioInfo = info;
                    afterAudioRead();
                });
            }
            if (audioFile2) {
                readAudioFile(audioFile2, function (audioErr, info) {
                    if (audioErr) {
                        audioFailed = true;
                        setMessage('studio2d.sheet.error.audio', 'Не удалось прочитать звук: {error}',
                            { error: audioErr.message || String(audioErr) }, true);
                        return;
                    }
                    state.audioSource2 = {
                        fileName: audioFile2.name || '', dataUrl: info.dataUrl,
                        duration: info.duration
                    };
                    audioInfo2 = info;
                    afterAudioRead();
                });
            }
        });
    }

    function downloadBlob(blob, filename) {
        var url = URL.createObjectURL(blob);
        var anchor = document.createElement('a');
        anchor.href = url;
        anchor.download = filename;
        if (document.body && document.body.appendChild) document.body.appendChild(anchor);
        anchor.click();
        if (document.body && document.body.removeChild) document.body.removeChild(anchor);
        window.setTimeout(function () {
            try { URL.revokeObjectURL(url); } catch (e) { /* download URL не критичен */ }
        }, 1000);
    }

    function downloadGenerated(kind) {
        var generated = state.generated;
        if (!generated) return;
        var isJson = kind === 'obone';
        var blob = isJson
            ? new Blob([generated.json], { type: 'application/json' })
            : new Blob([generated.bytes], { type: 'application/octet-stream' });
        downloadBlob(blob, generated.name + (isJson ? '.obone' : '.obonb'));
    }

    function parseProject(text) {
        var data;
        try { data = JSON.parse(String(text || '')); } catch (e) { return { error: 'json' }; }
        if (!data || typeof data !== 'object' || data.format !== 'studio2d-project' || Number(data.version) !== 1) {
            return { error: 'format' };
        }
        if (!data.sheet || typeof data.sheet.dataUrl !== 'string' || !data.sheet.dataUrl) {
            return { error: 'format' };
        }
        if (!(Number(data.sheet.width) > 0) || !(Number(data.sheet.height) > 0)) {
            return { error: 'format' };
        }
        if (data.audio && (typeof data.audio.dataUrl !== 'string' || !data.audio.dataUrl)) {
            return { error: 'format' };
        }
        if (data.audio2 && (typeof data.audio2.dataUrl !== 'string' || !data.audio2.dataUrl)) {
            return { error: 'format' };
        }
        return { project: data };
    }

    function buildProjectSnapshot() {
        if (!state.sheetSource) return { error: 'no_sheet' };
        var params = normalizeSheetParams(readSheetForm());
        if (params.error) return { error: params.error };
        var snapshot = {
            format: 'studio2d-project', version: 1, savedAt: new Date().toISOString(),
            sheet: {
                fileName: state.sheetSource.fileName || '',
                dataUrl: state.sheetSource.dataUrl,
                width: state.sheetSource.width, height: state.sheetSource.height,
                cols: params.cols, rows: params.rows, fps: params.fps, name: params.name,
                animation: params.animation, mode: params.mode,
                frames: Array.isArray(state.sheetFrames) ? state.sheetFrames : null
            },
            audio: null,
            audio2: null,
            generation: readGenerationForm()
        };
        var maxFrames = (Array.isArray(state.sheetFrames) && state.sheetFrames.length)
            ? state.sheetFrames.length : params.cols * params.rows;
        if (state.audioSource) {
            var eventForm = readAudioEventForm();
            var eventSpec = normalizeAudioEvent(eventForm, maxFrames);
            if (eventSpec.error) return { error: eventSpec.error };
            var extra = normalizeExtraEventFrames(eventForm.extraFrames, maxFrames);
            if (extra.error) return { error: extra.error };
            snapshot.audio = {
                fileName: state.audioSource.fileName || '',
                dataUrl: state.audioSource.dataUrl,
                duration: state.audioSource.duration,
                eventName: eventSpec.name, frame: eventSpec.frame, volume: eventSpec.volume,
                frames: [eventSpec.frame].concat(extra.frames)
            };
        }
        if (state.audioSource2) {
            var eventForm2 = readAudioEventForm(true);
            var eventSpec2 = normalizeAudioEvent(eventForm2, maxFrames);
            if (eventSpec2.error) return { error: eventSpec2.error };
            var extra2 = normalizeExtraEventFrames(eventForm2.extraFrames, maxFrames);
            if (extra2.error) return { error: extra2.error };
            snapshot.audio2 = {
                fileName: state.audioSource2.fileName || '',
                dataUrl: state.audioSource2.dataUrl,
                duration: state.audioSource2.duration,
                eventName: eventSpec2.name, frame: eventSpec2.frame, volume: eventSpec2.volume,
                frames: [eventSpec2.frame].concat(extra2.frames)
            };
        }
        return { project: snapshot };
    }

    function saveProject() {
        var snapshot = buildProjectSnapshot();
        if (snapshot.error === 'no_sheet') {
            setMessage('studio2d.project.error.no_sheet',
                'Сначала соберите .obonb из PNG-листа — проекту нужен лист.', null, true);
            return;
        }
        if (snapshot.error === 'event_name') {
            setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
            return;
        }
        if (snapshot.error === 'event_frame') {
            var maxFrame = Number(byId('studio2dSheetCols') && byId('studio2dSheetCols').value || 0) *
                Number(byId('studio2dSheetRows') && byId('studio2dSheetRows').value || 0) - 1;
            setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                { max: maxFrame }, true);
            return;
        }
        if (snapshot.error) {
            setSheetParamsError(snapshot.error);
            return;
        }
        var project = snapshot.project;
        var fileName = safeBaseName(project.sheet.name) + '.studio2d.json';
        downloadBlob(new Blob([JSON.stringify(project, null, 2)], { type: 'application/json' }), fileName);
        setMessage('studio2d.project.saved', 'Проект сохранён: {name}', { name: fileName }, false);
    }

    function serverApiUrl(path) {
        return apiBase() + '/api/v1/studio2d' + path;
    }

    function serverErrorText(err) {
        return err && err.message ? err.message : String(err || '');
    }

    function reportProjectSnapshotError(snapshot) {
        if (snapshot.error === 'no_sheet') {
            setMessage('studio2d.project.error.no_sheet',
                'Сначала соберите .obonb из PNG-листа — проекту нужен лист.', null, true);
            return;
        }
        if (snapshot.error === 'event_name') {
            setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
            return;
        }
        if (snapshot.error === 'event_frame') {
            var maxFrame = Number(byId('studio2dSheetCols') && byId('studio2dSheetCols').value || 0) *
                Number(byId('studio2dSheetRows') && byId('studio2dSheetRows').value || 0) - 1;
            setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                { max: maxFrame }, true);
            return;
        }
        if (snapshot.error) setSheetParamsError(snapshot.error);
    }

    function serverFetch(path, options) {
        options = options || {};
        var headers = authHeaders(options.headers || {});
        if (options.body && !headers['Content-Type']) headers['Content-Type'] = 'application/json';
        return fetch(serverApiUrl(path), {
            method: options.method || 'GET',
            credentials: 'same-origin',
            headers: headers,
            body: options.body
        }).then(function (resp) {
            if (resp.status === 424 || resp.status === 502 || resp.status === 504) {
                var unavailable = new Error(tr('studio2d.server.unavailable',
                    'Сервер 2D-студии недоступен (модуль studio2dworker не запущен).'));
                unavailable.serverUnavailable = true;
                throw unavailable;
            }
            if (!resp.ok) {
                return resp.text().then(function (text) {
                    var msg = 'HTTP ' + resp.status;
                    try {
                        var parsed = JSON.parse(text);
                        if (parsed && parsed.error && parsed.error.message) msg = parsed.error.message;
                    } catch (e) { /* тело не JSON */ }
                    throw new Error(msg);
                });
            }
            if (resp.status === 204) return null;
            return resp.json();
        });
    }

    function saveProjectToServer(silent) {
        var snapshot = buildProjectSnapshot();
        if (snapshot.error) {
            if (!silent) reportProjectSnapshotError(snapshot);
            return Promise.resolve(null);
        }
        var id = state.serverProjectId;
        var method = id ? 'PUT' : 'POST';
        var path = id ? '/projects/' + encodeURIComponent(id) : '/projects';
        return serverFetch(path, {
            method: method, body: JSON.stringify(snapshot.project)
        }).then(function (data) {
            var meta = data && data.project ? data.project : null;
            if (!meta || !meta.id) throw new Error('server returned no project id');
            state.serverProjectId = meta.id;
            if (!silent) {
                setMessage('studio2d.server.saved', 'Проект сохранён на сервере: {id}',
                    { id: meta.id }, false);
            }
            return meta;
        }).catch(function (err) {
            if (!silent) {
                setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                    { error: serverErrorText(err) }, true);
            }
            return null;
        });
    }

    function refreshServerProjects() {
        var select = byId('studio2dServerProject');
        return serverFetch('/projects').then(function (data) {
            var list = data && Array.isArray(data.projects) ? data.projects : [];
            if (select) {
                while (select.firstChild) select.removeChild(select.firstChild);
                var placeholder = document.createElement('option');
                placeholder.value = '';
                placeholder.textContent = tr('studio2d.server.select', '— выберите —');
                select.appendChild(placeholder);
                list.forEach(function (item) {
                    var option = document.createElement('option');
                    option.value = item.id;
                    option.textContent = (item.name || 'untitled') + ' · ' + item.id;
                    if (item.id === state.serverProjectId) option.selected = true;
                    select.appendChild(option);
                });
            }
            setMessage('studio2d.server.list_loaded', 'Серверных проектов: {count}',
                { count: list.length }, false);
            return list;
        }).catch(function (err) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: serverErrorText(err) }, true);
            return null;
        });
    }

    function renderServerJobs(jobs) {
        var host = byId('studio2dServerJobs');
        if (!host) return;
        while (host.firstChild) host.removeChild(host.firstChild);
        if (!jobs || !jobs.length) {
            var empty = document.createElement('div');
            empty.className = 'studio2d-server-job-empty';
            empty.textContent = tr('studio2d.server.jobs_none', 'Заданий экспорта пока нет.');
            host.appendChild(empty);
            return;
        }
        jobs.slice(0, 10).forEach(function (job) {
            if (!job) return;
            var row = document.createElement('div');
            row.className = 'studio2d-server-job';
            row.textContent = tr('studio2d.server.job_line',
                '{id} · {state} · {progress}% · {engine}', {
                    id: job.id || '—',
                    state: job.state || '—',
                    progress: Number.isFinite(Number(job.progress)) ? Number(job.progress) : 0,
                    engine: (job.params && job.params.engine) || '—'
                });
            host.appendChild(row);
        });
    }

    function loadServerJobs() {
        return serverFetch('/jobs').then(function (data) {
            var jobs = data && Array.isArray(data.jobs) ? data.jobs : [];
            renderServerJobs(jobs);
            return jobs;
        }).catch(function (err) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: serverErrorText(err) }, true);
            return null;
        });
    }

    function loadServerProject() {
        var select = byId('studio2dServerProject');
        var id = select ? String(select.value || '') : '';
        if (!id) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: tr('studio2d.server.select', '— выберите —') }, true);
            return Promise.resolve(false);
        }
        return serverFetch('/projects/' + encodeURIComponent(id)).then(function (data) {
            var project = data && data.data ? data.data : null;
            if (!project) throw new Error(tr('studio2d.server.bad_project', 'Серверный проект не удалось разобрать.'));
            var parsed = parseProject(JSON.stringify(project));
            if (parsed.error) throw new Error(tr('studio2d.server.bad_project', 'Серверный проект не удалось разобрать.'));
            if (!applyProject(parsed.project)) return false;
            state.serverProjectId = id;
            var name = parsed.project.sheet && parsed.project.sheet.name ? parsed.project.sheet.name : id;
            setMessage('studio2d.server.loaded', 'Проект загружен с сервера: {name}', { name: name }, false);
            return true;
        }).catch(function (err) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: serverErrorText(err) }, true);
            return false;
        });
    }

    function deleteServerProject() {
        var select = byId('studio2dServerProject');
        var id = select ? String(select.value || '') : '';
        if (!id) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: tr('studio2d.server.select', '— выберите —') }, true);
            return Promise.resolve(false);
        }
        var name = id;
        if (select && select.options && select.selectedIndex >= 0 && select.options[select.selectedIndex]) {
            name = select.options[select.selectedIndex].textContent || id;
        }
        if (typeof window.confirm === 'function') {
            if (!window.confirm(tr('studio2d.server.delete_confirm', 'Удалить серверный проект «{name}»?', { name: name }))) {
                return Promise.resolve(false);
            }
        }
        return serverFetch('/projects/' + encodeURIComponent(id), { method: 'DELETE' }).then(function () {
            if (state.serverProjectId === id) state.serverProjectId = null;
            if (select) select.value = '';
            return refreshServerProjects().then(function () {
                setMessage('studio2d.server.deleted', 'Серверный проект удалён: {id}', { id: id }, false);
                return true;
            });
        }).catch(function (err) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: serverErrorText(err) }, true);
            return false;
        });
    }

    function pollExportJob(jobId) {
        var attempts = 0;
        return new Promise(function (resolve, reject) {
            function tick() {
                serverFetch('/jobs/' + encodeURIComponent(jobId)).then(function (job) {
                    if (!job) { reject(new Error('job not found')); return; }
                    if (job.state === 'completed' || job.state === 'failed' || job.state === 'canceled') {
                        resolve(job);
                        return;
                    }
                    attempts++;
                    if (attempts >= 120) {
                        reject(new Error(tr('studio2d.server.export_timeout', 'Экспорт не завершился вовремя')));
                        return;
                    }
                    setTimeout(tick, 500);
                }).catch(reject);
            }
            tick();
        });
    }

    function exportProjectOnServer() {
        var engineEl = byId('studio2dExportEngine');
        var engine = engineEl ? String(engineEl.value || 'generic') : 'generic';
        setMessage('studio2d.server.exporting', 'Сохранение проекта и запуск экспорта…', null, false);
        return saveProjectToServer(true).then(function (meta) {
            if (!meta) {
                setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                    { error: tr('studio2d.project.error.no_sheet',
                        'Сначала соберите .obonb из PNG-листа — проекту нужен лист.') }, true);
                return;
            }
            return serverFetch('/jobs', {
                method: 'POST',
                body: JSON.stringify({ projectId: meta.id, format: 'spritesheet', engine: engine })
            }).then(function (job) {
                if (!job || !job.id) throw new Error('server returned no job id');
                setMessage('studio2d.server.export_queued', 'Экспорт запущен: {id}', { id: job.id }, false);
                return pollExportJob(job.id);
            }).then(function (job) {
                if (!job || job.state !== 'completed') {
                    throw new Error(job && job.error ? job.error : 'export failed');
                }
                var artifacts = Array.isArray(job.artifacts) ? job.artifacts : [];
                var artifact = null;
                artifacts.forEach(function (a) {
                    if (!artifact && a && a.name === 'studio2d-export.zip') artifact = a;
                });
                if (!artifact && artifacts.length) artifact = artifacts[0];
                if (!artifact || !artifact.name) throw new Error('artifact not found');
                var url = serverApiUrl('/artifacts/' + encodeURIComponent(job.id) + '/' +
                    encodeURIComponent(artifact.name));
                return fetch(url, { credentials: 'same-origin', headers: authHeaders() }).then(function (resp) {
                    if (!resp.ok) throw new Error('HTTP ' + resp.status);
                    return resp.blob();
                }).then(function (blob) {
                    var name = safeBaseName(meta.name || 'studio2d') + '-' + engine + '.zip';
                    downloadBlob(blob, name);
                    setMessage('studio2d.server.export_done', 'Экспорт готов: {name}', { name: name }, false);
                    loadServerJobs();
                });
            });
        }).catch(function (err) {
            setMessage('studio2d.server.error', 'Серверная операция не удалась: {error}',
                { error: serverErrorText(err) }, true);
        });
    }

    function applyProject(project) {
        if (!window.OpenBoneCore || typeof window.OpenBoneCore.createDocument !== 'function') {
            setMessage('studio2d.sheet.error.core', 'OpenBone core не загрузился.', null, true);
            return false;
        }
        var sheet = project.sheet;
        var params = normalizeSheetParams({
            cols: sheet.cols, rows: sheet.rows, fps: sheet.fps,
            name: sheet.name || project.name || 'sprite',
            animation: sheet.animation, mode: sheet.mode
        });
        if (params.error) {
            setSheetParamsError(params.error);
            return false;
        }
        var image = { dataUrl: sheet.dataUrl, width: Number(sheet.width), height: Number(sheet.height) };
        var framesOverride = Array.isArray(sheet.frames) && sheet.frames.length ? sheet.frames : null;
        var maxFrames = framesOverride ? framesOverride.length : params.cols * params.rows;
        var eventSpec = null;
        var audioInfo = null;
        var audioFrames = null;
        if (project.audio && project.audio.dataUrl) {
            eventSpec = normalizeAudioEvent({
                name: project.audio.eventName, frame: project.audio.frame, volume: project.audio.volume
            }, maxFrames);
            if (eventSpec.error === 'event_name') {
                setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
                return false;
            }
            if (eventSpec.error === 'event_frame') {
                setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                    { max: maxFrames - 1 }, true);
                return false;
            }
            var duration = Number(project.audio.duration);
            if (!Number.isFinite(duration) || duration <= 0) {
                setMessage('studio2d.project.error.duration', 'В проекте неизвестна длительность звука.', null, true);
                return false;
            }
            audioFrames = [eventSpec.frame].concat(Array.isArray(project.audio.frames) ? project.audio.frames : []);
            audioInfo = { dataUrl: project.audio.dataUrl, duration: duration };
        }
        var eventSpec2 = null;
        var audioInfo2 = null;
        var audioFrames2 = null;
        if (project.audio2 && project.audio2.dataUrl) {
            eventSpec2 = normalizeAudioEvent({
                name: project.audio2.eventName, frame: project.audio2.frame, volume: project.audio2.volume
            }, maxFrames);
            if (eventSpec2.error === 'event_name') {
                setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
                return false;
            }
            if (eventSpec2.error === 'event_frame') {
                setMessage('studio2d.sheet.error.event_frame', 'Кадр события должен быть в пределах 0..{max}.',
                    { max: maxFrames - 1 }, true);
                return false;
            }
            var duration2 = Number(project.audio2.duration);
            if (!Number.isFinite(duration2) || duration2 <= 0) {
                setMessage('studio2d.project.error.duration', 'В проекте неизвестна длительность звука.', null, true);
                return false;
            }
            audioFrames2 = [eventSpec2.frame].concat(Array.isArray(project.audio2.frames) ? project.audio2.frames : []);
            audioInfo2 = { dataUrl: project.audio2.dataUrl, duration: duration2 };
        }
        var built;
        try {
            built = buildSheetDocument(window.OpenBoneCore, image, sheet.dataUrl, params,
                audioInfo ? {
                    dataUrl: audioInfo.dataUrl, duration: audioInfo.duration,
                    name: eventSpec.name, frame: eventSpec.frame, volume: eventSpec.volume,
                    frames: audioFrames
                } : null, framesOverride,
                audioInfo2 ? {
                    dataUrl: audioInfo2.dataUrl, duration: audioInfo2.duration,
                    name: eventSpec2.name, frame: eventSpec2.frame, volume: eventSpec2.volume,
                    frames: audioFrames2
                } : null);
        } catch (e) {
            setMessage('studio2d.project.error.build', 'Не удалось собрать документ из проекта: {error}',
                { error: e && e.message ? e.message : String(e) }, true);
            return false;
        }
        setInputValue('studio2dSheetCols', params.cols);
        setInputValue('studio2dSheetRows', params.rows);
        setInputValue('studio2dSheetFps', params.fps);
        setInputValue('studio2dSheetName', params.name);
        setInputValue('studio2dSheetAnimName', params.animation);
        setInputValue('studio2dSheetMode', params.mode);
        if (eventSpec) {
            setInputValue('studio2dSheetEventName', eventSpec.name);
            setInputValue('studio2dSheetEventFrame', eventSpec.frame);
            setInputValue('studio2dSheetEventVolume', eventSpec.volume);
            var extras = [];
            (audioFrames || []).forEach(function (raw) {
                var f = Number(raw);
                if (Number.isInteger(f) && f !== eventSpec.frame && extras.indexOf(f) === -1) extras.push(f);
            });
            setInputValue('studio2dSheetEventFrames', extras.join(', '));
        }
        if (eventSpec2) {
            setInputValue('studio2dSheetEventName2', eventSpec2.name);
            setInputValue('studio2dSheetEventFrame2', eventSpec2.frame);
            setInputValue('studio2dSheetEventVolume2', eventSpec2.volume);
            var extras2 = [];
            (audioFrames2 || []).forEach(function (raw) {
                var f = Number(raw);
                if (Number.isInteger(f) && f !== eventSpec2.frame && extras2.indexOf(f) === -1) extras2.push(f);
            });
            setInputValue('studio2dSheetEventFrames2', extras2.join(', '));
        }
        var gen = project.generation || {};
        setInputValue('studio2dGenPrompt', gen.prompt);
        setInputValue('studio2dGenNegative', gen.negative);
        setInputValue('studio2dGenWidth', gen.width);
        setInputValue('studio2dGenHeight', gen.height);
        setInputValue('studio2dGenSteps', gen.steps);
        setInputValue('studio2dGenCfg', gen.cfg);
        setInputValue('studio2dGenSeed', gen.seed);
        setInputValue('studio2dGenCount', gen.n);
        setInputValue('studio2dGenModel', gen.model);
        setInputValue('studio2dGenBackend', gen.backend);
        state.genBackendId = gen.backend || '';
        var sheetInput = byId('studio2dSheetFileInput');
        if (sheetInput) sheetInput.value = '';
        var sheetJsonInput = byId('studio2dSheetJsonInput');
        if (sheetJsonInput) sheetJsonInput.value = '';
        var audioInput = byId('studio2dSheetAudioInput');
        if (audioInput) audioInput.value = '';
        var audioInput2 = byId('studio2dSheetAudioInput2');
        if (audioInput2) audioInput2.value = '';
        state.sheetSource = {
            fileName: sheet.fileName || '', dataUrl: sheet.dataUrl,
            width: image.width, height: image.height
        };
        state.sheetFrames = framesOverride;
        state.audioSource = project.audio && project.audio.dataUrl ? {
            fileName: project.audio.fileName || '', dataUrl: project.audio.dataUrl,
            duration: audioInfo.duration
        } : null;
        state.audioSource2 = project.audio2 && project.audio2.dataUrl ? {
            fileName: project.audio2.fileName || '', dataUrl: project.audio2.dataUrl,
            duration: audioInfo2.duration
        } : null;
        setSheetFileName({ name: sheet.fileName || '' });
        var generated = { bytes: built.bytes, json: built.json, name: params.name, frames: built.frames };
        if (!openBytes(built.bytes, params.name + '.obonb', generated)) return false;
        setMessage('studio2d.project.loaded', 'Проект загружен: {name}', { name: params.name }, false);
        return true;
    }

    function readProjectFile(file) {
        if (!file) return;
        var reader = new FileReader();
        reader.onload = function () {
            var parsed = parseProject(reader.result);
            if (parsed.error === 'json') {
                setMessage('studio2d.project.error.json', 'Файл проекта не JSON.', null, true);
                return;
            }
            if (parsed.error) {
                setMessage('studio2d.project.error.format', 'Неверный формат проекта.', null, true);
                return;
            }
            applyProject(parsed.project);
        };
        reader.onerror = function () {
            setMessage('studio2d.project.error.read', 'Не удалось прочитать проект: {error}',
                { error: reader.error && reader.error.message ? reader.error.message : 'read failed' }, true);
        };
        reader.readAsText(file);
    }

    function setGenMessage(key, fallback, vars, isError) {
        var node = byId('studio2dGenMessage');
        if (!node) return;
        node.textContent = tr(key, fallback, vars);
        node.hidden = !node.textContent;
        if (isError) node.classList.add('studio2d-message-error');
        else node.classList.remove('studio2d-message-error');
    }

    function setGenBusy(busy) {
        var btn = byId('studio2dGenerateBtn');
        if (btn) btn.disabled = !!busy;
    }

    function renderGeneratedImages(images) {
        var host = byId('studio2dGenResults');
        if (!host) return;
        while (host.firstChild) host.removeChild(host.firstChild);
        images.forEach(function (src, index) {
            var item = document.createElement('div');
            item.className = 'studio2d-gen-item';
            var img = document.createElement('img');
            img.src = src;
            img.alt = tr('studio2d.gen.image_alt', 'Сгенерированное изображение');
            img.loading = 'lazy';
            item.appendChild(img);
            var useBtn = document.createElement('button');
            useBtn.type = 'button';
            useBtn.className = 'btn btn-secondary btn-sm';
            useBtn.setAttribute('data-studio2d-use-gen', String(index));
            useBtn.textContent = tr('studio2d.gen.use_as_sheet', 'Использовать как лист');
            item.appendChild(useBtn);
            var downloadBtn = document.createElement('button');
            downloadBtn.type = 'button';
            downloadBtn.className = 'btn btn-secondary btn-sm';
            downloadBtn.setAttribute('data-studio2d-download-gen', String(index));
            downloadBtn.textContent = tr('studio2d.gen.download', 'Скачать PNG');
            item.appendChild(downloadBtn);
            host.appendChild(item);
        });
    }

    function downloadGeneratedImage(src, index) {
        if (!src) return;
        var link = document.createElement('a');
        link.href = src;
        link.download = 'studio2d-generated-' + (Number(index) + 1) + '.png';
        link.rel = 'noopener';
        document.body.appendChild(link);
        link.click();
        document.body.removeChild(link);
    }

    function renderGenHistory() {
        var host = byId('studio2dGenHistory');
        if (!host) return;
        while (host.firstChild) host.removeChild(host.firstChild);
        state.genHistory.forEach(function (entry, index) {
            var btn = document.createElement('button');
            btn.type = 'button';
            btn.className = 'studio2d-history-item';
            btn.setAttribute('data-studio2d-history', String(index));
            var prompt = String(entry.prompt || '').replace(/\s+/g, ' ').trim();
            if (prompt.length > 60) prompt = prompt.slice(0, 57) + '…';
            var time = '';
            try { time = new Date(entry.at || Date.now()).toLocaleTimeString(); } catch (e) { time = ''; }
            btn.textContent = (prompt || '—') + ' · ' + (entry.size || '') +
                (time ? ' · ' + time : '');
            btn.title = entry.prompt || '';
            host.appendChild(btn);
        });
    }

    function showGenHistory(index) {
        var entry = state.genHistory[index];
        if (!entry || !Array.isArray(entry.images) || !entry.images.length) return;
        state.genResults = entry.images.slice();
        renderGeneratedImages(state.genResults);
        setGenMessage('studio2d.gen.history_shown', 'Показана генерация: {prompt}',
            { prompt: entry.prompt || '—' }, false);
    }

    function imageModelNames(data) {
        var pure = window.ImagePage && window.ImagePage.pure;
        if (pure && typeof pure.normalizeModels === 'function') {
            return pure.normalizeModels(data).map(function (m) { return m.name; })
                .filter(function (name) { return !!name; });
        }
        var arr = Array.isArray(data) ? data : (data && Array.isArray(data.models) ? data.models : []);
        return arr.map(function (m) { return String((m && (m.name || m.id)) || ''); })
            .filter(function (name) { return !!name; });
    }

    function loadGenModelOptions() {
        var host = byId('studio2dGenModelList');
        var select = byId('studio2dGenBackend');
        var pure = window.ImagePage && window.ImagePage.pure;
        var headers = authHeaders();
        return fetch(apiBase() + '/api/v1/image/backends', {
            credentials: 'same-origin', headers: headers
        }).then(function (resp) {
            if (!resp.ok) throw new Error('HTTP ' + resp.status);
            return resp.json();
        }).then(function (data) {
            var backends = (pure && typeof pure.normalizeBackends === 'function')
                ? pure.normalizeBackends(data, true)
                : (Array.isArray(data) ? data : (data && Array.isArray(data.backends) ? data.backends : []));
            state.genBackends = backends;
            var preferred = state.genBackendId || (select ? String(select.value || '') : '');
            if (select) {
                while (select.firstChild) select.removeChild(select.firstChild);
                var auto = document.createElement('option');
                auto.value = '';
                auto.textContent = tr('studio2d.gen.backend_auto', 'Авто (балансер)');
                select.appendChild(auto);
                backends.forEach(function (b) {
                    if (!b || !b.id) return;
                    var option = document.createElement('option');
                    option.value = b.id;
                    option.textContent = (b.name || b.id) +
                        (b.status && b.status !== 'healthy' ? ' (' + b.status + ')' : '');
                    select.appendChild(option);
                });
                var hasPreferred = preferred && backends.some(function (b) {
                    return b && b.id === preferred;
                });
                select.value = hasPreferred ? preferred : '';
            }
            var chosen = null;
            if (preferred) {
                backends.forEach(function (b) {
                    if (!chosen && b && b.id === preferred) chosen = b;
                });
            }
            if (!chosen) {
                backends.forEach(function (b) {
                    if (!chosen && b && b.status === 'healthy') chosen = b;
                });
            }
            if (!chosen) chosen = backends[0];
            if (!chosen || !chosen.id) {
                if (host) while (host.firstChild) host.removeChild(host.firstChild);
                return null;
            }
            return fetch(apiBase() + '/api/v1/image/backends/' + encodeURIComponent(chosen.id) +
                '/proxy/api/image/models', { credentials: 'same-origin', headers: headers })
                .then(function (r) {
                    if (!r.ok) throw new Error('HTTP ' + r.status);
                    return r.json();
                });
        }).then(function (modelsData) {
            if (!modelsData || !host) return;
            var names = imageModelNames(modelsData);
            while (host.firstChild) host.removeChild(host.firstChild);
            names.forEach(function (name) {
                var option = document.createElement('option');
                option.value = name;
                host.appendChild(option);
            });
        }).catch(function () { /* список моделей необязателен для прототипа */ });
    }

    // generationEndpoint — R1029: явно выбранный image-бэкенд пинуем через
    // прокси балансера; «Авто» оставляет штатный клиентский путь.
    function generationEndpoint() {
        var select = byId('studio2dGenBackend');
        var id = select ? String(select.value || '') : (state.genBackendId || '');
        if (id) {
            return apiBase() + '/api/v1/image/backends/' + encodeURIComponent(id) +
                '/proxy/v1/images/generations';
        }
        return apiBase() + '/v1/images/generations';
    }

    function useGeneratedImageAsSheet(src) {
        if (!src) return;
        var params = normalizeSheetParams(readSheetForm());
        if (params.error) {
            setSheetParamsError(params.error);
            return;
        }
        var img = new Image();
        img.onload = function () {
            var width = img.naturalWidth || img.width;
            var height = img.naturalHeight || img.height;
            var project = {
                format: 'studio2d-project', version: 1,
                sheet: {
                    fileName: 'generated.png', dataUrl: src, width: width, height: height,
                    cols: params.cols, rows: params.rows, fps: params.fps, name: params.name,
                    animation: params.animation, mode: params.mode
                },
                audio: null,
                audio2: null,
                generation: readGenerationForm()
            };
            if (state.audioSource) {
                var eventForm = readAudioEventForm();
                var eventSpec = normalizeAudioEvent(eventForm, params.cols * params.rows);
                if (eventSpec.error) {
                    if (eventSpec.error === 'event_name') {
                        setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
                    } else {
                        setMessage('studio2d.sheet.error.event_frame',
                            'Кадр события должен быть в пределах 0..{max}.',
                            { max: params.cols * params.rows - 1 }, true);
                    }
                    return;
                }
                var extra = normalizeExtraEventFrames(eventForm.extraFrames, params.cols * params.rows);
                if (extra.error) {
                    setMessage('studio2d.sheet.error.event_frame',
                        'Кадр события должен быть в пределах 0..{max}.',
                        { max: params.cols * params.rows - 1 }, true);
                    return;
                }
                project.audio = {
                    fileName: state.audioSource.fileName || '', dataUrl: state.audioSource.dataUrl,
                    duration: state.audioSource.duration,
                    eventName: eventSpec.name, frame: eventSpec.frame, volume: eventSpec.volume,
                    frames: [eventSpec.frame].concat(extra.frames)
                };
            }
            if (state.audioSource2) {
                var eventForm2 = readAudioEventForm(true);
                var eventSpec2 = normalizeAudioEvent(eventForm2, params.cols * params.rows);
                if (eventSpec2.error) {
                    if (eventSpec2.error === 'event_name') {
                        setMessage('studio2d.sheet.error.event_name', 'Имя события не задано.', null, true);
                    } else {
                        setMessage('studio2d.sheet.error.event_frame',
                            'Кадр события должен быть в пределах 0..{max}.',
                            { max: params.cols * params.rows - 1 }, true);
                    }
                    return;
                }
                var extra2 = normalizeExtraEventFrames(eventForm2.extraFrames, params.cols * params.rows);
                if (extra2.error) {
                    setMessage('studio2d.sheet.error.event_frame',
                        'Кадр события должен быть в пределах 0..{max}.',
                        { max: params.cols * params.rows - 1 }, true);
                    return;
                }
                project.audio2 = {
                    fileName: state.audioSource2.fileName || '', dataUrl: state.audioSource2.dataUrl,
                    duration: state.audioSource2.duration,
                    eventName: eventSpec2.name, frame: eventSpec2.frame, volume: eventSpec2.volume,
                    frames: [eventSpec2.frame].concat(extra2.frames)
                };
            }
            if (applyProject(project)) {
                setMessage('studio2d.gen.use_as_sheet_done', 'Изображение использовано как лист.', null, false);
            }
        };
        img.onerror = function () {
            setMessage('studio2d.gen.use_as_sheet_error', 'Не удалось использовать изображение как лист.', null, true);
        };
        img.src = src;
    }

    function readGenerationForm() {
        return {
            prompt: byId('studio2dGenPrompt') ? byId('studio2dGenPrompt').value : '',
            negative: byId('studio2dGenNegative') ? byId('studio2dGenNegative').value : '',
            width: byId('studio2dGenWidth') ? byId('studio2dGenWidth').value : '',
            height: byId('studio2dGenHeight') ? byId('studio2dGenHeight').value : '',
            steps: byId('studio2dGenSteps') ? byId('studio2dGenSteps').value : '',
            cfg: byId('studio2dGenCfg') ? byId('studio2dGenCfg').value : '',
            seed: byId('studio2dGenSeed') ? byId('studio2dGenSeed').value : '',
            n: byId('studio2dGenCount') ? byId('studio2dGenCount').value : '',
            model: byId('studio2dGenModel') ? byId('studio2dGenModel').value : '',
            backend: byId('studio2dGenBackend') ? byId('studio2dGenBackend').value : (state.genBackendId || '')
        };
    }

    function generateImage() {
        var request = buildImageRequest(readGenerationForm());
        if (request.error === 'prompt') {
            setGenMessage('studio2d.gen.error.prompt', 'Введите промпт.', null, true);
            return;
        }
        setGenBusy(true);
        setGenMessage('studio2d.gen.running', 'Генерация…', null, false);
        fetch(generationEndpoint(), {
            method: 'POST',
            credentials: 'same-origin',
            headers: authHeaders({ 'Content-Type': 'application/json' }),
            body: JSON.stringify(request.body)
        }).then(function (resp) {
            return resp.text().then(function (text) {
                var parsed = null;
                if (text) {
                    try { parsed = JSON.parse(text); } catch (e) { parsed = null; }
                }
                if (!resp.ok) {
                    var message = (parsed && parsed.message) || ('HTTP ' + resp.status);
                    if (parsed && parsed.error) {
                        message = (typeof parsed.error === 'string')
                            ? parsed.error
                            : (parsed.error.message || parsed.error.code || message);
                    }
                    var err = new Error(String(message));
                    err.status = resp.status;
                    throw err;
                }
                return parsed || {};
            });
        }).then(function (data) {
            var images = [];
            (data.data || []).forEach(function (item) {
                if (item && typeof item.b64_json === 'string' && item.b64_json) {
                    images.push('data:image/png;base64,' + item.b64_json);
                } else if (item && typeof item.url === 'string' && item.url) {
                    images.push(item.url);
                }
            });
            if (!images.length) throw new Error('no images in response');
            state.genResults = images;
            state.genHistory.unshift({
                at: Date.now(), prompt: request.prompt,
                size: request.width + 'x' + request.height, images: images
            });
            if (state.genHistory.length > 6) state.genHistory.length = 6;
            renderGeneratedImages(images);
            renderGenHistory();
            setGenMessage('studio2d.gen.done', 'Готово: изображений {n}.', { n: images.length }, false);
        }).catch(function (e) {
            setGenMessage('studio2d.gen.error', 'Ошибка генерации: {error}',
                { error: e && e.message ? e.message : String(e) }, true);
        }).then(function () { setGenBusy(false); });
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

    function openBytes(bytes, displayName, generated) {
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
        state.generated = generated || null;
        setPlayEnabled(false);
        setDownloadEnabled(!!state.generated);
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
        var sheetInput = byId('studio2dSheetFileInput');
        var sheetJsonInput = byId('studio2dSheetJsonInput');
        var buildBtn = byId('studio2dBuildBtn');
        var downloadBinBtn = byId('studio2dDownloadBinBtn');
        var downloadJsonBtn = byId('studio2dDownloadJsonBtn');
        var saveProjectBtn = byId('studio2dSaveProjectBtn');
        var projectInput = byId('studio2dProjectInput');
        var generateBtn = byId('studio2dGenerateBtn');
        var genResults = byId('studio2dGenResults');
        var genHistory = byId('studio2dGenHistory');
        var genModelsBtn = byId('studio2dGenModelsBtn');
        var genBackend = byId('studio2dGenBackend');
        var serverRefreshBtn = byId('studio2dServerListBtn');
        var serverLoadBtn = byId('studio2dServerLoadBtn');
        var serverSaveBtn = byId('studio2dServerSaveBtn');
        var serverDeleteBtn = byId('studio2dServerDeleteBtn');
        var serverJobsBtn = byId('studio2dServerJobsBtn');
        var serverExportBtn = byId('studio2dServerExportBtn');
        var player = byId('studio2dPlayer');
        if (!player) return;

        renderSummary(null);
        renderEvents();
        setDownloadEnabled(false);

        if (fileInput) {
            fileInput.addEventListener('change', function () {
                var file = fileInput.files && fileInput.files[0];
                if (file) readFile(file);
            });
        }
        if (demoBtn) demoBtn.addEventListener('click', loadDemo);
        if (sheetInput) {
            sheetInput.addEventListener('change', function () {
                setSheetFileName(sheetInput.files && sheetInput.files[0]);
            });
        }
        if (sheetJsonInput) {
            sheetJsonInput.addEventListener('change', function () {
                var file = sheetJsonInput.files && sheetJsonInput.files[0];
                if (!file) {
                    state.sheetFrames = null;
                    return;
                }
                readSheetJsonFile(file, function (err, parsed) {
                    if (err) {
                        state.sheetFrames = null;
                        setMessage('studio2d.sheet.error.json', 'Не удалось разобрать JSON-лист: {error}',
                            { error: err.message || String(err) }, true);
                        return;
                    }
                    state.sheetFrames = parsed.frames;
                    var fps = Number(parsed.fps);
                    if (Number.isFinite(fps) && fps >= 1 && fps <= 60) {
                        setInputValue('studio2dSheetFps', fps);
                        setMessage('studio2d.sheet.json_loaded_fps', 'JSON-лист: кадров {n}, FPS {fps}.',
                            { n: parsed.frames.length, fps: fps }, false);
                    } else {
                        setMessage('studio2d.sheet.json_loaded', 'JSON-лист: кадров {n}.',
                            { n: parsed.frames.length }, false);
                    }
                });
            });
        }
        if (buildBtn) buildBtn.addEventListener('click', buildSheet);
        if (downloadBinBtn) downloadBinBtn.addEventListener('click', function () { downloadGenerated('obonb'); });
        if (downloadJsonBtn) downloadJsonBtn.addEventListener('click', function () { downloadGenerated('obone'); });
        if (saveProjectBtn) saveProjectBtn.addEventListener('click', saveProject);
        if (serverRefreshBtn) serverRefreshBtn.addEventListener('click', function () { refreshServerProjects(); });
        if (serverLoadBtn) serverLoadBtn.addEventListener('click', function () { loadServerProject(); });
        if (serverSaveBtn) serverSaveBtn.addEventListener('click', function () { saveProjectToServer(false); });
        if (serverDeleteBtn) serverDeleteBtn.addEventListener('click', function () { deleteServerProject(); });
        if (serverJobsBtn) serverJobsBtn.addEventListener('click', function () { loadServerJobs(); });
        if (serverExportBtn) serverExportBtn.addEventListener('click', function () { exportProjectOnServer(); });
        if (projectInput) {
            projectInput.addEventListener('change', function () {
                var file = projectInput.files && projectInput.files[0];
                if (file) readProjectFile(file);
            });
        }
        if (generateBtn) generateBtn.addEventListener('click', generateImage);
        if (genModelsBtn) genModelsBtn.addEventListener('click', loadGenModelOptions);
        if (genBackend) {
            genBackend.addEventListener('change', function () {
                state.genBackendId = String(genBackend.value || '');
                loadGenModelOptions();
            });
        }
        loadGenModelOptions();
        if (genResults) {
            genResults.addEventListener('click', function (ev) {
                var target = ev && ev.target;
                var useButton = target && target.closest ? target.closest('[data-studio2d-use-gen]') : null;
                if (useButton) {
                    var useIndex = parseInt(useButton.getAttribute('data-studio2d-use-gen'), 10);
                    if (Number.isInteger(useIndex) && state.genResults[useIndex]) {
                        useGeneratedImageAsSheet(state.genResults[useIndex]);
                    }
                    return;
                }
                var downloadButton = target && target.closest ? target.closest('[data-studio2d-download-gen]') : null;
                if (downloadButton) {
                    var downloadIndex = parseInt(downloadButton.getAttribute('data-studio2d-download-gen'), 10);
                    if (Number.isInteger(downloadIndex) && state.genResults[downloadIndex]) {
                        downloadGeneratedImage(state.genResults[downloadIndex], downloadIndex);
                    }
                }
            });
        }
        if (genHistory) {
            genHistory.addEventListener('click', function (ev) {
                var target = ev && ev.target;
                var button = target && target.closest ? target.closest('[data-studio2d-history]') : null;
                if (!button) return;
                var historyIndex = parseInt(button.getAttribute('data-studio2d-history'), 10);
                if (Number.isInteger(historyIndex)) showGenHistory(historyIndex);
            });
        }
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

        gate();
        if (window.setInterval) window.setInterval(gate, 15000);
        if (window.addEventListener) {
            window.addEventListener('hashchange', gate);
            window.addEventListener('popstate', gate);
        }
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
        normalizeSheetParams: normalizeSheetParams,
        normalizeAudioEvent: normalizeAudioEvent,
        normalizeExtraEventFrames: normalizeExtraEventFrames,
        buildImageRequest: buildImageRequest,
        buildProjectSnapshot: buildProjectSnapshot,
        parseProject: parseProject,
        applyProject: applyProject,
        buildSheetDocument: buildSheetDocument,
        buildSheet: buildSheet,
        generateImage: generateImage,
        useGeneratedImageAsSheet: useGeneratedImageAsSheet,
        downloadGeneratedImage: downloadGeneratedImage,
        downloadGenerated: downloadGenerated,
        openBytes: openBytes,
        loadDemo: loadDemo,
        saveProjectToServer: saveProjectToServer,
        refreshServerProjects: refreshServerProjects,
        loadServerProject: loadServerProject,
        deleteServerProject: deleteServerProject,
        loadServerJobs: loadServerJobs,
        renderServerJobs: renderServerJobs,
        exportProjectOnServer: exportProjectOnServer,
        loadGenModelOptions: loadGenModelOptions,
        generationEndpoint: generationEndpoint,
        gate: gate,
        setStudioVisible: setStudioVisible
    };
})();
