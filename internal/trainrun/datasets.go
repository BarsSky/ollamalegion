// datasets.go — R820 (2026-11-30): датасет — это данные, а не имя файла.
//
// ЗАЧЕМ. До этой правки страница «Обучение» показывала только ИМЯ файла из
// каталога датасетов. Оператор не видел ни числа примеров, ни формата, ни
// первого примера — то есть не мог ответить на вопрос «тот ли это датасет» и
// «правильно ли он собран», не открывая файл через docker exec.
//
// ЧТО ЗДЕСЬ.
//   - InspectDatasets: по каждому *.jsonl — размер, число строк, число ГОДНЫХ
//     примеров, формат (messages / prompt+response / text+completion / unknown),
//     первые строки как образец, предупреждения (битые строки, пустые примеры).
//   - ExampleDatasets: готовые примеры под конкретные ЦЕЛИ (тон и стиль, ответы
//     по базе знаний, JSON-инструменты, классификация, продолжение текста).
//     Их можно установить в каталог одной кнопкой — тогда «пример» не нужно
//     копировать из документации руками.
//   - Никаких ограничений по железу здесь нет: датасет — это данные, и он
//     одинаков на 6 ГБ и на 80 ГБ карте. Ограничения прогона живут в traingate.
package trainrun

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"ollama-loadbalancer/internal/i18n"
)

// Форматы датасета, которые понимает sft_qlora.py.
const (
	DatasetFormatMessages = "messages" // {"messages":[{role,content},…]}
	DatasetFormatPrompt   = "prompt"   // {"prompt":…,"response":…}
	DatasetFormatText     = "text"     // {"text":…} — продолжение текста
	// R823: открытые форматы. sft_qlora.py приводит их к каноническим, поэтому
	// страница обязана показывать их своими именами, а не «unknown».
	DatasetFormatAlpaca   = "alpaca"   // {"instruction","input"?,"output"}
	DatasetFormatShareGPT = "sharegpt" // {"conversations":[{from,value},…]}
	DatasetFormatDialogue = "dialogue" // {"dialogue":["вопрос","ответ",…]}
	DatasetFormatUnknown  = "unknown"  // ни один шаблон не совпал
	// R851: форматы движков, которых раньше не было в витрине. Воркер обязан
	// распознавать их так же, как скрипты образа (_train_common.py): иначе
	// dry-run своего/нового движка отвергал бы корректный датасет как unknown.
	DatasetFormatPreference = "preference"
	DatasetFormatPairs      = "pairs"
	DatasetFormatClassified = "classified"
	datasetPreviewLines     = 3      // сколько первых примеров показываем
	datasetPreviewChars     = 400    // предел на один пример в превью
	datasetScanMaxLines     = 200000 // предел разбора: дальше считаем по размеру
	datasetBadLineSamples   = 3      // сколько битых строк показать словами
)

// DatasetIssue — предупреждение по датасету (не ошибка: прогон возможен).
type DatasetIssue struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// DatasetPreview — один пример из датасета, как он выглядит для модели.
type DatasetPreview struct {
	Line   int    `json:"line"`
	Format string `json:"format,omitempty"`
	Text   string `json:"text"`
}

// DatasetInfo — всё, что нужно оператору, чтобы решить «тот ли это файл».
type DatasetInfo struct {
	Name      string           `json:"name"`
	File      string           `json:"file"`
	Bytes     int64            `json:"bytes"`
	Lines     int              `json:"lines"`
	Valid     int              `json:"valid"`
	BadLines  int              `json:"badLines"`
	Format    string           `json:"format"`
	AvgChars  int              `json:"avgChars"`
	Preview   []DatasetPreview `json:"preview"`
	BadSample []string         `json:"badSample,omitempty"`
	Issues    []DatasetIssue   `json:"issues,omitempty"`
	Modified  string           `json:"modified,omitempty"`
}

// InspectDatasets — разобрать каталог датасетов.
//
// Ошибка чтения каталога возвращается как есть: «каталога нет» — это факт,
// который страница обязана показать (в контейнере без тома его действительно
// нет), а не пустой список без причины.
func InspectDatasets(dir string) ([]DatasetInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]DatasetInfo, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".jsonl") {
			continue
		}
		info, inspectErr := inspectDataset(filepath.Join(dir, e.Name()))
		if inspectErr != nil {
			// Файл мог исчезнуть между ReadDir и Stat — это не повод валить весь
			// список, но и молчать нельзя: запись с предупреждением.
			out = append(out, DatasetInfo{
				Name:   strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())),
				File:   e.Name(),
				Format: DatasetFormatUnknown,
				Issues: []DatasetIssue{{Code: "unreadable", Message: inspectErr.Error()}},
			})
			continue
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// inspectDataset — разбор одного файла.
func inspectDataset(path string) (DatasetInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return DatasetInfo{}, err
	}
	defer f.Close()

	info := DatasetInfo{
		Name:    strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)),
		File:    filepath.Base(path),
		Format:  DatasetFormatUnknown,
		Preview: make([]DatasetPreview, 0, datasetPreviewLines),
	}
	if st, statErr := f.Stat(); statErr == nil {
		info.Bytes = st.Size()
		info.Modified = st.ModTime().UTC().Format("2006-01-02T15:04:05Z")
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	totalChars := 0
	for scanner.Scan() {
		if info.Lines >= datasetScanMaxLines {
			break
		}
		line := strings.TrimSpace(scanner.Text())
		info.Lines++
		if line == "" {
			continue
		}
		format, text, err := classifyExample(line)
		if err != nil {
			info.BadLines++
			if len(info.BadSample) < datasetBadLineSamples {
				info.BadSample = append(info.BadSample, fmt.Sprintf("строка %d: %s", info.Lines, err.Error()))
			}
			continue
		}
		info.Valid++
		info.Format = mergeFormat(info.Format, format)
		totalChars += len(text)
		if len(info.Preview) < datasetPreviewLines {
			info.Preview = append(info.Preview, DatasetPreview{
				Line: info.Lines, Format: format, Text: truncateRunes(text, datasetPreviewChars),
			})
		}
	}
	if scanErr := scanner.Err(); scanErr != nil {
		info.Issues = append(info.Issues, DatasetIssue{Code: "scan", Message: scanErr.Error()})
	}
	if info.Valid > 0 {
		info.AvgChars = totalChars / info.Valid
	}
	info.Issues = append(info.Issues, datasetIssues(info)...)
	return info, nil
}

// classifyExample — формат одного примера и его читаемый текст.
//
// Возвращает ошибку, если строка не JSON или не содержит ни одного известного
// поля: это и есть «битая строка», которую оператор должен увидеть числом.
func classifyExample(line string) (format, text string, err error) {
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return "", "", errors.New(i18n.T("trainrun.datasets.not_json", err))
	}
	if msgs, ok := rec["messages"].([]any); ok && len(msgs) > 0 {
		parts := make([]string, 0, len(msgs))
		for _, m := range msgs {
			obj, ok := m.(map[string]any)
			if !ok {
				continue
			}
			role, _ := obj["role"].(string)
			content, _ := obj["content"].(string)
			if content == "" {
				continue
			}
			parts = append(parts, role+": "+content)
		}
		if len(parts) == 0 {
			return "", "", errors.New(i18n.T("trainrun.datasets.messages_empty"))
		}
		return DatasetFormatMessages, strings.Join(parts, "\n"), nil
	}
	// R851: preference/pairs/classified — ДО prompt+response: у preference тоже
	// есть prompt, и без явной проверки он был бы принят за обычную пару
	// prompt/response, а DPO-датасет выглядел бы совместимым с SFT.
	if _, ok := rec["chosen"]; ok {
		if _, ok2 := rec["rejected"]; ok2 {
			p, _ := rec["prompt"].(string)
			chosen, _ := rec["chosen"].(string)
			rejected, _ := rec["rejected"].(string)
			if strings.TrimSpace(chosen) == "" || strings.TrimSpace(rejected) == "" {
				return "", "", errors.New(i18n.T("trainrun.datasets.preference_empty"))
			}
			text := "user: " + p + "\nchosen: " + chosen + "\nrejected: " + rejected
			return DatasetFormatPreference, text, nil
		}
	}
	if anchor, ok := rec["anchor"].(string); ok {
		if positive, ok2 := rec["positive"].(string); ok2 {
			if strings.TrimSpace(anchor) == "" || strings.TrimSpace(positive) == "" {
				return "", "", errors.New(i18n.T("trainrun.datasets.pairs_empty"))
			}
			text := "anchor: " + anchor + "\npositive: " + positive
			if negative, ok3 := rec["negative"].(string); ok3 && strings.TrimSpace(negative) != "" {
				text += "\nnegative: " + negative
			}
			return DatasetFormatPairs, text, nil
		}
	}
	if text, ok := rec["text"].(string); ok {
		if label, ok2 := rec["label"]; ok2 {
			if strings.TrimSpace(text) == "" {
				return "", "", errors.New(i18n.T("trainrun.datasets.classified_empty"))
			}
			return DatasetFormatClassified, fmt.Sprintf("text: %s\nlabel: %v", text, label), nil
		}
	}
	if p, ok := rec["prompt"].(string); ok {
		r, _ := rec["response"].(string)
		if strings.TrimSpace(p) == "" {
			return "", "", errors.New(i18n.T("trainrun.datasets.prompt_empty"))
		}
		if strings.TrimSpace(r) == "" {
			return "", "", errors.New(i18n.T("trainrun.datasets.response_empty"))
		}
		return DatasetFormatPrompt, "user: " + p + "\nassistant: " + r, nil
	}
	if t, ok := rec["text"].(string); ok {
		if strings.TrimSpace(t) == "" {
			return "", "", errors.New(i18n.T("trainrun.datasets.text_empty"))
		}
		return DatasetFormatText, t, nil
	}
	// R823: распространённые открытые форматы. Оператор скачал набор со страницы
	// «Обучение» и увидел «формат unknown, 0 примеров» — файл был {"dialogue":[…]}
	// из Hugging Face. Показывать «неизвестно» там, где набор читается тренером,
	// значит врать о совместимости.
	if instr, ok := rec["instruction"].(string); ok {
		out, _ := rec["output"].(string)
		if strings.TrimSpace(instr) == "" || strings.TrimSpace(out) == "" {
			return "", "", errors.New(i18n.T("trainrun.datasets.alpaca_empty"))
		}
		ctx, _ := rec["input"].(string)
		text := "user: " + instr
		if strings.TrimSpace(ctx) != "" {
			text += "\n" + ctx
		}
		return DatasetFormatAlpaca, text + "\nassistant: " + out, nil
	}
	if convs, ok := rec["conversations"].([]any); ok && len(convs) > 0 {
		parts, answers := make([]string, 0, len(convs)), 0
		for _, c := range convs {
			obj, ok := c.(map[string]any)
			if !ok {
				continue
			}
			role := strings.ToLower(strings.TrimSpace(fmt.Sprint(obj["from"])))
			value, _ := obj["value"].(string)
			switch role {
			case "gpt", "assistant":
				role = "assistant"
				answers++
			case "human", "user":
				role = "user"
			case "system":
				role = "system"
			default:
				continue
			}
			if strings.TrimSpace(value) != "" {
				parts = append(parts, role+": "+value)
			}
		}
		if answers == 0 {
			return "", "", errors.New(i18n.T("trainrun.datasets.sharegpt_no_assistant"))
		}
		return DatasetFormatShareGPT, strings.Join(parts, "\n"), nil
	}
	if dlg, ok := rec["dialogue"].([]any); ok && len(dlg) >= 2 {
		parts := make([]string, 0, len(dlg))
		for i, d := range dlg {
			text := strings.TrimSpace(fmt.Sprint(d))
			if text == "" {
				continue
			}
			role := "user"
			if i%2 == 1 {
				role = "assistant"
			}
			parts = append(parts, role+": "+text)
		}
		if len(parts) < 2 {
			return "", "", errors.New(i18n.T("trainrun.datasets.dialogue_too_short"))
		}
		return DatasetFormatDialogue, strings.Join(parts, "\n"), nil
	}
	return "", "", errors.New(i18n.T("trainrun.datasets.unknown_format"))
}

// mergeFormat — формат файла. Смешивать форматы в одном датасете можно, но
// оператор обязан это видеть: страница покажет "messages+prompt".
func mergeFormat(current, add string) string {
	if current == "" || current == DatasetFormatUnknown {
		return add
	}
	if add == "" || current == add {
		return current
	}
	for _, part := range strings.Split(current, "+") {
		if part == add {
			return current
		}
	}
	return current + "+" + add
}

// datasetIssues — предупреждения, которые видно до запуска, а не через час.
func datasetIssues(info DatasetInfo) []DatasetIssue {
	issues := make([]DatasetIssue, 0, 3)
	if info.Lines == 0 {
		issues = append(issues, DatasetIssue{Code: "empty", Message: "файл пустой: ни одной строки"})
		return issues
	}
	if info.BadLines > 0 {
		issues = append(issues, DatasetIssue{
			Code: "bad_lines",
			Message: fmt.Sprintf("битых строк: %d из %d — прогон их пропустит, но датасет "+
				"собран с ошибкой (частая причина: запятая после каждого JSON-объекта)",
				info.BadLines, info.Lines),
		})
	}
	if info.Valid > 0 && info.Valid < 20 {
		issues = append(issues, DatasetIssue{
			Code: "small",
			Message: fmt.Sprintf("примеров всего %d: для стиля хватает, для фактов по базе знаний — "+
				"мало, модель начнёт выдумывать", info.Valid),
		})
	}
	if info.Format == DatasetFormatUnknown && info.Valid > 0 {
		issues = append(issues, DatasetIssue{
			Code:    "format",
			Message: "формат не распознан: нужен messages / prompt+response / text",
		})
	}
	return issues
}

// truncateRunes — обрезать по рунам, а не по байтам (иначе рвём UTF-8).
func truncateRunes(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit]) + "…"
}

// --- примеры датасетов под конкретные цели --------------------------------

// DatasetExample — готовый пример, который можно установить в каталог.
type DatasetExample struct {
	Name    string `json:"name"`
	Purpose string `json:"purpose"`
	When    string `json:"when"`
	Format  string `json:"format"`
	Records int    `json:"records"`
	Content string `json:"content,omitempty"`
}

// ExampleDatasets — примеры «как собрать датасет» под разные ЗАДАЧИ.
//
// Это не «демо-файлы»: каждый пример соответствует цели, и в поле When написано,
// когда он уместен, а когда — нет. Примеры намеренно короткие: они показывают
// СТРУКТУРУ, а не заменяют собственные данные (модель, обученная на тридцати
// чужих примерах, выучит их наизусть — это ожидаемо).
func ExampleDatasets() []DatasetExample {
	chatStyle := `{"messages":[{"role":"system","content":"Ты — помощник сервиса доставки еды. Отвечай по-русски, коротко и по делу."},{"role":"user","content":"Есть ли вегетарианские блюда?"},{"role":"assistant","content":"Да: салат с киноа, овощной суп и паста с томатами. Уточните день — покажу состав и цены."}]}
{"messages":[{"role":"system","content":"Ты — помощник сервиса доставки еды. Отвечай по-русски, коротко и по делу."},{"role":"user","content":"Сколько идёт доставка на окраину?"},{"role":"assistant","content":"Обычно 45–60 минут. Точное время зависит от адреса — назовите улицу, проверю по зоне."}]}
{"messages":[{"role":"user","content":"Можно оплатить картой при получении?"},{"role":"assistant","content":"Да, карта и наличные — оба варианта доступны курьеру."}]}
`
	knowledgeQA := `{"prompt":"Вопрос: какие документы нужны для возврата?\nКонтекст: Возврат оформляется в течение 14 дней при наличии чека и упаковки.","response":"Для возврата нужны чек и оригинальная упаковка; срок — 14 дней с момента покупки."}
{"prompt":"Вопрос: сколько хранится заказ на пункте выдачи?\nКонтекст: Бесплатное хранение — 7 календарных дней, далее 20 рублей в сутки.","response":"7 календарных дней бесплатно, затем 20 рублей в сутки."}
{"prompt":"Вопрос: можно ли изменить адрес после оформления?\nКонтекст: Изменение адреса возможно до передачи заказа курьеру.","response":"Да, пока заказ не передан курьеру — после этого адрес изменить нельзя."}
`
	toolCalling := `{"messages":[{"role":"system","content":"Отвечай вызовом инструмента, если данных не хватает."},{"role":"user","content":"Покажи статус заказа 12345"},{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_order_status","arguments":{"order_id":"12345"}}}]}]}
{"messages":[{"role":"user","content":"Сколько стоит доставка в центр города?"},{"role":"assistant","content":"","tool_calls":[{"function":{"name":"delivery_price","arguments":{"zone":"center"}}}]}]}
`
	classification := `{"messages":[{"role":"system","content":"Определи тональность отзыва. Ответ — одно слово: positive, negative или neutral."},{"role":"user","content":"Привезли за 20 минут, всё горячее, спасибо!"},{"role":"assistant","content":"positive"}]}
{"messages":[{"role":"system","content":"Определи тональность отзыва. Ответ — одно слово: positive, negative или neutral."},{"role":"user","content":"Заказ опоздал на час, курьер не позвонил."},{"role":"assistant","content":"negative"}]}
{"messages":[{"role":"system","content":"Определи тональность отзыва. Ответ — одно слово: positive, negative или neutral."},{"role":"user","content":"Обычная пицца, ничего особенного."},{"role":"assistant","content":"neutral"}]}
`
	continuation := `{"text":"Политика возврата. Клиент вправе вернуть товар в течение 14 дней с момента покупки при сохранении упаковки и наличии чека. Возврат денежных средств выполняется на ту же карту, с которой была произведена оплата, в срок до 10 рабочих дней."}
{"text":"Доставка. Заказы, оформленные до 18:00, доставляются в тот же день. Заказы после 18:00 — на следующий рабочий день. В праздничные дни срок доставки может быть увеличен на один день."}
`
	// R851: примеры для новых движков — те же данные, что ждут их скрипты.
	preference := `{"prompt":"Сколько идёт доставка на окраину?","chosen":"Обычно 45–60 минут; точное время зависит от зоны — назовите улицу.","rejected":"Не знаю, смотрите на сайте."}
{"prompt":"Можно оплатить картой при получении?","chosen":"Да, курьер принимает карту и наличные.","rejected":"Карта не работает."}
`
	pairs := `{"anchor":"доставка за два часа","positive":"курьер приедет в течение двух часов","negative":"оплата картой при получении"}
{"anchor":"вегетарианские блюда","positive":"блюда без мяса: салат с киноа и овощной суп","negative":"стейк с кровью"}
`
	labeled := `{"text":"Привезли за 20 минут, всё горячее, спасибо!","label":"positive"}
{"text":"Заказ опоздал на час, курьер не позвонил.","label":"negative"}
{"text":"Обычная пицца, ничего особенного.","label":"neutral"}
`
	count := func(s string) int {
		n := 0
		for _, line := range strings.Split(strings.TrimSpace(s), "\n") {
			if strings.TrimSpace(line) != "" {
				n++
			}
		}
		return n
	}
	return []DatasetExample{
		{
			Name: "style-chat", Purpose: "Тон, стиль и формат ответов", Format: DatasetFormatMessages,
			When: "Нужно, чтобы модель отвечала по-вашему: короче/теплее/строже, на русском, в вашем формате. " +
				"Самый частый и самый дешёвый сценарий. Не добавит знаний, которых нет в базе.",
			Records: count(chatStyle), Content: chatStyle,
		},
		{
			Name: "knowledge-qa", Purpose: "Ответы по вашей базе знаний", Format: DatasetFormatPrompt,
			When: "Нужно, чтобы модель отвечала фактами из ваших документов (цены, правила, регламенты). " +
				"Давайте вопрос+контекст+эталонный ответ; 300–3000 примеров покрывают узкую тему. " +
				"Без контекста в промпте модель будет выдумывать.",
			Records: count(knowledgeQA), Content: knowledgeQA,
		},
		{
			Name: "tool-calling", Purpose: "Вызовы инструментов (tool-calling / JSON)", Format: DatasetFormatMessages,
			When: "Агенту нужно стабильно звать ваши функции: имя функции и аргументы в JSON. " +
				"Учите на РЕАЛЬНЫХ именах и аргументах; пустой content + tool_calls — нормальный пример.",
			Records: count(toolCalling), Content: toolCalling,
		},
		{
			Name: "classification", Purpose: "Разметка: категория, тональность, тема", Format: DatasetFormatMessages,
			When: "Нужен короткий машиночитаемый ответ (одно слово/метка). Дешёвая задача: хватает " +
				"нескольких сотен примеров, а польза большая — LoRA на разметку учится быстро и не ломает базу.",
			Records: count(classification), Content: classification,
		},
		{
			Name: "text-continuation", Purpose: "Продолжение текста в вашем стиле (CPT)", Format: DatasetFormatText,
			When: "Нужен «свой голос» в длинных текстах: документация, описания, письма. Это уже " +
				"дообучение на сыром тексте, а не инструкции: данных нужно на порядок больше (мегабайты).",
			Records: count(continuation), Content: continuation,
		},
		{
			Name: "preference-dpo", Purpose: "Предпочтения (DPO)", Format: DatasetFormatPreference,
			When: "Нужно выравнивание, а не знания: пара «лучше/хуже» на один и тот же запрос. " +
				"Данные дороже SFT — каждый пример требует двух ответов и решения, какой лучше.",
			Records: count(preference), Content: preference,
		},
		{
			Name: "pairs-embed", Purpose: "Эмбеддинги (поиск, кластеризация)", Format: DatasetFormatPairs,
			When:    "Нужен поиск по смыслу или дедупликация: пары близких текстов (и, если есть, далёкий пример).",
			Records: count(pairs), Content: pairs,
		},
		{
			Name: "labeled-classify", Purpose: "Классификация (тональность, категории)", Format: DatasetFormatClassified,
			When:    "Ответ — одна из закрытых меток, и генерировать текст не нужно: дешевле и точнее.",
			Records: count(labeled), Content: labeled,
		},
	}
}

// InstallExamples — положить примеры в каталог датасетов.
//
// Существующие файлы НЕ перезаписываются: пример нужен, чтобы учиться, а чужой
// датасет с тем же именем терять нельзя. Возвращает список установленных имён.
func InstallExamples(dir string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	installed := make([]string, 0, 5)
	for _, ex := range ExampleDatasets() {
		path := filepath.Join(dir, ex.Name+".jsonl")
		if _, err := os.Stat(path); err == nil {
			continue
		}
		if err := os.WriteFile(path, []byte(ex.Content), 0o644); err != nil {
			return installed, err
		}
		installed = append(installed, ex.Name)
	}
	return installed, nil
}
