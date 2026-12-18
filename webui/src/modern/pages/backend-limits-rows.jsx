/**
 * R909 stage 3 — keyed-таблица лимитов бэкендов (страница «Настройки»).
 *
 * AppModels по-прежнему отдаёт данные и сохраняет значения (saveBackendLimits
 * читает .backend-limit-input). Остров держит строки по key = backend id и
 * локальные правки оператора: auto-refresh не возвращает поле к серверному
 * значению и не требует RefreshGuard.
 */
import { Fragment } from 'preact';
import { useEffect, useState } from 'preact/hooks';

function useBackends(store) {
    const [backends, setBackends] = useState(() => store.getBackends());
    useEffect(() => {
        let alive = true;
        const sync = () => { if (alive) setBackends(store.getBackends()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return backends;
}

function tr(key, fallback) {
    try {
        if (window.I18N && typeof window.I18N.t === 'function') {
            const value = window.I18N.t(key);
            if (value && value !== key) return value;
        }
    } catch (e) { /* i18n не критичен */ }
    return fallback;
}

function sourceLabel(src) {
    if (!src) return '';
    const fallback = {
        model_slots: 'слоты модели',
        model_slots_unknown: 'слоты неизвестны',
        operator: 'лимит оператора',
        node: 'заявка узла',
        static: 'конфиг',
    }[src] || src;
    return tr('settings.capacity_source.' + src, fallback);
}

function serverValue(backend, type) {
    if (type === 'maxConcurrent') {
        const v = (backend.runtimeMaxConcurrentRequests !== undefined && backend.runtimeMaxConcurrentRequests !== null)
            ? backend.runtimeMaxConcurrentRequests
            : backend.maxConcurrentRequests;
        return (v === undefined || v === null) ? '0' : String(v);
    }
    return String(backend.maxModels || 0);
}

function rowKey(backend, type) {
    return String(backend && backend.id || '') + '|' + type;
}

export default function BackendLimitsRows({ store }) {
    const backends = useBackends(store);
    const [overrides, setOverrides] = useState({});

    if (!backends.length) {
        return (
            <tr>
                <td colSpan="7" className="loading-cell">{tr('common.loading', 'Loading...')}</td>
            </tr>
        );
    }

    function setValue(backend, type, value) {
        const key = rowKey(backend, type);
        setOverrides(function (prev) {
            const next = Object.assign({}, prev);
            next[key] = String(value);
            return next;
        });
    }

    function valueOf(backend, type) {
        const key = rowKey(backend, type);
        return Object.prototype.hasOwnProperty.call(overrides, key)
            ? overrides[key]
            : serverValue(backend, type);
    }

    return (
        <Fragment>
            {backends.map(function (b) {
                const id = String(b && b.id || '');
                const effective = (b.effectiveMaxConcurrentRequests !== undefined && b.effectiveMaxConcurrentRequests !== null)
                    ? b.effectiveMaxConcurrentRequests
                    : (b.maxConcurrentRequests || 0);
                const slots = b.runtimeModelSlots || 0;
                const source = sourceLabel(b.maxConcurrentRequestsSource || '');
                const title = 'Модель держит ' + (slots || '?') + ' слотов; балансер пропускает ' + effective +
                    (source ? ' (' + source + ')' : '') + '.' +
                    (slots > 0 && effective < slots
                        ? ' Потенциал раскрыт не полностью: увеличьте лимит балансера или проверьте, что слоты модели учитываются.'
                        : '');
                const statusClass = b.status === 'healthy' ? 'badge-success'
                    : (b.status === 'warning' ? 'badge-warning' : 'badge-error');
                const statusText = b.status || tr('common.unknown', 'Unknown');
                return (
                    <tr key={id}>
                        <td><strong>{id || '-'}</strong></td>
                        <td>
                            {String(b.host || '-')}
                            {b.agentPort ? (
                                <div style={{ color: 'var(--text-muted)', fontSize: 'var(--font-size-xs)' }}>
                                    agent :{String(b.agentPort)}
                                </div>
                            ) : null}
                        </td>
                        <td>{slots || '—'}</td>
                        <td>
                            <input
                                type="number"
                                className="form-control backend-limit-input"
                                data-backend-id={id}
                                data-limit-type="maxConcurrent"
                                value={valueOf(b, 'maxConcurrent')}
                                min="0"
                                style={{ width: '100px' }}
                                placeholder="0 = авто"
                                title="Лимит допуска балансера. 0 = автоматически по слотам модели. Применяется сразу, без перезагрузки модели."
                                onInput={function (ev) { setValue(b, 'maxConcurrent', ev.currentTarget.value); }}
                            />
                        </td>
                        <td title={title}>
                            <span style={(slots > 0 && effective < slots)
                                ? { color: 'var(--warning,#e0a030)', fontWeight: 600 } : null}
                            >{effective}</span>
                            {source ? (
                                <span style={{ color: 'var(--text-muted)', fontSize: 'var(--font-size-xs)' }}>
                                    {' '}({source})
                                </span>
                            ) : null}
                        </td>
                        <td>
                            <input
                                type="number"
                                className="form-control backend-limit-input"
                                data-backend-id={id}
                                data-limit-type="maxModels"
                                value={valueOf(b, 'maxModels')}
                                min="0"
                                style={{ width: '100px' }}
                                onInput={function (ev) { setValue(b, 'maxModels', ev.currentTarget.value); }}
                            />
                        </td>
                        <td><span className={'badge ' + statusClass}>{statusText}</span></td>
                    </tr>
                );
            })}
        </Fragment>
    );
}
