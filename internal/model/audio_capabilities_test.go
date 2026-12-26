package model

import (
	"context"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/group"
)

// Audio models are marked for one endpoint or the other; the two capabilities
// default to false and survive the store's create, update and gateway reads.
func TestAudioCapabilitiesRoundTripAndDefault(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	upstream := f.provider(t, "Upstream")

	open, err := f.groups.Create(ctx, nil, group.CreateInput{
		Name: "Open", IsDefault: true, AllowAllModels: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	plain, err := f.models.Create(ctx, CreateInput{
		ProviderID: upstream.ID, ModelID: "chat-model", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plain.SupportsTTS || plain.SupportsASR {
		t.Fatalf("a new model defaults to tts=%v asr=%v, want both false", plain.SupportsTTS, plain.SupportsASR)
	}
	reloaded, err := f.models.ByID(ctx, plain.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.SupportsTTS || reloaded.SupportsASR {
		t.Fatalf("defaults after read = tts %v asr %v, want false", reloaded.SupportsTTS, reloaded.SupportsASR)
	}

	speech, err := f.models.Create(ctx, CreateInput{
		ProviderID: upstream.ID, ModelID: "tts-model", Enabled: true,
		Capabilities: Capabilities{SupportsTTS: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := f.models.Authorize(ctx, open.ID, speech.ID, false)
	if err != nil {
		t.Fatal(err)
	}
	if !resolved.Model.SupportsTTS || resolved.Model.SupportsASR {
		t.Fatalf("speech model = tts %v asr %v, want tts only", resolved.Model.SupportsTTS, resolved.Model.SupportsASR)
	}

	asrTrue, ttsFalse := true, false
	updated, err := f.models.Update(ctx, speech.ID, Update{
		SupportsTTS: &ttsFalse, SupportsASR: &asrTrue,
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]Model{"Update": updated} {
		if got.SupportsTTS || !got.SupportsASR {
			t.Errorf("%s: tts=%v asr=%v, want asr only", name, got.SupportsTTS, got.SupportsASR)
		}
	}
	again, err := f.models.ByID(ctx, speech.ID)
	if err != nil {
		t.Fatal(err)
	}
	if again.SupportsTTS || !again.SupportsASR {
		t.Errorf("ByID after update: tts=%v asr=%v, want asr only", again.SupportsTTS, again.SupportsASR)
	}
}
