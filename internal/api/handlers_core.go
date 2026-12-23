package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"ollama-loadbalancer/internal/balancer"
	"ollama-loadbalancer/pkg/logger"
	"ollama-loadbalancer/pkg/types"
)

// ============================================================
// Core handlers (health, WebSocket, admin, static, autoPull)
// ============================================================

// pingHandler — liveness probe: всегда 200 OK, пока HTTP-сервер жив.
// Не зависит от состояния бэкендов. Используется в Docker healthcheck
// (`/api/v1/health` может вернуть 503 в режиме degraded, что вызывает
// restart loop до того, как бэкенды успели зарегистрироваться).
//
// R284 (2026-10-29): но «HTTP-сервер жив» ≠ «балансер работает». Живой дефект:
// балансер вставал в дедлок на p.mu, /api/v1/health не отвечал вовсе (000), а
// контейнер оставался healthy — healthcheck ходил сюда, а этот обработчик лок не
// трогал. Теперь пинг ДОПОЛНИТЕЛЬНО проверяет, что p.mu берётся за
// lockProbeBudget: если нет — 503 reason=lock_stuck, и Docker перезапустит
// контейнер вместо того, чтобы показывать оператору зелёный статус мёртвого API.
const pingLockProbeBudget = 2 * time.Second

// healthLockProbeBudget — бюджет пробы лока для «глубокого» health. Дольше ping,
// потому что сюда ходят люди и мониторинг, а не Docker с интервалом 10 с.
const healthLockProbeBudget = 3 * time.Second

func (s *Server) pingHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")

	if s.proxy != nil {
		if ok, waited := s.proxy.ProbeLocksHealthy(pingLockProbeBudget); !ok {
			// R1108: раньше отказ ping был полностью невидим в логе, поэтому
			// Docker-статус unhealthy нельзя было объяснить по архиву. Пишем
			// факт, бюджет и число in-flight запросов (без токенов/тел).
			logger.Get().Warnw("health: ping lock probe failed",
				"probe", "ping",
				"reason", "lock_stuck",
				"lock_wait_ms", int(waited/time.Millisecond),
				"lock_budget_ms", int(pingLockProbeBudget/time.Millisecond),
				"inflight_requests", s.proxy.InflightActiveCountR1108(),
				"inflight_streams", s.proxy.InflightActiveStreamsR1108())
			// Не «healthy»: лок не берётся, значит кластерное состояние отдать
			// невозможно и все запросы, которым нужен p.mu, уже стоят.
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"stuck","reason":"lock_stuck","lock_wait_ms":` +
				itoa(int(waited/time.Millisecond)) + `}`))
			return
		}
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

// healthHandler - глубокая проверка здоровья API (Docker healthcheck)
//
// R284 (2026-10-29): СНАЧАЛА проба лока. Раньше первым делом вызывался
// GetClusterState, который берёт p.mu.RLock: при дедлоке обработчик вставал
// навсегда, клиент получал 000 (таймаут), и «глубокий health» не мог сказать
// причину. Теперь причина называется прямо: reason=lock_stuck.
func (s *Server) healthHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if s.proxy != nil {
		if ok, waited := s.proxy.ProbeLocksHealthy(healthLockProbeBudget); !ok {
			logger.Get().Warnw("health: deep lock probe failed",
				"probe", "health",
				"reason", "lock_stuck",
				"lock_wait_ms", int(waited/time.Millisecond),
				"lock_budget_ms", int(healthLockProbeBudget/time.Millisecond),
				"inflight_requests", s.proxy.InflightActiveCountR1108(),
				"inflight_streams", s.proxy.InflightActiveStreamsR1108())
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusServiceUnavailable)
			encoder := json.NewEncoder(w)
			encoder.SetIndent("", "  ")
			_ = encoder.Encode(map[string]interface{}{
				"status":        "unhealthy",
				"reason":        "lock_stuck",
				"lockWaitMs":    int(waited / time.Millisecond),
				"timestamp":     time.Now().UTC(),
				"detail":        "балансер держит p.mu дольше бюджета пробы: HTTP-сервер жив, кластерное состояние недоступно",
				"lockBudgetSec": int(healthLockProbeBudget / time.Second),
			})
			return
		}
	}

	state := s.proxy.GetClusterState()

	// Считаем бэкенды с агентом
	hasAgentCount := 0
	for _, b := range state.Backends {
		if b.HasAgent {
			hasAgentCount++
		}
	}

	// Статус HTTP: 503 если нет ни одного healthy бэкенда при наличии зарегистрированных
	httpStatus := http.StatusOK
	statusText := "healthy"

	if state.TotalBackends > 0 && state.HealthyBackends == 0 {
		httpStatus = http.StatusServiceUnavailable
		statusText = "degraded"
	}

	response := map[string]interface{}{
		"status":          statusText,
		"timestamp":       time.Now().UTC(),
		"version":         "1.0.0",
		"healthyBackends": state.HealthyBackends,
		"totalBackends":   state.TotalBackends,
		"hasAgents":       hasAgentCount,
		"totalRequests":   state.TotalRequests,
		"authEnabled":     false,
		"authHeader":      "X-API-Token",
		"wsEndpoint":      "/ws/metrics",
	}

	if s.authenticator != nil {
		response["authEnabled"] = s.authenticator.IsEnabled()
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(httpStatus)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	encoder.Encode(response)
}

// wsMetricsHandler - WebSocket для real-time метрик (event-driven + гибридный ping)
// wsReadDeadline — окно, в течение которого отсутствие любых кадров от
// клиента считается разрывом. Продлевается control-pong'ом (см. ping ниже)
// и любым входящим сообщением.
const wsReadDeadline = 90 * time.Second

// wsSnapshotWriteDeadline — сколько ждём ОДНУ запись снапшота clusterState.
//
// Было 30 с (inline в обработчике). Причина уменьшить: за 30 с в канале
// подписчика (буфер 100) накапливается поток устаревших состояний, и клиент
// получал их пачкой уже после того, как они перестали быть правдой. Свежий
// снапшот — это данные, которые важны «сейчас»; если сокет не принял его за
// 15 с, клиент действительно не читает, и соединение закрывается (браузер
// переподключится сам — см. ws_snapshot_coalesce.go).
const wsSnapshotWriteDeadline = 15 * time.Second

// wsMetricsHandler — WebSocket handler для live-метрик.
func (s *Server) wsMetricsHandler(w http.ResponseWriter, r *http.Request) {
	// Auth до Upgrade. R493f (2026-11-17): сессия WebUI — законный доступ наравне
	// с токеном (см. AuthorizeWS). Раньше требовался только `?token=`, поэтому у
	// вошедшего оператора /ws/metrics не поднимался вовсе, и дашборд жил без
	// живого графика.
	if err := s.authenticator.AuthorizeWS(r); err != nil {
		http.Error(w, "Unauthorized: session or token required", http.StatusUnauthorized)
		return
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		logger.Get().Errorw("websocket upgrade error", "error", err)
		return
	}
	defer conn.Close()

	// Генерация уникального ID клиента
	clientID := fmt.Sprintf("client-%d", time.Now().UnixNano())

	// Канал для сигнала об отключении
	done := make(chan struct{})
	defer close(done)

	// Устанавливаем начальный write deadline
	conn.SetWriteDeadline(time.Now().Add(60 * time.Second))

	// Подписка на EventBus (event-driven)
	eventSubID, eventChan := s.proxy.SubscribeEvents()
	defer s.proxy.UnsubscribeEvents(eventSubID)

	// Подписка на periodic snapshot (fallback / heartbeat)
	metricsChan := s.metricsBroker.Subscribe(clientID, done)
	defer s.metricsBroker.Unsubscribe(clientID)

	// Канал для ошибок чтения
	errChan := make(chan error, 1)

	// Настраиваем read deadline и pong handler.
	//
	// R65d (2026-09-20) — ИСПРАВЛЕНИЕ ОБРЫВА WS КАЖДЫЕ 90 СЕКУНД.
	//
	// Было: deadline ставился один раз, и обновлялся ТОЛЬКО в SetPongHandler.
	// Но сервер не отправлял control-frame ping — вместо него уходил
	// ТЕКСТОВЫЙ JSON {"eventType":"ping"} (case <-pingTicker.C ниже). Браузер
	// на текстовый кадр control-pong'ом не отвечает, поэтому pong handler не
	// вызывался, deadline истекал ровно через 90s, ReadMessage падал с
	// i/o timeout → handler возвращался → сокет закрывался. Клиент переподключался
	// (счётчик попыток сбрасывается на onopen), и цикл повторялся бесконечно:
	// «WebSocket error» в консоли каждые ~90 секунд и подвисания дашборда.
	//
	// Теперь: (1) настоящий control-ping через WriteControl — на него браузер
	// отвечает pong автоматически, что и продлевает deadline; (2) deadline
	// обновляется на каждом успешном ReadMessage — клиентский текстовый
	// keep-alive (websocket.js:107-113) тоже продлевает соединение.
	conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
		return nil
	})

	// Goroutine для чтения сообщений от клиента (ping/pong/close).
	go func() {
		for {
			_, _, err := conn.ReadMessage()
			if err != nil {
				errChan <- err
				return
			}
			// Любой входящий кадр = клиент жив → продлеваем deadline.
			conn.SetReadDeadline(time.Now().Add(wsReadDeadline))
		}
	}()

	// Ping ticker.
	//
	// R65d (2026-09-20): 15s → 2s. Control-ping продлевает read deadline на
	// СТОРОНЕ КЛИЕНТА; интервал 15s был слишком близок к 30-60s idle-таймаутам
	// промежуточных прокси, а также делал keep-alive трудно проверяемым в
	// тестах. 2s — стандартная практика для WS heartbeat (RFC 6455 §5.5.2
	// рекомендует периодические ping при простое).
	pingTicker := time.NewTicker(2 * time.Second)
	defer pingTicker.Stop()

	// Отправка начального состояния кластера
	initialState := s.metricsBroker.GetClusterState(s.proxy)
	if err := conn.WriteJSON(map[string]interface{}{
		"eventType": "clusterState",
		"timestamp": time.Now().UTC(),
		"data":      initialState,
	}); err != nil {
		logger.Get().Errorw("failed to send initial websocket state", "error", err)
		return
	}

	// Основной цикл: event-driven + periodic snapshot + ping
	for {
		select {
		case ev, ok := <-eventChan:
			if !ok {
				return
			}
			// Отправляем событие клиенту с eventType wrapper + write deadline
			// R54.8 (2026-08-24): добавлены model/severity/source/message — раньше
			// клиенты получали только eventType+timestamp+backendId+data, что
			// заставляло их парсить human-readable строку из ev.Data. Теперь WebUI
			// toast handler может показать конкретный model + severity.
			conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
			wrapper := map[string]interface{}{
				"eventType": string(ev.Type),
				"timestamp": ev.Timestamp,
				"backendId": ev.BackendID,
				"model":     ev.Model,
				"severity":  string(ev.Severity),
				"source":    ev.Source,
				"message":   ev.Message,
				"data":      ev.Data,
			}
			if err := conn.WriteJSON(wrapper); err != nil {
				logger.Get().Errorw("failed to send websocket event", "error", err)
				return
			}

		case data, ok := <-metricsChan:
			if !ok {
				return
			}
			// R661 (2026-11-20): СКЛЕИВАНИЕ СНАПШОТОВ.
			//
			// Живая жалоба: `failed to send websocket snapshot` и «нет связи» в
			// браузере. Канал подписчика держит до 100 снапшотов; медленный клиент
			// получал их по одному, на каждый — 30 с write deadline, и одна
			// застрявшая запись рвала соединение ради данных, которые уже устарели.
			// Теперь берём ПОСЛЕДНИЙ снапшот, промежуточные отбрасываем: стоимость
			// тика не зависит от отставания клиента, а в лог попадает, сколько
			// устаревших пропущено (иначе «склейка» выглядела бы как потеря данных).
			data, coalesced, drainedClosed := drainLatestClusterSnapshot(metricsChan, data)
			if drainedClosed {
				return
			}
			conn.SetWriteDeadline(time.Now().Add(wsSnapshotWriteDeadline))
			// Periodic snapshot — отправляем как clusterState
			var clusterState types.ClusterState
			if err := json.Unmarshal(data, &clusterState); err != nil {
				logger.Get().Errorw("failed to unmarshal cluster state", "error", err)
				continue
			}
			wrapper := map[string]interface{}{
				"eventType": "clusterState",
				"timestamp": time.Now().UTC(),
				"data":      clusterState,
			}
			if err := conn.WriteJSON(wrapper); err != nil {
				// R661: причина называет, ЧТО произошло. «Не читает поток» —
				// единственный случай, когда соединение действительно надо
				// закрывать: сокет не принял одну свежую запись за
				// wsSnapshotWriteDeadline. Склеенные устаревшие снапшоты (coalesced)
				// показывают, насколько клиент отставал.
				logger.Get().Warnw("websocket: снапшот не отправлен — клиент не читает поток, закрываем соединение",
					"client", clientID, "coalesced_skipped", coalesced,
					"write_deadline_sec", int(wsSnapshotWriteDeadline.Seconds()),
					"error", err)
				return
			}

		case <-pingTicker.C:
			// R65d (2026-09-20): отправляем НАСТОЯЩИЙ control-ping.
			//
			// Раньше здесь уходил текстовый JSON {"eventType":"ping"}, который
			// НЕ продлевал read deadline на сервере (браузер отвечает pong'ом
			// только на control-frame ping). Именно из-за этого соединение
			// гарантированно умирало через 90 секунд — см. комментарий выше.
			//
			// control-ping нужен и как keep-alive для промежуточных прокси.
			conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				return
			}
			// Текстовый ping оставляем: WebUI использует его как heartbeat для
			// UI-индикатора связи (app-listeners.js case 'ping').
			if err := conn.WriteJSON(map[string]interface{}{
				"eventType": "ping",
				"timestamp": time.Now().UTC(),
			}); err != nil {
				return
			}

		case err := <-errChan:
			logger.Get().Warnw("websocket read error", "error", err)
			return

		case <-done:
			return
		}
	}
}

// webuiStaticDir — каталог статики WebUI (css/js/img/monitor.html/health.html)
// в рантайме или при запуске из репозитория.
//
// R66c (2026-09-22): тот же набор кандидатов, что у healthUIHandler.
// docker/balancer/Dockerfile копирует webui/{monitor,health}.html + css/js/img
// в образ (/app/webui), поэтому в Docker каталог всегда есть.
//
// R66d (2026-09-22): кандидат принимается только если в нём реально лежит
// monitor.html. Раньше проверялось лишь существование каталога с подходящим
// именем, и при cwd = tests/ выигрывал tests/webui (там фикстура
// tests/webui/sparkline.test.js): monitor.html в нём нет, поэтому GET /monitor
// отдавал 404 «Monitor page not found», а тот же путь использовался для раздачи
// /js//css//img в routes.go. Симптом был скрыт legacy-копией
// cmd/monitor/monitor.html, которая подхватывалась следующим кандидатом.
func webuiStaticDir() (string, bool) {
	for _, d := range []string{
		"/app/webui",  // Docker: WORKDIR /app
		"webui",       // запуск из корня репозитория
		"../webui",    // dev: cwd = internal/api
		"../../webui", // go test из internal/api
		"../../../webui",
	} {
		st, err := os.Stat(d)
		if err != nil || !st.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(d, "monitor.html")); err != nil {
			// Одноимённый каталог без страницы монитора (например tests/webui).
			continue
		}
		return d, true
	}
	return "", false
}

// monitorHandler - отдаёт HTML страницу монитора
func (s *Server) monitorHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Пути для поиска monitor.html.
	//
	// R66c (2026-09-22): канонический файл — webui/monitor.html; именно его
	// копирует docker/balancer/Dockerfile в /app/webui/monitor.html. В списке
	// его НЕ БЫЛО — handler искал только /app/monitor.html и legacy-копию
	// cmd/monitor/monitor.html, которых в образе нет, поэтому GET /monitor в
	// бандле всегда возвращал 404 «Monitor page not found», хотя файл в образе
	// лежал. Канонический путь теперь первый в списке.
	//
	// R66d (2026-09-22): legacy-копия cmd/monitor/monitor.html удалена (55 КБ,
	// дубликат webui/monitor.html, последний раз правилась в v0.5.9) — её никто
	// не отдавал и не собирал, а в списке путей она маскировала баг: при cwd с
	// одноимённым каталогом без страницы (tests/webui) handler молча отдавал
	// legacy-файл вместо канонического. Остаётся /app/monitor.html как fallback
	// для старых образов, куда страницу копировали в корень.
	paths := make([]string, 0, 3)
	if dir, ok := webuiStaticDir(); ok {
		paths = append(paths, filepath.Join(dir, "monitor.html"))
	}
	paths = append(paths, "/app/monitor.html")

	var data []byte
	var monitorPath string
	var err error
	for _, p := range paths {
		data, err = os.ReadFile(p)
		if err == nil {
			monitorPath = p
			break
		}
	}

	if err != nil {
		logger.Get().Errorw("monitor.html not found", "error", err)
		http.Error(w, "Monitor page not found", http.StatusNotFound)
		return
	}

	htmlStr := string(data)

	// Встраиваем WEBUI_CONFIG и config.js inline.
	// WEBUI_CONFIG должен содержать те же поля, что и webui/js/modules/config.js:
	// API_BASE, API_BASE_URL, API_TOKEN, CPPWORKER_URL, REFRESH_INTERVAL и т.д.
	// Для обратной совместимости с monitor.html/state.js также сохраняем apiBase/dashboardUrl.
	//
	// apiBase вычисляем из текущего запроса: relative path ('') корректно работает
	// как при прямом доступе, так и за nginx-прокси. Если явно задан X-Forwarded-Prefix,
	// используем его.
	apiBase := strings.TrimSuffix(r.Header.Get("X-Forwarded-Prefix"), "/")
	if apiBase == "" {
		// Для Docker/nginx relative path всегда безопасен.
		apiBase = ""
	}

	configObj := fmt.Sprintf(
		`window.WEBUI_CONFIG={apiBase:"%s",dashboardUrl:"/",API_BASE:"%s",API_BASE_URL:"%s",API_TOKEN:"",CPPWORKER_URL:"http://localhost:18092",REFRESH_INTERVAL:5000,MAX_RECONNECT_ATTEMPTS:10,RECONNECT_INTERVAL_BASE:3000,WS_URL:null};`,
		apiBase, apiBase, apiBase,
	)

	configPath := filepath.Join(filepath.Dir(monitorPath), "config.js")
	if configData, configErr := os.ReadFile(configPath); configErr == nil {
		inline := fmt.Sprintf(
			`<script>%s</script>`+"\n"+`<script>%s</script>`,
			configObj,
			string(configData),
		)
		// Заменяем <script src="config.js"></script> на inline-скрипты
		if strings.Contains(htmlStr, `<script src="config.js"></script>`) {
			htmlStr = strings.Replace(htmlStr, `<script src="config.js"></script>`, inline, 1)
		} else {
			// Fallback: вставляем перед </head>
			htmlStr = strings.Replace(htmlStr, "</head>", inline+"\n</head>", 1)
		}
	} else {
		// config.js не найден — встраиваем только WEBUI_CONFIG
		inline := `<script>` + configObj + `</script>`
		if strings.Contains(htmlStr, `<script src="config.js"></script>`) {
			htmlStr = strings.Replace(htmlStr, `<script src="config.js"></script>`, inline, 1)
		} else {
			htmlStr = strings.Replace(htmlStr, "</head>", inline+"\n</head>", 1)
		}
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(htmlStr))
}

// healthUIHandler — отдаёт HTML страницу cluster health (F.γ, 2026-06-28).
//
// Страница полностью самодостаточна: inline i18n (RU+EN) + inline тема.
// Данные берёт из /api/v1/health/detailed (handlers_health.go:healthDetailedHandler).
//
// Поиск health.html:
//  1. /app/webui/health.html         — runtime в Docker (CMD задаёт WORKDIR /app)
//  2. webui/health.html              — локальная разработка из корня репо
//  3. ../webui/health.html           — dev-режим из internal/api
func (s *Server) healthUIHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	paths := []string{
		"/app/webui/health.html",
		"webui/health.html",
		"../webui/health.html",
		// go test из internal/api: cwd = internal/api, нужно ../../webui/health.html
		"../../webui/health.html",
		"../../../webui/health.html",
	}

	var data []byte
	var err error
	for _, p := range paths {
		data, err = os.ReadFile(p)
		if err == nil {
			break
		}
	}

	if err != nil {
		logger.Get().Errorw("health.html not found", "error", err)
		http.Error(w, "Health page not found", http.StatusNotFound)
		return
	}

	// apiBase: relative path корректно работает и за nginx-прокси, и при прямом доступе.
	apiBase := strings.TrimSuffix(r.Header.Get("X-Forwarded-Prefix"), "/")

	// Встраиваем WEBUI_CONFIG (для будущей интеграции с основным webui,
	// сейчас health.html читает только apiBase). Inline-вариант — самый
	// простой и не зависит от того, какие файлы есть в /app/webui.
	configObj := fmt.Sprintf(
		`<script>window.WEBUI_CONFIG={apiBase:"%s",dashboardUrl:"/",API_BASE:"%s",API_BASE_URL:"%s",API_TOKEN:"",CPPWORKER_URL:"http://localhost:18092",REFRESH_INTERVAL:5000};</script>`,
		apiBase, apiBase, apiBase,
	)

	htmlStr := string(data)
	// Вставляем WEBUI_CONFIG перед </head> (если уже есть — заменяем).
	if strings.Contains(htmlStr, "</head>") {
		htmlStr = strings.Replace(htmlStr, "</head>", configObj+"\n</head>", 1)
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(htmlStr))
}

// restartHandler - перезапуск балансера (только для webui)
func (s *Server) restartHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	logger.Get().Infow("balancer restart requested via API")

	// Запускаем перезапуск в goroutine, чтобы ответить клиенту до остановки
	go func() {
		time.Sleep(500 * time.Millisecond) // Даём время на отправку ответа
		if err := s.proxy.Restart(); err != nil {
			logger.Get().Errorw("balancer restart failed", "error", err)
		}
	}()

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"success": true,
		"message": "Balancer restart initiated. The process will exit and be restarted by the supervisor.",
	})
}

// staticFileHandler — обработчик статических файлов (favicon, logo, etc.)
func (s *Server) staticFileHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	fileName := filepath.Base(r.URL.Path)
	if fileName == "." || fileName == "/" {
		http.NotFound(w, r)
		return
	}

	// Пути для поиска (сначала runtime Docker, потом локальная разработка)
	paths := []string{
		filepath.Join("/app", fileName),
		filepath.Join("webui", fileName),
		filepath.Join("../webui", fileName),
	}

	var data []byte
	var err error
	for _, p := range paths {
		data, err = os.ReadFile(p)
		if err == nil {
			break
		}
	}

	if err != nil {
		http.NotFound(w, r)
		return
	}

	// Определяем Content-Type
	contentType := "application/octet-stream"
	switch {
	case strings.HasSuffix(fileName, ".png"):
		contentType = "image/png"
	case strings.HasSuffix(fileName, ".ico"):
		contentType = "image/x-icon"
	case strings.HasSuffix(fileName, ".svg"):
		contentType = "image/svg+xml"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

// autoPullHandler — управление конфигурацией автоматической загрузки моделей (Pull-on-Demand).
func (s *Server) autoPullHandler(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		// Возвращаем конфигурацию и активные загрузки
		activePulls := []map[string]interface{}{}
		if s.proxy.AutoPull != nil {
			activePulls = s.proxy.AutoPull.GetActivePulls()
		}

		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"enabled":       s.config.Balancing.AutoPull.Enabled,
			"maxConcurrent": s.config.Balancing.AutoPull.MaxConcurrent,
			"pullTimeout":   s.config.Balancing.AutoPull.PullTimeout,
			"retryCount":    s.config.Balancing.AutoPull.RetryCount,
			"activePulls":   activePulls,
		})

	case http.MethodPut:
		var req struct {
			Enabled       *bool   `json:"enabled"`
			MaxConcurrent *int    `json:"maxConcurrent"`
			PullTimeout   *string `json:"pullTimeout"`
			RetryCount    *int    `json:"retryCount"`
		}

		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false,
				"error":   "Invalid request body",
			})
			return
		}

		// Валидация
		if req.PullTimeout != nil {
			if _, err := time.ParseDuration(*req.PullTimeout); err != nil {
				s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
					"success": false,
					"error":   fmt.Sprintf("Invalid pullTimeout: %v. Use Go duration format (e.g. '5m', '10m')", err),
				})
				return
			}
		}
		if req.MaxConcurrent != nil && *req.MaxConcurrent < 0 {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false,
				"error":   "maxConcurrent must be >= 0",
			})
			return
		}
		if req.RetryCount != nil && *req.RetryCount < 0 {
			s.writeJSON(w, http.StatusBadRequest, map[string]interface{}{
				"success": false,
				"error":   "retryCount must be >= 0",
			})
			return
		}

		// Применяем изменения
		if req.Enabled != nil {
			s.config.Balancing.AutoPull.Enabled = *req.Enabled
		}
		if req.MaxConcurrent != nil {
			s.config.Balancing.AutoPull.MaxConcurrent = *req.MaxConcurrent
		}
		if req.PullTimeout != nil {
			s.config.Balancing.AutoPull.PullTimeout = *req.PullTimeout
		}
		if req.RetryCount != nil {
			s.config.Balancing.AutoPull.RetryCount = *req.RetryCount
		}

		// Обновляем конфигурацию в AutoPullManager если он инициализирован
		if s.proxy.AutoPull != nil {
			s.proxy.AutoPull.SetConfig(s.config.Balancing.AutoPull)
		} else if s.config.Balancing.AutoPull.Enabled {
			// Если менеджер ещё не создан, но мы включили — создаём
			s.proxy.AutoPull = balancer.NewAutoPullManager(s.proxy, s.config.Balancing.AutoPull)
		}

		// Сохраняем конфигурацию на диск
		if s.configSaver != nil {
			if err := s.configSaver(); err != nil {
				logger.Get().Warnw("failed to save auto-pull config to disk",
					"error", err)
			}
		}

		s.writeJSON(w, http.StatusOK, map[string]interface{}{
			"success": true,
			"config": map[string]interface{}{
				"enabled":       s.config.Balancing.AutoPull.Enabled,
				"maxConcurrent": s.config.Balancing.AutoPull.MaxConcurrent,
				"pullTimeout":   s.config.Balancing.AutoPull.PullTimeout,
				"retryCount":    s.config.Balancing.AutoPull.RetryCount,
			},
			"message": "Auto-pull configuration updated successfully",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// autoPullStatusHandler — получение статуса активных и завершённых загрузок моделей
func (s *Server) autoPullStatusHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	activePulls := []map[string]interface{}{}
	if s.proxy.AutoPull != nil {
		activePulls = s.proxy.AutoPull.GetActivePulls()
	}

	s.writeJSON(w, http.StatusOK, map[string]interface{}{
		"enabled":     s.config.Balancing.AutoPull.Enabled,
		"activePulls": activePulls,
		"totalActive": len(activePulls),
	})
}
