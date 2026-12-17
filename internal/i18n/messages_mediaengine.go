package i18n

func init() { Register(messagesMediaEngine) }

// messagesMediaEngine — mediaengine/engine.go: выбор движка и модели, гейт
// установки весов и каталог артефактов.
//
// Русские тексты сохранены дословно: на них опираются тесты Resolve и
// подсказки оператору.
var messagesMediaEngine = map[string]map[Lang]string{
	"mediaengine.engine.lifecycle_unsupported": {
		RU: "движок не управляет загрузкой модели",
		EN: "the engine does not manage model loading",
	},
	"mediaengine.engine.empty_catalog": {
		RU: "медиа-движки: каталог пуст",
		EN: "media engines: the catalog is empty",
	},
	"mediaengine.engine.unsupported_protocol": {
		RU: "медиа-движки: protocol %q не поддержан",
		EN: "media engines: protocol %q is not supported",
	},
	"mediaengine.engine.no_enabled_engines": {
		RU: "медиа-движки: нет ни одного включённого движка",
		EN: "media engines: there is not a single enabled engine",
	},
	"mediaengine.engine.unsupported_format": {
		RU: "формат %q не поддержан (ожидалось %s)",
		EN: "format %q is not supported (expected %s)",
	},
	"mediaengine.engine.engine_kind_mismatch": {
		RU: "движок %q — %s, а формат %q — %s; выберите движок вида %s",
		EN: "engine %q is %s, while format %q is %s; choose an engine of kind %s",
	},
	"mediaengine.engine.engine_model_missing": {
		RU: "у движка %q нет модели %q (есть: %s)",
		EN: "engine %q has no model %q (available: %s)",
	},
	"mediaengine.engine.engine_no_models": {
		RU: "у движка %q нет ни одной модели",
		EN: "engine %q has no models at all",
	},
	"mediaengine.engine.unknown_model": {
		RU: "модель %q неизвестна (движки: %s; модели: %s)",
		EN: "model %q is unknown (engines: %s; models: %s)",
	},
	"mediaengine.engine.no_engine_for_format": {
		RU: "нет движка %s, умеющего формат %q (доступны: %s)",
		EN: "there is no %s engine that supports format %q (available: %s)",
	},
	"mediaengine.engine.model_format_unsupported": {
		RU: "модель %q движка %q не умеет формат %q (умеет: %s)",
		EN: "model %q of engine %q does not support format %q (supports: %s)",
	},
	"mediaengine.engine.model_not_installed": {
		RU: "весов %s/%s нет на диске: %s",
		EN: "no weights for %s/%s on disk: %s",
	},
	"mediaengine.engine.download_hint": {
		RU: "скачайте модель: POST /api/media/hf/pull {\"engine\":%q,\"model\":%q}",
		EN: "download the model: POST /api/media/hf/pull {\"engine\":%q,\"model\":%q}",
	},
	"mediaengine.engine.artifacts_dir_failed": {
		RU: "каталог артефактов",
		EN: "artifact directory",
	},
	"mediaengine.engine.builtin_catalog_warning": {
		RU: "каталог движков не задан: работаю на встроенной синтетике (source=builtin)",
		EN: "the engine catalog is not set: running on the built-in mock (source=builtin)",
	},
	"mediaengine.engine.disabled_engines_warning": {
		RU: "движки объявлены и выключены: %s",
		EN: "engines are declared and disabled: %s",
	},
	"mediaengine.engine.none_placeholder": {
		RU: "(нет)",
		EN: "(none)",
	},
}
