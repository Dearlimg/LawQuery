package corpus

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

var articleDigits = []rune("零一二三四五六七八九")

var articleUnits = map[rune]int{'千': 1000, '百': 100, '十': 10}

// aliasKey produces the UTF-8 bytes stored in statute_aliases.alias_key.
func aliasKey(name string) string {
	return strings.ToLower(unbracket(removeSpace(norm.NFKC.String(name))))
}

func unbracket(name string) string {
	if inner, ok := strings.CutPrefix(name, "《"); ok {
		if inner, ok := strings.CutSuffix(inner, "》"); ok {
			return strings.TrimSpace(inner)
		}
	}
	return name
}

// articleKey matches the ASCII decimal keys in release_passages.article_key.
// Appended articles use a hyphen, for example 第四十七条之一 becomes 47-1.
func articleKey(article string) string {
	replacer := strings.NewReplacer("條", "条", "兩", "二", "两", "二", "〇", "零")
	article = replacer.Replace(removeSpace(norm.NFKC.String(article)))
	main, appended, display := strings.Cut(article, "条")
	if display {
		main = strings.TrimPrefix(main, "第")
		if appended != "" {
			var hasPrefix bool
			appended, hasPrefix = strings.CutPrefix(appended, "之")
			if !hasPrefix || appended == "" {
				return ""
			}
		}
	} else {
		var hasSuffix bool
		main, appended, hasSuffix = strings.Cut(article, "-")
		if hasSuffix && appended == "" {
			return ""
		}
	}
	mainNumber := parseArticleNumber(main)
	if mainNumber == 0 {
		return ""
	}
	if appended == "" {
		return strconv.Itoa(mainNumber)
	}
	appendedNumber := parseArticleNumber(appended)
	if appendedNumber == 0 {
		return ""
	}
	return strconv.Itoa(mainNumber) + "-" + strconv.Itoa(appendedNumber)
}

func parseArticleNumber(number string) int {
	if n, err := strconv.ParseUint(number, 10, 32); err == nil {
		if n <= 9999 {
			return int(n)
		}
		return 0
	}
	var value, digit int
	for i, part := range number {
		if d := slices.Index(articleDigits, part); d >= 0 {
			digit = d
			continue
		}
		unit, ok := articleUnits[part]
		if !ok {
			return 0
		}
		if i == 0 && unit == 10 {
			digit = 1
		}
		value += digit * unit
		digit = 0
	}
	value += digit
	if strings.HasPrefix(number, "一十") {
		number = strings.TrimPrefix(number, "一")
	}
	if value > 9999 || chineseArticleNumber(value) != number {
		return 0
	}
	return value
}

func chineseArticleNumber(value int) string {
	var str strings.Builder
	var pendingZero bool
	for _, unit := range []struct {
		base int
		mark rune
	}{
		{base: 1000, mark: '千'},
		{base: 100, mark: '百'},
		{base: 10, mark: '十'},
		{base: 1},
	} {
		digit := value / unit.base % 10
		if digit == 0 {
			pendingZero = str.Len() != 0
			continue
		}
		if pendingZero {
			str.WriteRune('零')
			pendingZero = false
		}
		impliedOne := unit.base == 10 && str.Len() == 0 && digit == 1
		if !impliedOne {
			str.WriteRune(articleDigits[digit])
		}
		if unit.mark != 0 {
			str.WriteRune(unit.mark)
		}
	}
	return str.String()
}

func removeSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// MatchesArticle compares an explicit answer reference with the canonical passage key.
func (c Citation) MatchesArticle(label string) bool {
	return c.DocumentType == DocumentStatute && c.Article != "" && articleKey(label) == c.Article
}

// ValidArticle checks a locator using the same normalization as exact lookup.
// ArticleKey returns the canonical exact lookup key, or empty for an invalid label.
func ArticleKey(label string) string { return articleKey(label) }

func ValidArticle(label string) bool { return articleKey(label) != "" }
