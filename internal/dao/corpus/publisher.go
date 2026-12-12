package corpus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"LawQuery/internal/dao/vector"
	"LawQuery/pkg/embedding"
)

const (
	parserVersion    = "lawquery-jsonl-v2"
	maxReviewerRunes = 128
)

type Embedder interface {
	Embed(context.Context, string, embedding.Kind) ([]float32, error)
}

type Publisher struct {
	mysql *sql.DB
	index *vector.Store
}

func NewPublisher(mysql, postgres *sql.DB) *Publisher {
	return &Publisher{mysql: mysql, index: vector.New(postgres)}
}

type ImportOptions struct {
	VerifiedOn string
	Reviewer   string
	Profile    embedding.Profile
}

type passageForIndex struct {
	vector.Entry
	IndexText string
}

type releaseManifest struct {
	Profile [32]byte
	Hash    [32]byte
	Count   int
}

func (p *Publisher) Import(ctx context.Context, input io.Reader, options ImportOptions, embedder Embedder) (ImportReport, error) {
	inputHash := sha256.New()
	docs, report, err := parseBatch(io.TeeReader(input, inputHash), options.VerifiedOn)
	if err != nil {
		return report, err
	}
	options.Reviewer = strings.TrimSpace(options.Reviewer)
	switch {
	case !validLabel(options.Reviewer, maxReviewerRunes):
		return report, errors.New("请提供已核对语料原文的审核人")
	case embedder == nil:
		return report, errors.New("构建语料快照需要嵌入模型")
	}
	if err := options.Profile.Validate(); err != nil {
		return report, err
	}
	release, err := p.stage(ctx, inputHash.Sum(nil), docs, report, options)
	if err != nil {
		return report, err
	}
	report.ReleaseID = release
	passages, err := p.loadPassages(ctx, release)
	if err != nil {
		return report, err
	}
	if len(passages) != report.Passages {
		return report, errors.New("冻结的语料片段数与导入报告不符")
	}
	manifest := manifestFor(options.Profile.Digest(), passages)
	report.Manifest = hex.EncodeToString(manifest.Hash[:])
	err = p.index.Verify(ctx, release, manifest.Profile, manifest.Hash, manifest.Count)
	if errors.Is(err, vector.ErrUnsealed) {
		entries := make([]vector.Entry, 0, len(passages))
		for _, part := range passages {
			values, err := embedder.Embed(ctx, part.IndexText, embedding.Document)
			if err != nil {
				return report, fmt.Errorf("嵌入失败，快照 %d 可用原命令续跑: %w", release, err)
			}
			part.Values = values
			entries = append(entries, part.Entry)
		}
		err = p.index.Seal(ctx, release, manifest.Profile, manifest.Hash, entries)
	}
	if err != nil {
		return report, err
	}
	if err := p.markReady(ctx, release, manifest); err != nil {
		return report, err
	}
	return report, nil
}

func (p *Publisher) stage(
	ctx context.Context, inputHash []byte, docs []document, report ImportReport, options ImportOptions,
) (int64, error) {
	profile, _ := json.Marshal(options.Profile)
	profileHash := options.Profile.Digest()
	parser := contentHash(parserVersion + "\n" + options.VerifiedOn + "\n" + string(profile))
	tx, err := p.mysql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("开始导入事务: %w", err)
	}
	defer tx.Rollback()
	batch, err := insertID(ctx, tx, `
INSERT INTO ingest_batches (input_sha256, parser_config_sha256, status)
VALUES (?, ?, 'running') ON DUPLICATE KEY UPDATE id = LAST_INSERT_ID(id)`, inputHash, parser[:])
	if err != nil {
		return 0, fmt.Errorf("登记导入批次: %w", err)
	}
	var prior sql.NullInt64
	if err := tx.QueryRowContext(ctx, `
SELECT CAST(JSON_UNQUOTE(JSON_EXTRACT(report, '$.release_id')) AS SIGNED)
FROM ingest_batches WHERE id = ? FOR UPDATE`, batch).Scan(&prior); err != nil {
		return 0, fmt.Errorf("读取导入批次: %w", err)
	}
	if prior.Valid {
		return prior.Int64, tx.Commit()
	}
	release, err := insertID(ctx, tx, `
INSERT INTO corpus_releases (verified_through, embedding_config, embedding_config_sha256)
VALUES (?, ?, ?)`, options.VerifiedOn, string(profile), profileHash[:])
	if err != nil {
		return 0, fmt.Errorf("建立候选快照: %w", err)
	}
	var nextPassage int64
	for _, doc := range docs {
		if err := storeDocument(ctx, tx, batch, release, doc, options.Reviewer, &nextPassage); err != nil {
			return 0, err
		}
	}

	report.ReleaseID = release
	data, _ := json.Marshal(report)
	if _, err := tx.ExecContext(ctx, "UPDATE ingest_batches SET report = ? WHERE id = ?", string(data), batch); err != nil {
		return 0, fmt.Errorf("保存导入报告: %w", err)
	}
	return release, tx.Commit()
}

func storeDocument(
	ctx context.Context, tx *sql.Tx, batch, release int64, doc document, reviewer string, nextPassage *int64,
) error {
	source, err := insertID(ctx, tx, `
INSERT INTO source_documents (document_type, jurisdiction_code, source_key) VALUES (?, ?, ?)
ON DUPLICATE KEY UPDATE id = LAST_INSERT_ID(id)`, doc.Type, doc.Jurisdiction, doc.Key)
	if err != nil {
		return fmt.Errorf("登记来源: %w", err)
	}
	var revision int
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(internal_revision), 0) + 1
FROM document_versions WHERE source_document_id = ? AND official_version_key = ?`, source, doc.Version).Scan(&revision); err != nil {
		return fmt.Errorf("读取来源版本: %w", err)
	}
	digest := contentHash(doc.Body)
	var withdrawn bool
	if err := tx.QueryRowContext(ctx, `
SELECT EXISTS (
 SELECT 1 FROM document_versions
 WHERE source_document_id = ? AND official_version_key = ? AND body_sha256 = ? AND withdrawn_at IS NOT NULL
)`, source, doc.Version, digest[:]).Scan(&withdrawn); err != nil {
		return fmt.Errorf("核对原文撤回状态: %w", err)
	}
	if withdrawn {
		return errors.New("同一官方版本的原文已撤回")
	}
	version, err := insertID(ctx, tx, `
INSERT INTO document_versions
(source_document_id, ingest_batch_id, official_version_key, internal_revision, title, source_url,
 issuing_authority, published_on, valid_from, valid_to, transition_note, body, body_sha256,
 review_status, reviewed_by, reviewed_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?, 'approved', ?, UTC_TIMESTAMP(6))`,
		source, batch, doc.Version, revision, doc.Title, doc.URL, doc.Authority, doc.PublishedOn,
		doc.ValidFrom, doc.ValidTo, doc.Transition, doc.Body, digest[:], reviewer)
	if err != nil {
		return fmt.Errorf("保存审核版本: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO release_documents (release_id, source_document_id, official_version_key, document_version_id)
VALUES (?, ?, ?, ?)`, release, source, doc.Version, version); err != nil {
		return fmt.Errorf("冻结版本: %w", err)
	}
	aliases := make(map[string]bool)
	for _, name := range append([]string{doc.Title}, doc.Aliases...) {
		normalized := aliasKey(name)
		if doc.Type != "statute" || normalized == "" || len(normalized) > maxAliasBytes || aliases[normalized] {
			continue
		}
		aliases[normalized] = true
		if _, err := tx.ExecContext(ctx, `
INSERT INTO statute_aliases (release_id, alias_key, source_document_id) VALUES (?, ?, ?)
ON DUPLICATE KEY UPDATE source_document_id = statute_aliases.source_document_id`, release, []byte(normalized), source); err != nil {
			return fmt.Errorf("保存法规别名: %w", err)
		}
	}
	for _, part := range doc.Passages {
		(*nextPassage)++
		topic := doc.Topic
		if articleTopic, ok := doc.ArticleTopics[part.Article]; ok {
			topic = articleTopic
		}
		excerpt := doc.Body[part.Start:part.End]
		digest := contentHash(excerpt)
		inputDigest := contentHash(embeddingInput(doc.Title, part.Article, doc.ValidFrom, doc.ValidTo, excerpt))
		locator, _ := json.Marshal(struct {
			Article string `json:"article,omitempty"`
			Start   int    `json:"start_byte"`
			End     int    `json:"end_byte"`
		}{Article: part.Article, Start: part.Start, End: part.End})
		if _, err := tx.ExecContext(ctx, `
INSERT INTO release_passages
(release_id, passage_id, source_document_id, document_version_id, article_key, topic_key, start_byte,
 end_byte, source_locator, content_sha256, embedding_input_sha256)
VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?)`,
			release, *nextPassage, source, version, part.Article, topic,
			part.Start, part.End, string(locator), digest[:], inputDigest[:]); err != nil {
			return fmt.Errorf("保存原文片段: %w", err)
		}
	}
	return nil
}

func embeddingInput(title, article, validFrom, validTo, excerpt string) string {
	header := []string{title}
	if article != "" {
		header = append(header, "第"+article+"条")
	}
	if validFrom != "" {
		header = append(header, "施行日期 "+validFrom)
	}
	if validTo != "" {
		header = append(header, "失效日期 "+validTo)
	}
	return strings.Join(header, " · ") + "\n" + excerpt
}

func insertID(ctx context.Context, tx *sql.Tx, statement string, args ...any) (int64, error) {
	result, err := tx.ExecContext(ctx, statement, args...)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (p *Publisher) loadPassages(ctx context.Context, release int64) ([]passageForIndex, error) {
	rows, err := p.mysql.QueryContext(ctx, `
SELECT p.passage_id, p.document_version_id, s.document_type, s.jurisdiction_code, p.topic_key,
       COALESCE(DATE_FORMAT(v.valid_from, '%Y-%m-%d'), ''), COALESCE(DATE_FORMAT(v.valid_to, '%Y-%m-%d'), ''),
       COALESCE(DATE_FORMAT(v.published_on, '%Y-%m-%d'), ''), p.content_sha256, p.embedding_input_sha256,
       v.title, COALESCE(p.article_key, ''), p.start_byte, p.end_byte, `+excerptSQL+`
FROM release_passages p JOIN document_versions v ON v.id = p.document_version_id
JOIN source_documents s ON s.id = p.source_document_id
WHERE p.release_id = ? ORDER BY p.passage_id`, release)
	if err != nil {
		return nil, fmt.Errorf("读取候选快照片段: %w", err)
	}
	defer rows.Close()
	passages := []passageForIndex{}
	for rows.Next() {
		var part passageForIndex
		var start, end int
		var title, article string
		var digest, inputDigest, excerpt []byte
		if err := rows.Scan(&part.PassageID, &part.VersionID, &part.DocumentType, &part.Jurisdiction, &part.Topic,
			&part.ValidFrom, &part.ValidTo, &part.PublishedOn, &digest, &inputDigest, &title, &article, &start, &end, &excerpt); err != nil {
			return nil, fmt.Errorf("读取冻结片段: %w", err)
		}
		indexText := embeddingInput(title, article, part.ValidFrom, part.ValidTo, string(excerpt))
		indexHash := contentHash(indexText)
		if !verifiedExcerpt(start, end, excerpt, digest) || !bytes.Equal(indexHash[:], inputDigest) {
			return nil, errors.New("冻结片段的 UTF-8 范围或摘要无效")
		}
		copy(part.ContentHash[:], digest)
		part.IndexText = indexText
		passages = append(passages, part)
	}
	return passages, rows.Err()
}

func manifestFor(profile [32]byte, passages []passageForIndex) releaseManifest {
	metadata := make([]vector.Entry, 0, len(passages))
	for _, passage := range passages {
		metadata = append(metadata, passage.Entry)
	}
	return releaseManifest{Profile: profile, Hash: vector.ManifestDigest(metadata), Count: len(passages)}
}

func (p *Publisher) markReady(ctx context.Context, release int64, manifest releaseManifest) error {
	tx, err := p.mysql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
UPDATE corpus_releases SET status = 'ready', ready_at = COALESCE(ready_at, UTC_TIMESTAMP(6)),
 manifest_sha256 = ?, passage_count = ?
WHERE id = ? AND embedding_config_sha256 = ?
AND (status = 'building' OR (status = 'ready' AND manifest_sha256 = ? AND passage_count = ?))`,
		manifest.Hash[:], manifest.Count, release, manifest.Profile[:], manifest.Hash[:], manifest.Count)
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil {
		return err
	} else if count == 0 {
		if _, err := readyManifest(ctx, tx, release, manifest); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE ingest_batches SET status = 'completed', report = JSON_SET(report, '$.manifest_sha256', ?)
WHERE CAST(JSON_UNQUOTE(JSON_EXTRACT(report, '$.release_id')) AS SIGNED) = ?`,
		hex.EncodeToString(manifest.Hash[:]), release); err != nil {
		return err
	}
	return tx.Commit()
}

func (p *Publisher) Activate(ctx context.Context, release, expected int64) error {
	if release <= 0 || expected < 0 {
		return errors.New("快照编号或预期活动编号无效")
	}
	tx, err := p.mysql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var current int64
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(release_id, 0) FROM active_corpus_release WHERE singleton_id = 1 FOR UPDATE`).Scan(&current); err != nil {
		return err
	}
	if expected != current && release != current {
		return fmt.Errorf("活动快照已变化，当前编号 %d，预期 %d", current, expected)
	}
	manifest, err := readyManifest(ctx, tx, release, releaseManifest{})
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
SELECT v.review_status, v.withdrawn_at IS NOT NULL
FROM release_documents d JOIN document_versions v ON v.id = d.document_version_id
WHERE d.release_id = ? FOR UPDATE`, release)
	if err != nil {
		return err
	}
	for rows.Next() {
		var state string
		var withdrawn bool
		if err := rows.Scan(&state, &withdrawn); err != nil {
			rows.Close()
			return err
		}
		if withdrawn || state != "approved" {
			rows.Close()
			return errors.New("目标快照包含撤回或未通过审核的资料")
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if err := p.index.Verify(ctx, release, manifest.Profile, manifest.Hash, manifest.Count); err != nil {
		return err
	}
	if release != current {
		if _, err := tx.ExecContext(ctx, `
UPDATE active_corpus_release SET release_id = ?, switched_at = UTC_TIMESTAMP(6) WHERE singleton_id = 1`, release); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func readyManifest(ctx context.Context, tx *sql.Tx, release int64, expected releaseManifest) (releaseManifest, error) {
	var manifest releaseManifest
	var profile, hash []byte
	err := tx.QueryRowContext(ctx, `
SELECT embedding_config_sha256, manifest_sha256, passage_count
FROM corpus_releases WHERE id = ? AND status = 'ready' FOR UPDATE`, release).Scan(&profile, &hash, &manifest.Count)
	if errors.Is(err, sql.ErrNoRows) {
		return manifest, errors.New("目标快照尚未就绪")
	}
	if err != nil {
		return manifest, err
	}
	if len(profile) != len(manifest.Profile) || len(hash) != len(manifest.Hash) || manifest.Count <= 0 {
		return manifest, errors.New("目标快照清单无效")
	}
	copy(manifest.Profile[:], profile)
	copy(manifest.Hash[:], hash)
	if expected.Count > 0 && expected != manifest {
		return manifest, errors.New("已就绪的快照清单与候选清单不符")
	}
	return manifest, nil
}
