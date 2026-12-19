package i18n

// R914: API оптимизатора контекста (C0).
func init() {
	Register(map[string]map[Lang]string{
		"api.context_optimizer.admin_required": {
			RU: "изменение настроек оптимизатора контекста требует прав администратора",
			EN: "changing context optimizer settings requires administrator rights",
		},
		"api.context_optimizer.invalid_json": {
			RU: "не удалось разобрать настройки оптимизатора: %v",
			EN: "failed to parse context optimizer settings: %v",
		},
		"api.context_optimizer.session_not_found": {
			RU: "сессия оптимизатора не найдена (истекла по TTL или уже закрыта)",
			EN: "context optimizer session not found (expired by TTL or already closed)",
		},
		"api.context_optimizer.preview_body_required": {
			RU: "для предпросмотра нужно передать тело chat-запроса в поле body",
			EN: "the preview requires a chat request body in the body field",
		},
	})
}
