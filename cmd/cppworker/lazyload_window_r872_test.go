package main

// lazyload_window_r872_test.go — R872 (2026-12-11): явное окно клиента решает
// клиент, а не план воркера.
//
// ЖИВОЙ СИМПТОМ (архив diag-a1af3c1e + жалоба «потеря текста»): клиент просил
// 131072, воркер поднимал модель с меньшим окном (strategy.NCtx), а клиент
// продолжал считать, что у него 131072. Ответы обрезались/приходили пустыми уже
// на стороне клиента. R872: либо исполняем запрошенное, либо отказываем с
// числами до загрузки.

import "testing"

func TestR872_LazyLoadExplicitWindowWinsOverStrategy(t *testing.T) {
	// Клиент просил 131072 (суммарно с 2 слотами), стратегия предлагает 65536.
	if got := lazyLoadAppliedWindowR872(65536, 131072, 65536); got != 131072 {
		t.Fatalf("applied=%d, want 131072: явное окно клиента не подменяется планом воркера", got)
	}
}

func TestR872_LazyLoadNoExplicitUsesStrategy(t *testing.T) {
	// Клиент окно не задавал — планирование воркера уместно (профиль/env).
	if got := lazyLoadAppliedWindowR872(0, 32768, 16384); got != 16384 {
		t.Fatalf("applied=%d, want 16384: без запроса клиента план воркера применяется", got)
	}
}

func TestR872_LazyLoadStrategyZeroFallsBackToChosen(t *testing.T) {
	if got := lazyLoadAppliedWindowR872(0, 32768, 0); got != 32768 {
		t.Fatalf("applied=%d, want 32768 (выбранное окно профиля/env)", got)
	}
	if got := lazyLoadAppliedWindowR872(4096, 0, 0); got != 0 {
		t.Fatalf("applied=%d, want 0: окна нет — числа не выдумываем", got)
	}
}

func TestR872_LazyLoadWindowIsExplicit(t *testing.T) {
	if !lazyLoadWindowIsExplicitR872(1) || lazyLoadWindowIsExplicitR872(0) || lazyLoadWindowIsExplicitR872(-1) {
		t.Fatal("явным окном считается только положительный num_ctx клиента")
	}
}
