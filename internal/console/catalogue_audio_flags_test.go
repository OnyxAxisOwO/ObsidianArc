package console

import (
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/id"
)

func TestModelCreateAndEditAcceptAudioCapabilityFlags(t *testing.T) {
	rig := newAuditRig(t, nil)
	createLine := "model create --provider " + id.New() + " --model-id tts-1 --display-name Voice --supports-tts true --supports-asr true"
	if result, out := rig.run(createLine); !result.OK {
		t.Fatalf("%s was refused: %s", createLine, out)
	}
	created := lastBody(t, rig)
	if created["supports_tts"] != true || created["supports_asr"] != true {
		t.Errorf("create body supports_tts=%v supports_asr=%v, want both true",
			created["supports_tts"], created["supports_asr"])
	}

	rig = newAuditRig(t, nil)
	editLine := "model edit " + id.New() + " --supports-tts true --supports-asr false"
	if result, out := rig.run(editLine); !result.OK {
		t.Fatalf("%s was refused: %s", editLine, out)
	}
	edited := lastBody(t, rig)
	if edited["supports_tts"] != true || edited["supports_asr"] != false {
		t.Errorf("edit body supports_tts=%v supports_asr=%v, want true/false",
			edited["supports_tts"], edited["supports_asr"])
	}
}
