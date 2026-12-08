package tools

import (
	"fmt"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// rawGitGhBypass reports whether command invokes raw git/gh that must
// route through permissions.BypassShortcuts because the mediated git/gh
// tool is registered in this session (gitTooling/ghTooling). The
// mediated tools' own validators and tier tables (validateGitInvocation
// / validateGhInvocation over gitSpecs/ghSpecs) are the single source of
// truth: invocations that pass validation at the read-only tier (status,
// log, diff, rev-parse, gh pr view, ...) stay unblocked, while
// repo-mutating, credential-touching, and unsupported invocations
// (commit, push, git remote add, gh api, ...) prompt interactively and
// are denied headless/YOLO. Commands that fail to parse are not gated:
// they cannot execute in the shell interpreter anyway.
//
// Program resolution unwraps the wrappers the interpreter can execute
// (command/env/exec/time/timeout) and matches path-qualified programs by
// basename, so 'command git commit' or '/usr/bin/git commit' cannot
// bypass the gate. Shell wrappers (bash -c "...", eval, xargs) are
// gated whenever any literal git/gh token appears in their arguments:
// the wrapper can execute them, and the classifier cannot inspect the
// quoted script, so gating fails closed.
func rawGitGhBypass(command, workingDir string, gitTooling, ghTooling bool) (bool, string) {
	if !gitTooling && !ghTooling {
		return false, ""
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(file.Stmts) == 0 {
		return false, ""
	}
	var gate bool
	var reason string
	syntax.Walk(file, func(node syntax.Node) bool {
		if gate {
			return false
		}
		call, ok := node.(*syntax.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		prog, ok := rawLiteralWord(call.Args[0])
		if !ok {
			return true // a computed program name is not provably git/gh
		}
		if rawShellWrapper(prog) {
			if rawHasGitGhToken(call.Args[1:]) {
				gate, reason = true, prog+" wrapping git/gh"
				return false
			}
			return true
		}
		// Unwrap exec wrappers (command git ..., env -i git ..., timeout 5 git ...)
		// so wrapped invocations hit the same checks. After unwrapping,
		// arguments shift by the wrapper prefix and are re-sliced from
		// the inner program.
		argOff := 0
		if w, ok := rawExecWrapper(prog); ok {
			inner, offset, found := rawWrapperProgram(call.Args[1:], w)
			if !found {
				// The wrapped program cannot be resolved; it may still
				// execute git/gh, so gate rather than pass it through.
				gate, reason = true, prog+" wrapping an unresolved program"
				return false
			}
			prog = inner
			argOff = offset + 1
		}
		// Path-qualified programs (e.g. /usr/bin/git) classify by basename.
		if base := rawProgramBase(prog); base == "git" || base == "gh" {
			prog = base
		}
		args := call.Args[argOff:]
		switch prog {
		case "git":
			if !gitTooling {
				return true
			}
			if len(args) < 2 {
				gate, reason = true, "git without a subcommand"
				return false
			}
			sub, _ := rawLiteralWord(args[1])
			tail, literal := rawLiteralArgs(args[2:])
			if literal {
				if _, tier, verr := validateGitInvocation(sub, tail, workingDir); verr == nil && tier == gitTierReadOnly {
					return true
				}
			}
			gate, reason = true, "git "+sub
		case "gh":
			if !ghTooling {
				return true
			}
			if len(args) < 3 {
				gate, reason = true, "gh without a subcommand"
				return false
			}
			a1, ok1 := rawLiteralWord(args[1])
			a2, ok2 := rawLiteralWord(args[2])
			if !ok1 || !ok2 {
				gate, reason = true, "gh with non-literal subcommand"
				return false
			}
			sub := a1 + " " + a2
			tail, literal := rawLiteralArgs(args[3:])
			if literal {
				if _, tier, verr := validateGhInvocation(sub, tail); verr == nil && tier == gitTierReadOnly {
					return true
				}
			}
			gate, reason = true, "gh "+sub
		}
		return true
	})
	return gate, reason
}

// rawLiteralArgs literalizes trailing arguments; any word with an
// expansion or substitution makes the tier unverifiable.
func rawLiteralArgs(words []*syntax.Word) ([]string, bool) {
	args := make([]string, 0, len(words))
	for _, w := range words {
		v, ok := rawLiteralWord(w)
		if !ok {
			return nil, false
		}
		args = append(args, v)
	}
	return args, true
}

// rawLiteralWord returns the literal text of a word (unwrapping simple
// quotes), or false when the word embeds any expansion or substitution.
func rawLiteralWord(word *syntax.Word) (string, bool) {
	if word == nil || len(word.Parts) != 1 {
		return "", false
	}
	switch part := word.Parts[0].(type) {
	case *syntax.Lit:
		if part.Value == "" {
			return "", false
		}
		return part.Value, true
	case *syntax.SglQuoted:
		return part.Value, true
	case *syntax.DblQuoted:
		if len(part.Parts) == 1 {
			if lit, ok := part.Parts[0].(*syntax.Lit); ok && lit.Value != "" {
				return lit.Value, true
			}
		}
	}
	return "", false
}

// rawExecWrapper reports whether prog is a wrapper that executes its
// argument program (command/env/exec/time/timeout), and returns the
// wrapper kind for argument skipping.
func rawExecWrapper(prog string) (string, bool) {
	switch prog {
	case "command", "exec":
		return prog, true
	case "env":
		return "env", true
	case "time", "timeout":
		return "time", true
	}
	return "", false
}

// rawWrapperProgram skips wrapper flags/assignments/durations and
// returns the wrapped program name (resolved by basename so path-qualified
// forms like /usr/bin/git match) together with its offset within words.
// found=false when the wrapped program is missing or computed (the gate
// fails closed in that case).
func rawWrapperProgram(words []*syntax.Word, kind string) (string, int, bool) {
	for i := 0; i < len(words); i++ {
		v, ok := rawLiteralWord(words[i])
		if !ok {
			return "", 0, false
		}
		switch {
		case strings.HasPrefix(v, "-"):
			// Wrapper flag; skip.
			continue
		case kind == "env" && rawEnvAssignment(v):
			// env FOO=bar git ... : variable assignment, skip.
			continue
		case kind == "time" && rawTimeoutDuration(v):
			// timeout DURATION git ... : the duration argument, skip.
			// timeout(1) takes the duration as its first argument, so
			// this is checked at any position (rawTimeoutDuration
			// validates the token shape).
			continue
		}
		return rawProgramBase(v), i, true
	}
	return "", 0, false
}

// rawEnvAssignment reports whether v is an env-style variable assignment
// (NAME=value, not a flag).
func rawEnvAssignment(v string) bool {
	name, _, ok := strings.Cut(v, "=")
	return ok && name != "" && !strings.HasPrefix(name, "-")
}

// rawTimeoutDuration reports whether v looks like a timeout(1) duration
// argument (a number with optional time-unit suffix). A bare integer is
// valid and denotes seconds (timeout(1) accepts 'timeout 5 git ...').
func rawTimeoutDuration(v string) bool {
	i := 0
	for i < len(v) && v[i] >= '0' && v[i] <= '9' {
		i++
	}
	if i == 0 {
		return false
	}
	if i == len(v) {
		// Bare integer: seconds.
		return true
	}
	switch v[i] {
	case 's', 'm', 'h', 'd':
		return i+1 == len(v)
	}
	return false
}

// rawProgramBase resolves a possibly path-qualified program name to its
// basename, so /usr/bin/git classifies as git.
func rawProgramBase(prog string) string {
	if i := strings.LastIndexByte(prog, '/'); i >= 0 {
		return prog[i+1:]
	}
	return prog
}

// rawShellWrapper reports whether prog is a shell/interpreter wrapper
// that can execute a git/gh command hidden inside its quoted arguments
// (bash -c "git push", eval, xargs). The classifier cannot inspect the
// quoted script, so callers gate on any literal git/gh token.
func rawShellWrapper(prog string) bool {
	switch rawProgramBase(prog) {
	case "bash", "sh", "zsh", "ksh", "dash", "eval", "xargs", "watch":
		return true
	}
	return false
}

// rawHasGitGhToken reports whether any argument's literal text contains
// a git/gh token (matched by basename). It scans the whitespace-
// separated tokens of each argument rather than treating the whole word
// as a program, so a quoted script argument such as 'bash -c "git push"'
// is caught even though git appears inside the quoted payload.
// Conservative by design: the wrapper can execute these, and the tier of
// the inner invocation is unknowable, so gating fails closed.
func rawHasGitGhToken(words []*syntax.Word) bool {
	for _, w := range words {
		for _, tok := range strings.Fields(rawWordLiteralText(w)) {
			if base := rawProgramBase(tok); base == "git" || base == "gh" {
				return true
			}
		}
	}
	return false
}

// rawWordLiteralText returns the concatenated literal text of a word,
// unwrapping nested quotes. Expansions and substitutions contribute no
// literal text (their surrounding literals are still scanned), so the
// wrapper gate is driven by whatever concrete tokens are visible.
func rawWordLiteralText(word *syntax.Word) string {
	var b strings.Builder
	rawAppendLiteral(&b, word.Parts...)
	return b.String()
}

func rawAppendLiteral(b *strings.Builder, parts ...syntax.WordPart) {
	for _, p := range parts {
		switch part := p.(type) {
		case *syntax.Lit:
			b.WriteString(part.Value)
		case *syntax.SglQuoted:
			b.WriteString(part.Value)
		case *syntax.DblQuoted:
			rawAppendLiteral(b, part.Parts...)
		}
	}
}

// rawGitGhSteerMessage builds the non-fatal steering message returned when a
// raw git/gh invocation in bash is gated in favor of the mediated tool. It is
// tool-routing guidance, not a security denial: StopTurn stays false so the
// headless loop feeds the message back and the model can switch to the
// mediated git/gh tool and continue the turn. A model that keeps retrying raw
// git/gh is still halted by the consecutive-tool-failure loop guard.
func rawGitGhSteerMessage(gateReason string) string {
	const lead = "Raw git/gh commands in bash are gated; this command was not run."
	// gateReason is "git <sub>", "gh <sub>", or a wrapper / missing-subcommand
	// form. Recover the tool, and the subcommand when one is named.
	var tool, sub string
	if rest, ok := strings.CutPrefix(gateReason, "git "); ok {
		tool = "git"
		if !strings.HasPrefix(rest, "without") {
			sub = rest
		}
	} else if rest, ok := strings.CutPrefix(gateReason, "gh "); ok {
		tool = "gh"
		if !strings.HasPrefix(rest, "without") && !strings.HasPrefix(rest, "with non-literal") {
			sub = rest
		}
	}
	switch {
	case tool == "git" && sub != "":
		return fmt.Sprintf("%s Use the `git` tool instead: pass subcommand %q with the remaining flags as separate args entries.", lead, sub)
	case tool == "gh" && sub != "":
		return fmt.Sprintf("%s Use the `gh` tool instead: pass subcommand %q with the remaining flags as separate args entries.", lead, sub)
	case tool != "":
		return fmt.Sprintf("%s Use the `%s` tool instead (subcommand plus args).", lead, tool)
	default:
		return lead + " Use the `git` or `gh` tool (subcommand plus args) instead of raw git/gh in bash."
	}
}
