/**
 * R909 sessions table — Query-страница активных сессий.
 *
 * Legacy fetchSessions() продолжает работать для дашборда/остальных страниц,
 * но на открытой странице «Сессии» источником является один Query
 * ['sessions','list']. Query-компонент обновляет tbody, dashboard-метрики и
 * зеркалит data.sessions для ещё не мигрированного дашборда. Поиск остаётся
 * DOM-фильтром (он живёт в legacy-слушателе #sessionSearch); после каждого
 * commit компонент повторно применяет текущее значение поиска.
 */
import { Fragment } from 'preact';
import { useEffect, useLayoutEffect } from 'preact/hooks';
import { useQuery } from '@tanstack/preact-query';
import {
    markQueryError,
    markQueryFresh,
    pageQueryEnabled,
    refreshIntervalFor,
    usePageQuery,
} from '../runtime.js';

const t = (key, vars) => {
    try {
        if (window.I18N && typeof window.I18N.t === 'function') {
            return window.I18N.t(key, vars);
        }
    } catch (e) { /* keep the key */ }
    return key;
};

const setText = (id, value) => {
    const el = document.getElementById(id);
    if (el) el.textContent = String(value);
};

const messageRow = (text) => (
    <tr>
        <td colSpan="8" className="loading-cell">{text}</td>
    </tr>
);

export default function SessionsTable() {
    const runtime = usePageQuery('sessions');
    const interval = refreshIntervalFor(runtime);
    const statsQuery = useQuery({
        queryKey: ['sessions', 'list'],
        queryFn: () => window.Api.sessions(),
        enabled: pageQueryEnabled(runtime),
        refetchInterval: interval,
        refetchIntervalInBackground: false,
        retry: 1,
    });

    const stats = statsQuery.data;
    const sessions = stats && Array.isArray(stats.sessions) ? stats.sessions : [];

    useEffect(() => {
        if (!stats) return;
        const totalRequests = sessions.reduce((sum, s) => sum + (Number(s.requestCount) || 0), 0);
        setText('totalSessions', sessions.length);
        setText('sessionRate', totalRequests + ' ' + t('app.requests'));
        // Дашборд ещё читает legacy data.sessions. Пока он не переведён на
        // Query, зеркалим актуальный снимок, чтобы при переходе вкладки не
        // показывать устаревшее число сессий.
        try {
            if (window.App && window.App.context && window.App.context.data) {
                window.App.context.data.sessions = sessions;
            }
        } catch (e) { /* legacy shell недоступен — не критично */ }
    }, [stats]);

    useEffect(() => {
        markQueryFresh(statsQuery.dataUpdatedAt);
    }, [statsQuery.dataUpdatedAt]);
    useEffect(() => {
        markQueryError(statsQuery.error);
    }, [statsQuery.error]);

    // #sessionSearch обрабатывается legacy-слушателем (filterSessions). При
    // новом снимке Query строки пересоздаются/обновляются — повторяем фильтр,
    // иначе скрытые строки снова стали бы видимыми.
    useLayoutEffect(() => {
        const input = document.getElementById('sessionSearch');
        const query = String(input ? input.value : '').trim().toLowerCase();
        const rows = document.querySelectorAll('#sessionsTableBody tr[data-session-id]');
        rows.forEach((row) => {
            row.style.display = (!query || row.textContent.toLowerCase().indexOf(query) !== -1)
                ? '' : 'none';
        });
    }, [stats, runtime.active, runtime.revision]);

    if (statsQuery.error && !stats) {
        return messageRow(t('common.error') + ': ' + String(statsQuery.error.message || statsQuery.error));
    }
    if (!stats) {
        return messageRow(t('common.loading'));
    }
    if (!sessions.length) {
        return messageRow(t('sessions.no_sessions'));
    }

    const rowHtml = window.Renderers && typeof window.Renderers.sessionRow === 'function'
        ? window.Renderers.sessionRow
        : null;
    if (!rowHtml) {
        return messageRow(t('common.error'));
    }

    return (
        <Fragment>
            {sessions.map((session, index) => {
                const id = String((session && session.id) || ('__index_' + index));
                return (
                    <tr
                        key={id}
                        data-session-id={id}
                        dangerouslySetInnerHTML={{ __html: rowHtml(session) }}
                    />
                );
            })}
        </Fragment>
    );
}
