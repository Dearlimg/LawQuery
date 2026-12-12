package corpus

import (
	"encoding/json"
	"io"
	"os"
	"testing"
)

// Keep the frozen evidence labels tied to actual article versions and byte ranges.
func TestEvaluationEvidence(t *testing.T) {
	checkEvidence(t, "mainland.jsonl", "consultation-v1.jsonl", map[string]int{
		"labor": 15, "contract": 15, "needs_clarification": 5, "needs_review": 5,
		"insufficient_evidence": 5, "out_of_scope": 5,
	})
}

func TestExpandedEvaluationEvidence(t *testing.T) {
	checkEvidence(t, "candidates/mainland-expanded.jsonl", "consultation-v2.jsonl", map[string]int{
		"labor": 18, "contract": 17, "family": 1, "inheritance": 1, "needs_clarification": 5,
		"needs_review": 5, "insufficient_evidence": 5, "out_of_scope": 3,
	})
}

func checkEvidence(t *testing.T, corpus, questionsFile string, expected map[string]int) {
	t.Helper()
	file, err := os.Open("../../../data/corpus/" + corpus)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	docs, _, err := parseBatch(file, "2026-12-11")
	if err != nil {
		t.Fatal(err)
	}
	index := make(map[string]document)
	for _, doc := range docs {
		for _, part := range doc.Passages {
			key := doc.Key + "@" + doc.Version + "#" + part.Article
			index[key] = doc
		}
	}
	questions, err := os.Open("../../../data/eval/" + questionsFile)
	if err != nil {
		t.Fatal(err)
	}
	defer questions.Close()
	decoder := json.NewDecoder(questions)
	counts := make(map[string]int)
	for n := 1; ; n++ {
		var row struct {
			ID                                           int
			Group, Question, Facts, Expected, Status, On string
			Evidence                                     []string
		}
		err := decoder.Decode(&row)
		if err == io.EOF {
			break
		}
		if err != nil || row.ID != n || row.Question == "" || row.Facts == "" || row.Expected == "" || !validCivilDate(row.On) {
			t.Fatalf("invalid evaluation question %d: %v", n, err)
		}
		if row.Status == "answered" {
			if len(row.Evidence) == 0 {
				t.Fatalf("missing evidence for %d", n)
			}
			counts[row.Group]++
		} else {
			counts[row.Status]++
		}
		for _, key := range row.Evidence {
			doc, ok := index[key]
			expired := doc.ValidTo != "" && row.On >= doc.ValidTo
			if !ok || doc.Type != DocumentStatute || row.On < doc.ValidFrom || expired {
				t.Fatalf("question %d has missing or inapplicable evidence %s", n, key)
			}
		}
	}
	for group, want := range expected {
		if counts[group] != want {
			t.Errorf("%s = %d, want %d", group, counts[group], want)
		}
	}
}
