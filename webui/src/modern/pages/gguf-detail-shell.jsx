// GGUF detail shell — R909 follow-up: persistent keyed detail panes.
//
// The shell owns #ggufDetailPanel while a migrated pane is active. Auto-refresh
// updates the store instead of replacing the panel HTML, so the chrome and
// keyed section nodes survive. Supported layouts:
//   - `about`: two-column About grid with keyed donor/gpu/host/worker/models
//     blocks plus the client-access block;
//   - generic `sections`: top-level keyed blocks (used by Downloads and future
//     list panes).
// Switching to an unmigrated pane unmounts this shell before the legacy
// renderer writes its markup.
import { Fragment } from 'preact';
import { useEffect, useState } from 'preact/hooks';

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
                {about ? (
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
