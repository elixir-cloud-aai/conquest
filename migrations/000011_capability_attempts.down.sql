BEGIN;

-- Capabilities minted for attempts stop working with an older Conquest,
-- which doesn't know their format.
ALTER TABLE tasks DROP COLUMN IF EXISTS cap_attempt_at;
ALTER TABLE tasks DROP COLUMN IF EXISTS cap_attempt;

COMMIT;
