package vector

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"slices"
)

// ManifestDigest hashes passage metadata in passage ID order. Embeddings are excluded.
func ManifestDigest(entries []Entry) [32]byte {
	metadata := make([]Entry, len(entries))
	copy(metadata, entries)
	for i := range metadata {
		metadata[i].Values = nil
	}
	slices.SortFunc(metadata, func(a, b Entry) int {
		return cmp.Compare(a.PassageID, b.PassageID)
	})
	encoded, err := json.Marshal(metadata)
	if err != nil {
		// Entry metadata only contains JSON-compatible scalars and arrays.
		panic(err)
	}
	return sha256.Sum256(encoded)
}
