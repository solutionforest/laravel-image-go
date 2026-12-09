//go:build !vips || !cgo

package image_test

import (
	"strings"
	"testing"

	image "github.com/solutionforest/laravel-image-go"
)

// TestNewVipsDriverRequiresBuildTag verifies that requesting the libvips driver from a build that
// did not compile it in fails loudly instead of silently using the pure driver.
func TestNewVipsDriverRequiresBuildTag(t *testing.T) {
	driver, err := image.NewVipsDriver()
	if err == nil || driver != nil {
		t.Fatalf("NewVipsDriver = (%v, %v), want a build-tag error", driver, err)
	}
	if !strings.Contains(err.Error(), "vips") || !strings.Contains(err.Error(), "tags vips") {
		t.Fatalf("error %q should mention rebuilding with -tags vips", err)
	}
}
