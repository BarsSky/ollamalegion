// GGUF detail shell — R909 follow-up: persistent keyed detail panes.
//
// The shell owns #ggufDetailPanel while a migrated pane is active. Auto-refresh
// updates the store instead of replacing the panel HTML, so the chrome and
// keyed section nodes survive. Supported layouts:
//   - `about`: two-column About grid with keyed donor/gpu/host/worker/models
//     blocks plus the client-access block;
//   - `models` / `loaded`: keyed model cards with stable model-params hosts;
//     live read-only blocks/hints in the editor are refreshed in place;
//   - generic `sections`: top-level keyed blocks (used by Downloads and future
//     list panes).
// Switching to an unmigrated pane unmounts this shell before the legacy
// renderer writes its markup.
import { Fragment } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';

const MODEL_OPEN_UI_KEY = 'gguf.modelCardsOpen';

function readModelOpenMap() {
    try {
        const ui = typeof window !== 'undefined' ? window.UIState : null;
        const value = ui && typeof ui.getJSON === 'function'
            ? ui.getJSON(MODEL_OPEN_UI_KEY, null) : null;
        return value && typeof value === 'object' && !Array.isArray(value) ? value : {};
    } catch (e) {
        return {};
    }
}

function writeModelOpenMap(map) {
    try {
        const ui = typeof window !== 'undefined' ? window.UIState : null;
        if (!ui) return;
        if (map && Object.keys(map).length) {
            if (typeof ui.setJSON === 'function') ui.setJSON(MODEL_OPEN_UI_KEY, map);
        } else if (typeof ui.remove === 'function') {
            ui.remove(MODEL_OPEN_UI_KEY);
        }
    } catch (e) { /* UI-state is best-effort */ }
}

// syncLiveModelParams — обновляет только read-only блоки редактора
// (действующие значения, расширенные requested-факты и подсказки «сейчас»),
// не заменяя форму профиля и её input-узлы. Так загруженная модель видит
// свежие runtime-факты, а набранное оператором не теряется.
function syncLiveModelParams(host, html) {
    if (!host || !html || typeof document === 'undefined') return;
    try {
        const tpl = document.createElement('template');
        tpl.innerHTML = html;
        ['active', 'advanced'].forEach(function (name) {
            const fresh = tpl.content.querySelector('[data-mp-block="' + name + '"]');
            const current = host.querySelector('[data-mp-block="' + name + '"]');
            if (!fresh) {
                if (current) current.remove();
                return;
            }
            if (!current) {
                const editor = host.querySelector('.gguf-mp-editor');
                if (!editor) return;
                const form = host.querySelector('[data-mp-block="form"]');
                if (form && form.parentNode === editor) editor.insertBefore(fresh, form);
                else editor.appendChild(fresh);
                return;
            }
            if (fresh.outerHTML !== current.outerHTML) current.replaceWith(fresh);
        });
        const currentForm = host.querySelector('[data-mp-block="form"]');
        const freshForm = tpl.content.querySelector('[data-mp-block="form"]');
        if (!currentForm || !freshForm) return;
        const fields = currentForm.querySelectorAll('input[data-field]');
        Array.prototype.forEach.call(fields, function (input) {
            const field = input.getAttribute('data-field');
            if (!field) return;
            const freshInput = freshForm.querySelector('input[data-field="' + field + '"]');
            if (!freshInput) return;
            const currentRow = input.closest ? input.closest('tr') : null;
            const freshRow = freshInput.closest ? freshInput.closest('tr') : null;
            if (!currentRow || !freshRow) return;
            const freshHint = freshRow.querySelector('.gguf-mp-fact');
            const currentHint = currentRow.querySelector('.gguf-mp-fact');
            if (!freshHint) {
                if (currentHint) currentHint.remove();
                return;
            }
            if (currentHint) {
                if (freshHint.outerHTML !== currentHint.outerHTML) currentHint.replaceWith(freshHint);
                return;
            }
            const cell = currentRow.querySelector('.gguf-mp-input');
            if (cell) cell.appendChild(freshHint);
        });
    } catch (e) { /* DOM shell is best-effort; inputs stay untouched */ }
}

function ModelParamsHost({ html }) {
    const hostRef = useRef(null);
    const injected = useRef(false);
    useEffect(function () {
        if (!hostRef.current) return;
        if (!injected.current) {
            injected.current = true;
            hostRef.current.innerHTML = html || '';
            // Restored-open details get no summary click, so hydrate here too.
            try {
                if (hostRef.current.closest && hostRef.current.closest('details[open]')) {
                    const M = typeof window !== 'undefined' ? window.GgufModule : null;
                    if (M && typeof M.hydrateOnOpen === 'function') M.hydrateOnOpen(hostRef.current);
                }
            } catch (e) { /* hydration is best-effort; first open retries */ }
            return;
        }
        syncLiveModelParams(hostRef.current, html);
    }, [html]);
    return <div className="gguf-mp-host" data-gguf-mp-host="1" ref={hostRef} />;
}

function modelOpenId(prefix, backendId, name) {
    return String(prefix || '') + '|' + String(backendId || '') + '|' + String(name || '');
}

function ParamsDetails({ openId, name, summaryHtml, editorHtml }) {
    const detailsRef = useRef(null);
    const [open, setOpen] = useState(function () { return !!readModelOpenMap()[openId]; });
    useEffect(function () {
        if (!open || !detailsRef.current) return;
        try {
            const M = typeof window !== 'undefined' ? window.GgufModule : null;
            if (M && typeof M.hydrateOnOpen === 'function') M.hydrateOnOpen(detailsRef.current);
        } catch (e) { /* hydration retries on first open */ }
    }, [open]);
    function onToggle(ev) {
        const next = !!(ev && ev.currentTarget && ev.currentTarget.open);
        if (next === open) return;
        setOpen(next);
        const map = readModelOpenMap();
        if (next) map[openId] = true;
        else delete map[openId];
        writeModelOpenMap(map);
    }
    return (
        <details
            className="gguf-mp-acc"
            data-model-acc={name}
            open={open}
            onToggle={onToggle}
            ref={detailsRef}
        >
            <summary
                className="gguf-mp-summary"
                dangerouslySetInnerHTML={{ __html: summaryHtml || '' }}
            />
            <ModelParamsHost html={editorHtml} />
        </details>
    );
}

function ModelCard({ card, backendId }) {
    return (
        <div className="gguf-local-card" data-gguf-model-key={card.key}>
            <div className="gguf-local-icon"><i className="fas fa-cube" /></div>
            <div
                className="gguf-local-info"
                dangerouslySetInnerHTML={{ __html: card.infoHtml || '' }}
            />
            <div
                className="gguf-local-actions"
                style={{ display: 'flex', gap: '6px', flexWrap: 'wrap' }}
                dangerouslySetInnerHTML={{ __html: card.actionsHtml || '' }}
            />
            <ParamsDetails
                openId={modelOpenId('models', backendId, card.name)}
                name={card.name}
                summaryHtml={card.summaryHtml}
                editorHtml={card.editorHtml}
            />
        </div>
    );
}

function LoadedModelCard({ card, backendId }) {
    return (
        <div className="gguf-loaded-model-item" data-gguf-model-key={card.key}>
            <div
                style={{ display: 'contents' }}
                dangerouslySetInnerHTML={{ __html: card.bodyHtml || '' }}
            />
            <ParamsDetails
                openId={modelOpenId('loaded', backendId, card.name)}
                name={card.name}
                summaryHtml={card.summaryHtml}
                editorHtml={card.editorHtml}
            />
        </div>
    );
}

function useStoreState(store) {
    const [state, setState] = useState(function () { return store.getState(); });
    useEffect(function () {
        let alive = true;
        const sync = function () { if (alive) setState(store.getState()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return function () {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return state;
}

function KeyedBlock({ section, attribute }) {
    const props = {
        key: section.key,
        'data-gguf-detail-key': section.key,
        dangerouslySetInnerHTML: { __html: section.html || '' },
    };
    props[attribute] = section.key;
    return <div {...props} />;
}

export default function GgufDetailShell({ store }) {
    const data = useStoreState(store);
    useEffect(function () {
        if (!data || data.pane !== 'settings') return;
        try {
            const M = typeof window !== 'undefined' ? window.GgufModule : null;
            if (M && typeof M.afterModernSettingsMountR910 === 'function') {
                M.afterModernSettingsMountR910();
            }
        } catch (e) { /* settings init is best-effort; legacy loaders stay usable */ }
    }, [data]);
    useEffect(function () {
        if (!data || data.pane !== 'profiles') return;
        try {
            const M = typeof window !== 'undefined' ? window.GgufModule : null;
            if (M && typeof M.afterModernProfilesMountR1104 === 'function') {
                M.afterModernProfilesMountR1104();
            }
        } catch (e) { /* profiles init is best-effort; async cache restores on next tick */ }
    }, [data]);
    if (!data) return null;
    const settingsPane = data.pane === 'settings';
    const about = data.pane === 'about' && data.about ? data.about : null;
    const modelsPane = data.pane === 'models';
    const modelCards = modelsPane && Array.isArray(data.cards) ? data.cards : null;
    const noteHtml = modelsPane ? (data.noteHtml || '') : '';
    const emptyHtml = modelsPane ? (data.emptyHtml || '') : '';
    const loadedPane = data.pane === 'loaded';
    const loadedCards = loadedPane && Array.isArray(data.cards) ? data.cards : null;
    const loadedEmptyHtml = loadedPane ? (data.emptyHtml || '') : '';
    const sections = Array.isArray(data.sections) ? data.sections : [];
    const left = about && Array.isArray(about.left) ? about.left : [];
    const right = about && Array.isArray(about.right) ? about.right : [];
    return (
        <Fragment>
            <div
                key="header"
                data-gguf-keyed-header="1"
                dangerouslySetInnerHTML={{ __html: data.headerHtml || '' }}
            />
            <div
                key="tabs"
                data-gguf-keyed-tabs="1"
                dangerouslySetInnerHTML={{ __html: data.tabsHtml || '' }}
            />
            <div id="ggufDetailContent" className="gguf-detail-content">
                {data.search ? (
                    <div key="hf-search" className="gguf-search-form">
                        <div className="gguf-search-row">
                            <input
                                type="text"
                                id="ggufHfDetailSearch"
                                data-focus-key="hf-search"
                                className="form-control gguf-search-input"
                                value={data.search.query || ''}
                                placeholder={data.search.placeholder || ''}
                            />
                            <button className="btn btn-primary" id="ggufHfDetailSearchBtn">
                                {data.search.label || ''}
                            </button>
                        </div>
                    </div>
                ) : null}
                {settingsPane ? (
                    <div
                        key="settings"
                        data-gguf-detail-key="settings"
                        dangerouslySetInnerHTML={{ __html: data.settingsHtml || '' }}
                    />
                ) : modelCards ? (
                    <Fragment>
                        {emptyHtml ? (
                            <div
                                key="models-empty"
                                data-gguf-detail-key="empty"
                                dangerouslySetInnerHTML={{ __html: emptyHtml }}
                            />
                        ) : null}
                        {noteHtml ? (
                            <div
                                key="models-note"
                                data-gguf-detail-key="note"
                                dangerouslySetInnerHTML={{ __html: noteHtml }}
                            />
                        ) : null}
                        {modelCards.map(function (card) {
                            return (
                                <ModelCard
                                    key={(data.backendId || '') + '|' + card.key}
                                    card={card}
                                    backendId={data.backendId || ''}
                                />
                            );
                        })}
                    </Fragment>
                ) : loadedCards ? (
                    <Fragment>
                        {data.unloadingHtml ? (
                            <div
                                key="loaded-unloading"
                                data-gguf-detail-key="unloading"
                                dangerouslySetInnerHTML={{ __html: data.unloadingHtml }}
                            />
                        ) : null}
                        {data.loadingHtml ? (
                            <div
                                key="loaded-loading"
                                data-gguf-detail-key="loading"
                                dangerouslySetInnerHTML={{ __html: data.loadingHtml }}
                            />
                        ) : null}
                        {loadedEmptyHtml ? (
                            <div
                                key="loaded-empty"
                                data-gguf-detail-key="empty"
                                dangerouslySetInnerHTML={{ __html: loadedEmptyHtml }}
                            />
                        ) : null}
                        {loadedCards.map(function (card) {
                            return (
                                <LoadedModelCard
                                    key={(data.backendId || '') + '|' + card.key}
                                    card={card}
                                    backendId={data.backendId || ''}
                                />
                            );
                        })}
                    </Fragment>
                ) : about ? (
                    <Fragment>
                        <div className="gguf-about-grid">
                            <div>
                                {left.map(function (section) {
                                    return <KeyedBlock key={section.key} section={section} attribute="data-gguf-about-key" />;
                                })}
                            </div>
                            <div>
                                {right.map(function (section) {
                                    return <KeyedBlock key={section.key} section={section} attribute="data-gguf-about-key" />;
                                })}
                            </div>
                        </div>
                        {about.accessHtml ? (
                            <div
                                key="access"
                                data-gguf-detail-key="access"
                                data-gguf-about-key="access"
                                dangerouslySetInnerHTML={{ __html: about.accessHtml }}
                            />
                        ) : null}
                    </Fragment>
                ) : sections.map(function (section) {
                    return <KeyedBlock key={section.key} section={section} attribute="data-gguf-detail-key" />;
                })}
            </div>
        </Fragment>
    );
}
