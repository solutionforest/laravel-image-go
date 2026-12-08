package image_test

import (
	_ "embed"
	"encoding/json"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

//go:embed contracts/golden-vectors.json
var goldenVectorsJSON []byte

type goldenFile struct {
	Version int               `json:"version"`
	Presets map[string]string `json:"presets"`
	Vectors []goldenVector    `json:"vectors"`
}

type goldenVector struct {
	Name           string `json:"name"`
	Key            string `json:"key"`
	Path           string `json:"path"`
	NormalizedPath string `json:"normalized_path"`
	InputQuery     string `json:"input_query"`
	CanonicalQuery string `json:"canonical_query"`
	Signature      string `json:"signature"`
	PresetsOnly    bool   `json:"presets_only"`
	ExpectError    bool   `json:"expect_error"`
}

func TestMatchesAllSharedGoldenVectors(t *testing.T) {
	var file goldenFile
	if err := json.Unmarshal(goldenVectorsJSON, &file); err != nil {
		t.Fatalf("unmarshal golden-vectors.json: %v", err)
	}
	if file.Version != 2 || len(file.Vectors) == 0 {
		t.Fatalf("unexpected golden file: version=%d count=%d", file.Version, len(file.Vectors))
	}

	for _, v := range file.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			tr, sig, err := image.ParseTransformWithPresets(v.InputQuery, file.Presets, v.PresetsOnly)
			if v.ExpectError {
				if err == nil {
					t.Fatalf("expected ParseTransform(%q) to fail", v.InputQuery)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTransform(%q) error: %v", v.InputQuery, err)
			}
			if sig != "" {
				t.Fatalf("expected empty signature in input_query, got %q", sig)
			}
			if got := tr.Query(); got != v.CanonicalQuery {
				t.Fatalf("canonical query mismatch:\n got: %q\nwant: %q", got, v.CanonicalQuery)
			}
			if got := image.Sign(v.Key, v.Path, tr); got != v.Signature {
				t.Fatalf("signature mismatch:\n got: %q\nwant: %q", got, v.Signature)
			}
			if !image.Verify(v.Key, v.NormalizedPath, tr, v.Signature) {
				t.Fatalf("Verify returned false for valid signature")
			}
			if image.Verify("wrong-key", v.NormalizedPath, tr, v.Signature) {
				t.Fatalf("Verify returned true for wrong key")
			}
		})
	}
}
