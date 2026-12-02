-- Existing workers use hostname until an SSH destination is configured.
SET @ddl = IF(EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'gdcs' AND column_name = 'restart_ssh_host'
), 'DO 0', 'ALTER TABLE gdcs ADD COLUMN restart_ssh_host VARCHAR(255)');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = IF(EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'ldcs' AND column_name = 'restart_ssh_host'
), 'DO 0', 'ALTER TABLE ldcs ADD COLUMN restart_ssh_host VARCHAR(255)');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;
