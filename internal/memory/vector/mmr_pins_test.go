//nolint:testpackage // requires unexported vector internals for testing
package vector

import (
	"math"
	"reflect"
	"testing"

	"github.com/philippgille/chromem-go"
)

func TestApplyMMRPins(t *testing.T) {
	t.Parallel()
	nan := float32(math.NaN())
	negativeInfinity := float32(math.Inf(-1))
	candidates := []chromem.Result{
		{ID: "a", Similarity: 0.9, Embedding: []float32{1, 0}},
		{ID: "b", Similarity: 0.8, Embedding: []float32{1, 0}},
		{ID: "c", Similarity: 0.7, Embedding: []float32{0, 1}},
	}
	tests := []struct {
		name   string
		input  []chromem.Result
		lambda float32
		limit  int
		want   []string
	}{
		{"lambda_zero", candidates, 0, 3, []string{"a", "c", "b"}},
		{"lambda_one", candidates, 1, 3, []string{"a", "b", "c"}},
		{"above_count", candidates, 1, 9, []string{"a", "b", "c"}},
		{"zero_limit", candidates, 1, 0, nil},
		{"negative_limit", candidates, 1, -1, nil},
		{"empty", nil, 1, 2, nil},
		{"ties_first_wins", []chromem.Result{{ID: "first"}, {ID: "second"}}, 1, 2, []string{"first", "second"}},
		{"zero_vectors", []chromem.Result{{ID: "a", Embedding: []float32{0, 0}}, {ID: "b", Embedding: []float32{0, 0}}}, 0, 2, []string{"a", "b"}},
		{"nan_normalized", []chromem.Result{{ID: "negative", Similarity: -0.5}, {ID: "nan", Similarity: nan}}, 1, 2, []string{"nan", "negative"}},
		{"negative_cosine_floors_at_zero", []chromem.Result{{ID: "a", Similarity: 0.9, Embedding: []float32{1, 0}}, {ID: "b", Similarity: 0.5, Embedding: []float32{-1, 0}}, {ID: "c", Similarity: 0.6, Embedding: []float32{0, 1}}}, 0.5, 3, []string{"a", "c", "b"}},
		{"negative_infinity_fallback", []chromem.Result{{ID: "first", Similarity: negativeInfinity}, {ID: "second", Similarity: negativeInfinity}}, 1, 2, []string{"first", "second"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := applyMMR(tc.input, tc.lambda, tc.limit)
			if tc.want == nil && got != nil {
				t.Errorf("result = %#v, want nil", got)
			}
			var ids []string
			for _, result := range got {
				ids = append(ids, result.ID)
			}
			if !reflect.DeepEqual(ids, tc.want) {
				t.Errorf("IDs = %v, want %v", ids, tc.want)
			}
		})
	}
}

func TestCosineSimilarityZeroPins(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a, b []float32
	}{
		{"both_zero", []float32{0, 0}, []float32{0, 0}},
		{"one_zero", []float32{1, 0}, []float32{0, 0}},
		{"empty", nil, nil},
		{"mismatch", []float32{1}, []float32{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := cosineSimilarity(tc.a, tc.b); got != 0 {
				t.Errorf("cosineSimilarity = %v, want 0", got)
			}
		})
	}
}
