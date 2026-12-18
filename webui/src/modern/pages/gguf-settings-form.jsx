/**
 * R909 stage 3 — keyed-секции и keyed-строки формы настроек GGUF-бэкенда.
 *
 * Legacy-модуль по-прежнему собирает HTML формы (включая collapseSections), но
 * вставляет его не через innerHTML, а в стор. Компонент разбирает
 * верхнеуровневые <details data-acc="N">, а внутри — прямых детей
 * .gguf-acc-body (обычно .form-row) и держит их DOM-узлы стабильными. Статус
 * загрузки/ошибки живёт отдельно и не уничтожает уже показанную форму.
 */
import { Fragment } from 'preact';
import { useEffect, useState } from 'preact/hooks';

function useStoreState(store) {
    const [state, setState] = useState(() => store.getState());
    useEffect(() => {
        let alive = true;
        const sync = () => { if (alive) setState(store.getState()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return state;
}

function childKey(el, idx) {
    if (!el) return 'part-' + idx;
    if (el.id) return 'id:' + el.id;
    const withId = el.querySelector ? el.querySelector('[id]') : null;
    if (withId && withId.id) return 'id:' + withId.id;
    const cls = String(el.className || '').trim().split(/\s+/).filter(Boolean)[0] || el.tagName.toLowerCase();
    return 'class:' + cls + ':' + idx;
}

function parseSections(html) {
    if (!html || typeof document === 'undefined') return [];
    const tpl = document.createElement('template');
    tpl.innerHTML = String(html);
    const used = {};
    return Array.from(tpl.content.children).map(function (el, idx) {
        const sectionKey = el.getAttribute('data-acc') || el.id || ('section-' + idx);
        if (el.tagName === 'DETAILS') {
            const children = Array.from(el.children);
            const summary = children.filter(function (c) { return c.tagName === 'SUMMARY'; })[0] || null;
            const body = children.filter(function (c) { return c.classList.contains('gguf-acc-body'); })[0] || null;
            const parts = (body ? Array.from(body.children) : []).map(function (child, j) {
                let key = childKey(child, j);
                if (used[key]) key += ':' + j;
                used[key] = true;
                return { key: key, html: child.outerHTML };
            });
            return {
                key: sectionKey,
                kind: 'details',
                open: el.hasAttribute('open'),
                summaryHtml: summary ? summary.innerHTML : '',
                parts: parts,
            };
        }
        return {
            key: sectionKey,
            kind: 'raw',
            html: el.outerHTML,
        };
    });
}

export default function GgufSettingsForm({ store }) {
    const state = useStoreState(store);
    const sections = parseSections(state.formHtml);
    return (
        <Fragment>
            {state.statusHtml ? (
                <div
                    key="status"
                    data-gguf-settings-status="1"
                    dangerouslySetInnerHTML={{ __html: state.statusHtml }}
                />
            ) : null}
            {sections.map(function (section) {
                if (section.kind === 'details') {
                    return (
                        <details
                            key={'section:' + section.key}
                            className="gguf-acc"
                            data-acc={section.key}
                            data-gguf-keyed-section={section.key}
                            open={section.open}
                        >
                            <summary
                                className="gguf-acc-summary"
                                dangerouslySetInnerHTML={{ __html: section.summaryHtml }}
                            />
                            <div className="gguf-acc-body">
                                {section.parts.map(function (part) {
                                    return (
                                        <div
                                            key={'part:' + part.key}
                                            data-gguf-keyed-part={part.key}
                                            dangerouslySetInnerHTML={{ __html: part.html }}
                                        />
                                    );
                                })}
                            </div>
                        </details>
                    );
                }
                return (
                    <div
                        key={'section:' + section.key}
                        data-gguf-keyed-section={section.key}
                        dangerouslySetInnerHTML={{ __html: section.html }}
                    />
                );
            })}
        </Fragment>
    );
}
