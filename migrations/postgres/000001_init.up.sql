BEGIN;

CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE vector_releases (
    release_id BIGINT PRIMARY KEY CHECK (release_id > 0),
    embedding_config_sha256 BYTEA NOT NULL CHECK (octet_length(embedding_config_sha256) = 32),
    manifest_sha256 BYTEA CHECK (octet_length(manifest_sha256) = 32),
    passage_count BIGINT NOT NULL CHECK (passage_count >= 0),
    sealed_at TIMESTAMPTZ,
    CHECK (sealed_at IS NULL OR manifest_sha256 IS NOT NULL)
);

CREATE TABLE passage_vectors (
    release_id BIGINT NOT NULL REFERENCES vector_releases (release_id),
    passage_id BIGINT NOT NULL CHECK (passage_id > 0),
    document_version_id BIGINT NOT NULL CHECK (document_version_id > 0),
    content_sha256 BYTEA NOT NULL CHECK (octet_length(content_sha256) = 32),
    document_type TEXT NOT NULL CHECK (document_type IN ('statute', 'case', 'faq')),
    jurisdiction_code VARCHAR(24) NOT NULL,
    topic_key VARCHAR(48) NOT NULL,
    valid_from DATE,
    valid_to DATE,
    published_on DATE,
    embedding VECTOR(1024) NOT NULL CHECK (vector_norm(embedding) > 0),
    PRIMARY KEY (release_id, passage_id),
    CHECK (document_type <> 'statute' OR valid_from IS NOT NULL),
    CHECK (valid_to IS NULL OR (valid_from IS NOT NULL AND valid_from < valid_to))
);

CREATE INDEX ix_vector_filter
    ON passage_vectors (release_id, document_type, jurisdiction_code, topic_key, valid_from);

COMMIT;
