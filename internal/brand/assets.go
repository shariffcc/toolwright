package brand

import (
	"fmt"
	"image"
	"os"
	"path/filepath"
)

// Asset is one generated file.
type Asset struct {
	Name string
	Data []byte
}

// Assets generates every brand file (see `make brand`).
func Assets() ([]Asset, error) {
	// Icons use a 21-unit grid: one unit is one pixel at 21px, so a 32px
	// favicon draws the window at 1x and a 48px one at 2x, always sharp.
	// The window doesn't fit in 16px, so that size gets the bare TW mark.
	logo, icon, tiny := LogoScene(), IconScene(21), MarkScene(16)
	assets := []Asset{
		{"logo.svg", SVG(logo, SVGAuto, false)},
		{"logo-dark.svg", SVG(logo, SVGDark, false)},
		{"logo-light.svg", SVG(logo, SVGLight, false)},
		{"icon.svg", SVG(icon, SVGAuto, false)},
		{"banner.txt", []byte(Banner(BannerOptions{Unicode: true, Subtitle: Tagline}))},
	}

	// Favicons are transparent; touch/app icons get the dark background
	// because iOS and Android show transparency as black or white.
	pngs := []struct {
		name   string
		scene  Scene
		w, h   int
		opaque bool
	}{
		{"favicon-32.png", icon, 32, 32, false},
		{"apple-touch-icon.png", icon, 180, 180, true},
		{"icon-512.png", icon, 512, 512, true},
		{"social-preview.png", SocialScene(), 1280, 640, true},
	}
	for _, p := range pngs {
		data, err := PNG(Raster(p.scene, Dark, p.w, p.h, p.opaque))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.name, err)
		}
		assets = append(assets, Asset{p.name, data})
	}

	var sizes []*image.NRGBA
	for _, px := range []int{16, 32, 48} {
		scene := icon
		if px < 21 {
			scene = tiny
		}
		sizes = append(sizes, Raster(scene, Dark, px, px, false))
	}
	ico, err := ICO(sizes)
	if err != nil {
		return nil, err
	}
	return append(assets, Asset{"favicon.ico", ico}), nil
}

// WriteAssets writes all assets into dir.
func WriteAssets(dir string) error {
	assets, err := Assets()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	for _, a := range assets {
		if err := os.WriteFile(filepath.Join(dir, a.Name), a.Data, 0o644); err != nil { //nolint:gosec // public assets
			return err
		}
	}
	return nil
}
