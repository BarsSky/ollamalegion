/**
 * cppworker-advanced.js — R861 (2026-12-07): редактор расширенных параметров
 * llama.cpp в карточке модели (per-model profile).
 *
 * ЗАЧЕМ ОТДЕЛЬНЫЙ МОДУЛЬ. До R861 WebUI умел менять только curated-набор
 * (n_ctx, batchSize, numGpuLayers, flashAttn, numa, useMmap, kvCacheType,
 * parallel): всё остальное задавалось только пересборкой образа cppworker или
 * правкой config.json руками. Теперь набор параметров llama.cpp (n_ubatch,
 * load_mode, offload_kqv, op_offload, kv_unified, swa_full, no_perf, n_rs_seq,
 * ctx_type, pooling_type, rope/yarn) описывается ОДНОЙ таблицей здесь, а форма
 * профиля только вставляет её — без копипасты полей в двух местах.
 *
 * Контракт:
 *   window.CppWorkerAdvanced.render(container, values) — отрисовать поля;
 *   window.CppWorkerAdvanced.read(container)           — собрать объект advanced
 *                                                        (пустые поля не входят);
 *   window.CppWorkerAdvanced.validate(values)          — {ok, error} до отправки;
 *   window.CppWorkerAdvanced.FIELDS                    — схема (для тестов/аудита).
 *
 * Значения совпадают с JSON-именами llama.cpp (types.LlamaAdvanced в
 * pkg/types/llama_advanced.go): сервер отвергает неизвестные ключи строгим
 * декодером, а невалидные значения — при сохранении профиля и при загрузке.
 */
(function () {
    'use strict';

    // R941: единый перевод строк advanced-схемы. Ключи строятся от f.key
    // (advanced.<key>.label/help/placeholder), поэтому схема остаётся
    // единственным источником, а английский UI получает те же поля.
    function tr(key, fallback, vars) {
        var out = null;
        if (typeof window !== 'undefined' && window.I18N && typeof window.I18N.t === 'function') {
            try { out = window.I18N.t(key, vars); } catch (e) { out = null; }
        }
        if (out && out !== key) return out;
        var text = (fallback === undefined || fallback === null) ? key : String(fallback);
        if (vars && typeof vars === 'object') {
            text = text.replace(/\{(\w+)\}/g, function (m, name) {
                return vars[name] !== undefined ? String(vars[name]) : m;
            });
        }
        return text;
    }

    // Трёхсостояние: '' = не задано (наследовать дефолт llama.cpp),
    // 'on' = true, 'off' = false. Так же устроены flashAttn/numa/useMmap.
    const BOOL3 = [
        { value: '', labelKey: 'advanced.opt.not_set_default', label: '— не задано (дефолт llama.cpp) —' },
        { value: 'on', labelKey: 'advanced.opt.on', label: 'включено' },
        { value: 'off', labelKey: 'advanced.opt.off', label: 'выключено' }
    ];

    const LOAD_MODES = [
        { value: '', labelKey: 'advanced.opt.not_set', label: '— не задано —' },
        { value: 'auto', labelKey: 'advanced.load.auto', label: 'auto (как собран llama.cpp)' },
        { value: 'none', labelKey: 'advanced.load.none', label: 'none — читать целиком в RAM' },
        { value: 'mmap', labelKey: 'advanced.opt.mmap', label: 'mmap' },
        { value: 'mlock', labelKey: 'advanced.opt.mlock', label: 'mlock' },
        { value: 'mmap_mlock', labelKey: 'advanced.opt.mmap_mlock', label: 'mmap + mlock' },
        { value: 'direct_io', labelKey: 'advanced.opt.direct_io', label: 'direct_io' }
    ];

    // R1115: ctx_type=mtp на целевом контексте — не включатель MTP и запрещён
    // на сервере. MTP — отдельный operatorLoad-блок (после helper-слоя).
    const CTX_TYPES = [
        { value: '', labelKey: 'advanced.opt.not_set', label: '— не задано —' },
        { value: 'default', labelKey: 'advanced.opt.default', label: 'default' }
    ];

    const POOLING_TYPES = [
        { value: '', labelKey: 'advanced.opt.not_set', label: '— не задано —' },
        { value: 'none', labelKey: 'advanced.opt.none', label: 'none' },
        { value: 'mean', labelKey: 'advanced.opt.mean', label: 'mean' },
        { value: 'cls', labelKey: 'advanced.opt.cls', label: 'cls' },
        { value: 'last', labelKey: 'advanced.opt.last', label: 'last' },
        { value: 'rank', labelKey: 'advanced.opt.rank', label: 'rank' }
    ];

    const ROPE_SCALING = [
        { value: '', labelKey: 'advanced.opt.not_set', label: '— не задано —' },
        { value: 'none', labelKey: 'advanced.opt.none', label: 'none' },
        { value: 'linear', labelKey: 'advanced.opt.linear', label: 'linear' },
        { value: 'yarn', labelKey: 'advanced.opt.yarn', label: 'yarn' },
        { value: 'longrope', labelKey: 'advanced.opt.longrope', label: 'longrope' }
    ];

    // Схема. Порядок = порядок в форме.
    //   type: int | float | bool3 | enum
    //   min/max — для числовых; options — для enum.
    const FIELDS = [
        {
            key: 'n_ubatch', type: 'int', min: 1, placeholder: '0 = как batchSize',
            label: 'n_ubatch — физический батч',
            help: 'Размер батча на один шаг decode. Меньше n_ubatch — ниже пик VRAM при prefill, но медленнее. Пусто = как n_batch.'
        },
        {
            key: 'n_threads_batch', type: 'int', min: 1, placeholder: '0 = как n_threads',
            label: 'n_threads_batch — потоки на prefill',
            help: 'Потоки CPU на prefill. Пусто = как n_threads.'
        },
        {
            key: 'load_mode', type: 'enum', options: LOAD_MODES,
            label: 'load_mode — способ загрузки весов',
            help: 'mmap (дефолт) — файл модели отображается в память; none — читать целиком; mlock — удерживать в RAM; direct_io — без страничного кеша.'
        },
        {
            key: 'offload_kqv', type: 'bool3',
            label: 'offload_kqv — KQV-операции на GPU',
            help: 'Выключение снижает VRAM, но часть attention считается на CPU (медленнее).'
        },
        {
            key: 'op_offload', type: 'bool3',
            label: 'op_offload — операции тензоров на GPU',
            help: 'Включено (дефолт llama.cpp) — операции выполняются на устройстве, где лежит тензор.'
        },
        {
            key: 'kv_unified', type: 'bool3',
            label: 'kv_unified — единый KV-cache на слоты',
            help: 'Все слоты в одном KV-cache: экономит VRAM при parallel > 1, но слоты делят одно окно. Учтите при выборе n_ctx на клиента.'
        },
        {
            key: 'swa_full', type: 'bool3',
            label: 'swa_full — полный SWA-cache',
            help: 'Только для моделей со sliding-window attention: полный (не кольцевой) кеш. Дороже по VRAM.'
        },
        {
            key: 'no_perf', type: 'bool3',
            label: 'no_perf — без perf-таймеров',
            help: 'Отключает замеры производительности llama.cpp внутри модели: меньше шума в логах.'
        },
        {
            key: 'n_rs_seq', type: 'int', min: 0, placeholder: '0 = по числу слотов',
            label: 'n_rs_seq — последовательности recurrent-state',
            help: 'Для гибридных моделей (mamba/deltanet, например Qwen4): сколько последовательностей держать в recurrent-state. 0 = по числу слотов.'
        },
        {
            key: 'ctx_type', type: 'enum', options: CTX_TYPES,
            label: 'ctx_type — тип контекста',
            help: 'default — обычный контекст. Режим mtp на целевом контексте запрещён: это не включает MTP; используйте отдельную MTP-политику после её включения.'
        },
        {
            key: 'pooling_type', type: 'enum', options: POOLING_TYPES,
            label: 'pooling_type — pooling для embedding/rerank',
            help: 'Имеет смысл только для embedding/rerank-моделей.'
        },
        {
            key: 'rope_scaling_type', type: 'enum', options: ROPE_SCALING,
            label: 'rope_scaling_type — масштабирование RoPE',
            help: 'linear/yarn/longrope позволяют раздвинуть окно выше обученного. yarn требует параметров ниже.'
        },
        {
            key: 'rope_freq_base', type: 'float', min: 0.0001, placeholder: 'например 10000',
            label: 'rope_freq_base',
            help: 'Базовая частота RoPE. Пусто = из GGUF.'
        },
        {
            key: 'rope_freq_scale', type: 'float', min: 0,
            label: 'rope_freq_scale',
            help: 'Масштаб частот RoPE (для linear scaling). Пусто = из GGUF.'
        },
        {
            key: 'yarn_ext_factor', type: 'float', min: 0, group: 'yarn',
            label: 'yarn_ext_factor',
            help: 'YaRN: множитель «extrapolation». Стандартное значение 1.0.'
        },
        {
            key: 'yarn_attn_factor', type: 'float', min: 0, group: 'yarn',
            label: 'yarn_attn_factor',
            help: 'YaRN: множитель attention. Для большинства моделей 1.0 (для старых Llama — 1.0/0.1·ln(orig)).'
        },
        {
            key: 'yarn_beta_fast', type: 'float', min: 0, group: 'yarn',
            label: 'yarn_beta_fast',
            help: 'YaRN: граница «быстрого» затухания (обычно 32).'
        },
        {
            key: 'yarn_beta_slow', type: 'float', min: 0, group: 'yarn',
            label: 'yarn_beta_slow',
            help: 'YaRN: граница «медленного» затухания (обычно 1).'
        },
        {
            key: 'yarn_orig_ctx', type: 'int', min: 0, group: 'yarn',
            label: 'yarn_orig_ctx — обученное окно модели',
            help: 'YaRN: исходное (обученное) окно, относительно которого считается масштаб. Пусто = из GGUF.'
        }
    ];

    // Enum-допустимые значения (для валидации до отправки; сервер проверит ещё раз).
    const ENUM_VALUES = {
        load_mode: ['auto', 'none', 'off', 'mmap', 'mlock', 'mmap_mlock', 'mmap+mlock', 'direct_io', 'direct'],
        ctx_type: ['default'],
        pooling_type: ['none', 'mean', 'cls', 'last', 'rank'],
        rope_scaling_type: ['none', 'linear', 'yarn', 'longrope']
    };

    function esc(v) {
        return String(v === null || v === undefined ? '' : v)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;');
    }

    function num(v) {
        return (typeof v === 'number' && isFinite(v)) ? String(v) : '';
    }

    // inputId — стабильный id: по нему read/validate находят поле. Ключи
    // snake_case (как в API), поэтому заменяем '_' на '-'.
    function inputId(key) {
        return 'wizAdv_' + String(key).replace(/_/g, '-');
    }

    function renderField(f, values) {
        const cur = values ? values[f.key] : undefined;
        let control = '';
        if (f.type === 'enum') {
            control = '<select id="' + inputId(f.key) + '">' +
                f.options.map(o => '<option value="' + esc(o.value) + '"' +
                    ((cur !== undefined && cur !== null && String(cur) === o.value) ? ' selected' : '') +
                    '>' + esc(tr(o.labelKey, o.label)) + '</option>').join('') +
                '</select>';
        } else if (f.type === 'bool3') {
            const stateVal = (cur === undefined || cur === null) ? '' : (cur ? 'on' : 'off');
            control = '<select id="' + inputId(f.key) + '">' +
                BOOL3.map(o => '<option value="' + o.value + '"' +
                    (stateVal === o.value ? ' selected' : '') + '>' + esc(tr(o.labelKey, o.label)) + '</option>').join('') +
                '</select>';
        } else {
            const minAttr = (f.min !== undefined) ? ' min="' + f.min + '"' : '';
            const stepAttr = (f.type === 'float') ? ' step="any"' : ' step="1"';
            const ph = f.placeholder ? tr('advanced.' + f.key + '.placeholder', f.placeholder) : '';
            control = '<input type="number" id="' + inputId(f.key) + '" value="' + esc(num(cur)) + '"' +
                minAttr + stepAttr + ' placeholder="' + esc(ph) + '">';
        }
        return '<div class="wizard-field">' +
            '<label>' + esc(tr('advanced.' + f.key + '.label', f.label)) + '</label>' +
            control +
            '<div class="ctx-help">' + esc(tr('advanced.' + f.key + '.help', f.help)) + '</div>' +
            '</div>';
    }

    function render(container, values) {
        if (!container) { return; }
        const vals = (values && typeof values === 'object') ? values : {};
        const groups = [
            { titleKey: 'advanced.group.main', title: 'Расширенные параметры llama.cpp', fields: FIELDS.filter(f => !f.group) },
            { titleKey: 'advanced.group.rope', title: 'RoPE / YaRN (только при rope_scaling_type = yarn/linear)', fields: FIELDS.filter(f => f.group === 'yarn') }
        ];
        let html = '<div class="wizard-field">' +
            '<div class="ctx-help">' + esc(tr('advanced.render.intro',
                'Настройки применяются при следующей загрузке модели и по кнопке «Применить (reload)». ' +
                'Пустое поле = не задано: действует дефолт llama.cpp. Оставьте все поля пустыми, чтобы вернуть дефолты.')) + '</div>' +
            '</div>';
        groups.forEach(g => {
            html += '<div class="wizard-field"><label>' + esc(tr(g.titleKey, g.title)) + '</label></div>' +
                g.fields.map(f => renderField(f, vals)).join('');
        });
        container.innerHTML = html;
    }

    function readInput(f, root) {
        const el = root.querySelector('#' + inputId(f.key));
        if (!el) { return { present: false }; }
        const raw = (el.value === null || el.value === undefined) ? '' : String(el.value).trim();
        if (raw === '') { return { present: false }; }
        if (f.type === 'enum') { return { present: true, value: raw }; }
        if (f.type === 'bool3') { return { present: true, value: raw === 'on' }; }
        const parsed = (f.type === 'int') ? parseInt(raw, 10) : parseFloat(raw);
        return { present: true, value: parsed, badType: !isFinite(parsed) };
    }

    function read(root) {
        const out = {};
        if (!root) { return out; }
        FIELDS.forEach(f => {
            const r = readInput(f, root);
            if (r.present && !r.badType) { out[f.key] = r.value; }
        });
        return out;
    }

    function validate(values) {
        if (values === null || values === undefined) {
            return { ok: true };
        }
        if (typeof values !== 'object' || Array.isArray(values)) {
            return { ok: false, error: tr('advanced.error.object', 'advanced должен быть объектом') };
        }
        for (const f of FIELDS) {
            if (!Object.prototype.hasOwnProperty.call(values, f.key)) { continue; }
            const v = values[f.key];
            if (f.type === 'bool3') {
                if (typeof v !== 'boolean') {
                    return { ok: false, error: tr('advanced.error.bool', '{field}: ожидалось true/false', { field: f.key }) };
                }
                continue;
            }
            if (f.type === 'enum') {
                const allowed = ENUM_VALUES[f.key] || [];
                if (allowed.indexOf(String(v)) === -1) {
                    return { ok: false, error: tr('advanced.error.enum', '{field}: допустимые значения {allowed}', {
                        field: f.key, allowed: allowed.join('/')
                    }) };
                }
                continue;
            }
            if (typeof v !== 'number' || !isFinite(v)) {
                return { ok: false, error: tr('advanced.error.number', '{field}: ожидалось число', { field: f.key }) };
            }
            if (f.type === 'int' && Math.floor(v) !== v) {
                return { ok: false, error: tr('advanced.error.integer', '{field}: ожидалось целое число', { field: f.key }) };
            }
            if (f.min !== undefined && v < f.min) {
                return { ok: false, error: tr('advanced.error.min', '{field}: минимум {min}', { field: f.key, min: f.min }) };
            }
        }
        return { ok: true };
    }

    window.CppWorkerAdvanced = { FIELDS, render, read, validate };
})();
