package brand

// Small pixel icons for the social preview footer, 14×14. They were traced
// from the real icons and cleaned up by hand so they stay crisp at 2×.

// githubIcon is the GitHub mark: '#' is drawn in the theme's text color.
var githubIcon = []string{
	"....######....",
	"..##########..",
	".############.",
	".##..####..##.",
	"###........###",
	"###........###",
	"###........###",
	"###........###",
	"###........###",
	"####......####",
	".#####..#####.",
	".##.##..#####.",
	"..###....###..",
	"....#....#....",
}

// siteIcon is the shariff.cc mark: an "S" path with three nodes on a cyan
// tile. 'o' is the tile, '#' the path and 'w' the nodes (see iconPalette).
var siteIcon = []string{
	"..oooooooooo..",
	".oooooooooooo.",
	"ooooo#####wwoo",
	"oooo######wwoo",
	"ooo##ooooooooo",
	"ooo##ooooooooo",
	"oooo###ww#oooo",
	"ooooo##ww##ooo",
	"ooooooooo##ooo",
	"ooooooooo##ooo",
	"ooww######oooo",
	"ooww#####ooooo",
	".oooooooooooo.",
	"..oooooooooo..",
}

// iconPalette holds the site icon's own colors, picked by Paint.Row.
var iconPalette = []Color{RGBHex("#5CC8D9"), RGBHex("#1D1B18"), RGBHex("#F0FAFC")}

var siteIconPaints = map[rune]Paint{
	'o': {Role: RoleIcon, Row: 0},
	'#': {Role: RoleIcon, Row: 1},
	'w': {Role: RoleIcon, Row: 2},
}

var githubIconPaints = map[rune]Paint{'#': {Role: RoleText}}
