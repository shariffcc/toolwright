package brand

// wordH is the height of the big wordmark font: a 7-pixel cap height
// (wordCap) plus two descender rows for the 'g'.
const (
	wordCap = 7
	wordH   = 9
)

// wordFont is a chunky, proportional pixel font with strokes two pixels wide.
// It only has the letters of the wordmark; glyphs may differ in width.
var wordFont = map[rune][wordH]string{
	'T': {"######", "######", "..##..", "..##..", "..##..", "..##..", "..##..", "......", "......"},
	'o': {".....", ".....", ".###.", "##.##", "##.##", "##.##", ".###.", ".....", "....."},
	'l': {"##.", "##.", "##.", "##.", "##.", "##.", ".##", "...", "..."},
	'W': {"##...##", "##...##", "##...##", "##.#.##", "##.#.##", "#######", ".##.##.", ".......", "......."},
	'r': {".....", ".....", "##.##", "####.", "##...", "##...", "##...", ".....", "....."},
	'i': {"##", "..", "##", "##", "##", "##", "##", "..", ".."},
	'g': {".....", ".....", ".####", "##.##", "##.##", ".####", "...##", "...##", "####."},
	'h': {"##...", "##...", "####.", "##.##", "##.##", "##.##", "##.##", ".....", "....."},
	't': {".##.", ".##.", "####", ".##.", ".##.", ".##.", "..##", "....", "...."},
}

// WordGrid renders s in the wordmark font with a one-pixel gap between
// letters. It panics on a letter the font lacks: the wordmark is a constant,
// and TestWordFont checks it.
func WordGrid(s string) []string {
	out := make([]string, wordH)
	for i, ch := range s {
		g, ok := wordFont[ch]
		if !ok {
			panic("brand: no wordmark glyph for " + string(ch))
		}
		for r := range wordH {
			if i > 0 {
				out[r] += "."
			}
			out[r] += g[r]
		}
	}
	return out
}
