//go:build !vips || !cgo

package image

import (
	"errors"
)

// vipsBuildError is returned when the libvips driver is requested from a build that did not
// compile it in. Selecting it must fail loudly at boot instead of falling back to the pure driver.
const vipsBuildError = "image: IMAGE_DRIVER=vips requires the vips build tag with cgo; " +
	"rebuild with `CGO_ENABLED=1 go build -tags vips` (or unset IMAGE_DRIVER to use the pure driver)"

// NewVipsDriver reports that this binary was built without the vips build tag.
func NewVipsDriver() (Driver, error) {
	return nil, errors.New(vipsBuildError)
}
