// Package image provides dynamic image manipulation for Laravel Go applications.
//
// It offers two composable layers:
//  1. A fluent Laravel PHP 13-parity manipulation API ([Image]) supporting cropping,
//     resizing, smart cover/contain (including dominant-color fill), EXIF auto-orientation,
//     rotation, flipping, sharpening, contrast, brightness, gamma, saturation, blur,
//     pixelation, colorize, named presets, watermarking, remote sources ([FromURL]) with SSRF
//     protection, pluggable drivers ([Driver]), and custom transformations ([Transformation]).
//  2. A signed on-the-fly dynamic HTTP image route ([New] / [Manager.Show] at GET /img/{path...})
//     with canonical HMAC-SHA256 URL signing byte-for-byte compatible with
//     solutionforest/laravel-image-rust, disk derivative caching, weak ETag / 304 support,
//     Accept header AVIF/WebP negotiation (fm=auto), singleflight deduplication, concurrency
//     limiting, decompression-bomb protection, and the image:clear CLI command.
package image
