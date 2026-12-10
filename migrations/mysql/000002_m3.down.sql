ALTER TABLE consultation_runs
    DROP FOREIGN KEY fk_run_corpus;

ALTER TABLE consultation_runs
    MODIFY corpus_release_id BIGINT NOT NULL;

ALTER TABLE consultation_runs
    ADD CONSTRAINT fk_run_corpus FOREIGN KEY (corpus_release_id) REFERENCES corpus_releases (id);

DROP TABLE workspace_keys;

DELETE FROM memory_items WHERE deleted_at IS NOT NULL;
ALTER TABLE memory_items DROP COLUMN deleted_at;
