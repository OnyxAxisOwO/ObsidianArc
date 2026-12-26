package admin

import "testing"

// The model editor request has to carry both audio capability switches through
// to the store on create and update, or ticking either box saves nothing.
func TestModelRequestCarriesAudioCapabilities(t *testing.T) {
	tts, asr := true, false
	body := modelRequest{SupportsTTS: &tts, SupportsASR: &asr}

	update := body.update()
	if update.SupportsTTS == nil || !*update.SupportsTTS {
		t.Fatal("update dropped supports_tts")
	}
	if update.SupportsASR == nil || *update.SupportsASR {
		t.Fatal("update dropped supports_asr")
	}

	in := body.createInput()
	if !in.Capabilities.SupportsTTS || in.Capabilities.SupportsASR {
		t.Fatalf("createInput capabilities = tts %v asr %v, want tts only",
			in.Capabilities.SupportsTTS, in.Capabilities.SupportsASR)
	}
}
