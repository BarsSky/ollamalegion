/**
 * R909 agents table — вторая Query-страница (после очереди).
 *
 * Страница «Агенты» уже имеет статический каркас (три metric-card + table).
 * Preact владеет только строками tbody и обновляет числа карточек; сам каркас
 * и модалка деталей агента остаются legacy. Данные берутся не из глобального
 * data.agents, а из одного Query-ключа ['agents','stats']; legacy fetchAgents()
 * для этой страницы отключён, чтобы не было второго источника истины.
 */
import { Fragment } from 'preact';
import { useEffect } from 'preact/hooks';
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
        <td colSpan="9" className="loading-cell">{text}</td>
    </tr>
);

export default function AgentsTable() {
    const runtime = usePageQuery('agents');
    const interval = refreshIntervalFor(runtime);
    const statsQuery = useQuery({
        queryKey: ['agents', 'stats'],
        queryFn: () => window.Api.agentsStats(),
        enabled: pageQueryEnabled(runtime),
        refetchInterval: interval,
        refetchIntervalInBackground: false,
        retry: 1,
    });

    const stats = statsQuery.data;

    useEffect(() => {
        if (!stats) return;
        const total = Number(stats.totalAgents || 0);
        const healthy = Number(stats.healthyAgents || 0);
        setText('agentsTotal', total);
        setText('agentsHealthy', healthy);
        setText('agentsOffline', total - healthy);
    }, [stats]);

    useEffect(() => {
        markQueryFresh(statsQuery.dataUpdatedAt);
    }, [statsQuery.dataUpdatedAt]);
    useEffect(() => {
        markQueryError(statsQuery.error);
    }, [statsQuery.error]);

    if (statsQuery.error && !stats) {
        return messageRow(t('common.error') + ': ' + String(statsQuery.error.message || statsQuery.error));
    }
    if (!stats) {
        return messageRow(t('common.loading'));
    }

    const agents = Array.isArray(stats.agents) ? stats.agents : [];
    if (!agents.length) {
        return messageRow(t('agents.no_agents'));
    }

    const rowHtml = window.Renderers && typeof window.Renderers.agentRow === 'function'
        ? window.Renderers.agentRow
        : null;
    if (!rowHtml) {
        return messageRow(t('common.error'));
    }

    return (
        <Fragment>
            {agents.map((agent, index) => {
                const id = String((agent && agent.id) || ('__index_' + index));
                return (
                    <tr
                        key={id}
                        data-agent-id={id}
                        dangerouslySetInnerHTML={{ __html: rowHtml(agent) }}
                    />
                );
            })}
        </Fragment>
    );
}
