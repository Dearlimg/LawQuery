package vector

import (
	"testing"
)

func TestSearchRejectsInvalidQueryBeforeDatabase(t *testing.T) {
	values := make([]float32, 1024)
	values[0] = 1
	store := New(nil)
	for _, tc := range []struct {
		name   string
		date   string
		values []float32
	}{
		{name: "invalid date", date: "2025-02-29", values: values},
		{name: "empty date", values: values},
		{name: "invalid dimensions", date: "2025-01-01", values: values[:2]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.Search(t.Context(), 1, [32]byte{}, tc.date, tc.values, SearchOptions{}); err == nil {
				t.Fatal("invalid search accepted")
			}
		})
	}
}
