/**
 * R909 stage 3 — keyed-список моделей AutoTune.
 *
 * AutoTuneSettings по-прежнему загружает конфиг/модели и сохраняет значения
 * (saveConfig читает .autotune-per-model-override). Остров держит строки по key =
 * имя модели и локальный выбор оператора: авто-обновление больше не возвращает
 * select к серверному значению и не требует RefreshGuard.
 */
import { Fragment } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';

function useSnapshot(store) {
    const [snapshot, setSnapshot] = useState(() => store.getSnapshot());
    useEffect(() => {
        let alive = true;
        const sync = () => { if (alive) setSnapshot(store.getSnapshot()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return snapshot;
}

function readDraftR909() {
    try {
        if (window.UIState && typeof window.UIState.getJSON === 'function') {
            const d = window.UIState.getJSON('autotune.draft', null);
            if (d && typeof d === 'object' && !Array.isArray(d)) return d;
        }
    } catch (e) { /* UI-состояние не критично */ }
    return {};
}

function writeDraftR909(overrides) {
    try {
        if (!window.UIState) return;
        if (overrides && Object.keys(overrides).length) {
            if (typeof window.UIState.setJSON === 'function') {
                window.UIState.setJSON('autotune.draft', overrides);
            }
        } else if (typeof window.UIState.remove === 'function') {
            window.UIState.remove('autotune.draft');
        }
    } catch (e) { /* UI-состояние не критично */ }
}

function serverValue(config, name) {
    const per = (config && config.perModel) || {};
    if (!Object.prototype.hasOwnProperty.call(per, name)) return 'null';
    const value = per[name];
    return value === null ? 'null' : String(value);
}

export default function AutotunePerModelList({ store }) {
    const snapshot = useSnapshot(store);
    const [overrides, setOverrides] = useState(() => readDraftR909());
    const initialResetVersion = useRef(snapshot.resetVersion || 0);
    const models = snapshot.models || [];
    const config = snapshot.config || { globalEnabled: true, perModel: {} };

    useEffect(function () {
        writeDraftR909(overrides);
    }, [overrides]);

    useEffect(function () {
        const version = snapshot.resetVersion || 0;
        if (initialResetVersion.current === version) return;
        initialResetVersion.current = version;
        setOverrides({});
    }, [snapshot.resetVersion]);

    if (!models.length) {
        return <div className="hint">No models loaded yet. Start a model or wait for metrics poller to refresh.</div>;
    }
    return (
        <Fragment>
            {models.map(function (name) {
                const chosen = Object.prototype.hasOwnProperty.call(overrides, name)
                    ? overrides[name]
                    : serverValue(config, name);
                const inherited = chosen === 'null';
                const hint = inherited
                    ? '(inherit global: ' + (config.globalEnabled ? 'ON' : 'OFF') + ')'
                    : '(explicit: ' + (chosen === 'true' ? 'ON' : 'OFF') + ')';
                return (
                    <div key={name} className="autotune-per-model-item" data-model={name}>
                        <span className="model-name">{name}</span>
                        <div className="override-toggle">
                            <span className="hint">{hint}</span>
                            <select
                                className="autotune-per-model-override"
                                data-model={name}
                                value={chosen}
                                onChange={function (ev) {
                                    const value = String(ev.currentTarget.value);
                                    setOverrides(function (prev) {
                                        const next = Object.assign({}, prev);
                                        next[name] = value;
                                        return next;
                                    });
                                }}
                            >
                                <option value="null">inherit</option>
                                <option value="true">ON</option>
                                <option value="false">OFF</option>
                            </select>
                        </div>
                    </div>
                );
            })}
        </Fragment>
    );
}
