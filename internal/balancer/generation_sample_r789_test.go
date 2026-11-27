// generation_sample_r789_test.go — R789 (2026-11-27): «скорость недостоверная».
//
// ЖИВОЙ ДЕФЕКТ (архив 2026-11-27): DurationMs считался от СТАРТА запроса и
// включал очередь, загрузку модели и prefill. При prompt 50 566 токенов
// first_content_ms доходил до 379 808 ms, и «токены в секунду» из полного окна
// занижали скорость декода в разы: карточка группы показывала одно, а реальный
// eval_duration от llama.cpp — другое. Здесь закреплено: скорость считается от
// ПЕРВОГО токена, полное время остаётся отдельным полем, а при неизвестном
// первом токене поведение прежнее (не выдумываем).
package balancer

import (
	"testing"
	"time"
)

func r789Proxy(t *testing.T) *Proxy {
	t.Helper()
	return &Proxy{modelLatencyTracker: NewModelLatencyTracker()}
}

// r789LastSample — последний семпл модели (трекер в том же пакете).
func r789LastSample(t *testing.T, p *Proxy, model string) ModelSample {
	t.Helper()
	p.modelLatencyTracker.mu.Lock()
	defer p.modelLatencyTracker.mu.Unlock()
	samples := p.modelLatencyTracker.models[model]
	if len(samples) == 0 {
		t.Fatalf("нет семплов для %q", model)
	}
	return samples[len(samples)-1]
}

// TestR789_DecodeSpeedFromFirstToken — 100 токенов, старт 10 с назад, первый
// токен 2 с назад → скорость ≈50 tok/s, а не 10 (как было из полного окна).
func TestR789_DecodeSpeedFromFirstToken(t *testing.T) {
	p := r789Proxy(t)
	now := time.Now()
	start := now.Add(-10 * time.Second)
	firstDelta := now.Add(-2 * time.Second)

	p.recordGenerationSample("m", 100, start, firstDelta)

	stats := p.modelLatencyTracker.GetStats("m")
	if stats.SampleCount != 1 {
		t.Fatalf("семплов = %d, ожидался 1", stats.SampleCount)
	}
	if stats.AvgTokensPerSec < 40 || stats.AvgTokensPerSec > 60 {
		t.Fatalf("скорость = %.1f tok/s, ожидалось ~50 (100 токенов за 2 с декода)", stats.AvgTokensPerSec)
	}

	s := r789LastSample(t, p, "m")
	if s.DurationMs < 1500 || s.DurationMs > 2500 {
		t.Fatalf("DurationMs = %d, ожидалось ~2000 (окно декода, не полное время)", s.DurationMs)
	}
	if s.TotalMs < 9000 || s.TotalMs > 11000 {
		t.Fatalf("TotalMs = %d, ожидалось ~10000 (полная длительность запроса)", s.TotalMs)
	}
	if s.FirstByteLatencyMs < 7500 || s.FirstByteLatencyMs > 8500 {
		t.Fatalf("FirstByteLatencyMs = %d, ожидалось ~8000", s.FirstByteLatencyMs)
	}
}

// TestR789_UnknownFirstTokenKeepsFullWindow — первого токена не знаем: скорость
// считается по полному окну (прежнее поведение, без выдумки).
func TestR789_UnknownFirstTokenKeepsFullWindow(t *testing.T) {
	p := r789Proxy(t)
	start := time.Now().Add(-10 * time.Second)

	p.recordGenerationSample("m", 100, start, time.Time{})

	stats := p.modelLatencyTracker.GetStats("m")
	if stats.AvgTokensPerSec < 5 || stats.AvgTokensPerSec > 20 {
		t.Fatalf("скорость = %.1f, ожидалось ~10 (100 токенов за 10 с)", stats.AvgTokensPerSec)
	}
	s := r789LastSample(t, p, "m")
	// Полное время известно всегда; при неизвестном первом токене окно декода
	// совпадает с полным (никаких выдуманных чисел).
	if s.TotalMs < 9000 || s.TotalMs > 11000 {
		t.Fatalf("TotalMs = %d, ожидалось ~10000", s.TotalMs)
	}
	if s.DurationMs != s.TotalMs {
		t.Fatalf("DurationMs=%d ≠ TotalMs=%d: без первого токена окно декода = полное время",
			s.DurationMs, s.TotalMs)
	}
}

// TestR789_DecodeWindowTooShortIgnored — декод короче порога шума: остаётся
// полное окно (иначе tok/s выходит 10^4 и «измерение» врёт сильнее отсутствия).
func TestR789_DecodeWindowTooShortIgnored(t *testing.T) {
	p := r789Proxy(t)
	now := time.Now()
	start := now.Add(-5 * time.Second)
	firstDelta := now.Add(-10 * time.Millisecond) // декод ~10 мс — шум

	p.recordGenerationSample("m", 2, start, firstDelta)

	s := r789LastSample(t, p, "m")
	if s.DurationMs < 4000 {
		t.Fatalf("DurationMs = %d, ожидалось полное окно ~5000 при шумном декоде", s.DurationMs)
	}
}
