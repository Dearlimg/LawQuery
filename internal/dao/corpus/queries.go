package corpus

const activeSnapshotSQL = `
SELECT r.id, DATE_FORMAT(r.verified_through, '%Y-%m-%d'), r.embedding_config_sha256
FROM active_corpus_release AS a
JOIN corpus_releases AS r ON r.id = a.release_id
WHERE a.singleton_id = 1 AND r.status = 'ready'`

const eligibleStatutesSQL = `
WITH eligible AS (
    SELECT r.id AS release_id, v.id AS version_id, s.id AS source_id
    FROM release_documents AS d
    JOIN corpus_releases AS r ON r.id = d.release_id
    JOIN source_documents AS s ON s.id = d.source_document_id
    JOIN document_versions AS v ON v.id = d.document_version_id
    WHERE r.id = ? AND r.status = 'ready' AND r.verified_through >= CAST(? AS DATE)
      AND s.document_type = 'statute' AND s.jurisdiction_code = ?
      AND v.review_status = 'approved' AND v.withdrawn_at IS NULL
      AND v.valid_from <= CAST(? AS DATE) AND (v.valid_to IS NULL OR CAST(? AS DATE) < v.valid_to)
)`

// Casting to binary makes the SQL substring use the same byte offsets as the source locator.
const excerptSQL = `SUBSTRING(CAST(v.body AS BINARY), p.start_byte + 1, p.end_byte - p.start_byte)`

const selectCitationsSQL = `
SELECT p.passage_id, v.id, v.title, v.source_url, COALESCE(p.article_key, ''),
       COALESCE(p.start_byte, 0), COALESCE(p.end_byte, 0),
       CASE WHEN p.end_byte <= OCTET_LENGTH(v.body) AND p.end_byte - p.start_byte <= ?
         THEN ` + excerptSQL + ` END,
       p.content_sha256, c.candidate_count, COALESCE(OCTET_LENGTH(v.transition_note) > 0, FALSE),
       COALESCE(p.topic_key, '')
FROM candidates AS c
JOIN document_versions AS v ON v.id = c.version_id`

const joinPassageSQL = `
  ON p.release_id = c.release_id AND p.source_document_id = c.source_id
 AND p.document_version_id = c.version_id`

// The candidate count is taken before the article join and result limit. An absent
// article in one version must not hide ambiguity in the law name or effective version.
const exactCitationsSQL = eligibleStatutesSQL + `,
named_sources AS (
    SELECT DISTINCT e.source_id
    FROM eligible AS e
    JOIN document_versions AS named ON named.id = e.version_id
    WHERE CAST(named.title AS BINARY) = CAST(? AS BINARY)
       OR EXISTS (
          SELECT 1 FROM statute_aliases AS a
          WHERE a.release_id = e.release_id AND a.alias_key = ? AND a.source_document_id = e.source_id
       )
),
candidates AS (
    SELECT e.*, COUNT(*) OVER () AS candidate_count
    FROM eligible AS e
    JOIN named_sources AS named ON named.source_id = e.source_id
)` + selectCitationsSQL + `
LEFT JOIN release_passages AS p` + joinPassageSQL + ` AND p.article_key = ?
ORDER BY p.start_byte, p.passage_id
LIMIT ?`

// Literal phrase search keeps statutes discoverable when semantic retrieval is unavailable.
const keywordCitationsSQL = eligibleStatutesSQL + `,
candidates AS (
    SELECT e.*, COUNT(*) OVER (PARTITION BY e.source_id) AS candidate_count
    FROM eligible AS e
)` + selectCitationsSQL + `
JOIN release_passages AS p` + joinPassageSQL + `
WHERE c.candidate_count = 1 AND COALESCE(OCTET_LENGTH(v.transition_note), 0) = 0
  AND p.end_byte <= OCTET_LENGTH(v.body) AND p.end_byte - p.start_byte <= ?
  AND (? = '' OR FIND_IN_SET(p.topic_key, ?) > 0)
  AND (LOCATE(CAST(? AS BINARY), CAST(v.title AS BINARY)) > 0
       OR LOCATE(CAST(? AS BINARY), ` + excerptSQL + `) > 0)
ORDER BY LOCATE(CAST(? AS BINARY), ` + excerptSQL + `) > 0 DESC, p.passage_id
LIMIT ?`
