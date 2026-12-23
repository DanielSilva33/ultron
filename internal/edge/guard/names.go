package guard

import (
	"regexp"
	"slices"
	"strings"
)

// sentences are the refusals the code words itself; {} stands for what came
// from the call. TestNoRefusalInTheSourceIsWithoutAName
// keeps the list whole.
var sentences = []string{
	"the commit message file cannot be read: {}",
	"commit message file carries an attribution trailer.",
	"this command contains 'git push' outside a recognised {} push. Rephrase as a single plain command.",
	"nested shell too deep to verify.",
	"a quote or a substitution that does not end hides what follows it. Close it, or split the command.",
	"a heredoc delimiter that is not a plain word hides where it ends. Use a plain one: <<'EOF'",
	"a << inside an open [ is a shift to bash and a heredoc to zsh. Close the bracket, or split the command.",
	"a case inside brackets that is not written 'case WORD in PATTERN) ... esac' ends where each shell likes. Take it out of the brackets.",
	"a line that goes on (backslash, newline) in the middle of a word hides what the word spells. Put a space before the backslash, or write the word on one line.",
	"a comment inside $( ) that holds a bracket or a quote ends where each shell likes. Take the comment out of the $( ).",
	"a (( )) behind a word is an arithmetic to one shell and brackets to another, and the << in it a shift or a heredoc. Put it on a line of its own.",
	"zsh reads a { glued to a word as the start of a block. Put a space after the {.",
	"zsh reads a ( in the place of a name, or inside one, as a choice of names, so which one it is cannot be read. Write the names out.",
	"a heredoc that does not end hides what follows it. End it on a line of its own.",
	"reviewers may not redirect output to files.",
	"reviewers are read-only; '{}' is not on the read-only list.",
	"reviewers may not use '{}' with {}: it writes a file or starts a program.",
	"reviewers may not run 'git {}'.",
	hiddenRepo, hiddenAlias, handedReason,
	"git aliases are not allowed; they hide the real subcommand from this guard.",
	"git option '{}' before the subcommand is not known to this guard, so it cannot tell what runs.",
	"branch deletion is limited to {} branches, by the orchestrator.",
	"subagents may not run 'git {}' in the main checkout of {}. Work in your worktree under {}/.",
	"too many folder changes before a destructive git command to follow. Split it.",
	"'git {}' can destroy uncommitted work, and only the shell knows in which folder it runs. Write the folder out.",
	stuckReason,
	"subagents may not run 'git {}' where only the shell knows the folder. Write the folder out.",
	"subagents may only read remotes (git remote -v|show|get-url): a worktree shares them with the main checkout.",
	"subagents may only read git config (--get, --list): a worktree shares it with the main checkout.",
	"subagents may not move a branch by force (git branch -f, -M, -C): every worktree shares the branches.",
	"subagents never push. Hand back; the orchestrator pushes item branches.",
	"this project allows no push.",
	"git push with -c/--git-dir/--work-tree is not allowed. Use: {}",
	"push flags [{}] are not allowed (no force, mirror, all, tags, delete).",
	"push needs an explicit remote and refspec: {}",
	"only {} branches may be pushed (got '{}').{}",
	generalFlags, generalNoRef, generalWhere, generalProtected, pushSteered,
	"gh api is read-only (GET, no fields) and orchestrator-only; a ref update through the API is a deploy.",
	"subagents may only read through gh (got 'gh {}'). The orchestrator opens PRs.",
	"'gh {}' is outside the gh allowlist (PR create/edit/comment and reads).",
	"subagent '{}' may not write {}.",
	"{} may write only under {}. Root docs are the orchestrator's; propose deltas in your handback.",
	"the program is in a variable, next to a guarded verb. Write its name out.",
	"{} has no MCP access. Report what you need; the orchestrator reads platforms.",
	"{} credentialed or opaque call '{}'. Never from Claude Code.",
	"{} '{}' prints secrets; only the main session may call it.",
	lockedReason, approvalsReason, ownerReason,
	// a guard that could not decide
	"the rules cannot be used: {}",
	"the hook payload cannot be read: {}",
	"the doc could not be copied before the write: {}",
	"the guard crashed ({}",
	"no answer in {}",
}

// OtherRule is the name of a refusal no rule is known for.
const OtherRule = "a rule without a name"

var placeholder = regexp.MustCompile(`\{[a-z]*\}`)

type ruleName struct {
	name string
	re   *regexp.Regexp
}

// Names tells which rule a sentence comes from. A name is the text of the
// rule and holds no word of the call.
type Names []ruleName

// NewNames takes nil for rules that could not be read.
func NewNames(r *Rules) (n Names) {
	texts := sentences
	if r != nil {
		texts = slices.Concat(r.reasons(), sentences)
	}
	for _, text := range texts {
		if text == "" {
			continue
		}
		parts := placeholder.Split(text, -1)
		for i := range parts {
			parts[i] = regexp.QuoteMeta(parts[i])
		}
		n = append(n, ruleName{text, regexp.MustCompile(`(?s)^` + strings.Join(parts, `.*`) + `$`)})
	}
	return n
}

func (r *Rules) reasons() (out []string) {
	for _, t := range *r.Text {
		out = append(out, t.Reason)
	}
	out = append(out, r.Attribution.Reason, r.SecretFiles.Reason, r.SecretFiles.SearchReason, r.GH.DenyReason, r.Write.ShellReason)
	for _, c := range slices.Concat(*r.Commands, r.Git.Rules) {
		out = append(out, c.Reason)
	}
	for _, c := range *r.CLIs {
		out = append(out, c.Reason)
	}
	for _, d := range r.Write.Deny {
		out = append(out, d.Reason)
	}
	for _, m := range *r.MCP {
		out = append(out, m.Reason)
	}
	return out
}

// Of names the rule of a refusal, with or without its "BLOCKED by" head.
func (n Names) Of(sentence string) string {
	if rest, ok := strings.CutPrefix(sentence, "BLOCKED by "); ok {
		if _, reason, ok := strings.Cut(rest, ": "); ok {
			sentence = reason
		}
	}
	sentence, _, _ = strings.Cut(sentence, brokenTail)
	for _, x := range n {
		if x.re.MatchString(sentence) {
			return x.name
		}
	}
	return OtherRule
}
