package image

import "testing"

func TestDecodeHintSkipsFitResize(t *testing.T) {
	t.Parallel()

	resize, _, err := ParseTransform("w=400&h=400&fit=resize")
	if err != nil {
		t.Fatal(err)
	}
	if w, h, ok := resize.decodeHint(); ok {
		t.Fatalf("fit=resize must decode at full resolution, got hint %dx%d", w, h)
	}

	cover, _, err := ParseTransform("w=400&h=400&fit=cover")
	if err != nil {
		t.Fatal(err)
	}
	if w, h, ok := cover.decodeHint(); !ok || w != 400 || h != 400 {
		t.Fatalf("fit=cover hint = %dx%d ok=%v, want 400x400 true", w, h, ok)
	}
}
