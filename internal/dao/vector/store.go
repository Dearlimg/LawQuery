// Package vector stores sealed PostgreSQL candidate indexes for reviewed corpus releases.
package vector

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strconv"
)

const (
	dimensions = 1024

	verifyReleaseSQL = `
SELECT embedding_config_sha256, manifest_sha256, passage_count, sealed_at IS NOT NULL
FROM vector_releases
WHERE release_id = $1`
	readEntriesSQL = `
SELECT passage_id, document_version_id, content_sha256, document_type, jurisdiction_code, topic_key,
       COALESCE(TO_CHAR(valid_from, 'YYYY-MM-DD'), ''),
       COALESCE(TO_CHAR(valid_to, 'YYYY-MM-DD'), ''),
       COALESCE(TO_CHAR(published_on, 'YYYY-MM-DD'), '')
FROM passage_vectors
WHERE release_id = $1
ORDER BY passage_id`
	createReleaseSQL = `
INSERT INTO vector_releases (release_id, embedding_config_sha256, passage_count)
VALUES ($1, $2, 0)
ON CONFLICT (release_id) DO NOTHING`
	lockReleaseSQL = `
SELECT embedding_config_sha256, manifest_sha256, sealed_at IS NOT NULL
FROM vector_releases
WHERE release_id = $1
FOR UPDATE`
	insertPassageSQL = `
INSERT INTO passage_vectors (
    release_id, passage_id, document_version_id, content_sha256, document_type,
    jurisdiction_code, topic_key, valid_from, valid_to, published_on, embedding
) VALUES (
    $1, $2, $3, $4, $5, $6, $7,
    NULLIF($8, '')::date, NULLIF($9, '')::date, NULLIF($10, '')::date, $11::text::vector
)`
	sealReleaseSQL = `
UPDATE vector_releases
SET manifest_sha256 = $2, passage_count = $3, sealed_at = CURRENT_TIMESTAMP
WHERE release_id = $1`
)

var (
	// ErrUnsealed indicates that the vector release is missing or has not been sealed.
	ErrUnsealed = errors.New("vector release is not sealed")
	// ErrReleaseMismatch indicates that vector release metadata conflicts with the expected snapshot.
	ErrReleaseMismatch = errors.New("vector release differs from expected snapshot")
)

type Store struct {
	db *sql.DB
}

type Entry struct {
	PassageID    int64
	VersionID    int64
	ContentHash  [32]byte
	DocumentType string
	Jurisdiction string
	Topic        string
	ValidFrom    string
	ValidTo      string
	PublishedOn  string
	Values       []float32
}

func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// Verify checks the seal and contents of a vector release in one PostgreSQL snapshot.
func (s *Store) Verify(ctx context.Context, releaseID int64, profileHash, manifestHash [32]byte, count int) error {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("begin verification for vector release %d: %w", releaseID, err)
	}
	defer tx.Rollback()
	return verifyRelease(
		ctx,
		tx,
		releaseID,
		profileHash,
		manifestHash,
		count,
	)
}

func verifyRelease(
	ctx context.Context,
	tx *sql.Tx,
	releaseID int64,
	profileHash, manifestHash [32]byte,
	count int,
) error {
	var profile, manifest []byte
	var declared int64
	var sealed bool
	err := tx.QueryRowContext(ctx, verifyReleaseSQL, releaseID).Scan(
		&profile,
		&manifest,
		&declared,
		&sealed,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrUnsealed
	}
	if err != nil {
		return fmt.Errorf("read vector release %d: %w", releaseID, err)
	}
	if !sealed {
		return ErrUnsealed
	}
	hashesMatch := bytes.Equal(profile, profileHash[:]) && bytes.Equal(manifest, manifestHash[:])
	if !hashesMatch || declared != int64(count) {
		return fmt.Errorf("verify vector release %d: %w", releaseID, ErrReleaseMismatch)
	}
	entries, err := readEntries(ctx, tx, releaseID)
	if err != nil {
		return err
	}
	if len(entries) != count || ManifestDigest(entries) != manifestHash {
		return fmt.Errorf("verify vector release %d contents: %w", releaseID, ErrReleaseMismatch)
	}
	return nil
}

// Seal stores and seals all entries in one transaction. A matching sealed release is reusable.
func (s *Store) Seal(
	ctx context.Context,
	releaseID int64,
	profileHash, manifestHash [32]byte,
	entries []Entry,
) error {
	if ManifestDigest(entries) != manifestHash {
		return fmt.Errorf("seal vector release %d manifest: %w", releaseID, ErrReleaseMismatch)
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return fmt.Errorf("begin sealing vector release %d: %w", releaseID, err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(
		ctx,
		createReleaseSQL,
		releaseID,
		profileHash[:],
	); err != nil {
		return fmt.Errorf("create vector release %d: %w", releaseID, err)
	}
	var profile, manifest []byte
	var sealed bool
	if err := tx.QueryRowContext(ctx, lockReleaseSQL, releaseID).Scan(&profile, &manifest, &sealed); err != nil {
		return fmt.Errorf("lock vector release %d: %w", releaseID, err)
	}
	if sealed {
		return verifyRelease(
			ctx,
			tx,
			releaseID,
			profileHash,
			manifestHash,
			len(entries),
		)
	}
	manifestMatches := len(manifest) == 0 || bytes.Equal(manifest, manifestHash[:])
	if !bytes.Equal(profile, profileHash[:]) || !manifestMatches {
		return fmt.Errorf("lock vector release %d: %w", releaseID, ErrReleaseMismatch)
	}
	// Any abandoned unsealed rows are replaced by the complete manifest under the release lock.
	if _, err := tx.ExecContext(ctx, `DELETE FROM passage_vectors WHERE release_id = $1`, releaseID); err != nil {
		return fmt.Errorf("clear unsealed vector release %d: %w", releaseID, err)
	}
	for _, entry := range entries {
		if err := insertPassage(
			ctx,
			tx,
			releaseID,
			entry,
		); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(
		ctx,
		sealReleaseSQL,
		releaseID,
		manifestHash[:],
		len(entries),
	); err != nil {
		return fmt.Errorf("set seal on vector release %d: %w", releaseID, err)
	}
	if err := verifyRelease(
		ctx,
		tx,
		releaseID,
		profileHash,
		manifestHash,
		len(entries),
	); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit sealed vector release %d: %w", releaseID, err)
	}
	return nil
}

func readEntries(ctx context.Context, tx *sql.Tx, releaseID int64) ([]Entry, error) {
	rows, err := tx.QueryContext(ctx, readEntriesSQL, releaseID)
	if err != nil {
		return nil, fmt.Errorf("read manifest for vector release %d: %w", releaseID, err)
	}
	defer rows.Close()
	entries := []Entry{}
	for rows.Next() {
		var entry Entry
		var digest []byte
		if err := rows.Scan(
			&entry.PassageID,
			&entry.VersionID,
			&digest,
			&entry.DocumentType,
			&entry.Jurisdiction,
			&entry.Topic,
			&entry.ValidFrom,
			&entry.ValidTo,
			&entry.PublishedOn,
		); err != nil {
			return nil, fmt.Errorf("read manifest entry for vector release %d: %w", releaseID, err)
		}
		if len(digest) != len(entry.ContentHash) {
			return nil, fmt.Errorf("invalid content hash for vector passage %d: %w", entry.PassageID, ErrReleaseMismatch)
		}
		copy(entry.ContentHash[:], digest)
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read manifest for vector release %d: %w", releaseID, err)
	}
	return entries, nil
}

func insertPassage(ctx context.Context, tx *sql.Tx, releaseID int64, entry Entry) error {
	literal, err := vectorLiteral(entry.Values)
	if err != nil {
		return fmt.Errorf("validate vector passage %d: %w", entry.PassageID, err)
	}
	if _, err := tx.ExecContext(
		ctx,
		insertPassageSQL,
		releaseID,
		entry.PassageID,
		entry.VersionID,
		entry.ContentHash[:],
		entry.DocumentType,
		entry.Jurisdiction,
		entry.Topic,
		entry.ValidFrom,
		entry.ValidTo,
		entry.PublishedOn,
		literal,
	); err != nil {
		return fmt.Errorf("write vector passage %d: %w", entry.PassageID, err)
	}
	return nil
}

func vectorLiteral(values []float32) (string, error) {
	if len(values) != dimensions {
		return "", fmt.Errorf("expected %d vector dimensions, got %d", dimensions, len(values))
	}
	buffer := make([]byte, 0, dimensions*4)
	buffer = append(buffer, '[')
	nonzero := false
	for i, value := range values {
		number := float64(value)
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return "", fmt.Errorf("non-finite vector component at index %d", i)
		}
		nonzero = nonzero || value != 0
		if i > 0 {
			buffer = append(buffer, ',')
		}
		buffer = strconv.AppendFloat(buffer, number, 'g', -1, 32)
	}
	if !nonzero {
		return "", errors.New("zero vector")
	}
	return string(append(buffer, ']')), nil
}
