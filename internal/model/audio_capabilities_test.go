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

// A model may serve either audio endpoint, both, or neither; callers read the
// pair through the capability value without changing the stored JSON shape.
func TestCapabilitiesAudioCapabilities(t *testing.T) {
	cases := []struct {
		name          string
		capabilities  Capabilities
		speech        bool
		transcription bool
	}{
		{name: "neither", capabilities: Capabilities{}},
		{name: "speech only", capabilities: Capabilities{SupportsTTS: true}, speech: true},
		{name: "transcription only", capabilities: Capabilities{SupportsASR: true}, transcription: true},
		{
			name:          "both",
			capabilities:  Capabilities{SupportsTTS: true, SupportsASR: true},
			speech:        true,
			transcription: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			speech, transcription := tc.capabilities.AudioCapabilities()
			if speech != tc.speech || transcription != tc.transcription {
				t.Fatalf("AudioCapabilities() = (%v, %v), want (%v, %v)", speech, transcription, tc.speech, tc.transcription)
			}
		})
	}
}
