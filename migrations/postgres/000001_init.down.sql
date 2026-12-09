BEGIN;

DROP TABLE passage_vectors;
DROP TABLE vector_releases;

-- The extension may have been provisioned separately or used by other tables.
COMMIT;
