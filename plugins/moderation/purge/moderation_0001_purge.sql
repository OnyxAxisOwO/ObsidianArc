-- Undo schema for the moderation plugin when uninstalled with data removal.

DROP INDEX IF EXISTS idx_moderation_events_created;
DROP INDEX IF EXISTS idx_moderation_events_user;

DROP TABLE IF EXISTS moderation_events;
