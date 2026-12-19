package contextopt

// relevance.go — C3: детерминированный P2-скоринг для выбора жертв trim.
//
// Эмбеддингов и внешних моделей здесь нет. Признаки:
//   - свежесть (более новые единицы ценнее);
//   - пересечение с последним вопросом пользователя по словам и 4-граммам
//     символов (грубая, но дешёвая замена BM25);
//   - роль (user чуть ценнее assistant/tool);
//   - размер (очень длинные единицы удаляются охотнее).
//
// Системные сообщения, последние два пользовательских хода, новый вопрос и
// неделимые tool-группы защищены до вызова скоринга (см. removableUnits и
// protectedTailStart). Поэтому скоринг только меняет порядок жертв, но не
// расширяет множество допустимых к удалению сообщений.

import (
	"sort"
	"strings"
	"unicode"
)

const relevanceTextCap = 8192

var relevanceStopwords = map[string]struct{}{
	"the": {}, "and": {}, "for": {}, "with": {}, "that": {}, "this": {},
	"you": {}, "are": {}, "was": {}, "were": {}, "from": {}, "have": {},
	"has": {}, "had": {}, "not": {}, "but": {}, "can": {}, "will": {},
	"what": {}, "when": {}, "where": {}, "which": {}, "who": {}, "how": {},
	"что": {}, "как": {}, "для": {}, "это": {}, "или": {}, "при": {},
	"про": {}, "если": {}, "уже": {}, "все": {}, "его": {}, "она": {},
	"они": {}, "там": {}, "тут": {}, "мой": {}, "мне": {}, "меня": {},
	"тебе": {}, "вас": {}, "ваш": {}, "нас": {}, "был": {}, "была": {},
	"были": {}, "будет": {}, "есть": {}, "нет": {}, "так": {}, "ещё": {},
	"еще": {}, "только": {}, "тоже": {}, "чтобы": {}, "этот": {}, "эта": {},
	// Имена ролей и служебные порядковые слова часто попадают в филлер
	// тестовых/агентных историй и не отражают тему запроса.
	"user": {}, "assistant": {}, "system": {}, "message": {}, "messages": {},
	"latest": {}, "recent": {}, "old": {}, "second": {}, "first": {},
	"answer": {}, "question": {}, "response": {}, "request": {},
	"пользователь": {}, "ассистент": {}, "система": {}, "сообщение": {},
	"последний": {}, "последнее": {}, "старый": {}, "старое": {},
	"второй": {}, "первый": {}, "ответ": {}, "вопрос": {}, "запрос": {},
}

type relevanceSets struct {
	words map[string]struct{}
	grams map[string]struct{}
}

func textFeatures(text string) relevanceSets {
	text = capRunes(strings.ToLower(text), relevanceTextCap)
	sets := relevanceSets{
		words: make(map[string]struct{}),
		grams: make(map[string]struct{}),
	}
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		word := b.String()
		b.Reset()
		runes := []rune(word)
		if len(runes) < 3 {
			return
		}
		if _, stop := relevanceStopwords[word]; stop {
			return
		}
		sets.words[word] = struct{}{}
		if len(runes) >= 4 {
			for i := 0; i+4 <= len(runes); i++ {
				sets.grams[string(runes[i:i+4])] = struct{}{}
			}
		}
	}
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			continue
		}
		flush()
	}
	flush()
	return sets
}

func capRunes(text string, max int) string {
	if max <= 0 {
		return text
	}
	r := []rune(text)
	if len(r) <= max {
		return text
	}
	return string(r[:max])
}

func (q relevanceSets) overlap(target relevanceSets) float64 {
	wordRatio := 0.0
	if len(q.words) > 0 {
		matched := 0
		for w := range q.words {
			if _, ok := target.words[w]; ok {
				matched++
			}
		}
		wordRatio = float64(matched) / float64(len(q.words))
	}
	gramRatio := 0.0
	if len(q.grams) > 0 {
		matched := 0
		for g := range q.grams {
			if _, ok := target.grams[g]; ok {
				matched++
			}
		}
		gramRatio = float64(matched) / float64(len(q.grams))
	}
	if len(q.words) == 0 && len(q.grams) == 0 {
		return 0
	}
	if len(q.words) == 0 {
		return gramRatio
	}
	if len(q.grams) == 0 {
		return wordRatio
	}
	return 0.7*wordRatio + 0.3*gramRatio
}

func newestUserText(msgs []trimMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].role == "user" {
			return msgs[i].content
		}
	}
	return ""
}

func roleRelevance(role string) float64 {
	switch role {
	case "user":
		return 0.08
	case "assistant":
		return 0.04
	case "tool", "function":
		return -0.05
	default:
		return 0
	}
}

func unitContent(msgs []trimMessage, unit []int) string {
	var b strings.Builder
	for _, idx := range unit {
		if idx < 0 || idx >= len(msgs) {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(msgs[idx].content)
		if b.Len() >= relevanceTextCap*4 {
			break
		}
	}
	return b.String()
}

func unitScore(msgs []trimMessage, unit []int, query relevanceSets, total int) float64 {
	if len(unit) == 0 {
		return 0
	}
	content := unitContent(msgs, unit)
	features := textFeatures(content)
	freshness := 0.0
	if total > 1 {
		freshness = float64(unit[0]) / float64(total-1)
	}
	role := roleRelevance(msgs[unit[0]].role)
	sizePenalty := 0.0
	if runes := len([]rune(content)); runes > 0 {
		sizePenalty = float64(runes) / 20000.0
		if sizePenalty > 0.5 {
			sizePenalty = 0.5
		}
	}
	// Свежесть и релевантность весят больше мелких поправок роли/размера.
	return freshness + 2.0*query.overlap(features) + role - sizePenalty
}

// orderRemovableUnits сортирует единицы так, чтобы первыми удалялись самые
// бесполезные: с минимальным score (свежесть + пересечение + роль - размер).
// При равенстве сначала удаляется более старая единица — план остаётся
// детерминированным и идемпотентным.
func orderRemovableUnits(msgs []trimMessage, units [][]int, tail int) [][]int {
	if len(units) < 2 {
		return units
	}
	query := textFeatures(newestUserText(msgs))
	type scored struct {
		unit  []int
		score float64
		pos   int
	}
	scoredUnits := make([]scored, 0, len(units))
	for _, unit := range units {
		if len(unit) == 0 {
			continue
		}
		scoredUnits = append(scoredUnits, scored{
			unit:  unit,
			score: unitScore(msgs, unit, query, tail),
			pos:   unit[0],
		})
	}
	sort.SliceStable(scoredUnits, func(i, j int) bool {
		if scoredUnits[i].score != scoredUnits[j].score {
			return scoredUnits[i].score < scoredUnits[j].score
		}
		return scoredUnits[i].pos < scoredUnits[j].pos
	})
	out := make([][]int, len(scoredUnits))
	for i := range scoredUnits {
		out[i] = scoredUnits[i].unit
	}
	return out
}
