package balancer

// donor_exclusive.go — R304 (2026-10-30): донор держит ТОЛЬКО память.
//
// ДОКТРИНА ОПЕРАТОРА. «Если бэкенд становится донором, он уже не может подымать
// свои копии моделей — он становится именно донором мастера и может только
// делить память с мастером». Это не оптимизация, а смысл роли: VRAM донора
// целиком отдана слоям чужой модели через rpc-server. Своя копия на том же узле
// отнимает у мастера ровно те гигабайты, ради которых донора и назначили.
//
// ЧТО БЫЛО НЕ ТАК ДО ЭТОЙ ПРАВКИ (живой класс дефектов, не гипотеза).
// Роль donor описана в types.BackendRoleDonor как «отдаёт свою GPU через
// rpc-server», но НИ ОДИН путь выбора бэкенда её не проверял: единственным
// фильтром «этот узел не держит модель целиком» был isGroupWorkerR92 (воркер
// логического бэкенда из balancing.backendGroups[]). Роль донора и участие в
// группе — РАЗНЫЕ вещи, и вторая из них в обычном развёртывании не настроена.
//
// Следствия, которые наблюдались живьём:
//   - «второй агент вырвал модель у первого»: селектор выбирал узел, который
//     оператор только что назначил донором (или наоборот — донор продолжал
//     обслуживать копию, пока мастер грузил в его VRAM слои, и загрузка падала
//     по памяти);
//   - модель грузилась НА донор, хотя по роли он должен только отдавать память:
//     оператор видел в панели «донор», а в списке моделей — загруженную копию;
//   - перезагрузка n_ctx выбирала донора целью и тратила его VRAM впустую.
//
// ЧТО ЗДЕСЬ СДЕЛАНО. Один предикат на весь горячий путь — cannotHostModelR304:
// «узел не имеет права держать копию модели». Он объединяет воркера раскладки
// (R92) и донора (R118/R304), и его обязаны спрашивать все места выбора. Роли
// читаются из НЕИЗМЕНЯЕМОГО снимка под atomic.Pointer, а не через GetBackend:
// горячий путь уже держит p.mu.RLock, и вложенный RLock при ожидающем писателе —
// это ровно дедлок R284 (см. docs, заморозка балансера 2026-10-29).
//
// ЧЕГО ЭТО НЕ ДЕЛАЕТ. Не выгружает самовольно модель у донора и не меняет роль
// оператора. Факт «донор держит копию» (осталась с прежней роли либо загружена
// в обход) честно называется в API (donor.ownCopies) и в логе: решение выгружать
// чужую работу принимает оператор или путь загрузки, а не фоновая уборка.
// Флаг LB_DONOR_ALLOW_OWN_COPIES (по умолчанию 0) возвращает прежнее поведение
// целиком — тем же одним предикатом, чтобы «выключено» не оставляло дыр.

import (
	"sort"
	"strings"
	"time"

	"ollama-loadbalancer/internal/i18n"
	"ollama-loadbalancer/internal/settings"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// donorCopyLogR304 — ограничитель: «донор держит свою копию» не чаще раза в
// 5 минут на узел. Тик гарда раскладки — 15–20 с, без ограничителя это полотно
// одинаковых строк (класс R299).
var donorCopyLogR304 = newLogRateLimiter(5 * time.Minute)

// donorSelfDeclaredReasonR824 — машиночитаемая причина самометки донора.
//
// Значение ТО ЖЕ, что у воркера (cppbackend.DonorReasonRPCServerEnabled): это одна
// и та же причина, названная с двух сторон, и разводить два написания значило бы
// заставлять панель сопоставлять строки.
const donorSelfDeclaredReasonR824 = "rpc_server_enabled"

// donorAllowOwnCopiesR304 — оператор разрешил донорам держать свои копии.
//
// ПОЧЕМУ ФЛАГ-ИСКЛЮЧЕНИЕ, А НЕ ФЛАГ-ВОЗМОЖНОСТЬ. Доктрина — «донор только
// память», поэтому по умолчанию запрещено. Исключение нужно для одного
// практического случая: оператор ставит роль донора на узел, который продолжает
// обслуживать уже идущую работу, и хочет дожить до конца стримов без обрыва.
func donorAllowOwnCopiesR304() bool {
	if v, ok := settings.HotInt("LB_DONOR_ALLOW_OWN_COPIES"); ok {
		return v != 0
	}
	return false
}

// donorIndexR304 — неизменяемый снимок ролей раскладки.
//
// ЗАЧЕМ СНИМОК, А НЕ ЗАПРОС К p.backends. Предикат нужен в горячем пути и в
// местах, где p.mu уже удерживается на чтение. Обращение к карте без блокировки
// — гонка, а вложенный RLock — дедлок R284. Снимок снимает оба вопроса: он
// подменяется целиком (atomic.Pointer), читается без локов и не бывает
// полу-built.
type donorIndexR304 struct {
	// masterID — главный бэкенд раскладки ("" — не назначен).
	masterID string
	// donors — донор -> мастер ("" = мастер не назначен; роль уже донорская).
	donors map[string]string
	// self — R828: доноры ПО ФАКТУ: роль не donor, но у узла поднят свой
	// rpc-server, поэтому воркер отказывает в загрузке/импорте модели
	// (409 donor_cannot_host_models, reason=rpc_server_enabled).
	//
	// ЗАЧЕМ В СНИМКЕ. Тот же вопрос, что и у роли: «может ли этот узел держать
	// модель». Ответ обязан быть в горячем пути без блокировок: живой факт —
	// балансер выбрал такой узел исполнителем для food-1.5b, авто-загрузка
	// получила 409, клиент ждал 70 с и получил 503.
	self map[string]bool
	// hosts — R1120 (2026-12-25): host бэкенда в том же неизменяемом снимке.
	//
	// ЗАЧЕМ. donorServingLayersR885 считает слои по устройству RPC, сопоставляя
	// Node из device_layers с host донора. Раньше host брался через GetBackend —
	// то есть p.mu.RLock. Функция вызывается из derivedBackendGroupsFromRolesR1013
	// по цепочке isGroupWorkerR92 → cannotHostModelR304, а та почти всегда уже
	// идёт под p.mu.RLock селектора. При ожидающем писателе вложенный RLock даёт
	// ровно lock_stuck из архива 2026-12-25. Снимок убирает p.mu из горячего пути.
	hosts map[string]string
}

// isDonor — узел имеет роль донора.
func (idx *donorIndexR304) isDonor(backendID string) bool {
	if idx == nil {
		return false
	}
	_, ok := idx.donors[backendID]
	return ok
}

// isSelfDonor — R828: узел — донор по факту поднятого rpc-server.
func (idx *donorIndexR304) isSelfDonor(backendID string) bool {
	if idx == nil {
		return false
	}
	return idx.self[backendID]
}

// hostOf — host бэкенда из снимка (без p.mu). Пустая строка = неизвестен.
func (idx *donorIndexR304) hostOf(backendID string) string {
	if idx == nil {
		return ""
	}
	return idx.hosts[backendID]
}

// rebuildDonorIndexR304 — пересобрать снимок ролей.
//
// Вызывается: при смене роли (SetBackendRole), при построении реестра групп
// (старт/перезагрузка конфига) и на каждом тике гарда раскладки. Тик не лишний:
// роль может прийти из persistent-оверрайдов после старта, а забыть вызов —
// ровно тот класс «новая точка записи обошла общий путь».
func (p *Proxy) rebuildDonorIndexR304() {
	if p == nil {
		return
	}
	p.mu.RLock()
	idx := p.buildDonorIndexLockedR304()
	p.mu.RUnlock()
	p.donorIdxR304.Store(idx)
}

// buildDonorIndexLockedR304 — снимок из текущего реестра (p.mu удерживается).
//
// Детерминизм: при нескольких главных берём наименьший ID, а не «какой попался
// в карте» — иначе два одинаковых запроса подряд показывали бы разные адреса
// мастера (класс R91, пинг-понг).
func (p *Proxy) buildDonorIndexLockedR304() *donorIndexR304 {
	idx := &donorIndexR304{donors: map[string]string{}, hosts: map[string]string{}}
	masters := make([]string, 0, 1)
	for id, state := range p.backends {
		if state == nil || state.Backend == nil {
			continue
		}
		// R1202: disabled master cannot own a layout/donor set for new plans.
		if backendDisabledGloballyState(state) {
			continue
		}
		// R1120: host для donorServingLayersR885 — только из снимка, чтобы
		// вызовы под p.mu не уходили в GetBackend (вложенный RLock).
		idx.hosts[id] = strings.TrimSpace(state.Backend.Host)
		if strings.TrimSpace(state.Backend.Role) == types.BackendRoleMain {
			masters = append(masters, id)
		}
	}
	if len(masters) > 0 {
		sort.Strings(masters)
		idx.masterID = masters[0]
	}
	for id, state := range p.backends {
		if state == nil || state.Backend == nil {
			continue
		}
		// R1202: disabled donor is not eligible for new layouts.
		if backendDisabledGloballyState(state) {
			continue
		}
		if strings.TrimSpace(state.Backend.Role) != types.BackendRoleDonor {
			continue
		}
		master := ""
		// R862: явная связка важнее вывода «наименьший ID мастера». Донор,
		// привязанный к конкретному мастеру, принадлежит ему; непривязанный —
		// по-прежнему единственному главному (обратная совместимость).
		if bound := masterBoundToDonorLockedR862(p.rpcBindings, id); bound != "" {
			master = bound
		} else if id != idx.masterID {
			master = idx.masterID
		}
		if master == id {
			master = ""
		}
		idx.donors[id] = master
	}
	// R828: донор ПО ФАКТУ. Метрики читаются здесь же (порядок блокировок
	// p.mu → metricsMgr: обратного порядка в коде нет — поллер пишет метрики,
	// уже отпустив p.mu, и под metricsMgr не зовёт ничего, что берёт p.mu).
	idx.self = map[string]bool{}
	if p.metricsMgr != nil {
		p.metricsMgr.mu.RLock()
		for id, lm := range p.metricsMgr.llamaMetrics {
			if lm == nil || lm.RPCNode == nil || !lm.RPCNode.Enabled {
				continue
			}
			if _, roleDonor := idx.donors[id]; roleDonor {
				continue
			}
			if state := p.backends[id]; state == nil || state.Backend == nil || backendDisabledGloballyState(state) {
				continue
			}
			idx.self[id] = true
		}
		p.metricsMgr.mu.RUnlock()
	}
	return idx
}

// donorIndex — текущий снимок ролей (неизменяемый; nil безопасен).
func (p *Proxy) donorIndex() *donorIndexR304 {
	if p == nil {
		return nil
	}
	return p.donorIdxR304.Load()
}

// isDonorR304 — у этого бэкенда РОЛЬ донора (факт, без флага разрешения).
//
// Здесь роль — единственный источник: «у него случайно поднят rpc-server» роль
// не назначает. Но вопрос «может ли узел держать модель» этим НЕ исчерпывается:
// RPC-узел без роли воркер всё равно считает донором и отказывает в загрузке —
// см. isSelfDeclaredDonorR824 и cannotHostModelR304 (R828).
func (p *Proxy) isDonorR304(backendID string) bool {
	return p.donorIndex().isDonor(backendID)
}

// isSelfDeclaredDonorR824 — R828: узел сам считает себя донором.
//
// Условие одно и то же, что у воркера (cppbackend.DonorOnly) и у нашего
// DonorMarkR304: роль не donor И поднят собственный rpc-server. Читается из
// снимка, поэтому годится для горячего пути и не берёт p.mu.
func (p *Proxy) isSelfDeclaredDonorR824(backendID string) bool {
	return p.donorIndex().isSelfDonor(backendID)
}

// donorMasterIDR304 — какой мастеру принадлежит донор ("" — не назначен).
func (p *Proxy) donorMasterIDR304(donorID string) string {
	idx := p.donorIndex()
	if idx == nil {
		return ""
	}
	return idx.donors[donorID]
}

// cannotHostModelR304 — узел не имеет права держать СВОЮ копию модели.
//
// Это единственная точка, которую обязаны спрашивать все селекторы и пути
// загрузки. Воркер раскладки (R92) не держит модель целиком по построению;
// донор (R304) — потому что его VRAM отдана мастеру; донор ПО ФАКТУ (R828) —
// потому что воркер такого узла отвечает 409 на загрузку/импорт, даже если роль
// ему не объявляли (живой факт: выбор исполнителем → 409 → 503 через 70 с).
func (p *Proxy) cannotHostModelR304(backendID string) bool {
	if p.isGroupWorkerR92(backendID) {
		return true
	}
	if p.donorHostsForbiddenR304(backendID) {
		return true
	}
	return p.isSelfDeclaredDonorR824(backendID)
}

// donorHostsForbiddenR304 — донору запрещены свои копии (с учётом флага).
func (p *Proxy) donorHostsForbiddenR304(backendID string) bool {
	if !p.isDonorR304(backendID) {
		return false
	}
	return !donorAllowOwnCopiesR304()
}

// DonorMarkR304 — пометка донора для API и панели.
//
// ПОЧЕМУ ОТДЕЛЬНЫЙ ОБЪЕКТ, А НЕ ПОЛЕ role. Роль отвечает на вопрос «что решил
// оператор», а панели нужно ответить ещё на три: чей это донор, может ли он
// грузить свои модели и держит ли он их сейчас вопреки роли. Без последнего
// пометка «донор» рядом с загруженной копией выглядит как противоречие в
// интерфейсе, а не как нарушение инварианта.
type DonorMarkR304 struct {
	// Donor — роль донора (то же, что role == "donor"; отдельным полем, чтобы
	// панель не собирала смысл из строки).
	Donor bool `json:"donor"`
	// SelfDeclaredDonor — R824: узел САМ считает себя донором, хотя роль donor
	// ему не объявляли: на нём поднят собственный узел раскладки (rpc-server).
	//
	// ПОЧЕМУ ЭТО ВООБЩЕ ВОЗМОЖНО. Правило воркера (cmd/cppworker/donor_guard.go,
	// internal/cppbackend/donor_role.go) считает донором ЛЮБУЮ машину с поднятым
	// rpc-server: раз узел слушает и отдаёт память мастеру, своих копий он не
	// поднимает. Балансер же роль донора знает только по своей записи — и если
	// оператор снял роль в панели, воркер об этом узнаёт лишь следующим приказом
	// (а приказ «погаси узел» уходит ТОЛЬКО если узел поднимал сам балансер,
	// R133: ручной тумблер оператора не затаптывается).
	//
	// ЖИВОЙ ФАКТ (стенд 2026-12-02). cppworker-cyborg: role="" , rpc_server
	// enabled/running=listening, /api/models отвечает donor=true,
	// can_load_own_models=false, donor_reason="rpc_server_enabled". Панель при
	// этом показывала donor=false и предлагала узел приёмником переноса —
	// перенос падал 409 donor_cannot_host_models после открытия потока.
	SelfDeclaredDonor bool `json:"selfDeclaredDonor,omitempty"`
	// SelfDeclaredReason — машиночитаемая причина самометки (rpc_server_enabled).
	SelfDeclaredReason string `json:"selfDeclaredReason,omitempty"`
	// MasterBackendID/MasterHost — чей это донор ("" — мастер не назначен).
	MasterBackendID string `json:"masterBackendId,omitempty"`
	MasterHost      string `json:"masterHost,omitempty"`
	// CanHostOwnModels — может ли узел поднимать СВОИ копии моделей.
	CanHostOwnModels bool `json:"canHostOwnModels"`
	// OwnCopies — модели, которые у него сейчас загружены/грузятся (нарушение).
	OwnCopies []string `json:"ownCopies,omitempty"`
	// Note — человекочитаемая причина запрета (для подсказки в панели).
	Note string `json:"note,omitempty"`
}

// DonorMarkR304 — собрать пометку по бэкенду.
//
// R824: пометка отвечает не только «что решил оператор», но и «что узел о себе
// сообщает». Второе обязательно: воркер отказывает в загрузке по ФАКТУ поднятого
// rpc-server, и панель, которая об этом не знает, показывает рабочий узел там,
// где любая загрузка/перенос закончится 409.
func (p *Proxy) DonorMarkR304(backendID string) DonorMarkR304 {
	mark := DonorMarkR304{CanHostOwnModels: true}
	if p == nil || backendID == "" {
		return mark
	}
	mark.Donor = p.isDonorR304(backendID)
	if p.isGroupWorkerR92(backendID) {
		// Воркер раскладки (R92) — другой механизм, но ответ на вопрос тот же:
		// своих копий у него быть не может.
		mark.CanHostOwnModels = false
		if mark.Note == "" {
			mark.Note = i18n.T("balancer.donor.note_layout_worker")
		}
	}
	if mark.Donor {
		mark.MasterBackendID = p.donorMasterIDR304(backendID)
		if b := p.GetBackend(mark.MasterBackendID); b != nil {
			mark.MasterHost = b.Host
		}
		mark.CanHostOwnModels = donorAllowOwnCopiesR304()
		if mark.MasterBackendID != "" {
			mark.Note = i18n.T("balancer.donor.note_with_master", mark.MasterBackendID)
		} else {
			mark.Note = i18n.T("balancer.donor.note_no_master")
		}
		mark.OwnCopies = p.ownCopiesOnBackendR304(backendID)
		return mark
	}
	// R824: роль не донорская, но узел поднял свой rpc-server — значит ПО ФАКТУ
	// он отдаёт память мастеру и сам откажет в копии модели. Это не «догадка по
	// соседнему полю»: enabled приходит из /api/models самого воркера (R133),
	// то же поле, по которому работает его собственный гард.
	if node := p.RPCNodeReport(backendID); node.Enabled {
		mark.SelfDeclaredDonor = true
		mark.SelfDeclaredReason = donorSelfDeclaredReasonR824
		mark.CanHostOwnModels = false
		mark.Note = i18n.T("balancer.donor.note_self_declared")
	}
	return mark
}

// ownCopiesOnBackendR304 — модели, загруженные или грузящиеся на узле.
//
// Источник — снапшот поллера (тот же, по которому принимается решение о копиях):
// ходить в сеть из отчёта панели нельзя, а «есть ли копия» обязано совпадать с
// тем, что видит селектор.
//
// ПОЧЕМУ У «ГРУЗЯЩИХСЯ» ЕСТЬ СРОК ГОДНОСТИ. Поллер, не увидев у воркера ни одной
// загрузки, НЕ очищает LoadingModels — оставляет прежнее значение «до следующего
// успешного опроса» (llamacpp_metrics_poller.go, pollLoadingProgress). Поэтому в
// кэше могут жить записи о загрузках, которых давно нет: на стенде у донора
// висела «llama-3-8b (loading)» при пустом /api/models у самого воркера. Для
// нарушения роли это важная разница: настоящая загрузка — это копия, которая
// сейчас отнимает VRAM у мастера, а протухшая запись — ложная тревога. Свежие
// (по LoadingStartedAt) показываем честно, протухшие — нет.
func (p *Proxy) ownCopiesOnBackendR304(backendID string) []string {
	if p == nil || p.metricsMgr == nil || backendID == "" {
		return nil
	}
	lm, ok := p.metricsMgr.SnapshotLlamaCppMetrics(backendID)
	if !ok || lm == nil {
		return nil
	}
	out := make([]string, 0, len(lm.LoadedModels)+len(lm.LoadingModels))
	for _, m := range lm.LoadedModels {
		if name := strings.TrimSpace(m.Name); name != "" {
			out = append(out, name)
		}
	}
	for _, m := range lm.LoadingModels {
		name := strings.TrimSpace(m.Name)
		if name == "" || loadingRecordStaleR304(m) {
			continue
		}
		out = append(out, name+" (loading)")
	}
	sort.Strings(out)
	return out
}

// donorLoadingStaleAfterR304 — с какого возраста запись «грузится» считается
// протухшей. Загрузка модели на CPU-стенде идёт десятки секунд, на GPU — минуты;
// два часа не бывает ни у одной реальной загрузки, но кэш поллера столько живёт
// спокойно.
const donorLoadingStaleAfterR304 = 2 * time.Hour

// loadingRecordStaleR304 — запись о загрузке протухла (или возраст неизвестен).
//
// Неизвестный возраст трактуем как протухший: показать оператору копию, которая
// «может быть, грузится», значит поднять ложную тревогу о нарушении роли — а у
// нас есть точный список загруженных (LoadedModels), которого достаточно.
func loadingRecordStaleR304(m types.LlamaCppModel) bool {
	if m.LoadingStartedAt == nil {
		return true
	}
	started, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*m.LoadingStartedAt))
	if err != nil {
		return true
	}
	return time.Since(started) > donorLoadingStaleAfterR304
}

// noteDonorOwnCopiesR304 — записать в лог, что донор вопреки роли держит копию.
//
// Одна строка на узел не чаще раза в 5 минут: это диагностика состояния, а не
// событие запроса. Возвращает true, если сообщение прошло (чтобы вызывающий не
// считал это решением — решение принимает оператор).
func (p *Proxy) noteDonorOwnCopiesR304(backendID string, copies []string) {
	if len(copies) == 0 || donorAllowOwnCopiesR304() {
		return
	}
	if ok, dropped := donorCopyLogR304.allow(backendID); ok {
		logger.Get().Warnw("donor holds its own model copies (R304: donor must only serve the master's memory)",
			"backend", backendID,
			"master", p.donorMasterIDR304(backendID),
			"own_copies", strings.Join(copies, ", "),
			"suppressed_before", dropped)
	}
}
