ALTER TABLE consultation_runs
    DROP FOREIGN KEY fk_run_corpus;

ALTER TABLE consultation_runs
    MODIFY corpus_release_id BIGINT NULL;

ALTER TABLE consultation_runs
    ADD CONSTRAINT fk_run_corpus FOREIGN KEY (corpus_release_id) REFERENCES corpus_releases (id);

CREATE TABLE workspace_keys (
    singleton_id TINYINT NOT NULL PRIMARY KEY,
    secret BINARY(32) NOT NULL,
    CONSTRAINT chk_workspace_keys_singleton CHECK (singleton_id = 1)
) ENGINE=InnoDB;

INSERT INTO workspace_keys (singleton_id, secret) VALUES (1, RANDOM_BYTES(32));

ALTER TABLE memory_items ADD COLUMN deleted_at DATETIME(6) NULL;
