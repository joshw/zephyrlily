package ui

import (
	"image/color"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The styles %style edits are package globals: every test here puts them back.
func resetStylesAfter(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { handleStyleCommand([]string{"all", "default"}) })
}

func style(args string) []string { return handleStyleCommand(strings.Fields(args)) }

func TestParseColor(t *testing.T) {
	tests := []struct {
		tok       string
		want      color.Color
		unset, ok bool
	}{
		{"none", nil, true, true},
		{" NONE ", nil, true, true},
		{"#ff8000", lipgloss.Color("#ff8000"), false, true},
		{"0", lipgloss.Color("0"), false, true},
		{"255", lipgloss.Color("255"), false, true},
		{"256", nil, false, false},
		{"-1", nil, false, false},
		{"red", lipgloss.Color("1"), false, true},
		{"Bright_Red", nil, false, false},
		{"BrightRed", lipgloss.Color("9"), false, true},
		{"grey", lipgloss.Color("8"), false, true},
		{"chartreuse", nil, false, false},
	}
	for _, tt := range tests {
		c, unset, ok := parseColor(tt.tok)
		assert.Equal(t, tt.ok, ok, "%q ok", tt.tok)
		assert.Equal(t, tt.unset, unset, "%q unset", tt.tok)
		assert.Equal(t, tt.want, c, "%q color", tt.tok)
	}
}

func TestCanonicalToken(t *testing.T) {
	for tok, want := range map[string]string{
		"RED":     "red",
		"1":       "red",
		"9":       "brightred",
		"grey":    "gray",
		"8":       "gray",
		"#FF8000": "#ff8000",
		"196":     "196",
		" None ":  "none",
	} {
		assert.Equal(t, want, canonicalToken(tok), tok)
	}
}

func TestTokenFromColor(t *testing.T) {
	assert.Equal(t, "red", tokenFromColor(ansi.BasicColor(1)))
	assert.Equal(t, "brightwhite", tokenFromColor(ansi.BasicColor(15)))
	assert.Equal(t, "196", tokenFromColor(ansi.IndexedColor(196)))
	assert.Equal(t, "#ff8000", tokenFromColor(color.RGBA{R: 0xff, G: 0x80, B: 0, A: 0xff}))
	assert.Equal(t, "none", tokenFromColor(nil))
	assert.Equal(t, "none", tokenFromColor(lipgloss.NoColor{}))
}

// row returns the %style table row for name, with its swatch's escapes removed.
func row(t *testing.T, name string) []string {
	t.Helper()
	out := style(name)
	require.Len(t, out, 2, "%%style %s", name)
	return strings.Fields(ansi.Strip(out[1]))
}

func TestStyleTable(t *testing.T) {
	resetStylesAfter(t)

	out := style("")
	assert.Equal(t, out, style("list"))
	assert.Equal(t, out, style("LIST"))
	require.Len(t, out, 1+len(styleList)+2)
	assert.Equal(t, []string{"NAME", "FG", "BG", "BOLD", "UNDR", "DEFAULT?", "SAMPLE"}, strings.Fields(out[0]))
	for i, d := range styleList {
		f := strings.Fields(ansi.Strip(out[1+i]))
		assert.Equal(t, d.name, f[0])
		assert.Equal(t, "yes", f[5], "%s starts at its default", d.name)
		assert.Equal(t, "sample", f[6])
	}
	assert.Equal(t, "", out[len(out)-2])
	assert.Contains(t, out[len(out)-1], "%help style")
}

func TestStyleCommand(t *testing.T) {
	resetStylesAfter(t)

	t.Run("fg", func(t *testing.T) {
		assert.Equal(t, []string{"public-body fg set to red."}, style("public-body fg RED"))
		assert.Equal(t, ansi.BasicColor(1), publicBodyStyle.GetForeground())
		f := row(t, "public-body")
		assert.Equal(t, "red", f[1])
		assert.Equal(t, "no", f[5], "a changed style is not the default")

		assert.Equal(t, []string{"public-body fg set to #102030."}, style("public-body fg #102030"))
		assert.Equal(t, "#102030", tokenFromColor(publicBodyStyle.GetForeground()))
	})

	t.Run("bg reaches every aliased style", func(t *testing.T) {
		assert.Equal(t, []string{"public-header bg set to 196."}, style("public-header bg 196"))
		assert.Equal(t, ansi.IndexedColor(196), publicHeaderStyle.GetBackground())
		assert.Equal(t, ansi.IndexedColor(196), publicTimestampStyle.GetBackground())
		assert.Equal(t, "196", row(t, "public-header")[2])
	})

	t.Run("none unsets a color", func(t *testing.T) {
		style("error bg red")
		assert.Equal(t, []string{"error bg set to none."}, style("error bg none"))
		assert.Equal(t, lipgloss.NoColor{}, errorStyle.GetBackground())
		assert.Equal(t, "none", row(t, "error")[2])
		style("error fg none")
		assert.Equal(t, lipgloss.NoColor{}, errorStyle.GetForeground())
	})

	t.Run("an invalid color changes nothing", func(t *testing.T) {
		before := errorStyle.GetForeground()
		out := style("error fg chartreuse")
		assert.Equal(t, "Invalid color: chartreuse", out[0])
		assert.Equal(t, before, errorStyle.GetForeground())
		assert.Equal(t, "Invalid color: 300", style("error bg 300")[0])
	})

	t.Run("bold and underline", func(t *testing.T) {
		assert.Equal(t, []string{"prompt bold on."}, style("prompt bold on"))
		assert.True(t, promptStyle.GetBold())
		assert.Equal(t, "on", row(t, "prompt")[3])
		assert.Equal(t, []string{"prompt bold off."}, style("prompt bold off"))
		assert.False(t, promptStyle.GetBold())

		assert.Equal(t, []string{"prompt underline on."}, style("prompt underline on"))
		assert.True(t, promptStyle.GetUnderline())
		assert.Equal(t, "on", row(t, "prompt")[4])
		assert.Equal(t, []string{"Usage: %style prompt underline on|off"}, style("prompt underline maybe"))
	})

	t.Run("style names ignore case and echo the canonical name", func(t *testing.T) {
		assert.Equal(t, []string{"status-bar fg set to cyan."}, style("STATUS-Bar fg cyan"))
	})

	t.Run("a style with only bold changed is not the default", func(t *testing.T) {
		d := styleByName["link-preview"]
		style("link-preview bold " + onOff(!d.defBold))
		assert.Equal(t, "no", row(t, "link-preview")[5])
		style("link-preview bold " + onOff(d.defBold))
		assert.Equal(t, "yes", row(t, "link-preview")[5])
	})

	t.Run("a style with only underline changed is not the default", func(t *testing.T) {
		d := styleByName["link-preview"]
		style("link-preview underline " + onOff(!d.defUnderline))
		assert.Equal(t, "no", row(t, "link-preview")[5])
	})

	t.Run("none clears the whole style", func(t *testing.T) {
		style("command bold on")
		assert.Equal(t, []string{"command cleared (unstyled)."}, style("command none"))
		assert.Equal(t, lipgloss.NewStyle().String(), commandResultStyle.String())
		f := row(t, "command")
		assert.Equal(t, []string{"none", "none", "off", "off"}, f[1:5])
	})

	t.Run("default restores one style", func(t *testing.T) {
		style("emote fg red")
		style("emote bold on")
		assert.Equal(t, []string{"emote reset to default."}, style("emote default"))
		assert.Equal(t, "yes", row(t, "emote")[5])
		assert.Equal(t, styleByName["emote"].def.GetForeground(), emoteBodyStyle.GetForeground())
	})

	t.Run("all default restores every style", func(t *testing.T) {
		style("emote fg red")
		style("prompt bg blue")
		assert.Equal(t, []string{"All styles reset to defaults."}, style("all default"))
		for _, d := range styleList {
			assert.Equal(t, "yes", row(t, d.name)[5], d.name)
		}
	})
}

// fg/bg default restore just that color, whether the default is a color or
// unset.
func TestStyleResetOneColor(t *testing.T) {
	resetStylesAfter(t)

	for _, d := range styleList {
		for _, attr := range []string{"fg", "bg"} {
			defTok := d.defFgTok
			if attr == "bg" {
				defTok = d.defBgTok
			}
			style(d.name + " " + attr + " #123456")
			style(d.name + " bold " + onOff(!d.defBold))
			assert.Equal(t, []string{d.name + " " + attr + " reset to default."},
				style(d.name+" "+attr+" default"))

			f := row(t, d.name)
			col := map[string]int{"fg": 1, "bg": 2}[attr]
			assert.Equal(t, defTok, f[col], "%s %s token", d.name, attr)
			got := d.ptrs[0].GetForeground()
			want := d.def.GetForeground()
			if attr == "bg" {
				got, want = d.ptrs[0].GetBackground(), d.def.GetBackground()
			}
			assert.Equal(t, want, got, "%s %s color", d.name, attr)
			assert.Equal(t, onOff(!d.defBold), f[3], "%s: only the color is reset", d.name)
			style(d.name + " default")
		}
	}
}

func TestStyleCommandUsage(t *testing.T) {
	resetStylesAfter(t)
	usage := style("prompt frobnicate")
	require.NotEmpty(t, usage)
	assert.True(t, strings.HasPrefix(usage[0], "Usage: %style"))

	for _, args := range []string{"all", "all reset", "prompt fg", "prompt bg red blue", "prompt bold", "prompt underline on off"} {
		assert.Equal(t, usage, style(args), "%%style %s", args)
	}
	assert.Equal(t, "yes", row(t, "prompt")[5], "usage errors change nothing")
}
