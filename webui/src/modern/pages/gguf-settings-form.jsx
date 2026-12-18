/**
 * R909 stage 3 — keyed-секции формы настроек GGUF-бэкенда.
 *
 * Legacy-модуль по-прежнему собирает HTML формы (включая collapseSections), но
 * вставляет его не через innerHTML, а в стор. Компонент разбирает верхнеуровневые
 * узлы (это <details class="gguf-acc" data-acc="N">), раздаёт их по key и держит
 * DOM-узлы секций стабильными. Статус загрузки/ошибки живёт отдельно и не
 * уничтожает уже показанную форму.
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

function parseSections(html) {
    if (!html || typeof document === 'undefined') return [];
    const tpl = document.createElement('template');
    tpl.innerHTML = String(html);
    return Array.from(tpl.content.children).map(function (el, idx) {
        return {
            key: el.getAttribute('data-acc') || el.id || ('section-' + idx),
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
