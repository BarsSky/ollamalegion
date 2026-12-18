/**
 * R909 stage 3 — keyed-строки реестра «горячих» настроек.
 *
 * Данные, черновики, сообщения и действия остаются в legacy SettingsRegistry;
 * компонент только владеет DOM. Каждая строка обёрнута в keyed-узел
 * (key = имя настройки), поэтому обновление другой строки не пересоздаёт поля
 * и не сбрасывает фокус/значения. Без ModernUI работает прежний swapPanel.
 */
import { Fragment } from 'preact';
import { useEffect, useState } from 'preact/hooks';

function useRevision(store) {
    const [revision, setRevision] = useState(() => store.getRevision());
    useEffect(() => {
        let alive = true;
        const sync = () => { if (alive) setRevision(store.getRevision()); };
        const unsubscribe = store.subscribe(sync);
        sync();
        return () => {
            alive = false;
            unsubscribe();
        };
    }, [store]);
    return revision;
}

export default function HotSettingsPanel({ store }) {
    const revision = useRevision(store);
    const SR = (typeof window !== 'undefined' && window.SettingsRegistry) || null;
    if (!SR || !SR.state) return null;
    const state = SR.state;
    const special = !state.loaded || state.unavailable || state.error ||
        !Array.isArray(state.settings) || state.settings.length === 0;
    if (special) {
        let html = '';
        try { html = typeof SR.renderPanel === 'function' ? SR.renderPanel() : ''; } catch (e) { html = ''; }
        return <div dangerouslySetInnerHTML={{ __html: html }} />;
    }

    let summary = '';
    try { summary = typeof SR.renderSummaries === 'function' ? SR.renderSummaries() : ''; } catch (e) { summary = ''; }
    let groups = [];
    try { groups = typeof SR.groupItems === 'function' ? SR.groupItems() : []; } catch (e) { groups = []; }

    return (
        <Fragment>
            <div key="summary" dangerouslySetInnerHTML={{ __html: summary }} />
            {groups.map(function (bucket) {
                const group = String(bucket.group || 'other');
                return (
                    <div key={'group:' + group} className="hot-settings-group" data-hot-group={group}>
                        <div dangerouslySetInnerHTML={{ __html: SR.renderGroupHeader(group) }} />
                        {bucket.items.map(function (item) {
                            const name = String(item.name || '');
                            return (
                                <div
                                    key={'row:' + name}
                                    data-modern-hot-row={name}
                                    dangerouslySetInnerHTML={{ __html: SR.renderRow(item) }}
                                />
                            );
                        })}
                    </div>
                );
            })}
        </Fragment>
    );
}
