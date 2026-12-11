package workspace

import (
	"context"
	"errors"
	"testing"

	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
)

type testModelUsage struct {
	reserveErr error
	reserved   int
	state      string
	units      int
}

func (u *testModelUsage) reserve(_ context.Context, _ string, units, _, _ int) ([]byte, error) {
	u.reserved = units
	return []byte{1}, u.reserveErr
}

func (u *testModelUsage) settle(_ context.Context, _ []byte, state string, units int) error {
	u.state, u.units = state, units
	return nil
}

type testStreamingModel struct{}

func (testStreamingModel) Complete(context.Context, agent.Request) (agent.Response, error) {
	return agent.Response{}, errors.New("unexpected non-streaming call")
}

func (testStreamingModel) Stream(_ context.Context, _ agent.Request, emit func(agent.Chunk)) (agent.Response, error) {
	emit(agent.Chunk{TotalTokens: 42})
	return agent.Response{TotalTokens: 42}, nil
}

func TestModelMeteringPreservesStreaming(t *testing.T) {
	ledger := &testModelUsage{}
	model, ok := meterModel(ledger, testStreamingModel{}).(agent.StreamingModel)
	if !ok {
		t.Fatal("metered model lost streaming")
	}
	request := agent.Request{MaxOutput: 64}
	var chunks int
	callback := func(_ agent.Chunk) {
		if ledger.reserved != agent.EstimateRequest(request) || ledger.state != "" {
			t.Fatalf("expected reservation before stream and settlement after it: %+v", ledger)
		}
		chunks++
	}
	response, err := model.Stream(t.Context(), request, callback)
	if err != nil || response.TotalTokens != 42 || chunks != 1 || ledger.state != "actual" || ledger.units != 42 {
		t.Fatalf("unexpected stream result: %+v, error=%v, chunks=%d, ledger=%+v", response, err, chunks, ledger)
	}
	*ledger = testModelUsage{reserveErr: status.ErrQuotaExhausted}
	_, err = model.Stream(t.Context(), request, func(agent.Chunk) { t.Fatal("stream started after quota denial") })
	if !errors.Is(err, status.ErrQuotaExhausted) || ledger.state != "" {
		t.Fatalf("unexpected quota denial: %v, ledger=%+v", err, ledger)
	}
}
