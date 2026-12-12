package corpus

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxBatchBytes      = 8 << 20
	maxRecordBytes     = 512 << 10
	maxAliasBytes      = 512
	maxTopicBytes      = 48
	maxSourceKeyBytes  = 256
	maxVersionKeyBytes = 128
	maxTitleRunes      = 512
	maxAuthorityRunes  = 255
	maxURLBytes        = 2048
)

var (
	ErrInvalidCorpus = errors.New("语料校验失败，请查看逐行报告")
	keyPattern       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	articleHeader    = regexp.MustCompile(`(?m)^第[0-9０-９〇零一二两三四五六七八九十百千万]+条(?:之[0-9０-９〇零一二两三四五六七八九十百千万]+)?`)
)

type ImportProblem struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

type ImportReport struct {
	Documents int             `json:"documents"`
	Passages  int             `json:"passages"`
	ReleaseID int64           `json:"release_id,omitempty"`
	Manifest  string          `json:"manifest_sha256,omitempty"`
	Problems  []ImportProblem `json:"problems"`
}

type sourceRecord struct {
	Type          string            `json:"type"`
	Key           string            `json:"key"`
	Version       string            `json:"version"`
	Title         string            `json:"title"`
	URL           string            `json:"url"`
	Authority     string            `json:"authority"`
	Jurisdiction  string            `json:"jurisdiction"`
	Topic         string            `json:"topic"`
	ArticleTopics map[string]string `json:"article_topics,omitempty"`
	PublishedOn   string            `json:"published_on"`
	ValidFrom     string            `json:"valid_from,omitempty"`
	ValidTo       string            `json:"valid_to,omitempty"`
	Transition    string            `json:"transition_note,omitempty"`
	Aliases       []string          `json:"aliases,omitempty"`
	Body          string            `json:"body"`
}

type document struct {
	sourceRecord
	Passages []passage
}

type passage struct {
	Article    string
	Start, End int
}

func Validate(reader io.Reader, verifiedOn string) (ImportReport, error) {
	_, report, err := parseBatch(reader, verifiedOn)
	return report, err
}

func parseBatch(reader io.Reader, verifiedOn string) ([]document, ImportReport, error) {
	report := ImportReport{Problems: []ImportProblem{}}
	if !validCivilDate(verifiedOn) {
		report.Problems = append(report.Problems, ImportProblem{Message: "核验截止日必须为 YYYY-MM-DD"})
		return nil, report, ErrInvalidCorpus
	}
	limited := &io.LimitedReader{R: reader, N: maxBatchBytes + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(nil, maxRecordBytes)
	docs := []document{}
	seen := make(map[[3]string]bool)
	versions := make(map[string][]sourceRecord)
	for line := 1; scanner.Scan(); line++ {
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		doc, err := parseDocument(raw, verifiedOn)
		if err == nil {
			id := [3]string{doc.Type, doc.Key, doc.Version}
			if seen[id] {
				err = errors.New("同一资料及版本在批次内重复")
			} else if doc.Type == "statute" && overlaps(versions[doc.Key], doc.sourceRecord) {
				err = errors.New("同一法规的版本效力区间重叠")
			} else {
				seen[id] = true
				if doc.Type == "statute" {
					versions[doc.Key] = append(versions[doc.Key], doc.sourceRecord)
				}
			}
		}
		if err != nil {
			report.Problems = append(report.Problems, ImportProblem{Line: line, Message: err.Error()})
			continue
		}
		report.Passages += len(doc.Passages)
		docs = append(docs, doc)
	}
	report.Documents = len(docs)
	switch {
	case limited.N == 0:
		report.Problems = append(report.Problems, ImportProblem{Message: "批次文件超出大小上限"})
	case scanner.Err() != nil:
		report.Problems = append(report.Problems, ImportProblem{Message: "无法读取批次文件，或单条记录超出大小上限"})
	case len(docs) == 0 && len(report.Problems) == 0:
		report.Problems = append(report.Problems, ImportProblem{Message: "批次没有有效语料"})
	}
	if len(report.Problems) > 0 {
		return nil, report, ErrInvalidCorpus
	}
	return docs, report, nil
}

func overlaps(prior []sourceRecord, candidate sourceRecord) bool {
	for _, version := range prior {
		if (version.ValidTo == "" || candidate.ValidFrom < version.ValidTo) &&
			(candidate.ValidTo == "" || version.ValidFrom < candidate.ValidTo) {
			return true
		}
	}
	return false
}

func parseDocument(raw []byte, verifiedOn string) (document, error) {
	var record sourceRecord
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(raw) || decoder.Decode(&record) != nil || decoder.Decode(new(any)) != io.EOF {
		return document{}, errors.New("每行必须为一个有效的 UTF-8 JSON 资料对象")
	}
	switch record.Type {
	case "statute", "case", "faq":
	default:
		return document{}, errors.New("资料类型须为 statute、case 或 faq")
	}
	if !validKeyText(record.Key, maxSourceKeyBytes) || !validKeyText(record.Version, maxVersionKeyBytes) ||
		!validKeyText(record.Topic, maxTopicBytes) || record.Jurisdiction != nationalJurisdiction {
		return document{}, errors.New("资料键、版本键、主题键或法域无效")
	}
	if len(record.URL) > maxURLBytes || !publicSourceURL(record.URL) ||
		!validLabel(record.Title, maxTitleRunes) || !validLabel(record.Authority, maxAuthorityRunes) {
		return document{}, errors.New("缺少有效的官方来源、标题或发布机关")
	}
	if !validCivilDate(record.PublishedOn) || record.PublishedOn > verifiedOn ||
		(record.Type == "statute" && !validCivilDate(record.ValidFrom)) ||
		(record.ValidFrom != "" && (!validCivilDate(record.ValidFrom) || record.ValidFrom > verifiedOn)) ||
		(record.ValidTo != "" && (!validCivilDate(record.ValidTo) || record.ValidFrom == "" || record.ValidTo <= record.ValidFrom)) {
		return document{}, errors.New("发布日期或效力区间无效")
	}
	record.Body = strings.TrimSpace(record.Body)
	if record.Body == "" {
		return document{}, errors.New("缺少审核原文")
	}
	if record.Type != "statute" && len(record.Aliases) > 0 {
		return document{}, errors.New("只有法规可配置条文查询别名")
	}
	uniqueAliases := make(map[string]bool)
	for _, alias := range record.Aliases {
		key := aliasKey(alias)
		if key == "" || len(key) > maxAliasBytes || uniqueAliases[key] {
			return document{}, errors.New("法律别名无效或重复")
		}
		uniqueAliases[key] = true
	}
	parts, err := splitDocument(record)
	if err != nil {
		return document{}, err
	}
	articles := make(map[string]bool, len(parts))
	for _, part := range parts {
		articles[part.Article] = part.Article != ""
	}
	for article, topic := range record.ArticleTopics {
		if !articles[article] || !validKeyText(topic, maxTopicBytes) {
			return document{}, errors.New("条文主题须对应已收录的条号和有效主题键")
		}
	}
	return document{sourceRecord: record, Passages: parts}, nil
}

func validKeyText(value string, limit int) bool {
	return len(value) <= limit && keyPattern.MatchString(value)
}

func validLabel(value string, limit int) bool {
	return strings.TrimSpace(value) != "" && utf8.RuneCountInString(value) <= limit
}

func validCivilDate(value string) bool {
	d, err := time.Parse(time.DateOnly, value)
	return err == nil && d.Year() > 0
}

func splitDocument(doc sourceRecord) ([]passage, error) {
	body := doc.Body
	parts := []passage{}
	if doc.Type == "statute" {
		matches := articleHeader.FindAllStringIndex(body, -1)
		if len(matches) == 0 || matches[0][0] != 0 {
			return nil, errors.New("法条正文须从条号开始，各条另起一行")
		}
		seen := make(map[string]bool)
		for index, match := range matches {
			article := articleKey(body[match[0]:match[1]])
			if article == "" || seen[article] {
				return nil, errors.New("条号无效或重复")
			}
			seen[article] = true
			end := len(body)
			if index+1 < len(matches) {
				end = matches[index+1][0]
			}
			parts = append(parts, passage{Article: article, Start: match[0],
				End: match[0] + len(strings.TrimRightFunc(body[match[0]:end], unicode.IsSpace))})
		}
	} else {
		offset := 0
		for _, line := range strings.SplitAfter(body, "\n") {
			left := strings.TrimLeftFunc(line, unicode.IsSpace)
			if text := strings.TrimRightFunc(left, unicode.IsSpace); text != "" {
				start := offset + len(line) - len(left)
				parts = append(parts, passage{Start: start, End: start + len(text)})
			}
			offset += len(line)
		}
	}
	for _, item := range parts {
		if item.End-item.Start > maxExcerptBytes {
			return nil, errors.New("单个条文或段落超出原文片段大小上限")
		}
	}
	return parts, nil
}

func contentHash(text string) [32]byte { return sha256.Sum256([]byte(text)) }
