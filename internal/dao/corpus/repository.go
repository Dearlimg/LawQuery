// Package corpus reads reviewed statutes and citations from a pinned MySQL release.
package corpus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"LawQuery/internal/dao/vector"
)

const (
	DocumentStatute = "statute"
	DocumentCase    = "case"
	DocumentFAQ     = "faq"

	nationalJurisdiction = "CN" // National rules for mainland China.
	maxExcerptBytes      = 4096
	maxExactCitations    = 16
	// MaxSearchResults bounds the candidate list shared with consultation tools.
	MaxSearchResults     = 10
	maxKeywordCandidates = 20
	maxKeywordBytes      = 256
)

var (
	// ErrNoSnapshot indicates that MySQL has no active, ready corpus release.
	ErrNoSnapshot = errors.New("no active corpus release")
	// ErrAmbiguousSource indicates that the law, its version, or its transition rule needs clarification.
	ErrAmbiguousSource = errors.New("statute or effective version needs clarification")

	dnsLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	dnsTLD   = regexp.MustCompile(`^[a-z]{2,63}$`)
)

type Repository struct {
	ranker     Reranker
	db         *sql.DB
	semantic   *semanticSearch
	lexical    indexSlot
	historical indexSlot
}

type Snapshot struct {
	ID         string
	VerifiedOn string
	profile    [32]byte
}

type Query struct {
	Keyword        string
	StatuteName    string
	Article        string
	ApplicableDate string
	Topics         []string
	// VectorDiagnostics is used by offline corpus queries to measure the embedding cutoff.
	VectorDiagnostics *VectorDiagnostics
}

type VectorDiagnostics struct {
	MaxDistance float64
}

type Citation struct {
	Topic          string   `json:"-"`
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Excerpt        string   `json:"excerpt"`
	SourceURL      string   `json:"source_url"`
	Article        string   `json:"article"`
	VersionID      string   `json:"version_id"`
	DocumentType   string   `json:"document_type"`
	StartByte      int      `json:"start_byte"`
	EndByte        int      `json:"end_byte"`
	VectorDistance *float64 `json:"vector_distance,omitempty"`
}

func New(db *sql.DB) *Repository {
	return &Repository{db: db}
}

// Active loads the ready release pointer once for the caller to pin for the run.
func (r *Repository) Active(ctx context.Context) (Snapshot, error) {
	var s Snapshot
	var profile []byte
	err := r.db.QueryRowContext(ctx, activeSnapshotSQL).Scan(&s.ID, &s.VerifiedOn, &profile)
	if errors.Is(err, sql.ErrNoRows) {
		return Snapshot{}, ErrNoSnapshot
	}
	if err != nil {
		return Snapshot{}, fmt.Errorf("load active corpus release: %w", err)
	}
	if len(profile) != len(s.profile) {
		return Snapshot{}, errors.New("invalid corpus embedding profile")
	}
	copy(s.profile[:], profile)
	return s, nil
}

// Find searches eligible statutes in the caller's pinned release. When there is no
// applicable date, the lookup uses the release's last verified civil date.
func (r *Repository) Find(ctx context.Context, s Snapshot, q Query) ([]Citation, error) {
	results := []Citation{}
	releaseID, err := strconv.ParseInt(s.ID, 10, 64)
	if err != nil || releaseID <= 0 {
		return nil, fmt.Errorf("invalid corpus release ID %q", s.ID)
	}
	verifiedOn, err := time.Parse(time.DateOnly, s.VerifiedOn)
	if err != nil {
		return nil, fmt.Errorf("invalid corpus verification date: %w", err)
	}
	date := s.VerifiedOn
	if q.ApplicableDate != "" {
		date = q.ApplicableDate
	}
	applicableOn, err := time.Parse(time.DateOnly, date)
	if err != nil {
		return nil, fmt.Errorf("invalid applicable date: %w", err)
	}
	if applicableOn.After(verifiedOn) {
		return results, nil
	}

	requestedName := strings.TrimSpace(q.StatuteName)
	name := unbracket(requestedName)
	exact := requestedName != "" && strings.TrimSpace(q.Article) != ""
	args := []any{releaseID, date, nationalJurisdiction, date, date}
	var statement string
	if exact {
		key := articleKey(q.Article)
		if name == "" || key == "" {
			return results, nil
		}
		statement = exactCitationsSQL
		args = append(args, name, []byte(aliasKey(q.StatuteName)), maxExcerptBytes, key, maxExactCitations+1)
	} else {
		keyword := strings.TrimSpace(q.Keyword)
		if keyword == "" {
			keyword = name
		}
		if keyword == "" || len(keyword) > maxKeywordBytes {
			return results, nil
		}
		// Only explicit filters restrict recall. Query terms affect ranking.
		options := vector.SearchOptions{
			Topics: strings.Join(q.Topics, ","), MaxDistance: vector.DefaultMaxCosineDistance,
		}
		if q.VectorDiagnostics != nil {
			options.MaxDistance = q.VectorDiagnostics.MaxDistance
		}
		semantic, searchErr := r.vectorFind(ctx, s, releaseID, date, keyword, options, q.VectorDiagnostics != nil)
		if q.VectorDiagnostics != nil {
			return semantic, searchErr
		}
		q.Keyword = keyword
		lexical, lexErr := r.lexicalFind(ctx, s, releaseID, date, q)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slog.InfoContext(ctx, "retrieval", "stage", "hybrid", "release", releaseID,
			"vector_hits", len(semantic), "lexical_hits", len(lexical),
			"vector_error", searchErr != nil, "lexical_error", lexErr != nil)
		if len(lexical) > 0 || len(semantic) > 0 {
			hits, err := r.rankCandidates(ctx, keyword, semantic, lexical)
			if err != nil {
				return nil, err
			}
			return r.withRelated(ctx, s, q, hits), nil
		}
		if lexErr != nil && searchErr != nil {
			return nil, lexErr
		}
		statement = keywordCitationsSQL
		args = append(args,
			maxExcerptBytes,
			maxExcerptBytes,
			options.Topics,
			options.Topics,
			keyword,
			keyword,
			keyword,
			maxKeywordCandidates,
		)
	}
	rows, err := r.db.QueryContext(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("search corpus release %s: %w", s.ID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var citation Citation
		var passageID sql.NullInt64
		var excerpt, digest []byte
		var candidateCount int
		var hasTransition bool
		err := rows.Scan(
			&passageID,
			&citation.VersionID,
			&citation.Title,
			&citation.SourceURL,
			&citation.Article,
			&citation.StartByte,
			&citation.EndByte,
			&excerpt,
			&digest,
			&candidateCount,
			&hasTransition,
			&citation.Topic,
		)
		if err != nil {
			return nil, fmt.Errorf("read corpus citation: %w", err)
		}
		if exact && (candidateCount > 1 || hasTransition) {
			return nil, ErrAmbiguousSource
		}
		if !passageID.Valid {
			continue
		}
		excerptValid := verifiedExcerpt(citation.StartByte, citation.EndByte, excerpt, digest)
		if !excerptValid || !publicSourceURL(citation.SourceURL) {
			if exact {
				return []Citation{}, nil
			}
			continue
		}
		citation.ID = strconv.FormatInt(passageID.Int64, 10)
		citation.DocumentType = DocumentStatute
		citation.Excerpt = string(excerpt)
		results = append(results, citation)
		if !exact && len(results) == MaxSearchResults {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read corpus citations: %w", err)
	}
	if exact && len(results) > maxExactCitations {
		return []Citation{}, nil
	}
	return results, nil
}

func verifiedExcerpt(start, end int, excerpt, digest []byte) bool {
	rangeValid := start >= 0 && start < end && end-start == len(excerpt)
	if !rangeValid || !utf8.Valid(excerpt) {
		return false
	}
	sum := sha256.Sum256(excerpt)
	return bytes.Equal(sum[:], digest)
}

// publicSourceURL accepts reviewed web links with a conventional public DNS hostname.
func publicSourceURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || strings.Contains(raw, "\\") {
		return false
	}
	schemeValid := u.Scheme == "https" || u.Scheme == "http"
	if !schemeValid || u.User != nil || u.Opaque != "" {
		return false
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return false
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	labels := strings.Split(host, ".")
	if len(labels) < 2 || len(host) > 253 || !dnsTLD.MatchString(labels[len(labels)-1]) {
		return false
	}
	switch labels[len(labels)-1] {
	case "alt", "arpa", "corp", "example", "home", "i2p", "internal", "invalid", "lan", "local", "localdomain",
		"localhost", "onion", "test":
		return false
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}
