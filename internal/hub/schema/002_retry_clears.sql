-- A Sweep that sees a Ticket in Needs Human closes its failure streak.
-- after_rowid is the last Run row that no longer counts. A later Run, even
-- one that starts in the same second, has a higher rowid and still counts.
-- One row per Ticket. A later report only moves after_rowid forward.

CREATE TABLE retry_clears (
    ticket      TEXT    PRIMARY KEY,
    cleared_at  INTEGER NOT NULL,
    after_rowid INTEGER NOT NULL
);

-- Reports already stored before this table existed. A card moved out of
-- Needs Human before the next Sweep would otherwise keep its old streak.
INSERT INTO retry_clears(ticket, cleared_at, after_rowid)
SELECT latest.ticket, latest.at,
       COALESCE((SELECT max(r.rowid) FROM runs r
                 WHERE r.ticket = latest.ticket AND r.started_at <= latest.at), 0)
FROM (
    SELECT ticket, max(at) AS at FROM events
    WHERE kind = 'ticket.needs-human' AND ticket IS NOT NULL AND ticket != ''
    GROUP BY ticket
) AS latest;
