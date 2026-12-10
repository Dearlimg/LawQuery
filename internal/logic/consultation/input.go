package consultation

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type Route string

const (
	RouteAgent  Route = "agent"
	RouteSource Route = "source_lookup"

	MaxQuestionRunes   = 2000
	MaxSourceNameRunes = 150
	MaxArticleRunes    = 48
)

type Input struct {
	ConversationID string `json:"conversation_id,omitempty"`
	Mode           Route  `json:"mode,omitempty"`
	Message        string `json:"message,omitempty"`
	StatuteName    string `json:"statute_name,omitempty"`
	Article        string `json:"article,omitempty"`
	ApplicableDate string `json:"applicable_date,omitempty"`
}

func (i Input) Normalize() (Input, bool) {
	if i.Mode == "" {
		i.Mode = RouteAgent
	}
	i.Message = strings.TrimSpace(i.Message)
	i.StatuteName = strings.TrimSpace(i.StatuteName)
	i.Article = strings.TrimSpace(i.Article)
	i.ApplicableDate = strings.TrimSpace(i.ApplicableDate)
	i.ConversationID = strings.TrimSpace(i.ConversationID)
	if len(i.ConversationID) > 128 {
		return i, false
	}

	switch i.Mode {
	case RouteAgent:
		return i, validText(i.Message, MaxQuestionRunes) && i.StatuteName == "" &&
			i.Article == "" && i.ApplicableDate == ""
	case RouteSource:
		return i, i.Message == "" && validText(i.StatuteName, MaxSourceNameRunes) &&
			validText(i.Article, MaxArticleRunes) && validDate(i.ApplicableDate)
	default:
		return i, false
	}
}

func (i Input) Redacted() Input {
	i.Message = redact(i.Message)
	i.StatuteName = redact(i.StatuteName)
	i.Article = redact(i.Article)
	return i
}

func (i Input) Display() string {
	if i.Mode == RouteSource {
		label := "查原文 · " + i.StatuteName + " " + i.Article
		if i.ApplicableDate != "" {
			label += " · " + i.ApplicableDate
		}
		return label
	}
	return i.Message
}

func validText(value string, limit int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= limit
}

func validDate(value string) bool {
	if value == "" {
		return true
	}
	date, err := time.Parse(time.DateOnly, value)
	return err == nil && date.Year() > 0
}

var personalPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)[a-z0-9._%+!-]+@[a-z0-9.-]+\.[a-z]{2,}`),
	regexp.MustCompile(`\b[0-9]{17}[0-9Xx]\b`),
	regexp.MustCompile(`(?:\+86[ -]?)?\b1[3-9][0-9]{9}\b`),
}

func redact(value string) string {
	for _, pattern := range personalPatterns {
		value = pattern.ReplaceAllString(value, "[已隐去]")
	}
	return value
}
