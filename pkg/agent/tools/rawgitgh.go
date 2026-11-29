package tools

import (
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
		switch prog {
		case "git":
			if !gitTooling {
				return true
			}
			if len(call.Args) < 2 {
				gate, reason = true, "git without a subcommand"
				return false
			}
			sub, _ := rawLiteralWord(call.Args[1])
			tail, literal := rawLiteralArgs(call.Args[2:])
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
			if len(call.Args) < 3 {
				gate, reason = true, "gh without a subcommand"
				return false
			}
			a1, ok1 := rawLiteralWord(call.Args[1])
			a2, ok2 := rawLiteralWord(call.Args[2])
			if !ok1 || !ok2 {
				gate, reason = true, "gh with non-literal subcommand"
				return false
			}
			sub := a1 + " " + a2
			tail, literal := rawLiteralArgs(call.Args[3:])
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
