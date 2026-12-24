/**
 * studio2d-server.js — серверные проекты и экспорт 2D-студии (R1018).
 * Вынесены из studio2d-page.js (R1111), чтобы страница оставалась ниже
 * порога читаемости R628. Все внешние зависимости приходят через ctx;
 * собственная логика работает с переданным state.
 */
(function () {
    'use strict';
    function create(ctx) {
        var state = ctx.state;
        var apiBase = ctx.apiBase;
        var authHeaders = ctx.authHeaders;
        var buildProjectSnapshot = ctx.buildProjectSnapshot;
        var buildSheetDocument = ctx.buildSheetDocument;
        var byId = ctx.byId;
        var downloadBlob = ctx.downloadBlob;
        var normalizeAudioEvent = ctx.normalizeAudioEvent;
        var normalizeSheetParams = ctx.normalizeSheetParams;
        var openBytes = ctx.openBytes;
        var parseProject = ctx.parseProject;
        var safeBaseName = ctx.safeBaseName;
        var setInputValue = ctx.setInputValue;
        var setMessage = ctx.setMessage;
        var setSheetFileName = ctx.setSheetFileName;
        var setSheetParamsError = ctx.setSheetParamsError;
        var tr = ctx.tr;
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

        return {
            serverApiUrl: serverApiUrl,
            serverErrorText: serverErrorText,
            reportProjectSnapshotError: reportProjectSnapshotError,
            serverFetch: serverFetch,
            saveProjectToServer: saveProjectToServer,
            refreshServerProjects: refreshServerProjects,
            renderServerJobs: renderServerJobs,
            loadServerJobs: loadServerJobs,
            loadServerProject: loadServerProject,
            deleteServerProject: deleteServerProject,
            pollExportJob: pollExportJob,
            exportProjectOnServer: exportProjectOnServer,
            applyProject: applyProject
        };
    }
    window.Studio2DServer = { create: create };
})();
