CREATE TABLE IF NOT EXISTS authUsers (
    username VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY,
    password_hash VARBINARY(72) NULL,
    failed_attempts TINYINT UNSIGNED NOT NULL DEFAULT 0,
    login_after BIGINT NOT NULL DEFAULT 0,
    roles TINYINT UNSIGNED NOT NULL,
    disabled BOOLEAN NOT NULL DEFAULT FALSE,
    service_account BOOLEAN NOT NULL DEFAULT FALSE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS authSessions (
    access_hash BINARY(32) PRIMARY KEY,
    refresh_hash BINARY(32) NOT NULL UNIQUE,
    username VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    access_until BIGINT NOT NULL,
    refresh_until BIGINT NOT NULL,
    INDEX (refresh_until),
    FOREIGN KEY (username) REFERENCES authUsers(username) ON DELETE CASCADE
) ENGINE=InnoDB;

CREATE TABLE IF NOT EXISTS authServiceTokens (
    id CHAR(36) CHARACTER SET ascii PRIMARY KEY,
    token_hash BINARY(32) NOT NULL UNIQUE,
    username VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    label VARCHAR(100) NOT NULL,
    expires_at BIGINT NOT NULL,
    FOREIGN KEY (username) REFERENCES authUsers(username) ON DELETE CASCADE
) ENGINE=InnoDB;
