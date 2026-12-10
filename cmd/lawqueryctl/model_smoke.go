package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"LawQuery/internal/config"
	"LawQuery/internal/logic/agent"
	"LawQuery/internal/status"
	"LawQuery/pkg/deepseek"
)

const (
	smokeEntropyBytes = 8
	smokeMaxOutput    = 256
	smokeRoundTrips   = 2
)

func smokeModel(ctx context.Context) error {
	cfg, err := config.LoadDeepSeek()
	if err != nil {
		return err
	}
	client := deepseek.New(cfg.URL, cfg.APIKey, cfg.Model, cfg.Timeout)
	var seed [smokeEntropyBytes]byte
	rand.Read(seed[:])
	code := hex.EncodeToString(seed[:])
	limits := agent.DefaultLimits()
	limits.Timeout, limits.MaxOutput = cfg.Timeout, smokeMaxOutput

	returnedCode := false
	tools := []agent.Tool{
		{
			Definition: agent.Definition{
				Name:        "read_fixture",
				Description: "Read the synthetic verification code for this run.",
				Parameters:  json.RawMessage(`{"type":"object","additionalProperties":false}`),
			},
			Run: func(context.Context, json.RawMessage) (json.RawMessage, error) {
				returnedCode = true
				return json.RawMessage(`{"code":"` + code + `"}`), nil
			},
		},
		{
			Definition: agent.Definition{
				Name:        "submit_answer",
				Description: "Submit exactly the verification code returned by read_fixture.",
				Parameters:  json.RawMessage(`{"type":"object","properties":{"code":{"type":"string"}},"required":["code"],"additionalProperties":false}`),
			},
			Terminal: true,
			Run: func(_ context.Context, arguments json.RawMessage) (json.RawMessage, error) {
				var value struct{ Code string }
				if err := json.Unmarshal(arguments, &value); err != nil || !returnedCode || value.Code != code {
					return nil, errors.New("fixture did not round trip")
				}
				return json.RawMessage(`{"verified":true}`), nil
			},
		},
	}
	runner, err := agent.New(client, tools, limits)
	if err != nil {
		return err
	}
	result := runner.Run(ctx, agent.Message{
		Role:    agent.RoleUser,
		Content: "Call read_fixture with no arguments first. Then call submit_answer alone with the exact returned code. Use tools only.",
	}, nil, nil)
	if result.StopReason != status.Completed || result.ModelCalls < smokeRoundTrips || result.ToolCalls < smokeRoundTrips {
		return fmt.Errorf("model tool round trip failed: %s (model calls %d, tool calls %d)",
			result.StopReason, result.ModelCalls, result.ToolCalls)
	}
	fmt.Printf("model tool round trip verified (%d model calls, %d tool calls, %d tokens)\n",
		result.ModelCalls, result.ToolCalls, result.Tokens)
	return nil
}
