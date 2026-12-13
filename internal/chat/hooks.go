package chat

import (
	"context"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/model"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/plugingate"
	"github.com/OnyxAxisOwO/ObsidianArc/internal/user"
)

// TurnHookInput carries prompt text before an upstream call or billing hold.
type TurnHookInput struct {
	User      user.User
	Model     model.Model
	Source    string // "web" or "api"
	Prompt    string
	RequestID string
}

// TurnHookOutput carries the generated reply after an upstream call finishes.
type TurnHookOutput struct {
	User      user.User
	Model     model.Model
	Source    string
	Prompt    string
	Reply     string
	RequestID string
}

// TurnHook lets an enabled plugin inspect prompts before spending quota and
// replies once generated. Returning an *httpx.Error from BeforeTurn aborts the
// turn cleanly before any provider call or charge.
type TurnHook struct {
	Plugin     string
	BeforeTurn func(ctx context.Context, in TurnHookInput) error
	AfterTurn  func(ctx context.Context, out TurnHookOutput) error
}

func (s *Service) SetPluginGate(g plugingate.Gate) { s.gate = g }

func (s *Service) AddTurnHook(h TurnHook) {
	s.turnHooks = append(s.turnHooks, h)
}

func (s *Service) CheckBeforeTurn(ctx context.Context, in TurnHookInput) error {
	for _, h := range s.turnHooks {
		if h.BeforeTurn == nil || !s.gate.Allows(h.Plugin) {
			continue
		}
		if err := h.BeforeTurn(ctx, in); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) CheckAfterTurn(ctx context.Context, out TurnHookOutput) error {
	for _, h := range s.turnHooks {
		if h.AfterTurn == nil || !s.gate.Allows(h.Plugin) {
			continue
		}
		if err := h.AfterTurn(ctx, out); err != nil {
			return err
		}
	}
	return nil
}
