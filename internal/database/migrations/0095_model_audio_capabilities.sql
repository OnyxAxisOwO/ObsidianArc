-- Marks models served by the OpenAI-compatible audio endpoints: speech
-- synthesis and audio transcription. Both default to false so existing models
-- stay chat models and only explicitly marked rows accept audio calls.
ALTER TABLE models ADD COLUMN supports_tts BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE models ADD COLUMN supports_asr BOOLEAN NOT NULL DEFAULT FALSE;
