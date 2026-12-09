CREATE TABLE users (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    username VARCHAR(80) NOT NULL,
    username_key VARBINARY(320) NOT NULL,
    password_hash VARCHAR(255) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY uq_users_username (username_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE ingest_batches (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    input_sha256 BINARY(32) NOT NULL,
    parser_config_sha256 BINARY(32) NOT NULL,
    status ENUM('pending', 'running', 'completed', 'failed') NOT NULL DEFAULT 'pending',
    report JSON NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY uq_ingest_input_config (input_sha256, parser_config_sha256)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE source_documents (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    document_type ENUM('statute', 'case', 'faq') NOT NULL,
    jurisdiction_code VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    source_key VARBINARY(256) NOT NULL,
    UNIQUE KEY uq_source_identity (document_type, jurisdiction_code, source_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE document_versions (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    source_document_id BIGINT NOT NULL,
    ingest_batch_id BIGINT NOT NULL,
    official_version_key VARBINARY(128) NOT NULL,
    internal_revision INT UNSIGNED NOT NULL,
    title VARCHAR(512) NOT NULL,
    source_url VARCHAR(2048) NOT NULL,
    issuing_authority VARCHAR(255) NOT NULL,
    published_on DATE NULL,
    valid_from DATE NULL,
    valid_to DATE NULL,
    transition_note TEXT NULL,
    body LONGTEXT NOT NULL,
    body_sha256 BINARY(32) NOT NULL,
    review_status ENUM('pending', 'approved', 'rejected') NOT NULL DEFAULT 'pending',
    reviewed_by VARCHAR(128) NULL,
    reviewed_at DATETIME(6) NULL,
    withdrawn_at DATETIME(6) NULL,
    UNIQUE KEY uq_document_revision (source_document_id, official_version_key, internal_revision),
    UNIQUE KEY uq_document_version_reference (source_document_id, official_version_key, id),
    KEY ix_document_ingest (ingest_batch_id),
    CONSTRAINT fk_document_source FOREIGN KEY (source_document_id) REFERENCES source_documents (id),
    CONSTRAINT fk_document_ingest FOREIGN KEY (ingest_batch_id) REFERENCES ingest_batches (id),
    CONSTRAINT chk_document_revision CHECK (internal_revision > 0),
    CONSTRAINT chk_document_validity CHECK (valid_to IS NULL OR (valid_from IS NOT NULL AND valid_from < valid_to)),
    CONSTRAINT chk_document_review CHECK (review_status <> 'approved' OR (reviewed_by IS NOT NULL AND reviewed_at IS NOT NULL))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE corpus_releases (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    status ENUM('building', 'ready', 'failed') NOT NULL DEFAULT 'building',
    verified_through DATE NOT NULL,
    embedding_config JSON NOT NULL,
    embedding_config_sha256 BINARY(32) NOT NULL,
    manifest_sha256 BINARY(32) NULL,
    passage_count BIGINT UNSIGNED NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    ready_at DATETIME(6) NULL,
    CONSTRAINT chk_corpus_ready CHECK (status <> 'ready' OR (manifest_sha256 IS NOT NULL AND passage_count IS NOT NULL AND ready_at IS NOT NULL))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE release_documents (
    release_id BIGINT NOT NULL,
    source_document_id BIGINT NOT NULL,
    official_version_key VARBINARY(128) NOT NULL,
    document_version_id BIGINT NOT NULL,
    PRIMARY KEY (release_id, source_document_id, official_version_key),
    UNIQUE KEY uq_release_doc_version (release_id, source_document_id, document_version_id),
    KEY ix_release_doc_reference (source_document_id, official_version_key, document_version_id),
    CONSTRAINT fk_release_doc_release FOREIGN KEY (release_id) REFERENCES corpus_releases (id),
    CONSTRAINT fk_release_doc_version FOREIGN KEY (source_document_id, official_version_key, document_version_id)
        REFERENCES document_versions (source_document_id, official_version_key, id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE statute_aliases (
    release_id BIGINT NOT NULL,
    alias_key VARBINARY(512) NOT NULL,
    source_document_id BIGINT NOT NULL,
    PRIMARY KEY (release_id, alias_key, source_document_id),
    KEY ix_statute_alias_source (source_document_id),
    CONSTRAINT fk_statute_alias_release FOREIGN KEY (release_id) REFERENCES corpus_releases (id),
    CONSTRAINT fk_statute_alias_source FOREIGN KEY (source_document_id) REFERENCES source_documents (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE release_passages (
    release_id BIGINT NOT NULL,
    passage_id BIGINT NOT NULL,
    source_document_id BIGINT NOT NULL,
    document_version_id BIGINT NOT NULL,
    article_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NULL,
    topic_key VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    start_byte INT UNSIGNED NOT NULL,
    end_byte INT UNSIGNED NOT NULL,
    source_locator JSON NOT NULL,
    content_sha256 BINARY(32) NOT NULL,
    embedding_input_sha256 BINARY(32) NOT NULL,
    PRIMARY KEY (release_id, passage_id),
    UNIQUE KEY uq_passage_range (release_id, source_document_id, document_version_id, start_byte, end_byte),
    KEY ix_passage_article (release_id, source_document_id, article_key, document_version_id, start_byte),
    CONSTRAINT fk_passage_release_document FOREIGN KEY (release_id, source_document_id, document_version_id)
        REFERENCES release_documents (release_id, source_document_id, document_version_id),
    CONSTRAINT chk_passage_range CHECK (start_byte < end_byte)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE active_corpus_release (
    singleton_id TINYINT NOT NULL PRIMARY KEY,
    release_id BIGINT NULL,
    switched_at DATETIME(6) NULL,
    KEY ix_active_release (release_id),
    CONSTRAINT fk_active_release FOREIGN KEY (release_id) REFERENCES corpus_releases (id),
    CONSTRAINT chk_active_singleton CHECK (singleton_id = 1)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO active_corpus_release (singleton_id) VALUES (1);

CREATE TABLE conversations (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    user_id BIGINT NOT NULL,
    title VARCHAR(255) NOT NULL DEFAULT '',
    revision BIGINT UNSIGNED NOT NULL DEFAULT 0,
    summary JSON NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY uq_conversation_owner (user_id, id),
    KEY ix_conversation_history (user_id, updated_at DESC, id DESC),
    CONSTRAINT fk_conversation_user FOREIGN KEY (user_id) REFERENCES users (id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE consultation_runs (
    id BINARY(16) NOT NULL PRIMARY KEY,
    user_id BIGINT NOT NULL,
    conversation_id BIGINT NOT NULL,
    conversation_revision BIGINT UNSIGNED NOT NULL,
    idempotency_key_sha256 BINARY(32) NOT NULL,
    request_sha256 BINARY(32) NOT NULL,
    corpus_release_id BIGINT NOT NULL,
    route ENUM('agent', 'source_lookup') NOT NULL,
    status ENUM('running', 'completed', 'cancelled', 'failed') NOT NULL DEFAULT 'running',
    deadline_at DATETIME(6) NOT NULL,
    finished_at DATETIME(6) NULL,
    stop_reason VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NULL,
    response_status SMALLINT UNSIGNED NULL,
    response_payload JSON NULL,
    policy_versions JSON NOT NULL,
    tool_trace JSON NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY uq_run_idempotency (user_id, idempotency_key_sha256),
    UNIQUE KEY uq_run_owner_conversation (user_id, conversation_id, id),
    KEY ix_run_recovery (status, deadline_at),
    KEY ix_run_corpus (corpus_release_id),
    CONSTRAINT fk_run_conversation FOREIGN KEY (user_id, conversation_id) REFERENCES conversations (user_id, id) ON DELETE CASCADE,
    CONSTRAINT fk_run_corpus FOREIGN KEY (corpus_release_id) REFERENCES corpus_releases (id),
    CONSTRAINT chk_run_terminal CHECK (
        (status = 'running' AND finished_at IS NULL AND response_status IS NULL AND response_payload IS NULL)
        OR (status <> 'running' AND finished_at IS NOT NULL AND response_status BETWEEN 200 AND 599
            AND response_status IS NOT NULL AND response_payload IS NOT NULL)
    )
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE consultation_request_tombstones (
    user_id BIGINT NOT NULL,
    idempotency_key_sha256 BINARY(32) NOT NULL,
    expires_at DATETIME(6) NOT NULL,
    PRIMARY KEY (user_id, idempotency_key_sha256),
    KEY ix_request_tombstone_expiry (expires_at),
    CONSTRAINT fk_request_tombstone_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE messages (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    user_id BIGINT NOT NULL,
    conversation_id BIGINT NOT NULL,
    run_id BINARY(16) NOT NULL,
    role ENUM('user', 'assistant') NOT NULL,
    content JSON NOT NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    UNIQUE KEY uq_message_source (user_id, conversation_id, id),
    UNIQUE KEY uq_message_run_role (user_id, conversation_id, run_id, role),
    CONSTRAINT fk_message_run FOREIGN KEY (user_id, conversation_id, run_id)
        REFERENCES consultation_runs (user_id, conversation_id, id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE memory_items (
    id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
    proposal_id BINARY(16) NOT NULL,
    user_id BIGINT NOT NULL,
    source_conversation_id BIGINT NOT NULL,
    source_message_id BIGINT NOT NULL,
    scope ENUM('account', 'conversation') NOT NULL,
    memory_type VARCHAR(48) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    value_json JSON NOT NULL,
    revision BIGINT UNSIGNED NOT NULL DEFAULT 1,
    confirmed_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    updated_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6) ON UPDATE CURRENT_TIMESTAMP(6),
    UNIQUE KEY uq_memory_proposal (proposal_id),
    KEY ix_memory_source (user_id, source_conversation_id, source_message_id),
    KEY ix_memory_context (user_id, scope, source_conversation_id, id),
    CONSTRAINT fk_memory_message FOREIGN KEY (user_id, source_conversation_id, source_message_id)
        REFERENCES messages (user_id, conversation_id, id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE model_usage (
    call_id BINARY(16) NOT NULL PRIMARY KEY,
    scope_sha256 BINARY(32) NOT NULL,
    period_start DATETIME(6) NOT NULL,
    metric ENUM('chat_tokens', 'embedding_calls') NOT NULL,
    quota_epoch BINARY(16) NOT NULL,
    status ENUM('reserved', 'actual', 'estimated', 'released') NOT NULL DEFAULT 'reserved',
    reserved_units INT UNSIGNED NOT NULL,
    charged_units INT UNSIGNED NULL,
    input_tokens INT UNSIGNED NULL,
    output_tokens INT UNSIGNED NULL,
    cache_hit_tokens INT UNSIGNED NULL,
    cache_miss_tokens INT UNSIGNED NULL,
    reservation_deadline_at DATETIME(6) NOT NULL,
    settled_at DATETIME(6) NULL,
    created_at DATETIME(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    KEY ix_usage_rebuild (period_start, metric, scope_sha256),
    KEY ix_usage_pending (status, reservation_deadline_at),
    CONSTRAINT chk_usage_units CHECK (
        (status = 'reserved' AND charged_units IS NULL AND settled_at IS NULL)
        OR (status IN ('actual', 'estimated') AND charged_units IS NOT NULL AND settled_at IS NOT NULL)
        OR (status = 'released' AND charged_units IS NOT NULL AND charged_units = 0 AND settled_at IS NOT NULL)
    )
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE quota_control (
    singleton_id TINYINT NOT NULL PRIMARY KEY,
    epoch BINARY(16) NULL,
    status ENUM('closed', 'open') NOT NULL DEFAULT 'closed',
    CONSTRAINT chk_quota_singleton CHECK (singleton_id = 1),
    CONSTRAINT chk_quota_epoch CHECK (status <> 'open' OR epoch IS NOT NULL)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

INSERT INTO quota_control (singleton_id) VALUES (1);
