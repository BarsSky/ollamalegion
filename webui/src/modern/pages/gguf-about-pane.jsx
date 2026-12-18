// GGUF About pane — R909 follow-up: keyed detail pane.
//
// The legacy renderer still builds the header/tabs and the individual About
// section HTML, but the persistent shell below owns the panel root. Auto-refresh
// updates the store; keyed section wrappers keep their DOM nodes across updates,
// and switching tabs unmounts this shell before the legacy detail renderer takes
// over again.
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

function Section({ section }) {
    return (
        <div
            key={section.key}
            data-gguf-about-key={section.key}
            dangerouslySetInnerHTML={{ __html: section.html || '' }}
        />
    );
}

export default function GgufAboutPane({ store }) {
    const data = useStoreState(store);
    if (!data) return null;
    const left = Array.isArray(data.left) ? data.left : [];
    const right = Array.isArray(data.right) ? data.right : [];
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
                <div className="gguf-about-grid">
                    <div>
                        {left.map(function (section) {
                            return <Section key={section.key} section={section} />;
                        })}
                    </div>
                    <div>
                        {right.map(function (section) {
                            return <Section key={section.key} section={section} />;
                        })}
                    </div>
                </div>
                {data.accessHtml ? (
                    <div
                        key="access"
                        data-gguf-about-key="access"
                        dangerouslySetInnerHTML={{ __html: data.accessHtml }}
                    />
                ) : null}
            </div>
        </Fragment>
    );
}
