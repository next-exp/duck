-- Give existing accounts a revision before accepting edits from the new API.
SET @ddl = IF(EXISTS(
  SELECT 1 FROM information_schema.columns
  WHERE table_schema = DATABASE() AND table_name = 'authUsers' AND column_name = 'revision'
), 'DO 0', 'ALTER TABLE authUsers ADD COLUMN revision CHAR(36) CHARACTER SET ascii');
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

UPDATE authUsers SET revision = UUID() WHERE revision IS NULL;
ALTER TABLE authUsers MODIFY revision CHAR(36) CHARACTER SET ascii NOT NULL;
