-- How a Sweep was started: a person typed `squad sweep` (manual), the OS
-- job ran it (scheduled), or the caller did not say (unknown). Rows stored
-- before this column existed stay unknown.

ALTER TABLE sweeps ADD COLUMN started_by TEXT NOT NULL DEFAULT 'unknown'
    CHECK (started_by IN ('manual', 'scheduled', 'unknown'));
