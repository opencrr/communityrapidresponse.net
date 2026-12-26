-- Wrong-password counter for signed-in routes that ask for the account password.
CREATE TABLE IF NOT EXISTS password_check_attempts (
    user_id CHAR(36) PRIMARY KEY,
    window_start TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    attempts INT NOT NULL,

    CONSTRAINT fk_password_check_attempts_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_unicode_ci;
