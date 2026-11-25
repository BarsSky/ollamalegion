// autotune_journal_r762_test.go — сторож журнала решений AutoTune.
//
// Проверяются СВОЙСТВА, ради которых журнал заведён (владелец проекта: «к автотюну
// много вопросов по его корректности … надо повести статистику»):
//
//  1. кольцо не растёт бесконечно и вытесняет САМОЕ СТАРОЕ, а не свежее;
//  2. направление окна считается и «пинг-понг» (up → down) виден в агрегатах;
//  3. коды причин — машинные, по ним и считаются отказы предохранителей;
//  4. в записи нет текста клиента (только модель, коды, числа) — R761;
//  5. решение строит запись с ВХОДАМИ (текущее окно/KV/слои) и предложением.
package balancer

import (
	"encoding/json"
	"strings"
	"testing"

	"ollama-loadbalancer/pkg/types"
)

// journalModelR762 — модель, какой её видит балансер: n_layers — ВИЗИТЫ llama.cpp
// (48 у Inkling-2 при 24 блоках с весами), kv_layers — слоты кэша.
func journalModelR762() types.LlamaCppModel {
	return types.LlamaCppModel{
		Name:           "inkling2-loop",
		ContextLength:  32768,
		NumGPULayers:   24,
		KvCacheType:    "q8_0",
		NLayers:        48,
		KVGlobalLayers: 8,
		KVSWALayers:    40,
	}
}

// TestR762_JournalRingKeepsFreshest — переполнение вытесняет старое.
func TestR762_JournalRingKeepsFreshest(t *testing.T) {
	ResetAutoTuneJournalR762()
	for i := 0; i < AutoTuneJournalLimitR762+5; i++ {
		RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
			Model: "m", Event: AutoTuneEventPlanR762, ProposedNCtx: 1000 + i,
		})
	}
	if got := len(RecentAutoTuneJournalR762(0)); got != AutoTuneJournalLimitR762 {
		t.Fatalf("в журнале %d записей, want %d", got, AutoTuneJournalLimitR762)
	}
	recent := RecentAutoTuneJournalR762(1)
	if len(recent) != 1 || recent[0].ProposedNCtx != 1000+AutoTuneJournalLimitR762+4 {
		t.Fatalf("свежая запись потеряна: %+v", recent)
	}
	// Свежие первыми: порядок нужен для чтения журнала в панели.
	all := RecentAutoTuneJournalR762(0)
	if all[0].ProposedNCtx < all[len(all)-1].ProposedNCtx {
		t.Errorf("порядок журнала не «свежие первыми»: %d … %d",
			all[0].ProposedNCtx, all[len(all)-1].ProposedNCtx)
	}
}

// TestR762_DirectionFlipsDetected — метрика пинг-понга окна.
//
// Живой случай R69: 65536 → 38385 → 65536 → … Каждый такой ход стоил клиенту 503,
// и по одному логу это не видно — видно только по истории решений.
func TestR762_DirectionFlipsDetected(t *testing.T) {
	ResetAutoTuneJournalR762()
	ctxs := []int{65536, 38385, 65536, 38385}
	current := 65536
	for _, proposed := range ctxs {
		RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
			Model: "m", Event: AutoTuneEventPlanR762,
			CurrentNCtx: current, ProposedNCtx: proposed,
		})
		current = proposed
	}
	stats := AutoTuneJournalStats()
	if stats.Total != 4 {
		t.Fatalf("total = %d, want 4", stats.Total)
	}
	if got := stats.DirectionFlips["m"]; got != 2 {
		t.Errorf("direction_flips = %d, want 2 (down и up)", got)
	}
	if stats.ByEvent[AutoTuneEventPlanR762] != 4 {
		t.Errorf("by_event[plan] = %d, want 4", stats.ByEvent[AutoTuneEventPlanR762])
	}
}

// TestR762_SkipReasonsCounted — отказы предохранителей считаются по КОДАМ.
func TestR762_SkipReasonsCounted(t *testing.T) {
	ResetAutoTuneJournalR762()
	RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
		Model: "m", Event: AutoTuneEventSkipR762, Reason: AutoTuneReasonCtxDowngradeR762})
	RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
		Model: "m", Event: AutoTuneEventSkipR762, Reason: AutoTuneReasonLayersAutoR762})
	RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
		Model: "m", Event: AutoTuneEventApplyR762, Reason: AutoTuneReasonApplyModeR762})

	stats := AutoTuneJournalStats()
	if stats.ByReason[AutoTuneReasonCtxDowngradeR762] != 1 ||
		stats.ByReason[AutoTuneReasonLayersAutoR762] != 1 {
		t.Errorf("причины отказов не посчитаны: %v", stats.ByReason)
	}
	if stats.EventsApplied != 1 {
		t.Errorf("events_applied = %d, want 1", stats.EventsApplied)
	}
	if stats.LastSeenAt == "" {
		t.Error("last_seen_at пуст при непустом журнале")
	}
}

// TestR762_NoClientTextInJournal — в журнале нет текста клиента (R761).
//
// Проверяется JSON целиком: если в записи появится поле с телом/промптом, тест
// покраснеет до того, как архив уедет в тикет.
func TestR762_NoClientTextInJournal(t *testing.T) {
	ResetAutoTuneJournalR762()
	RecordAutoTuneJournalR762(AutoTuneJournalEntryR762{
		Model:       "m",
		Event:       AutoTuneEventPlanR762,
		Reason:      AutoTuneReasonCtxOverAllocR762,
		Detail:      "ctx_over_allocation", // машинный код, не текст запроса
		CurrentNCtx: 65536, ProposedNCtx: 32768,
	})
	fields := AutoTuneJournalFieldsR762(10)
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	lowered := strings.ToLower(string(raw))
	for _, banned := range []string{`"body"`, `"prompt"`, `"content"`, `"messages"`, `"tail"`, `"preview"`} {
		if strings.Contains(lowered, banned) {
			t.Errorf("в журнале появился ключ с текстом (%s): %s", banned, raw)
		}
	}
	if fields["mode"] == nil {
		t.Error("режим применения (LB_AUTOTUNE_APPLY) не записан — журнал нельзя истолковать")
	}
}

// TestR762_PlanProducesJournalEntry — решение AutoTune строит запись с входами.
func TestR762_PlanProducesJournalEntry(t *testing.T) {
	ResetAutoTuneJournalR762()
	t.Setenv("LB_AUTOTUNE_APPLY", "recommend")

	current := journalModelR762()
	analysis := &AutoTuneAnalysis{
		ModelName:    current.Name,
		IsSubOptimal: true,
		Recommendations: []AutoTuneRecommendation{{
			Category: "context", Severity: "warning",
			CurrentNumCtx: current.ContextLength, RecommendedNumCtx: 16384,
		}},
	}
	plan := PlanApplyAutoTune(analysis, current)
	if plan == nil {
		t.Fatal("план не построен — сценарий теста сломался")
	}
	entries := RecentAutoTuneJournalR762(0)
	if len(entries) != 1 {
		t.Fatalf("в журнале %d записей, want 1: %+v", len(entries), entries)
	}
	e := entries[0]
	if e.Event != AutoTuneEventPlanR762 || e.Reason != AutoTuneReasonCtxOverAllocR762 {
		t.Errorf("event/reason = %s/%s", e.Event, e.Reason)
	}
	if e.Model != current.Name {
		t.Errorf("model = %q, want %q", e.Model, current.Name)
	}
	// ВХОДЫ: без них запись не отвечает «из чего считали».
	if e.CurrentNCtx != current.ContextLength || e.ProposedNCtx != 16384 {
		t.Errorf("окно: current=%d proposed=%d, want %d/%d",
			e.CurrentNCtx, e.ProposedNCtx, current.ContextLength, 16384)
	}
	if e.NLayers != 48 || e.KVSlots != 48 {
		t.Errorf("единицы: n_layers=%d kv_slots=%d, want 48/48 (визиты Inkling-2)", e.NLayers, e.KVSlots)
	}
	if e.Mode != AutoTuneApplyModeRecommend {
		t.Errorf("mode = %q, want %q (политика по умолчанию)", e.Mode, AutoTuneApplyModeRecommend)
	}
}

// TestR762_NoPlanStillJournaled — «менять нечего» тоже событие: иначе статистика
// видит только планы и доля проблемных моделей завышается.
func TestR762_NoPlanStillJournaled(t *testing.T) {
	ResetAutoTuneJournalR762()
	current := journalModelR762()
	if plan := PlanApplyAutoTune(&AutoTuneAnalysis{ModelName: current.Name, IsSubOptimal: false},
		current); plan != nil {
		t.Fatalf("для оптимальной модели план не нужен, получено %+v", plan)
	}
	entries := RecentAutoTuneJournalR762(0)
	if len(entries) != 1 || entries[0].Event != AutoTuneEventNeutralR762 {
		t.Fatalf("нейтральное решение не записано: %+v", entries)
	}
	if entries[0].Reason != AutoTuneReasonNoChangeR762 {
		t.Errorf("reason = %q, want %q", entries[0].Reason, AutoTuneReasonNoChangeR762)
	}
}

// TestR762_KvGuardSkipJournaled — подавление смены KV предохранителем видно в
// журнале отдельным кодом (живой случай R416: смена отменена, а reload всё равно
// запускался).
func TestR762_ApplyResultJournaled(t *testing.T) {
	ResetAutoTuneJournalR762()
	recordAutoTuneApplyResultR762("m", true, "R54.4: n_ctx 65536 → 32768")
	recordAutoTuneApplyResultR762("m", false, "contextSize: want 32768, got 65536")

	entries := RecentAutoTuneJournalR762(0)
	if len(entries) != 2 {
		t.Fatalf("записей %d, want 2", len(entries))
	}
	if entries[0].Event != AutoTuneEventApplyFailedR762 {
		t.Errorf("первая (свежайшая) запись = %s, want %s", entries[0].Event, AutoTuneEventApplyFailedR762)
	}
	if entries[1].Event != AutoTuneEventApplyR762 {
		t.Errorf("вторая запись = %s, want %s", entries[1].Event, AutoTuneEventApplyR762)
	}
	stats := AutoTuneJournalStats()
	if stats.EventsApplied != 1 {
		t.Errorf("events_applied = %d, want 1", stats.EventsApplied)
	}
}
