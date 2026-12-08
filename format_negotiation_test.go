package image_test

import (
	_ "embed"
	"encoding/json"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

//go:embed contracts/format-negotiation.json
var formatNegotiationJSON []byte

type negotiationFile struct {
	Version int               `json:"version"`
	Cases   []negotiationCase `json:"cases"`
}

type negotiationCase struct {
	Name      string `json:"name"`
	Accept    string `json:"accept"`
	Fallback  string `json:"fallback"`
	SourceICC string `json:"source_icc"`
	StripICC  bool   `json:"strip_icc"`
	Expected  string `json:"expected"`
}

// TestMatchesSharedFormatNegotiationVectors is the cross-language contract for `fm=auto`:
// Rust and Go must pick the same format for the same Accept header and source ICC profile. The
// vector file is committed identically in both repositories.
func TestMatchesSharedFormatNegotiationVectors(t *testing.T) {
	var file negotiationFile
	if err := json.Unmarshal(formatNegotiationJSON, &file); err != nil {
		t.Fatalf("unmarshal format-negotiation.json: %v", err)
	}
	if file.Version != 1 || len(file.Cases) == 0 {
		t.Fatalf("unexpected negotiation file: version=%d count=%d", file.Version, len(file.Cases))
	}

	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			fallback, err := image.ParseFormat(c.Fallback)
			if err != nil {
				t.Fatalf("parse fallback %q: %v", c.Fallback, err)
			}
			want, err := image.ParseFormat(c.Expected)
			if err != nil {
				t.Fatalf("parse expected %q: %v", c.Expected, err)
			}
			sourceICC, err := image.ParseSourceICC(c.SourceICC)
			if err != nil {
				t.Fatalf("parse source_icc %q: %v", c.SourceICC, err)
			}
			if got := image.NegotiateAcceptWithICC(c.Accept, fallback, sourceICC, !c.StripICC); got != want {
				t.Fatalf("NegotiateAcceptWithICC(%q, %s, %s) = %s, want %s", c.Accept, c.Fallback, c.SourceICC, got, want)
			}
			// Plain negotiation stays the source of truth when no ICC fallback applies.
			if sourceICC == image.SourceICCNone && !c.StripICC {
				if got := image.NegotiateAccept(c.Accept, fallback); got != want {
					t.Fatalf("NegotiateAccept(%q, %s) = %s, want %s", c.Accept, c.Fallback, got, want)
				}
				if got := image.FormatAuto.Resolve(c.Accept, fallback); got != want {
					t.Fatalf("FormatAuto.Resolve(%q, %s) = %s, want %s", c.Accept, c.Fallback, got, want)
				}
			}
		})
	}
}
