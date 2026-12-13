package brand

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/shariffcc/toolwright/internal/testutil"
)

func TestMarkIsRectangular(t *testing.T) {
	for i, row := range Mark {
		assert.Len(t, row, len(Mark[0]), "row %d", i)
	}
	assert.Len(t, markRows, len(Mark), "one gradient color per row")
}

func TestPictureLayout(t *testing.T) {
	p := LogoPicture()
	assert.Equal(t, 13, p.H)
	assert.Equal(t, wordX+len(WordGrid(Wordmark)[0]), p.W)
	assert.Equal(t, RoleNone, p.Px[0][0].Role, "rounded corner")
	assert.Equal(t, RoleFrame, p.Px[0][1].Role)
	assert.Equal(t, RoleDot, p.Px[1][winW-3].Role, "buttons on the right of the title bar")
	assert.Equal(t, RoleScreen, p.Px[3][1].Role)
	assert.Equal(t, Paint{Role: RoleMark, Row: 0}, p.Px[markY][markX])
	assert.Equal(t, RoleShadow, p.Px[markY+len(Mark)][markX+3].Role, "shadow under the T stem")
	assert.Equal(t, len(Mark[0]), 14, "update markX")
	assert.Equal(t, len(Mark), 6, "update markY")

	// The mark plus its shadow has the same margin on every side of the screen.
	left, top := markX-screenX, markY-screenY
	right := screenX + screenW - (markX + len(Mark[0]) + 1)
	bottom := screenY + screenH - (markY + len(Mark) + 1)
	assert.Equal(t, [2]int{left, top}, [2]int{right, bottom}, "TW centered on the screen")

	// "Tool" is theme text, "Wright" the orange gradient.
	capTop := (winH - wordCap) / 2
	assert.Equal(t, RoleText, p.Px[capTop][wordX].Role)
	assert.Equal(t, RoleAccent, p.Px[capTop][p.W-2].Role)
	assert.Equal(t, winH-1-(capTop+wordCap-1), capTop, "capitals centered on the window")
}

func TestColors(t *testing.T) {
	orange := RGBHex("#E95420")
	assert.Equal(t, "#e95420", orange.Hex())
	assert.Equal(t, uint8(166), orange.Xterm256(), "nearest 256-color fallback")
	assert.Equal(t, uint8(196), RGBHex("#FF0000").Xterm256())
	assert.Equal(t, uint8(231), RGBHex("#FFFFFF").Xterm256())
	assert.Equal(t, "\x1b[38;2;233;84;32m", orange.ANSI(true))
	assert.Equal(t, "\x1b[38;5;166m", orange.ANSI(false))
	assert.Equal(t, "\x1b[48;2;233;84;32m", orange.ANSIBg(true))
	assert.Equal(t, "\x1b[48;5;166m", orange.ANSIBg(false))
	assert.Panics(t, func() { RGBHex("orange") })

	r := ramp(gradient, wordCap)
	assert.Len(t, r, wordCap)
	assert.Equal(t, gradient[0], r[0], "ramp keeps the first stop")
	assert.Equal(t, gradient[len(gradient)-1], r[len(r)-1], "and the last")
}

func TestBannerGolden(t *testing.T) {
	testutil.Golden(t, "banner_unicode", []byte(Banner(BannerOptions{Unicode: true, Subtitle: Tagline})))
	testutil.Golden(t, "banner_ascii", []byte(Banner(BannerOptions{Unicode: false, Subtitle: Tagline})))
}

func TestBannerFitsTerminal(t *testing.T) {
	out := Banner(BannerOptions{Unicode: true, Subtitle: Tagline})
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	assert.LessOrEqual(t, len(lines), 8)
	for _, l := range lines {
		assert.LessOrEqual(t, utf8.RuneCountInString(l), 80, l)
	}
}

func TestBannerColor(t *testing.T) {
	plain := Banner(BannerOptions{Unicode: true, Subtitle: "v1"})
	assert.NotContains(t, plain, "\x1b[", "no escapes when color is off")

	tc := Banner(BannerOptions{Unicode: true, Color: true, TrueColor: true, Subtitle: "v1"})
	assert.Contains(t, tc, frameColor.ANSI(true)+"▄███", "frame top edge in orange")
	assert.Contains(t, tc, frameColor.ANSI(true)+dotColor.ANSIBg(true)+"▀", "buttons below the frame edge")
	assert.Contains(t, tc, Terminal.Muted.ANSI(true)+"v1"+reset, "muted subtitle")
	assert.NotContains(t, tc, Terminal.Text.ANSI(true), `"Tool" uses the terminal's default color`)
	for _, l := range strings.Split(tc, "\n") {
		assert.False(t, strings.Contains(l, "\x1b[") && !strings.HasSuffix(l, reset), "line leaks color: %q", l)
	}

	fallback := Banner(BannerOptions{Unicode: true, Color: true})
	assert.Contains(t, fallback, "\x1b[38;5;")
	assert.NotContains(t, fallback, "\x1b[38;2;", "256-color terminals get no 24-bit codes")
	assert.NotContains(t, fallback, "\x1b[48;2;")
}

func TestTrueColorTerm(t *testing.T) {
	env := func(v string) func(string) string { return func(string) string { return v } }
	assert.True(t, TrueColorTerm(env("truecolor")))
	assert.True(t, TrueColorTerm(env("24bit")))
	assert.False(t, TrueColorTerm(env("")))
}

func TestUTF8Locale(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	assert.True(t, UTF8Locale(env(map[string]string{"LANG": "en_US.UTF-8"})))
	assert.True(t, UTF8Locale(env(map[string]string{"LC_ALL": "C.utf8", "LANG": "C"})))
	assert.False(t, UTF8Locale(env(map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"})), "LC_ALL wins")
	assert.False(t, UTF8Locale(env(nil)), "unset = POSIX locale")
}

func TestFontCoversBrandText(t *testing.T) {
	for _, ch := range Tagline + RepoURL + Website {
		_, ok := font[ch]
		assert.True(t, ok, "missing glyph %q", ch)
	}
	for _, ch := range Wordmark {
		_, ok := wordFont[ch]
		assert.True(t, ok, "missing wordmark glyph %q", ch)
	}
	for ch, g := range wordFont {
		for r, row := range g {
			assert.Len(t, row, len(g[0]), "wordmark glyph %q row %d", ch, r)
		}
	}
	assert.Panics(t, func() { WordGrid("?") })
	for ch, g := range font {
		for r, row := range g {
			assert.Len(t, row, glyphW, "glyph %q row %d", ch, r)
		}
	}
	grid := TextGrid("ab")
	assert.Len(t, grid, glyphH)
	assert.Len(t, grid[0], 2*glyphW+1)
}

func TestSVGGoldenAndWellFormed(t *testing.T) {
	for name, svg := range map[string][]byte{
		"logo_auto.svg": SVG(LogoScene(), SVGAuto, false),
		"logo_dark.svg": SVG(LogoScene(), SVGDark, true),
		"icon.svg":      SVG(IconScene(21), SVGAuto, false),
	} {
		t.Run(name, func(t *testing.T) {
			dec := xml.NewDecoder(bytes.NewReader(svg))
			for {
				_, err := dec.Token()
				if errors.Is(err, io.EOF) {
					break
				}
				require.NoError(t, err, "SVG must be valid XML")
			}
			testutil.Golden(t, name, svg)
		})
	}
}

func TestRasterUsesSameColors(t *testing.T) {
	s := SocialScene()
	img := Raster(s, Dark, 1280, 640, true)
	require.Equal(t, 1280, img.Bounds().Dx())

	// Every role lands in the image with the color the SVG uses for it.
	seen := map[Role]bool{}
	for _, rect := range s.Rects {
		if seen[rect.Role] {
			continue
		}
		seen[rect.Role] = true
		r, g, b := rect.Color(Dark).RGB()
		px := img.NRGBAAt(rect.X, rect.Y)
		assert.Equal(t, [3]uint8{r, g, b}, [3]uint8{px.R, px.G, px.B}, "role %d", rect.Role)
	}
	assert.Len(t, seen, int(roleCount)-1, "every role except RoleNone is drawn")

	// Background corner.
	br, bg, bb := Dark.Background.RGB()
	c := img.NRGBAAt(0, 0)
	assert.Equal(t, [3]uint8{br, bg, bb}, [3]uint8{c.R, c.G, c.B})
}

func TestICOStructure(t *testing.T) {
	ico, err := ICO(nil)
	require.NoError(t, err)
	assert.Len(t, ico, 6)

	assets, err := Assets()
	require.NoError(t, err)
	var data []byte
	for _, a := range assets {
		if a.Name == "favicon.ico" {
			data = a.Data
		}
	}
	require.NotEmpty(t, data)
	assert.Equal(t, uint16(1), binary.LittleEndian.Uint16(data[2:4]), "type 1 = icon")
	assert.Equal(t, uint16(3), binary.LittleEndian.Uint16(data[4:6]), "16, 32 and 48 px")

	// The first entry's PNG must decode to 16×16.
	size := binary.LittleEndian.Uint32(data[6+8 : 6+12])
	off := binary.LittleEndian.Uint32(data[6+12 : 6+16])
	img, err := png.Decode(bytes.NewReader(data[off : off+size]))
	require.NoError(t, err)
	assert.Equal(t, 16, img.Bounds().Dx())
}

// TestCommittedAssetsAreUpToDate fails when the grid or palette changed but
// `make brand` was not run, so web assets can never drift from the source.
func TestCommittedAssetsAreUpToDate(t *testing.T) {
	assets, err := Assets()
	require.NoError(t, err)
	dir := filepath.Join("..", "..", "assets", "brand")
	for _, a := range assets {
		got, err := os.ReadFile(filepath.Join(dir, a.Name))
		require.NoError(t, err, "missing %s: run make brand", a.Name)
		assert.True(t, bytes.Equal(a.Data, got), "%s is stale: run make brand", a.Name)
	}
}
