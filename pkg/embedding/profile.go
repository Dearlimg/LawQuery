package embedding

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const Dimensions = 1024

// Profile identifies the embedding configuration persisted with a snapshot.
type Profile struct {
	Endpoint   string `json:"endpoint"`
	Model      string `json:"model"`
	Dimensions int    `json:"dimensions"`
}

func (p Profile) Digest() [32]byte {
	encoded, _ := json.Marshal(p)
	return sha256.Sum256(encoded)
}

func (p Profile) Validate() error {
	endpoint, err := url.Parse(p.Endpoint)
	if err != nil || !utf8.ValidString(p.Endpoint) {
		return errors.New("invalid embedding endpoint")
	}
	validHost := endpoint.Scheme == "https" && endpoint.Hostname() != ""
	hasQuery := endpoint.ForceQuery || endpoint.RawQuery != ""
	hasExtraFields := endpoint.User != nil || hasQuery || strings.Contains(p.Endpoint, "#")
	if !validHost || hasExtraFields {
		return errors.New("embedding endpoint must be an HTTPS URL without credentials, query, or fragment")
	}
	validModel := p.Model != "" && utf8.ValidString(p.Model)
	if !validModel || strings.ContainsFunc(p.Model, invalidModelRune) {
		return errors.New("invalid embedding model name")
	}
	if p.Dimensions != Dimensions {
		return errors.New("embedding dimensions must be 1024")
	}
	return nil
}

func invalidModelRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}
