CREATE TABLE IF NOT EXISTS serviceRestartTargets (
  operation_id CHAR(36) NOT NULL,
  target_index INT NOT NULL,
  name VARCHAR(255) NOT NULL,
  role VARCHAR(8) NOT NULL,
  host VARCHAR(255) NOT NULL,
  ip VARCHAR(255) NOT NULL,
  port INT NOT NULL,
  state VARCHAR(16) NOT NULL DEFAULT 'queued',
  previous_slot CHAR(36) NOT NULL DEFAULT '',
  detail TEXT NOT NULL,
  PRIMARY KEY (operation_id, target_index),
  FOREIGN KEY (operation_id) REFERENCES runOperations(request_id)
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS serviceRestartEvents (
  operation_id CHAR(36) NOT NULL,
  target_index INT NOT NULL,
  state VARCHAR(16) NOT NULL,
  at_utc VARCHAR(32) NOT NULL,
  detail TEXT NOT NULL,
  previous_container_start VARCHAR(40) NOT NULL DEFAULT '',
  PRIMARY KEY (operation_id, target_index, state),
  FOREIGN KEY (operation_id, target_index) REFERENCES serviceRestartTargets(operation_id, target_index) ON DELETE CASCADE
) ENGINE=InnoDB;


-- Earlier restart controllers released run control after a verification timeout.
-- Reconcile the current restart only. Newer operations own their own lifecycle.
START TRANSACTION;
UPDATE serviceRestartTargets t
JOIN runControl h ON h.latest_request = t.operation_id AND h.id = 1 AND h.active_instance = ''
JOIN runOperations o ON o.request_id = t.operation_id
SET t.state = 'unconfirmed'
WHERE o.record->>'$.action' = 'restart' AND o.record->>'$.outcome' IN ('accepted', 'failed')
  AND (t.state = 'timed out' OR (t.state = 'failed' AND t.detail LIKE 'restart unconfirmed:%'));

UPDATE runOperations o
JOIN runControl h ON h.latest_request = o.request_id AND h.id = 1 AND h.active_instance = ''
JOIN serviceRestartTargets t ON t.operation_id = o.request_id AND t.state = 'unconfirmed'
SET o.record = JSON_REMOVE(JSON_SET(o.record, '$.outcome', 'accepted',
    '$.updated_at', DATE_FORMAT(UTC_TIMESTAMP(6), '%Y-%m-%dT%H:%i:%s.%fZ')), '$.detail'),
    h.revision = UUID()
WHERE o.record->>'$.action' = 'restart' AND o.record->>'$.outcome' = 'failed';
COMMIT;
