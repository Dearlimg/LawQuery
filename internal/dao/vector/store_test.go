package vector

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestManifestDigestOrdersMetadataAndIgnoresValues(t *testing.T) {
	first := Entry{
		PassageID: 1, VersionID: 21, ContentHash: sha256.Sum256([]byte("one")),
		DocumentType: "statute", Jurisdiction: "CN", Topic: "labour", ValidFrom: "2010-01-01",
	}
	second := Entry{
		PassageID: 2, VersionID: 23, ContentHash: sha256.Sum256([]byte("two")),
		DocumentType: "case", Jurisdiction: "CN", Topic: "general", PublishedOn: "2020-04-02",
	}
	encoded, err := json.Marshal([]Entry{first, second})
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(encoded)
	first.Values = []float32{1}
	second.Values = []float32{2}
	entries := []Entry{second, first}
	if got := ManifestDigest(entries); got != want {
		t.Errorf("digest = %x, want %x", got, want)
	}
	if entries[0].PassageID != 2 || len(entries[0].Values) != 1 {
		t.Error("digest mutated its input")
	}
}

func TestVectorLiteralPreservesComponents(t *testing.T) {
	values := make([]float32, 1024)
	values[0] = -1.25
	values[1023] = 3.5

	literal, err := vectorLiteral(values)
	if err != nil {
		t.Fatal(err)
	}
	want := "[-1.25," + strings.Repeat("0,", 1022) + "3.5]"
	if literal != want {
		t.Fatalf("unexpected vector literal with %d components", strings.Count(literal, ",")+1)
	}
}

func TestVectorLiteralRejectsInvalidVectors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		size  int
		value float32
	}{
		{name: "short", size: 1023, value: 1},
		{name: "long", size: 1025, value: 1},
		{name: "zero", size: 1024},
		{name: "NaN", size: 1024, value: float32(math.NaN())},
		{name: "positive infinity", size: 1024, value: float32(math.Inf(1))},
		{name: "negative infinity", size: 1024, value: float32(math.Inf(-1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			values := make([]float32, tc.size)
			values[0] = tc.value
			if _, err := vectorLiteral(values); err == nil {
				t.Fatal("invalid vector accepted")
			}
		})
	}
}
