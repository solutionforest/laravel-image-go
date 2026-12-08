package image_test

import (
	"fmt"

	image "github.com/solutionforest/laravel-image-go"
)

func ExampleNewCanvasWithColor() {
	img := image.NewCanvasWithColor(200, 100, image.RGB(40, 120, 200)).
		CoverAt(80, 80, image.Focal(0.5, 0.3)).
		Sharpen(15).
		Contrast(10).
		Filter(image.FilterWarm).
		ToWebP().
		Quality(82)

	w, h := img.Dimensions()
	fmt.Printf("%dx%d %s\n", w, h, img.MimeType())
	// Output:
	// 80x80 image/webp
}

func ExampleSignedURL() {
	t := image.NewTransform().
		Width(800).
		Height(600).
		Fit(image.FitCover).
		Position(image.Focal(0.5, 0.3)).
		Sharpen(15).
		Filter(image.FilterWarm).
		AutoFormat()

	signed, err := image.SignedURL("/img", "example-key", "photos/hero.jpg", t)
	if err != nil {
		panic(err)
	}
	fmt.Println(signed[:42])
	// Output:
	// /img/photos/hero.jpg?w=800&h=600&fit=cover
}
