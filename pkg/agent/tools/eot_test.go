package tools

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Control-token material is built from the split-part helpers above (chatMLToken,
// bracketNotation, angleOpen/angleClose) so no raw control-token bigram ever
// appears in this file's source bytes, per the rule at the top of
// token_defang.go.

// TestStripTrailingEOTMarkers is table-driven over the trailing end-of-turn
// marker forms an inference engine can leak into an otherwise complete
// response: the raw angle-pipe form, the square-bracket notation the defanger
// produces, and Gemma's bare angle-bracket form. It also pins that only the
// trailing end is touched — the same marker mid-prose or inside a closed code
// fence is legitimate text and must survive byte-for-byte.
func TestStripTrailingEOTMarkers(t *testing.T) {
	t.Parallel()

	bracketEnd := bracketNotation("im_end")
	rawEnd := chatMLToken("im_end")
	gemmaEnd := angleOpen() + "end_of_turn" + angleClose()
	llamaEnd := bracketNotation("eot_id")
	eotTextEnd := chatMLToken("endoftext")
	imStartEnd := bracketNotation("im_start")

	cases := []struct {
		name        string
		in          string
		want        string
		wantChanged bool
	}{
		{
			name:        "clean text untouched",
			in:          "The answer is 42.",
			want:        "The answer is 42.",
			wantChanged: false,
		},
		{
			name:        "single bracket marker stripped",
			in:          "The answer is 42." + bracketEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "single raw marker stripped",
			in:          "The answer is 42." + rawEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "repeated bracket markers stripped",
			in:          "The answer is 42." + bracketEnd + bracketEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "mixed raw and bracket markers stripped",
			in:          "The answer is 42." + bracketEnd + rawEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "markers separated by whitespace stripped",
			in:          "The answer is 42." + bracketEnd + "  \n\t" + bracketEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "trailing whitespace after marker tolerated",
			in:          "The answer is 42." + bracketEnd + "\n\n",
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "gemma angle form stripped",
			in:          "The answer is 42." + gemmaEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "llama eot_id stripped",
			in:          "The answer is 42." + llamaEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "endoftext stripped",
			in:          "The answer is 42." + eotTextEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "im_start stripped",
			in:          "The answer is 42." + imStartEnd,
			want:        "The answer is 42.",
			wantChanged: true,
		},
		{
			name:        "marker only stripped to empty",
			in:          bracketEnd,
			want:        "",
			wantChanged: true,
		},
		{
			name:        "mid-prose bracket text untouched",
			in:          "The config value " + bracketEnd + " is set in the file.",
			want:        "The config value " + bracketEnd + " is set in the file.",
			wantChanged: false,
		},
		{
			name:        "marker inside closed code fence untouched",
			in:          "Use this marker:\n```\n" + bracketEnd + "\n```",
			want:        "Use this marker:\n```\n" + bracketEnd + "\n```",
			wantChanged: false,
		},
		{
			name:        "similar bracket text untouched",
			in:          "See [TODO] for details.",
			want:        "See [TODO] for details.",
			wantChanged: false,
		},
		{
			name:        "empty string untouched",
			in:          "",
			want:        "",
			wantChanged: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, changed := StripTrailingEOTMarkers(tc.in)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.wantChanged, changed)
		})
	}
}

// TestStripTrailingEOTMarkers_Idempotent guards that running the strip twice
// is a no-op relative to once, so a value can never be re-mutated downstream.
func TestStripTrailingEOTMarkers_Idempotent(t *testing.T) {
	t.Parallel()

	in := "answer" + chatMLToken("im_end") + bracketNotation("im_end")
	once, changed := StripTrailingEOTMarkers(in)
	require.True(t, changed)
	require.Equal(t, "answer", once)

	twice, changedAgain := StripTrailingEOTMarkers(once)
	require.Equal(t, once, twice)
	require.False(t, changedAgain)
}

// TestStripTrailingEOTMarkers_DefangedOutputStrips pins the integration with
// the defanger: a raw marker that DefangSpecialTokens rewrites into bracket
// notation is still stripped from the trailing end. This is the exact shape a
// local engine that fails to consume its own end-of-turn boundary produces.
func TestStripTrailingEOTMarkers_DefangedOutputStrips(t *testing.T) {
	t.Parallel()

	defanged := DefangSpecialTokens("The answer is 42." + chatMLToken("im_end"))
	require.NotContains(t, defanged, chatMLToken("im_end"))

	got, changed := StripTrailingEOTMarkers(defanged)
	require.True(t, changed)
	require.Equal(t, "The answer is 42.", got)
}
