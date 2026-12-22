package corpus

import (
	_ "embed"
	"encoding/json"
	"strings"
)

// These prospective imports are a discovery index only. The Agent must open
// the official page before using it. No candidate text becomes evidence.
//
//go:embed case-links.jsonl
var caseLinks string

type CaseLink struct{ Title, URL string }

func CaseLinks(query string) []CaseLink {
	var index lexicalIndex
	links := []CaseLink{}
	for line := range strings.Lines(caseLinks) {
		var row struct{ Title, URL, Body string }
		if json.Unmarshal([]byte(line), &row) != nil || !publicSourceURL(row.URL) {
			continue
		}
		var doc lexicalDoc
		doc.ref.PassageID = int64(len(links))
		links = append(links, CaseLink{Title: row.Title, URL: row.URL})
		index.add(doc, row.Title+" "+row.Body)
	}
	ranked := []CaseLink{}
	for _, hit := range index.rank(query, nil) {
		ranked = append(ranked, links[hit.PassageID])
		if len(ranked) == MaxSearchResults {
			break
		}
	}
	return ranked
}
