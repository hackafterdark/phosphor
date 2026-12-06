package tools

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The raw control-token bigram must never appear as source text: this file is
// itself written through a tool-call pipeline whose sanitizers rewrite that
// bigram, which once silently turned every key below into an inert
// bracket-form no-op. Build all token keys from numeric runes instead, and
// keep the behaviour pinned by TestDefangSpecialTokens_KnownTokensBecomeBracketNotation.

// tokenOpen returns the two-byte introducer every ChatML-family control token
// starts with.
func tokenOpen() string { return string([]rune{0x3c, 0x7c}) }

// tokenClose returns the two-byte terminator of a ChatML-family control token.
func tokenClose() string { return string([]rune{0x7c, 0x3e}) }

// chatMLToken assembles the raw form of the named ChatML-family control token.
func chatMLToken(name string) string { return tokenOpen() + name + tokenClose() }

// zeroWidthSpace is the parser-inert separator inserted after an introducer
// that the explicit replacements did not cover.
func zeroWidthSpace() string { return string([]rune{0x200b}) }

// defanger is built once at init time. strings.NewReplacer matches the
// longest pattern at each position, so the five-byte explicit tokens win over
// the two-byte introducer fallback regardless of argument order.
var defanger = strings.NewReplacer(
	// Hard-replace the most dangerous ChatML / tool-call tokens with bracket
	// notation. Square brackets break the tokenizer's association with the
	// special token IDs (e.g. 151645 for [im_end] in Qwen3) so the model
	// reads bracket text rather than the control token, and its probability
	// mass never shifts toward emitting the fatal token when producing its
	// reply.
	chatMLToken("im_start"), "[im_start]",
	chatMLToken("im_end"), "[im_end]",
	chatMLToken("call"), "[call]",
	chatMLToken("call_end"), "[call_end]",
	chatMLToken("endoftext"), "[endoftext]",
	// Fallback: insert a zero-width space after any unrecognised introducer
	// so the sequence stays visually readable but parser-inert.
	tokenOpen(), tokenOpen()+zeroWidthSpace(),
)

// DefangSpecialTokens neutralizes inference-engine control tokens in s so they
// cannot poison the LLM context window or trigger vLLM stop sequences.
//
// Known high-risk tokens are replaced with square-bracket notation. Unknown
// introducer sequences get a zero-width space as a fallback. Call this on
// every string that enters the message history from outside the agent: file
// reads, bash output, grep results, MCP results, and user prompts.
//
// A pre-pass strips U+200B zero-width spaces a previous pass inserted, so a
// token that was only made parser-inert by the fallback can match an explicit
// replacement on a later pass. Text with no zero-width space is never
// otherwise modified, so previously defanged output round-trips unchanged.
func DefangSpecialTokens(s string) string {
	// Fast path: nothing to do.
	if !strings.Contains(s, tokenOpen()) {
		return s
	}
	// Strip previously-inserted zero-width spaces so a fallback-defanged
	// token collapses back to its raw form and can match the explicit
	// replacements below.
	s = strings.ReplaceAll(s, zeroWidthSpace(), "")
	if !strings.Contains(s, tokenOpen()) {
		return s
	}
	return defanger.Replace(s)
}

// escapeByte is the VT100 ESC introducer; bell and delete are the auxiliary
// control bytes that terminate or appear inside device-control sequences.
const (
	escapeByte = 0x1b // ESC
	bellByte   = 0x07 // BEL, an alternative terminator for OSC/DCS/SOS/PM
	deleteByte = 0x7f // DEL
)

// StripDeviceControls removes VT100 device-control sequences that a tool's
// output could use to actuate the terminal itself rather than merely colour its
// text: OSC (notably OSC-52 clipboard writes and OSC-0/2 title sets), DCS/SOS/PM
// (the Sixel/image-injection family), the 8-bit C1 controls, and DEL. Colour and
// cursor CSI sequences are deliberately preserved so the rendered transcript is
// byte-for-byte unchanged for ordinary ANSI output; only the bytes that can move
// the terminal's own state or the user's clipboard are dropped. Run it on any
// untrusted string before it is stored or echoed. Idempotent.
func StripDeviceControls(s string) string {
	// Fast path: the overwhelming majority of tool output carries no escape
	// introducer, no DEL, no 8-bit C1 control, and no stray C0 control, so return
	// it untouched. The predicate is kept in step with the switch below so the
	// fast path and the scanner can never disagree about what counts as control.
	// A raw (non-UTF-8-encoded) C1 byte such as 0x9D is not visible to the
	// rune-based predicate, which only ever sees U+FFFD for it, so invalid UTF-8
	// must also take the scanner path; there the byte becomes an inert U+FFFD
	// instead of reaching the terminal as a live 8-bit control introducer.
	if utf8.ValidString(s) && !strings.ContainsFunc(s, isTerminalControl) {
		return s
	}

	var b strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); {
		r := rs[i]
		i++
		switch {
		case r == escapeByte:
			// ESC followed by an OSC/DCS/SOS/PM introducer opens a sequence that
			// runs to a BEL or an ST (ESC \). Consume and drop the whole thing.
			if i < len(rs) {
				r2 := rs[i]
				switch r2 {
				case ']', 'P', 'X', '^':
					i++
					for i < len(rs) {
						r3 := rs[i]
						i++
						if r3 == bellByte {
							break
						}
						if r3 == escapeByte && i < len(rs) && rs[i] == '\\' {
							i++
							break
						}
					}
					continue
				case '[':
					// CSI: keep the introducer so colour/cursor styling survives;
					// its parameter runes are printable and pass through below.
					b.WriteRune(escapeByte)
					b.WriteRune(r2)
					i++
					continue
				}
			}
			// A lone trailing ESC, or ESC before an unrecognised introducer, is
			// itself device control: drop it.
		case r == deleteByte || isC1Control(r):
			// dropped below
		case r < 0x20 && r != '\t' && r != '\n' && r != '\r':
			// Remaining C0 controls (NUL..US minus the three whitespace ones) are
			// stripped; they carry no printable meaning in a transcript.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isC1Control reports whether r is an 8-bit C1 control (U+0080..U+009F), the
// range that includes the 8-bit OSC/CSI introducers used to smuggle terminal
// commands without a printable ESC byte.
func isC1Control(r rune) bool { return r >= 0x80 && r <= 0x9f }

// isTerminalControl is the fast-path predicate: it reports whether r is any
// byte the scanner below would remove or act upon, so the fast path returns a
// string untouched only when the scanner would leave every byte as-is. It must
// stay in step with the switch cases in [StripDeviceControls].
func isTerminalControl(r rune) bool {
	switch {
	case r == escapeByte, r == deleteByte:
		return true
	case isC1Control(r):
		return true
	case r < 0x20 && r != '\t' && r != '\n' && r != '\r':
		return true
	}
	return false
}

// angleOpen returns the single-byte angle-bracket introducer, used by model
// families whose control tokens carry no pipe introducer (Gemma's
// end-of-turn marker among them).
func angleOpen() string { return string([]rune{0x3c}) }

// angleClose returns the single-byte angle-bracket terminator.
func angleClose() string { return string([]rune{0x3e}) }

// bracketNotation wraps a control-token name in the square-bracket notation
// [DefangSpecialTokens] rewrites known tokens into.
func bracketNotation(name string) string { return "[" + name + "]" }

// eotMarkerNames are the end-of-turn marker names shared across the major
// open-weights model families: ChatML/Qwen (im_end, im_start), Llama 3
// (eot_id), Gemma (end_of_turn), and the GPT-family sequence terminator
// (endoftext).
var eotMarkerNames = []string{"im_end", "im_start", "eot_id", "end_of_turn", "endoftext"}

// eotMarkers is the canonical list of known end-of-turn markers in every
// textual form an inference engine can leak into a response: the raw
// angle-pipe form, the square-bracket notation [DefangSpecialTokens] produces,
// and for Gemma the bare angle-bracket form. Built once at init from split
// parts so no raw delimiter appears as source text (see the note at the top
// of this file).
var eotMarkers = buildEOTMarkers()

func buildEOTMarkers() []string {
	var markers []string
	for _, name := range eotMarkerNames {
		markers = append(markers,
			chatMLToken(name),
			bracketNotation(name),
		)
	}
	// Gemma's end-of-turn marker uses bare angle brackets with no pipe
	// introducer, so it needs its own entry beyond the ChatML-family forms.
	markers = append(markers, angleOpen()+"end_of_turn"+angleClose())
	return markers
}

// StripTrailingEOTMarkers removes known end-of-turn markers from the trailing
// end of s, repeatedly and tolerating whitespace between markers and at the
// very end, and reports whether anything was removed. It is the counterpart
// to [DefangSpecialTokens] for the completion-detection case: an inference
// engine that fails to consume the model's own end-of-turn boundary delivers
// it as content glued to the tail of an otherwise complete response, and
// those trailing markers must not be mistaken for a mid-generation cutoff.
//
// Only the trailing end is touched: the same marker appearing mid-prose or
// inside a code block is legitimate text and is preserved byte-for-byte.
// Idempotent.
func StripTrailingEOTMarkers(s string) (string, bool) {
	changed := false
	for {
		trimmed := strings.TrimRightFunc(s, unicode.IsSpace)
		var match string
		for _, marker := range eotMarkers {
			if strings.HasSuffix(trimmed, marker) {
				match = marker
				break
			}
		}
		if match == "" {
			return s, changed
		}
		s = trimmed[:len(trimmed)-len(match)]
		changed = true
	}
}
