-- A Sweep that sees a Ticket in Needs Human closes its failure streak.
-- The retry cap tells a human to look; that column is the human looking.
-- The next Run then starts at attempt 1. One row per Ticket, updated in place.

CREATE TABLE retry_clears (
    ticket     TEXT    PRIMARY KEY,
    cleared_at INTEGER NOT NULL
);
