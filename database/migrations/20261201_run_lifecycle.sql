-- Apply during an idle maintenance window, before updating the API and workers.
CREATE TABLE IF NOT EXISTS runControl (
  id TINYINT PRIMARY KEY, revision CHAR(36) NOT NULL,
  active_instance CHAR(36) NOT NULL DEFAULT '', latest_request CHAR(36) NOT NULL DEFAULT ''
) ENGINE=InnoDB;
INSERT IGNORE INTO runControl (id,revision) VALUES (1,UUID());
CREATE TABLE IF NOT EXISTS runInstances (
  instance CHAR(36) PRIMARY KEY, run_number INT NOT NULL,
  record JSON NOT NULL, INDEX (run_number)
) ENGINE=InnoDB;
CREATE TABLE IF NOT EXISTS runOperations (
  request_id CHAR(36) PRIMARY KEY, precondition_id CHAR(36) NOT NULL,
  record JSON NOT NULL
) ENGINE=InnoDB;
