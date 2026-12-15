package consultation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"LawQuery/internal/dao/corpus"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

func calculationFacts(t *testing.T, req agent.Request) []struct {
	ID   string `json:"id"`
	Text string `json:"text"`
} {
	t.Helper()
	for _, message := range req.Messages {
		_, encoded, ok := strings.Cut(message.Content, factMessageLabel)
		if ok {
			var facts []struct {
				ID   string `json:"id"`
				Text string `json:"text"`
			}
			if err := json.Unmarshal([]byte(encoded), &facts); err != nil {
				t.Fatalf("invalid calculation facts: %v", err)
			}
			return facts
		}
	}
	return nil
}

func TestCalculationContextStaysWithCurrentQuestionUnderBudgetPressure(t *testing.T) {
	input := Input{Message: "分别支付10元和20元。"}
	limits := agent.DefaultLimits()
	var minimum int
	probe := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		if len(calculationFacts(t, req)) != 2 {
			t.Fatal("fixture is missing current calculation facts")
		}
		minimum = agent.EstimateRequest(req)
		return agent.Response{}, nil
	})
	New(probe, &corpusFixture{}, limits, nil).Run(t.Context(), input, nil)
	limits.Tokens = minimum - 1
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		t.Fatalf("model called without enough room for the current turn: %+v", req.Messages)
		return agent.Response{}, nil
	})
	result, _ := New(model, &corpusFixture{}, limits, nil).Run(t.Context(), input, nil)
	if result.StopReason != status.TokenBudget {
		t.Fatalf("stop reason = %s", result.StopReason)
	}
}

func TestCalculationUsesCurrentFactsAndRendersVerifiedResult(t *testing.T) {
	question := "我交了0.10元，又交了＋0.20元，退了－0.05元。"
	var calls int
	model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
		calls++
		switch calls {
		case 1:
			facts := calculationFacts(t, req)
			if len(facts) != 3 || facts[0].Text != "0.10元" || facts[2].Text != "－0.05元" {
				t.Fatalf("expected current explicit amounts in message order: %+v", facts)
			}
			return invoke("math", "calculate_values", fmt.Sprintf(`{
				"issue_id":"refund","operation":"sum_amounts","confirmed_cny":true,"fact_ids":[%q,%q,%q]}`,
				facts[0].ID, facts[1].ID, facts[2].ID)), nil
		case 2:
			var result struct {
				ID     string `json:"id"`
				Value  string `json:"value"`
				Unit   string `json:"unit"`
				Inputs []struct {
					Text      string `json:"text"`
					StartByte int    `json:"start_byte"`
					EndByte   int    `json:"end_byte"`
				} `json:"inputs"`
			}
			reply := req.Messages[len(req.Messages)-1]
			if err := json.Unmarshal([]byte(reply.Content), &result); err != nil || result.ID == "" ||
				result.Value != "0.25" || result.Unit != "元" || len(result.Inputs) != 3 {
				t.Fatalf("incorrect tool result: %s / %v", reply.Content, err)
			}
			for _, input := range result.Inputs {
				if got := question[input.StartByte:input.EndByte]; got != input.Text {
					t.Fatalf("source range points to %q instead of %q", got, input.Text)
				}
			}
			return invoke("lookup", "search_statutes", `{"query":"退款"}`), nil
		case 3:
			return invoke("read", "get_evidence", `{"id":"source-1"}`), nil
		case 4:
			for _, message := range req.Messages {
				if message.ToolCallID == "math" {
					var result struct{ ID string }
					if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
						t.Fatal(err)
					}
					return invoke("finish", "submit_answer", fmt.Sprintf(`{"issues":[
						{"status":"answered","text":"核对收付款记录。","citation_ids":["source-1"],
						"issue_id":"refund","calculation_ids":[%q]}]}`, result.ID)), nil
				}
			}
		}
		t.Fatal("missing prior calculation result")
		return agent.Response{}, nil
	})
	service := New(model, &corpusFixture{}, agent.DefaultLimits(), nil)
	result, code := service.Run(t.Context(), Input{Message: question}, nil)
	if result.Process == nil || len(result.Process.Steps) < 2 || result.Process.Steps[1].Summary != "0.25 元" {
		t.Fatalf("missing calculation summary: %+v", result.Process)
	}
	if code != status.OK || result.Status != status.Answered || !strings.Contains(result.Issues[0].Text, "0.25 元") ||
		!strings.Contains(result.Issues[0].Text, "－0.05元") {
		t.Fatalf("missing server-rendered amount or source: %+v / %s", result, code)
	}
}

func TestCalculationRejectsInvalidInputsAndHandlesDateRange(t *testing.T) {
	tests := []struct {
		name, message, operation, wanted string
		facts                            int
		unknown, duplicate, unconfirmed  bool
	}{
		{name: "leap day", message: "从2024年2月28日到2024-03-01", operation: "calendar_days_between", facts: 2, wanted: "2"},
		{name: "same day", message: "从2024-02-29到2024-02-29", operation: "calendar_days_between", facts: 2, wanted: "0"},
		{name: "over 290 years", message: "从0001-01-01到9999-12-31", operation: "calendar_days_between", facts: 2, wanted: "3652058"},
		{name: "reversed dates", message: "从2024-03-01到2024-02-29", operation: "calendar_days_between", facts: 2},
		{name: "invalid leap day", message: "从2023-02-29到2023-03-01", operation: "calendar_days_between", facts: 1},
		{name: "unknown fact", message: "100元、200元", operation: "sum_amounts", facts: 2, unknown: true},
		{name: "duplicate fact ID", message: "100元、200元", operation: "sum_amounts", facts: 2, duplicate: true},
		{name: "wrong fact type", message: "100元和2024-02-29", operation: "sum_amounts", facts: 2},
		{name: "single value", message: "100元", operation: "sum_amounts", facts: 1},
		{name: "overflow", message: "92233720368547758.07元、1元", operation: "sum_amounts", facts: 2},
		{name: "underflow", message: "-92233720368547758.08元、-0.01元", operation: "sum_amounts", facts: 2},
		{name: "minimum signed amount", message: "-92233720368547758.08元、0元", operation: "sum_amounts", facts: 2, wanted: "-92233720368547758.08"},
		{name: "large offsetting inputs", message: "92233720368547758.07元、1元、-1元", operation: "sum_amounts", facts: 3, wanted: "92233720368547758.07"},
		{name: "below zero", message: "-1元、0.95元", operation: "sum_amounts", facts: 2, wanted: "-0.05"},
		{name: "ambiguous formats", message: "约100元、200元左右、10-20元、1e2元、2.345元、2,000元、- 8元", operation: "sum_amounts", facts: 2, unconfirmed: true},
		{name: "foreign currency", message: "100美元、USD 200元、300元和400元", operation: "sum_amounts", facts: 2, unconfirmed: true},
		{name: "foreign yuan prefix", message: "港币100元和200元", operation: "sum_amounts", facts: 2, unconfirmed: true},
		{name: "amount range", message: "100元至200元", operation: "sum_amounts", facts: 2, unconfirmed: true},
		{name: "hyphenated amount range", message: "100元-200元、500元", operation: "sum_amounts", facts: 1},
		{name: "mixed digits", message: "２10元和５20元", operation: "sum_amounts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls int
			model := modelFunc(func(_ context.Context, req agent.Request) (agent.Response, error) {
				calls++
				if calls == 1 {
					facts := calculationFacts(t, req)
					if len(facts) != tt.facts {
						t.Fatalf("facts = %+v, expected %d", facts, tt.facts)
					}
					if len(facts) < 2 {
						for _, tool := range req.Tools {
							if tool.Name == calculateValues {
								t.Fatal("advertised unusable calculation")
							}
						}
						return invoke("finish", submitAnswer, `{"issues":[{"status":"needs_clarification","text":"请核对日期及金额。","citation_ids":[]}]}`), nil
					}
					ids := make([]string, 0, len(facts))
					for _, fact := range facts {
						ids = append(ids, fact.ID)
					}
					switch {
					case tt.unknown:
						ids[1] = "invented"
					case tt.duplicate:
						ids[1] = ids[0]
					}
					encoded, _ := json.Marshal(ids)
					return invoke("test", "calculate_values", fmt.Sprintf(`{
						"issue_id":"test","operation":%q,"confirmed_cny":%t,"fact_ids":%s}`, tt.operation, !tt.unconfirmed, encoded)), nil
				}
				reply := req.Messages[len(req.Messages)-1]
				if tt.wanted == "" {
					if !strings.Contains(reply.Content, string(status.InvalidArguments)) {
						t.Fatalf("expected invalid arguments: %s", reply.Content)
					}
				} else if !strings.Contains(reply.Content, fmt.Sprintf(`"value":%q`, tt.wanted)) {
					t.Fatalf("expected %q: %s", tt.wanted, reply.Content)
				}
				return invoke("finish", "submit_answer", `{"issues":[
					{"status":"needs_clarification","text":"请核对日期及金额。","citation_ids":[]}]}`), nil
			})
			service := New(model, &corpusFixture{}, agent.DefaultLimits(), nil)
			_, code := service.Run(t.Context(), Input{Message: tt.message}, nil)
			expectedCalls := 2
			if tt.facts < 2 {
				expectedCalls = 1
			}
			if code != status.OK || calls != expectedCalls {
				t.Fatalf("unexpected consultation outcome: %s, %d model calls", code, calls)
			}
		})
	}
}

func TestCalculationCannotAttachToAnotherIssueOrRun(t *testing.T) {
	state := newRunState(nil, corpus.Snapshot{})
	state.byID["verified"] = corpus.Citation{ID: "verified", DocumentType: corpus.DocumentStatute}
	state.read["verified"] = true
	facts := currentCalculationFacts("我交了20元和40元。")
	for _, fact := range facts {
		state.mathFacts[fact.ID] = fact
	}
	encoded, err := state.calculate(t.Context(), json.RawMessage(fmt.Sprintf(`{
		"issue_id":"refund","operation":"sum_amounts","confirmed_cny":true,"fact_ids":[%q,%q]}`, facts[0].ID, facts[1].ID)))
	if err != nil {
		t.Fatal(err)
	}
	var computed calculation
	if err = json.Unmarshal(encoded, &computed); err != nil {
		t.Fatal(err)
	}
	otherRun := newRunState(nil, corpus.Snapshot{})
	otherRun.byID, otherRun.read = state.byID, state.read
	for _, tt := range []struct {
		name, issueID string
		run           *runState
	}{
		{name: "different issue", issueID: "unpaid_wages", run: state},
		{name: "different run", issueID: "refund", run: otherRun},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.run.submit(t.Context(), json.RawMessage(fmt.Sprintf(`{"issues":[
				{"status":"answered","text":"说明规则。","citation_ids":["verified"],
				"issue_id":%q,"calculation_ids":[%q]}]}`, tt.issueID, computed.ID)))
			var rejected agent.Rejection
			if !errors.As(err, &rejected) || rejected.Code != status.InvalidArguments {
				t.Fatalf("unexpected processing of calculation %s: %v", computed.ID, err)
			}
		})
	}
}
