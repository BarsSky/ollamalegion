// rpc_bindings.go — R862 (2026-12-07): ЯВНАЯ связка «мастер ↔ донор».
//
// ЗАЧЕМ. До R862 выбор «кто чей донор» выводился из одних ролей: все бэкенды с
// ролью donor отдавались КАЖДОМУ мастеру, а «какой мастер главный» при
// нескольких main решался наименьшим ID (donor_exclusive.go). Владелец проекта
// сформулировал это так: «есть вариант выбора сразу какая модель будет разложена,
// но по сути сейчас это делает балансер в авто режиме регулируя слои по
// контексту, следовательно переработать следует сразу по варианту точного выбора
// принадлежности к мастеру донора». То есть оператор хочет НАЗНАЧИТЬ донора
// конкретному мастеру, а не надеяться на вывод из ролей.
//
// ПРАВИЛА (проверяются юнит-тестами rpc_bindings_r862_test.go):
//  1. Явная связка мастера M — источник истины для M: если для M есть запись в
//     карте (даже пустая), мастер получает РОВНО перечисленных доноров.
//  2. Один донор служит ОДНОМУ мастеру: донор, привязанный к другому мастеру, в
//     список M не попадает (иначе rpc-server донора держит соединение одного
//     мастера, и второй получает те же слои от чужого процесса — RPC-сессия
//     живёт одна, см. listen(sockfd, 1) в ggml-rpc).
//  3. Обратная совместимость: пока карта ПУСТА, состав выводится из ролей как
//     раньше (все доноры). Мастер без записи в непустой карте получает
//     НЕпривязанных доноров — это «ничьи узлы по-прежнему доступны». Так старая
//     схема «роли без связок» продолжает работать, а новая не требует правки
//     всех мастеров сразу.
//  4. Донор без роли donor в связку не попадает: роль — по-прежнему условие
//     участия (её и назначает WebUI при сохранении связки), а связка уточняет
//     адресата.
package balancer

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// SetRPCBindings — заменить карту связок (nil/пусто = прежнее поведение).
//
// Значения нормализуются: trim, удаление пустых и дублей, сортировка. Снимок
// хранится копией — вызывающий может менять свою карту после вызова. После
// замены пересобирается индекс доноров R304: он отвечает на вопрос «чей это
// донор», и от него зависит запрет донору держать свою копию модели.
func (p *Proxy) SetRPCBindings(bindings map[string][]string) {
	if p == nil {
		return
	}
	normalized := normalizeRPCBindingsR862(bindings)
	p.mu.Lock()
	p.rpcBindings = normalized
	p.mu.Unlock()
	p.rebuildDonorIndexR304()
}

// RPCBindings — копия карты связок (для API и персиста).
func (p *Proxy) RPCBindings() map[string][]string {
	if p == nil {
		return map[string][]string{}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return copyRPCBindingsR862(p.rpcBindings)
}

// normalizeRPCBindingsR862 — каноническая форма карты связок.
func normalizeRPCBindingsR862(bindings map[string][]string) map[string][]string {
	out := make(map[string][]string, len(bindings))
	for master, donors := range bindings {
		m := strings.TrimSpace(master)
		if m == "" {
			continue
		}
		seen := map[string]bool{}
		list := make([]string, 0, len(donors))
		for _, d := range donors {
			id := strings.TrimSpace(d)
			if id == "" || id == m || seen[id] {
				continue
			}
			seen[id] = true
			list = append(list, id)
		}
		sort.Strings(list)
		out[m] = list
	}
	return out
}

// copyRPCBindingsR862 — глубокая копия (nil безопасен).
func copyRPCBindingsR862(in map[string][]string) map[string][]string {
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// bindingsLockedR862 — снимок карты под p.mu (внутренний помощник).
func (p *Proxy) bindingsLockedR862() map[string][]string {
	return copyRPCBindingsR862(p.rpcBindings)
}

// masterBoundToDonorR862 — мастер, которому ЯВНО привязан донор ("" — никому).
//
// Берётся первый по алфавиту мастер: API не даёт привязать донора к двум
// мастерам (rejected), но карта могла прийти из файла, отредактированного
// руками, — поэтому выбор детерминирован, а не «какой попался в карте».
func (p *Proxy) masterBoundToDonorR862(donorID string) string {
	if p == nil {
		return ""
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	return masterBoundToDonorLockedR862(p.rpcBindings, donorID)
}

// masterBoundToDonorLockedR862 — то же по готовой карте (p.mu удерживается).
//
// Отдельная функция нужна индексу доноров R304: он строится под p.mu и не может
// звать метод, который берёт тот же лок (RLock поверх RLock допустим, но
// зависимость от порядка захвата здесь лишняя).
func masterBoundToDonorLockedR862(bindings map[string][]string, donorID string) string {
	if donorID == "" || len(bindings) == 0 {
		return ""
	}
	best := ""
	for master, donors := range bindings {
		for _, d := range donors {
			if d != donorID {
				continue
			}
			if best == "" || master < best {
				best = master
			}
			break
		}
	}
	return best
}

// hasExplicitBindingR862 — для мастера есть запись в карте (в т.ч. пустая).
func (p *Proxy) hasExplicitBindingR862(masterID string) (list []string, explicit bool) {
	if p == nil {
		return nil, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	list, explicit = p.rpcBindings[masterID]
	return append([]string(nil), list...), explicit
}

// layoutDonorServersForR862 — адреса узлов раскладки ДЛЯ КОНКРЕТНОГО мастера.
//
// Отличие от layoutDonorServers (прежнее поведение) только в составе: правила
// выбора см. в шапке файла. Проверки живости узла и разрешение адреса — те же,
// что были (R861/R350), чтобы не потерять уже оплаченные живыми отказами уроки:
//   - узел донора обязан подтвердить running+listening (R861);
//   - адрес берётся разрешённый (reported → host, R350/R171).
func (p *Proxy) layoutDonorServersForR862(masterID string) []string {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	bindings := copyRPCBindingsR862(p.rpcBindings)
	p.mu.RUnlock()
	return p.donorServersFromBindingsR862(masterID, bindings, false)
}

// PreviewDonorServersR862 — тот же состав, но для ПЛАНА связки (dryRun).
//
// ЗАЧЕМ ОТДЕЛЬНО. План показывает оператору адреса ДО применения. Раньше это
// делалось через временную подстановку карты в прокси (SetRPCBindings туда-сюда):
// кратковременно менялся и индекс доноров R304, который читают горячие пути
// («донору нельзя держать свою копию модели»). Здесь карта не трогается вовсе:
// берём снимок и накладываем план только для расчёта.
func (p *Proxy) PreviewDonorServersR862(masterID string, donorIDs []string) []string {
	if p == nil {
		return nil
	}
	p.mu.RLock()
	merged := copyRPCBindingsR862(p.rpcBindings)
	p.mu.RUnlock()
	list := normalizeDonorIDsR862(masterID, donorIDs)
	merged[masterID] = list
	return p.donorServersFromBindingsR862(masterID, merged, true)
}

// donorServersFromBindingsR862 — ядро выбора состава по готовой карте связок.
//
// plannedAsDonor — расчёт для ПЛАНА (dryRun): перечисленный донором узел
// считается участником, даже если роль donor ему ещё не выставлена (её выставит
// применение). Без этого план показывал «доноров нет, адресов нет» и выглядел
// сломанным, хотя после подтверждения всё поедет — ровно та путаница, из-за
// которой страница и переделывалась.
func (p *Proxy) donorServersFromBindingsR862(masterID string, bindings map[string][]string, plannedAsDonor bool) []string {
	wanted, explicit := bindings[masterID]
	wantedSet := map[string]bool{}
	for _, d := range wanted {
		wantedSet[d] = true
	}
	var out []string
	for _, b := range p.GetAllBackends() {
		if backendDisabledGloballyBackend(b) {
			continue
		}
		isDonorRole := strings.TrimSpace(b.Role) == types.BackendRoleDonor
		if !isDonorRole && !(plannedAsDonor && wantedSet[b.ID]) {
			continue
		}
		if b.ID == masterID {
			continue
		}
		owner := masterBoundToDonorLockedR862(bindings, b.ID)
		if owner != "" && owner != masterID {
			// Правило 2: донор уже принадлежит другому мастеру.
			continue
		}
		if explicit {
			// Правило 1: мастер с записью получает РОВНО своих доноров.
			if !wantedSet[b.ID] {
				continue
			}
		} else if owner != "" {
			// Правило 3: без записи мастер получает только НЕпривязанных.
			continue
		}
		if addr := p.donorServerAddrR862(&b); addr != "" {
			out = append(out, addr)
		}
	}
	sort.Strings(out)
	return out
}

// normalizeDonorIDsR862 — trim, без пустых, дублей и самопривязки.
func normalizeDonorIDsR862(masterID string, donorIDs []string) []string {
	seen := map[string]bool{}
	list := make([]string, 0, len(donorIDs))
	for _, d := range donorIDs {
		id := strings.TrimSpace(d)
		if id == "" || id == masterID || seen[id] {
			continue
		}
		seen[id] = true
		list = append(list, id)
	}
	sort.Strings(list)
	return list
}

// LayoutDonorServersForR862 — адреса узлов, которые получит мастер с учётом
// ЯВНОЙ связки (экспорт для API: dryRun показывает состав ДО применения).
func (p *Proxy) LayoutDonorServersForR862(masterID string) []string {
	return p.layoutDonorServersForR862(masterID)
}

// donorServerAddrR862 — адрес rpc-server донора или "" (узел ещё не готов).
//
// Вынесено из layoutDonorServers, чтобы оба пути (явная связка и прежний
// вывод из ролей) пользовались ОДНИМИ правилами готовности узла.
func (p *Proxy) donorServerAddrR862(b *types.Backend) string {
	if b == nil {
		return ""
	}
	host := strings.TrimSpace(b.Host)
	if host == "" {
		return ""
	}
	// R861: пока собственный узел донора не подтвердил running+listening,
	// мастеру его адрес не отдаём. Иначе layout применяется, а первая
	// генерация отменяется на TCP-гейте (живой архив 2026-12-07).
	//
	// R885: НО занятый rpc-server рапортует listening=false и не принимает
	// TCP-пробу, хотя уже исполняет слои нашей модели (ggml-rpc держит одно
	// соединение). Если факт слоёв на этом доноре есть — адрес обязан остаться,
	// иначе гард гасит раскладку сразу после успешной загрузки, и следующая
	// загрузка идёт локально (31/64, 34 слоя на CPU).
	if running, listening, _, known := p.cppworkerRPCNode(b.ID); known && (!running || !listening) {
		// R1120: host уже есть в b — не идём в снимок/GetBackend под p.mu.
		if layers := p.donorServingLayersForHostR885(host); layers <= 0 {
			return ""
		} else if changedR813("donor_busy_ready:"+b.ID, strconv.Itoa(layers)) {
			logger.Get().Infow("R885: донор занят обслуживанием раскладки — адрес остаётся в составе, несмотря на listening=false",
				"donor", b.ID, "layers", layers,
				"note", "rpc-server обслуживает одно соединение; TCP-проба в это время не подключается")
		}
	}
	// R171/R350: у ВНЕШНЕГО узла порт может быть не rpcNodePort; сообщённый
	// адрес приоритетен, но проверяется (rpcNodeAddrResolved).
	if addr, _ := p.rpcNodeAddrResolved(b, rpcNodeServeDialTimeout); addr != "" {
		return addr
	}
	return fmt.Sprintf("%s:%d", host, p.rpcNodePort())
}
