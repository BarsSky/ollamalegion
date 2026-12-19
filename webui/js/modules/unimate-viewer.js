// unimate-viewer.js — R947 (2026-12-20): клиентский GLB-плеер UniMate.
//
// ЗАЧЕМ. Карточка задания UniMate показывала только статичный PNG и ссылки на
// скачивание. Здесь — модальный просмотр завершённой анимации: GLB грузится
// через ту же админ-поверхность /api/v1/unimate/artifacts/..., что и скачивание,
// с сессионными заголовками (токен воркера в браузер не попадает). Библиотека
// Three.js лежит локально в vendor-бандле, без CDN.
(function () {
    'use strict';

    var state = {
        open: false,
        jobId: '',
        artifacts: [],
        title: '',
        loadSeq: 0,
        renderer: null,
        scene: null,
        camera: null,
        controls: null,
        model: null,
        mixer: null,
        action: null,
        clip: null,
        clips: [],
        duration: 0,
        playing: false,
        speed: 1,
        raf: 0,
        clock: null,
        resize: null
    };

    function byId(id) { return document.getElementById(id); }

    function lib() { return window.UnimateThree || null; }

    function t(key, fallback, params) {
        var v = '';
        try {
            if (window.I18N && typeof window.I18N.t === 'function') v = window.I18N.t(key, params);
        } catch (e) { v = ''; }
        if (v && v !== key) return v;
        var text = String(fallback === undefined || fallback === null ? key : fallback);
        if (params && typeof params === 'object') {
            text = text.replace(/\{(\w+)\}/g, function (m, name) {
                return params[name] !== undefined ? String(params[name]) : m;
            });
        }
        return text;
    }

    function authHeaders() {
        if (window.Api && typeof window.Api.getAuthHeaders === 'function') {
            try { return window.Api.getAuthHeaders() || {}; } catch (e) { return {}; }
        }
        return {};
    }

    function artifactUrl(jobId, name) {
        if (window.UnimatePage && typeof window.UnimatePage.artifactUrl === 'function') {
            return window.UnimatePage.artifactUrl(jobId, name);
        }
        return '/api/v1/unimate/artifacts/' + encodeURIComponent(jobId) + '/' + encodeURIComponent(name);
    }

    function available() {
        var L = lib();
        return !!(L && L.THREE && L.GLTFLoader && L.OrbitControls);
    }

    function formatTime(seconds) {
        var n = Number(seconds);
        if (!isFinite(n) || n < 0) n = 0;
        var m = Math.floor(n / 60);
        var s = n - m * 60;
        return m + ':' + (s < 10 ? '0' : '') + s.toFixed(1);
    }

    function setStatus(text, isError) {
        var box = byId('unimateViewerStatus');
        if (!box) return;
        box.textContent = text || '';
        box.style.color = isError ? 'var(--danger, #ff6b6b)' : '';
    }

    function setPlayLabel() {
        var btn = byId('unimateViewerPlay');
        if (!btn) return;
        btn.textContent = state.playing
            ? t('unimate.viewer.pause', 'Пауза')
            : t('unimate.viewer.play', 'Играть');
        btn.disabled = !state.clip;
    }

    function setClipOptions(clips) {
        var sel = byId('unimateViewerClip');
        if (!sel) return;
        state.clips = clips;
        sel.innerHTML = clips.map(function (clip, i) {
            return '<option value="' + i + '">' +
                escapeHtml(t('unimate.viewer.clip_n', 'Клип {n}: {name}', { n: i + 1, name: clip.name || ('clip-' + (i + 1)) })) +
                '</option>';
        }).join('');
        sel.disabled = clips.length < 2;
        sel.style.display = clips.length ? '' : 'none';
        var field = byId('unimateViewerClipField');
        if (field) field.style.display = clips.length ? '' : 'none';
    }

    function escapeHtml(s) {
        return String(s == null ? '' : s).replace(/[&<>"']/g, function (c) {
            return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
        });
    }

    function disposeModel() {
        if (!state.model) return;
        if (state.scene) state.scene.remove(state.model);
        state.model.traverse(function (obj) {
            if (obj.geometry && obj.geometry.dispose) obj.geometry.dispose();
            var mats = obj.material ? (Array.isArray(obj.material) ? obj.material : [obj.material]) : [];
            mats.forEach(function (m) {
                if (!m) return;
                Object.keys(m).forEach(function (k) {
                    var v = m[k];
                    if (v && v.isTexture && typeof v.dispose === 'function') v.dispose();
                });
                if (typeof m.dispose === 'function') m.dispose();
            });
        });
        state.model = null;
    }

    function disposeScene() {
        if (state.raf) { cancelAnimationFrame(state.raf); state.raf = 0; }
        if (state.mixer) { state.mixer.stopAllAction(); state.mixer = null; }
        state.action = null;
        state.clip = null;
        state.clips = [];
        state.duration = 0;
        state.playing = false;
        disposeModel();
        if (state.controls && typeof state.controls.dispose === 'function') state.controls.dispose();
        state.controls = null;
        if (state.renderer && typeof state.renderer.dispose === 'function') state.renderer.dispose();
        state.renderer = null;
        state.scene = null;
        state.camera = null;
        state.clock = null;
        if (state.resize) {
            window.removeEventListener('resize', state.resize);
            state.resize = null;
        }
    }

    function fitCamera(model) {
        var L = lib();
        var THREE = L.THREE;
        var box = new THREE.Box3().setFromObject(model);
        if (box.isEmpty()) return;
        var size = box.getSize(new THREE.Vector3());
        var center = box.getCenter(new THREE.Vector3());
        var maxDim = Math.max(size.x, size.y, size.z, 0.001);
        state.camera.near = Math.max(maxDim / 1000, 0.001);
        state.camera.far = Math.max(maxDim * 100, 100);
        state.camera.position.set(center.x + maxDim * 1.4, center.y + maxDim * 0.8, center.z + maxDim * 1.4);
        state.camera.updateProjectionMatrix();
        state.controls.target.set(center.x, center.y, center.z);
        state.controls.update();
    }

    function updateSeek() {
        var seek = byId('unimateViewerSeek');
        if (!seek || !state.clip || !state.duration) return;
        seek.max = '1000';
        var time = state.action ? state.action.time : 0;
        seek.value = String(Math.max(0, Math.min(1000, Math.round((time / state.duration) * 1000))));
        var timeBox = byId('unimateViewerTime');
        if (timeBox) timeBox.textContent = formatTime(time) + ' / ' + formatTime(state.duration);
    }

    function tick() {
        state.raf = requestAnimationFrame(tick);
        if (!state.renderer || !state.scene || !state.camera) return;
        var delta = state.clock ? state.clock.getDelta() : 0;
        if (state.mixer && state.clip && state.playing) {
            state.mixer.update(Math.min(delta, 0.25) * state.speed);
            updateSeek();
        }
        state.renderer.render(state.scene, state.camera);
    }

    function setupScene() {
        disposeScene();
        var L = lib();
        var THREE = L.THREE;
        var canvas = byId('unimateViewerCanvas');
        if (!canvas) return false;
        state.renderer = new THREE.WebGLRenderer({ canvas: canvas, antialias: true, alpha: false });
        state.renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
        var w = canvas.clientWidth || 900;
        var h = canvas.clientHeight || 520;
        state.renderer.setSize(w, h, false);
        state.scene = new THREE.Scene();
        state.scene.background = new THREE.Color(0x11151c);
        state.camera = new THREE.PerspectiveCamera(45, w / h, 0.01, 1000);
        state.controls = new L.OrbitControls(state.camera, canvas);
        state.controls.enableDamping = true;
        state.controls.dampingFactor = 0.08;
        state.scene.add(new THREE.HemisphereLight(0xffffff, 0x334455, 2.2));
        var dir = new THREE.DirectionalLight(0xffffff, 2.0);
        dir.position.set(3, 6, 4);
        state.scene.add(dir);
        var grid = new THREE.GridHelper(6, 24, 0x445566, 0x223344);
        grid.position.y = 0;
        state.scene.add(grid);
        state.clock = new THREE.Clock();
        state.resize = function () {
            if (!state.renderer || !state.camera) return;
            var cw = canvas.clientWidth || 900;
            var ch = canvas.clientHeight || 520;
            state.renderer.setSize(cw, ch, false);
            state.camera.aspect = cw / ch;
            state.camera.updateProjectionMatrix();
        };
        window.addEventListener('resize', state.resize);
        return true;
    }

    function selectClip(index) {
        if (!state.mixer || !state.clips || !state.clips[index]) {
            state.clip = null;
            state.action = null;
            state.duration = 0;
            state.playing = false;
            setPlayLabel();
            var box = byId('unimateViewerStatus');
            if (box) setStatus(t('unimate.viewer.no_animation', 'В GLB нет анимационных клипов'), false);
            return;
        }
        state.mixer.stopAllAction();
        state.clip = state.clips[index];
        state.action = state.mixer.clipAction(state.clip);
        state.action.reset();
        state.action.setLoop(lib().THREE.LoopRepeat, Infinity);
        state.action.play();
        state.duration = state.clip.duration || 0;
        state.playing = true;
        setPlayLabel();
        updateSeek();
    }

    function loadArtifact(name) {
        if (!available()) {
            setStatus(t('unimate.viewer.unavailable', '3D-просмотр недоступен: библиотека не загружена'), true);
            return;
        }
        var url = artifactUrl(state.jobId, name);
        var seq = ++state.loadSeq;
        setStatus(t('unimate.viewer.loading', 'Загружаю GLB…'), false);
        var opts = { credentials: 'same-origin', headers: authHeaders() };
        fetch(url, opts).then(function (r) {
            if (!r.ok) throw new Error('HTTP ' + r.status);
            return r.arrayBuffer();
        }).then(function (buffer) {
            if (seq !== state.loadSeq || !state.open) return;
            var L = lib();
            var loader = new L.GLTFLoader();
            loader.parse(buffer, '', function (gltf) {
                if (seq !== state.loadSeq || !state.open) return;
                disposeModel();
                state.model = gltf.scene || (gltf.scenes && gltf.scenes[0]) || null;
                if (!state.model) throw new Error('GLB has no scene');
                state.scene.add(state.model);
                fitCamera(state.model);
                state.mixer = new L.THREE.AnimationMixer(state.model);
                var clips = gltf.animations || [];
                setClipOptions(clips);
                if (clips.length) {
                    selectClip(0);
                } else {
                    selectClip(-1);
                }
                setStatus('', false);
            }, function (err) {
                setStatus(t('unimate.viewer.load_error', 'Не удалось загрузить GLB: {error}',
                    { error: (err && err.message) || String(err) }), true);
            });
        }).catch(function (err) {
            if (seq !== state.loadSeq) return;
            setStatus(t('unimate.viewer.load_error', 'Не удалось загрузить GLB: {error}',
                { error: (err && err.message) || String(err) }), true);
        });
    }

    function makeReplicaOptions(artifacts) {
        var sel = byId('unimateViewerReplica');
        if (!sel) return;
        if (!artifacts.length) {
            sel.style.display = 'none';
            return;
        }
        sel.innerHTML = artifacts.map(function (a) {
            var label = String(a.name || '');
            return '<option value="' + escapeHtml(label) + '">' + escapeHtml(label) + '</option>';
        }).join('');
        sel.style.display = artifacts.length > 1 ? '' : 'none';
        sel.disabled = artifacts.length < 2;
        var field = byId('unimateViewerReplicaField');
        if (field) field.style.display = artifacts.length > 1 ? '' : 'none';
    }

    function open(opts) {
        opts = opts || {};
        var artifacts = (opts.artifacts || []).filter(function (a) {
            return a && a.name && String(a.format || '').toLowerCase() === 'glb';
        });
        if (!artifacts.length) return false;
        state.open = true;
        state.jobId = String(opts.jobId || '');
        state.artifacts = artifacts;
        state.title = String(opts.title || t('unimate.viewer.title', 'Просмотр анимации'));
        state.playing = false;
        state.speed = 1;
        state.clip = null;
        state.clips = [];
        state.action = null;
        var modal = byId('unimateViewerModal');
        if (!modal) return false;
        var title = byId('unimateViewerTitle');
        if (title) title.textContent = state.title;
        makeReplicaOptions(artifacts);
        setClipOptions([]);
        var play = byId('unimateViewerPlay');
        if (play) { play.disabled = true; play.textContent = t('unimate.viewer.play', 'Играть'); }
        var seek = byId('unimateViewerSeek');
        if (seek) seek.value = '0';
        var time = byId('unimateViewerTime');
        if (time) time.textContent = '0:00.0 / 0:00.0';
        var speed = byId('unimateViewerSpeed');
        if (speed) speed.value = '1';
        modal.classList.add('active');
        modal.setAttribute('aria-hidden', 'false');
        if (!available()) {
            setStatus(t('unimate.viewer.unavailable', '3D-просмотр недоступен: библиотека не загружена'), true);
            return true;
        }
        if (!setupScene()) {
            setStatus(t('unimate.viewer.unavailable', '3D-просмотр недоступен: библиотека не загружена'), true);
            return true;
        }
        state.raf = requestAnimationFrame(tick);
        loadArtifact(artifacts[0].name);
        return true;
    }

    function openJob(jobId, artifacts, title) {
        return open({ jobId: jobId, artifacts: artifacts || [], title: title || '' });
    }

    function close() {
        state.open = false;
        state.loadSeq++;
        disposeScene();
        var modal = byId('unimateViewerModal');
        if (modal) {
            modal.classList.remove('active');
            modal.setAttribute('aria-hidden', 'true');
        }
    }

    function init() {
        var modal = byId('unimateViewerModal');
        if (!modal) return;
        var closeBtn = byId('unimateViewerClose');
        if (closeBtn) closeBtn.addEventListener('click', close);
        modal.addEventListener('click', function (ev) {
            if (ev.target === modal) close();
        });
        document.addEventListener('keydown', function (ev) {
            if (state.open && (ev.key === 'Escape' || ev.key === 'Esc')) close();
        });
        var play = byId('unimateViewerPlay');
        if (play) play.addEventListener('click', function () {
            if (!state.clip) return;
            state.playing = !state.playing;
            setPlayLabel();
        });
        var seek = byId('unimateViewerSeek');
        if (seek) seek.addEventListener('input', function () {
            if (!state.action || !state.duration) return;
            state.action.time = (Number(seek.value) / 1000) * state.duration;
            if (state.mixer) state.mixer.update(0);
            updateSeek();
        });
        var speed = byId('unimateViewerSpeed');
        if (speed) speed.addEventListener('change', function () {
            state.speed = Number(speed.value) || 1;
        });
        var clip = byId('unimateViewerClip');
        if (clip) clip.addEventListener('change', function () {
            selectClip(Number(clip.value));
        });
        var replica = byId('unimateViewerReplica');
        if (replica) replica.addEventListener('change', function () {
            loadArtifact(replica.value);
        });
    }

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init);
    else init();

    window.UnimateViewer = {
        open: open,
        openJob: openJob,
        close: close,
        available: available,
        formatTime: formatTime,
        _state: state
    };
})();
