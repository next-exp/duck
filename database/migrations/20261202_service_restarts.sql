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
