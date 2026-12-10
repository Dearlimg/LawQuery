package consultation

import (
	"encoding/json"
	"errors"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func TestCaseCannotAloneSupportAnswered(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	state.byID["judgment"] = corpus.Citation{ID: "judgment", DocumentType: corpus.DocumentCase}
	state.read["judgment"] = true
	_, err := state.submit(t.Context(), json.RawMessage(`{
		"issues":[{"status":"answered","text":"测试","citation_ids":["judgment"]}]
	}`))
	var rejected agent.Rejection
	if !errors.As(err, &rejected) || rejected.Code != status.InvalidCitation {
		t.Fatalf("unsupported case-only answer: %v", err)
	}
}
