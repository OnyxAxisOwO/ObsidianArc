package model

// AudioCapabilities reports which audio endpoints a model serves. Consumers
// can probe it through an optional interface on Capabilities or on Model,
// which embeds it, without altering the stored capability JSON.
func (c Capabilities) AudioCapabilities() (speech, transcription bool) {
	return c.SupportsTTS, c.SupportsASR
}
