// Package slotplan — R1101: чистая логика ручного распределения слотов модели
// по разным контекстным окнам.
//
// Здесь нет llama.cpp и cgo: только разбор плана, валидация, разворачивание
// классов в слоты, best-fit выбор и очередь ожидания. Воркер использует этот
// модуль для выдачи seq_id и проверки окна; балансер/WebUI — для сохранения
// профиля и preview.
package slotplan

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"ollama-loadbalancer/pkg/types"
)

// ContextPadStep — шаг выравнивания окон, тот же что у llama.cpp (GGML_PAD
// 256). Не импортируем cppbackend, чтобы модуль остался независимым.
const ContextPadStep = 256

// MaxEngineSlots — LLAMA_MAX_SEQ текущей сборки llama.cpp. Это верхняя
// граница n_seq_max, а не «рекомендуемые 8»: конкретный план может быть любым
// допустимым числом слотов.
const MaxEngineSlots = 256

// Limits — внешние ограничения загрузки, известные вызывающему.
type Limits struct {
	ModelMaxCtx int // обучающее окно модели; 0 = неизвестно
	MaxTotalCtx int // CPPWORKER_MAX_N_CTX или аналогичный предел; 0 = не задан
	MaxSlots    int // предел движка/политики; 0 = MaxEngineSlots
}

// Slot — один развёрнутый логический слот.
type Slot struct {
	Index      int
	ClassIndex int
	Class      string
	Ctx        int
	Priority   int
	AllowSpill bool
}

// ClassInfo — класс плана с развёрнутым количеством слотов.
type ClassInfo struct {
	Name       string
	Count      int
	Ctx        int
	Priority   int
	AllowSpill bool
}

// Compiled — проверенный неизменяемый план, развёрнутый в слоты.
type Compiled struct {
	TotalCtx int
	Reserve  int
	Policy   string
	Classes  []ClassInfo
	Slots    []Slot
}

// ErrAllSlotsBusy — ctx отменён, пока подходящего слота не было.
var ErrAllSlotsBusy = errors.New("slot plan: all compatible slots busy and context cancelled")

// ErrUnknownClass — запрос явно выбрал класс, которого нет в плане.
var ErrUnknownClass = errors.New("slot plan: unknown slot class")

// NoSlotFitsError — в плане нет слота достаточного размера.
type NoSlotFitsError struct {
	Need   int
	MaxCap int
	Class  string
}

func (e *NoSlotFitsError) Error() string {
	if e.Class != "" {
		return fmt.Sprintf("slot plan: class %q has ctx=%d, request needs %d", e.Class, e.MaxCap, e.Need)
	}
	return fmt.Sprintf("slot plan: no class fits need=%d (max slot ctx=%d)", e.Need, e.MaxCap)
}

// Validate/Compile — публичная проверка без разворачивания (для API/WebUI).
func Validate(plan *types.SlotPlan, limits Limits) error {
	_, err := Compile(plan, limits)
	return err
}

// Compile — валидирует план и разворачивает классы в слоты.
func Compile(plan *types.SlotPlan, limits Limits) (*Compiled, error) {
	if plan == nil {
		return nil, errors.New("slot plan: nil plan")
	}
	if plan.Version != types.SlotPlanVersion {
		return nil, fmt.Errorf("slot plan: version must be %d, got %d", types.SlotPlanVersion, plan.Version)
	}
	if plan.TotalCtx <= 0 {
		return nil, fmt.Errorf("slot plan: total_ctx must be > 0, got %d", plan.TotalCtx)
	}
	if plan.TotalCtx%ContextPadStep != 0 {
		return nil, fmt.Errorf("slot plan: total_ctx=%d must be divisible by %d", plan.TotalCtx, ContextPadStep)
	}
	if limits.ModelMaxCtx > 0 && plan.TotalCtx > limits.ModelMaxCtx {
		return nil, fmt.Errorf("slot plan: total_ctx=%d exceeds model training context=%d", plan.TotalCtx, limits.ModelMaxCtx)
	}
	if limits.MaxTotalCtx > 0 && plan.TotalCtx > limits.MaxTotalCtx {
		return nil, fmt.Errorf("slot plan: total_ctx=%d exceeds configured limit=%d", plan.TotalCtx, limits.MaxTotalCtx)
	}
	if plan.Reserve < 0 {
		return nil, fmt.Errorf("slot plan: reserve must be >= 0, got %d", plan.Reserve)
	}
	if plan.Reserve%ContextPadStep != 0 {
		return nil, fmt.Errorf("slot plan: reserve=%d must be divisible by %d", plan.Reserve, ContextPadStep)
	}
	// Reserve — часть пула, оставленная под служебный запас/округление. Само
	// TotalCtx может быть больше суммы слотов: свободный остаток допустим.
	if len(plan.Classes) == 0 {
		return nil, errors.New("slot plan: at least one class is required")
	}
	policy := plan.Policy
	if policy == "" {
		policy = types.SlotPlanPolicyBestFitNoSpill
	}
	if policy != types.SlotPlanPolicyBestFitNoSpill {
		return nil, fmt.Errorf("slot plan: unsupported policy %q (only %q is supported)", policy, types.SlotPlanPolicyBestFitNoSpill)
	}
	maxSlots := limits.MaxSlots
	if maxSlots <= 0 {
		maxSlots = MaxEngineSlots
	}
	seen := make(map[string]bool, len(plan.Classes))
	classes := make([]ClassInfo, 0, len(plan.Classes))
	slots := make([]Slot, 0, len(plan.Classes))
	sum := 0
	for i, c := range plan.Classes {
		name := strings.TrimSpace(c.Name)
		if name == "" {
			return nil, fmt.Errorf("slot plan: class[%d] has empty name", i)
		}
		if seen[name] {
			return nil, fmt.Errorf("slot plan: duplicate class name %q", name)
		}
		seen[name] = true
		if c.Count <= 0 {
			return nil, fmt.Errorf("slot plan: class %q count must be > 0, got %d", name, c.Count)
		}
		if c.Ctx <= 0 {
			return nil, fmt.Errorf("slot plan: class %q ctx must be > 0, got %d", name, c.Ctx)
		}
		if c.Ctx%ContextPadStep != 0 {
			return nil, fmt.Errorf("slot plan: class %q ctx=%d must be divisible by %d", name, c.Ctx, ContextPadStep)
		}
		if c.Ctx > plan.TotalCtx {
			return nil, fmt.Errorf("slot plan: class %q ctx=%d exceeds total_ctx=%d", name, c.Ctx, plan.TotalCtx)
		}
		if limits.ModelMaxCtx > 0 && c.Ctx > limits.ModelMaxCtx {
			return nil, fmt.Errorf("slot plan: class %q ctx=%d exceeds model training context=%d", name, c.Ctx, limits.ModelMaxCtx)
		}
		if c.Count > maxSlots || len(slots)+c.Count > maxSlots {
			return nil, fmt.Errorf("slot plan: slot count %d exceeds engine limit %d", len(slots)+c.Count, maxSlots)
		}
		if c.Count > 0 && c.Ctx > 0 && c.Count > (plan.TotalCtx-sum)/c.Ctx {
			return nil, fmt.Errorf("slot plan: class %q count*ctx=%d overflows total_ctx=%d (sum=%d)",
				name, c.Count*c.Ctx, plan.TotalCtx, sum)
		}
		sum += c.Count * c.Ctx
		if sum+plan.Reserve > plan.TotalCtx {
			return nil, fmt.Errorf("slot plan: sum(ctx×count)=%d + reserve=%d exceeds total_ctx=%d",
				sum, plan.Reserve, plan.TotalCtx)
		}
		classes = append(classes, ClassInfo{
			Name: name, Count: c.Count, Ctx: c.Ctx, Priority: c.Priority, AllowSpill: c.AllowSpill,
		})
		for j := 0; j < c.Count; j++ {
			slots = append(slots, Slot{
				Index: len(slots), ClassIndex: len(classes) - 1, Class: name,
				Ctx: c.Ctx, Priority: c.Priority, AllowSpill: c.AllowSpill,
			})
		}
	}
	if sum == 0 {
		return nil, errors.New("slot plan: plan has no slots")
	}
	if len(slots) > maxSlots {
		return nil, fmt.Errorf("slot plan: slot count %d exceeds engine limit %d", len(slots), maxSlots)
	}
	return &Compiled{
		TotalCtx: plan.TotalCtx,
		Reserve:  plan.Reserve,
		Policy:   policy,
		Classes:  classes,
		Slots:    slots,
	}, nil
}

// ApplyToProfileR1101 — нормализовать legacy-поля профиля из плана слотов.
//
// Пустые поля выводятся из плана; явные несовпадающие значения — ошибка (план
// требует не молчаливой подмены, а явного отказа). Advanced.KVUnified=true
// обязателен: без unified KV разные окна логических слотов не имеют физического
// смысла.
func ApplyToProfileR1101(profile *types.LlamaCppModelProfile, limits Limits) error {
	if profile == nil || profile.SlotPlan == nil {
		return nil
	}
	plan := profile.SlotPlan
	if err := Validate(plan, limits); err != nil {
		return err
	}
	if profile.ContextLength != 0 && profile.ContextLength != plan.TotalCtx {
		return fmt.Errorf("slot plan: profile contextLength=%d conflicts with total_ctx=%d", profile.ContextLength, plan.TotalCtx)
	}
	slots := plan.SlotCount()
	if profile.Parallel != 0 && profile.Parallel != slots {
		return fmt.Errorf("slot plan: profile parallel=%d conflicts with slot count=%d", profile.Parallel, slots)
	}
	maxCtx := plan.MaxCtx()
	if profile.ContextPerSeq != 0 && profile.ContextPerSeq != maxCtx {
		return fmt.Errorf("slot plan: profile contextPerSeq=%d conflicts with max class ctx=%d", profile.ContextPerSeq, maxCtx)
	}
	if profile.Advanced == nil {
		profile.Advanced = &types.LlamaAdvanced{}
	} else {
		profile.Advanced = profile.Advanced.Clone()
	}
	if profile.Advanced.KVUnified != nil && !*profile.Advanced.KVUnified {
		return errors.New("slot plan: profile advanced.kv_unified must be true")
	}
	kv := true
	profile.Advanced.KVUnified = &kv
	profile.ContextLength = plan.TotalCtx
	profile.Parallel = slots
	profile.ContextPerSeq = maxCtx
	// План фиксирован: auto-адаптация окна и legacy-потолок не должны
	// пересчитывать total_ctx/классы за профилем.
	profile.ContextLengthAuto = false
	profile.ContextLengthMax = 0
	return nil
}

// MaxSlotCtx — максимальное окно класса.
func (c *Compiled) MaxSlotCtx() int {
	if c == nil {
		return 0
	}
	max := 0
	for _, s := range c.Slots {
		if s.Ctx > max {
			max = s.Ctx
		}
	}
	return max
}

// SlotCount — число логических слотов.
func (c *Compiled) SlotCount() int {
	if c == nil {
		return 0
	}
	return len(c.Slots)
}

// ClassByName — поиск класса по точному имени.
func (c *Compiled) ClassByName(name string) (ClassInfo, bool) {
	if c == nil {
		return ClassInfo{}, false
	}
	for _, cl := range c.Classes {
		if cl.Name == name {
			return cl, true
		}
	}
	return ClassInfo{}, false
}

type waiter struct {
	ch          chan int
	need        int
	classHint   string
	minCap      int
	allowSpill  bool
	priority    int
	targetClass string
	meta        RequestMeta
}

// Manager — потокобезопасный пул слотов с разными окнами.
//
// Очередь выбирает не просто FIFO: при освобождении слота сначала получает
// подходящий waiter с наибольшим Priority (явная метка класса), затем — более
// ранний. Если слот не подходит ни одному waiter'у, он остаётся свободным:
// большой слот не отдаётся мелкому запросу без AllowSpill.
type Manager struct {
	mu      sync.Mutex
	plan    *Compiled
	inUse   []bool
	waiters []*waiter
	// meta — R1113: кто занимает каждый слот; очищается при Release.
	meta []RequestMeta
}

// NewManager — создать менеджер по проверенному плану.
func NewManager(plan *Compiled) *Manager {
	if plan == nil {
		return nil
	}
	return &Manager{
		plan:  plan,
		inUse: make([]bool, len(plan.Slots)),
		meta:  make([]RequestMeta, len(plan.Slots)),
	}
}

// Plan — неизменяемый скомпилированный план.
func (m *Manager) Plan() *Compiled {
	if m == nil {
		return nil
	}
	return m.plan
}

// MaxSlots — число слотов плана.
func (m *Manager) MaxSlots() int {
	if m == nil || m.plan == nil {
		return 0
	}
	return len(m.plan.Slots)
}

// ActiveCount — всего занятых слотов.
func (m *Manager) ActiveCount() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.activeLocked()
}

func (m *Manager) activeLocked() int {
	n := 0
	for _, b := range m.inUse {
		if b {
			n++
		}
	}
	return n
}

// Lease — подтверждённое право использовать конкретный слот. Release
// идемпотентен; после Release слот можно отдавать другому запросу.
type Lease struct {
	Slot     int
	Cap      int
	Class    string
	Priority int
	release  func()
}

// Release — освободить слот. Повторный вызов безопасен.
func (l *Lease) Release() {
	if l != nil && l.release != nil {
		l.release()
	}
}

// Acquire — получить минимально достаточный слот под need.
//
// classHint — явное имя класса (операторский заголовок/маршрут), не выводится
// из имени клиента или текста. Если класса с таким именем нет — ErrUnknownClass.
// Если ни один класс не подходит по размеру — NoSlotFitsError. Если подходящие
// слоты есть, но заняты — ждём; spill вверх разрешён только если AllowSpill
// соответствующего класса/минимального класса.
func (m *Manager) Acquire(ctx context.Context, need int, classHint string) (*Lease, error) {
	if m == nil || m.plan == nil {
		return nil, errors.New("slot plan: manager is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()

	minCap, allowSpill, priority, targetClass, err := m.selectionLocked(need, classHint)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	meta := RequestMetaFromContext(ctx)
	if slot := m.findCompatibleFreeLocked(minCap, allowSpill, targetClass); slot >= 0 {
		m.inUse[slot] = true
		m.meta[slot] = meta
		m.mu.Unlock()
		return m.lease(slot), nil
	}
	w := &waiter{
		ch:          make(chan int, 1),
		need:        need,
		classHint:   classHint,
		minCap:      minCap,
		allowSpill:  allowSpill,
		priority:    priority,
		targetClass: targetClass,
		meta:        meta,
	}
	m.waiters = append(m.waiters, w)
	m.mu.Unlock()

	select {
	case slot := <-w.ch:
		// releaseInternal уже зарезервировал слот за нами.
		if err := ctx.Err(); err != nil {
			m.releaseInternal(slot)
			return nil, ErrAllSlotsBusy
		}
		return m.lease(slot), nil
	case <-ctx.Done():
		m.mu.Lock()
		removed := false
		for i, ww := range m.waiters {
			if ww == w {
				m.waiters = append(m.waiters[:i], m.waiters[i+1:]...)
				removed = true
				break
			}
		}
		m.mu.Unlock()
		if removed {
			return nil, ErrAllSlotsBusy
		}
		// Гонка R413: release уже забрал waiter и положил id в буфер.
		select {
		case slot := <-w.ch:
			m.releaseInternal(slot)
		default:
		}
		return nil, ErrAllSlotsBusy
	}
}

// selectionLocked — вычисляет минимальный достаточный класс и правило spill.
// Вызывается под m.mu.
func (m *Manager) selectionLocked(need int, classHint string) (minCap int, allowSpill bool, priority int, targetClass string, err error) {
	if need < 0 {
		return 0, false, 0, "", fmt.Errorf("slot plan: need must be >= 0, got %d", need)
	}
	if classHint != "" {
		cl, ok := m.plan.ClassByName(classHint)
		if !ok {
			return 0, false, 0, "", fmt.Errorf("%w: %q", ErrUnknownClass, classHint)
		}
		if cl.Ctx < need {
			return 0, false, 0, "", &NoSlotFitsError{Need: need, MaxCap: cl.Ctx, Class: classHint}
		}
		return cl.Ctx, cl.AllowSpill, cl.Priority, classHint, nil
	}
	found := false
	for _, cl := range m.plan.Classes {
		if cl.Ctx < need {
			continue
		}
		if !found || cl.Ctx < minCap {
			minCap = cl.Ctx
			allowSpill = cl.AllowSpill
			priority = cl.Priority
			found = true
		} else if cl.Ctx == minCap {
			allowSpill = allowSpill || cl.AllowSpill
			if cl.Priority > priority {
				priority = cl.Priority
			}
		}
	}
	if !found {
		return 0, false, 0, "", &NoSlotFitsError{Need: need, MaxCap: m.plan.MaxSlotCtx()}
	}
	return minCap, allowSpill, priority, "", nil
}

// findCompatibleFreeLocked — минимальный по окну свободный слот, допустимый
// для запроса. Большой слот не используется, если minCap свободен.
func (m *Manager) findCompatibleFreeLocked(minCap int, allowSpill bool, targetClass string) int {
	best := -1
	for i, sl := range m.plan.Slots {
		if m.inUse[i] || !slotAllowed(sl, minCap, allowSpill, targetClass) {
			continue
		}
		if best < 0 || sl.Ctx < m.plan.Slots[best].Ctx {
			best = i
		}
	}
	return best
}

func slotAllowed(sl Slot, minCap int, allowSpill bool, targetClass string) bool {
	if targetClass != "" {
		if sl.Class == targetClass {
			return true
		}
		return allowSpill && sl.Ctx > minCap
	}
	if sl.Ctx == minCap {
		return true
	}
	return allowSpill && sl.Ctx > minCap
}

func (m *Manager) lease(slot int) *Lease {
	sl := m.plan.Slots[slot]
	var once sync.Once
	return &Lease{
		Slot: slot, Cap: sl.Ctx, Class: sl.Class, Priority: sl.Priority,
		release: func() { once.Do(func() { m.releaseInternal(slot) }) },
	}
}

func (m *Manager) releaseInternal(slot int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slot < 0 || slot >= len(m.inUse) {
		return
	}
	m.inUse[slot] = false
	m.meta[slot] = RequestMeta{}
	// Выбираем подходящего waiter'а: сначала priority, затем FIFO.
	chosen := -1
	chosenPriority := 0
	for i, w := range m.waiters {
		if !slotAllowed(m.plan.Slots[slot], w.minCap, w.allowSpill, w.targetClass) {
			continue
		}
		if chosen < 0 || w.priority > chosenPriority {
			chosen = i
			chosenPriority = w.priority
		}
	}
	if chosen < 0 {
		return
	}
	w := m.waiters[chosen]
	m.waiters = append(m.waiters[:chosen], m.waiters[chosen+1:]...)
	m.inUse[slot] = true
	m.meta[slot] = w.meta
	w.ch <- slot
}

// Status — снимок классов/занятости/ожидания для /api/models и диагностики.
func (m *Manager) Status() []types.SlotClassStatus {
	if m == nil || m.plan == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]types.SlotClassStatus, len(m.plan.Classes))
	index := make(map[string]int, len(m.plan.Classes))
	for i, cl := range m.plan.Classes {
		out[i] = types.SlotClassStatus{Name: cl.Name, Count: cl.Count, Ctx: cl.Ctx, Priority: cl.Priority, AllowSpill: cl.AllowSpill}
		index[cl.Name] = i
	}
	for i, sl := range m.plan.Slots {
		if !m.inUse[i] {
			continue
		}
		idx, ok := index[sl.Class]
		if !ok {
			continue
		}
		out[idx].Active++
		meta := RequestMeta{}
		if i < len(m.meta) {
			meta = m.meta[i]
		}
		out[idx].ActiveSlots = append(out[idx].ActiveSlots, types.SlotAssignment{
			Slot: i, Class: sl.Class, Ctx: sl.Ctx,
			RequestID: meta.RequestID, SessionID: meta.SessionID,
			ChatID: meta.ChatID, Client: meta.Client,
		})
	}
	for _, w := range m.waiters {
		if w.targetClass != "" {
			if idx, ok := index[w.targetClass]; ok {
				out[idx].Waiting++
			}
			continue
		}
		// R1113: waiter без явного класса ждёт минимальный достаточный класс.
		// Раньше условие требовало свободный слот этого класса — при полностью
		// занятом классе очередь не отображалась вовсе (waiting=0), хотя запрос
		// реально ждал. Считаем ожидание по самому классу, независимо от
		// текущей занятости; один waiter учитывается один раз.
		for idx, cl := range m.plan.Classes {
			if cl.Ctx == w.minCap {
				out[idx].Waiting++
				break
			}
		}
	}
	return out
}
