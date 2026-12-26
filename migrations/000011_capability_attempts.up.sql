BEGIN;

-- Submission attempts of tasks (internal/storagegw): storage gateway
-- capabilities minted for an attempt work only while it is the task's
-- current one. cap_attempt counts the attempts begun or revoked (0: none);
-- cap_attempt_at is when the current attempt began.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS cap_attempt BIGINT NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS cap_attempt_at TIMESTAMPTZ;

COMMIT;
