// GGUF detail shell — R909 follow-up: persistent keyed detail panes.
//
// The shell owns #ggufDetailPanel while a migrated pane is active. Auto-refresh
// updates the store instead of replacing the panel HTML, so the chrome and
// keyed section nodes survive. Supported layouts:
//   - `about`: two-column About grid with keyed donor/gpu/host/worker/models
//     blocks plus the client-access block;
//   - `models`: note/empty + keyed model cards with stable model-params hosts;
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

function ModelParamsHost({ html }) {
    const hostRef = useRef(null);
    const injected = useRef(false);
    useEffect(function () {
        if (injected.current || !hostRef.current) return;
        injected.current = true;
        hostRef.current.innerHTML = html || '';
        // Restored-open details get no summary click, so hydrate here too.
        try {
            if (hostRef.current.closest && hostRef.current.closest('details[open]')) {
                const M = typeof window !== 'undefined' ? window.GgufModule : null;
                if (M && typeof M.hydrateOnOpen === 'function') M.hydrateOnOpen(hostRef.current);
            }
        } catch (e) { /* hydration is best-effort; first open retries */ }
    }, []);
    return <div className="gguf-mp-host" data-gguf-mp-host="1" ref={hostRef} />;
}

function ModelCard({ card, backendId }) {
    const detailsRef = useRef(null);
    const openId = String(backendId || '') + '|' + String(card.name || '');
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
            <details
                className="gguf-mp-acc"
                data-model-acc={card.name}
                open={open}
                onToggle={onToggle}
                ref={detailsRef}
            >
                <summary
                    className="gguf-mp-summary"
                    dangerouslySetInnerHTML={{ __html: card.summaryHtml || '' }}
                />
                <ModelParamsHost html={card.editorHtml} />
            </details>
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
    if (!data) return null;
    const about = data.pane === 'about' && data.about ? data.about : null;
    const modelsPane = data.pane === 'models';
    const modelCards = modelsPane && Array.isArray(data.cards) ? data.cards : null;
    const noteHtml = modelsPane ? (data.noteHtml || '') : '';
    const emptyHtml = modelsPane ? (data.emptyHtml || '') : '';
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
                {modelCards ? (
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
                            return <ModelCard key={card.key} card={card} backendId={data.backendId || ''} />;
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
