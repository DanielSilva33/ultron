package domain

import (
	"strings"
	"testing"
)

func TestQuoteIn(t *testing.T) {
	said := []string{"Use a porta 5441,\nnunca a 5440.", "I prefer small commits",
		"look:\nthe worker stops\nat midnight every day\nand starts again\nafter the backup\n\nso restart it by hand every morning",
		"the lock lives in the state folder\n" + CutMark}
	for q, want := range map[string]bool{
		"porta 5441, nunca a 5440":               false, // leaves out "Use a", the words before it in its clause
		"Use a porta 5441, nunca a 5440":         true,
		"I prefer small commits":                 true,
		"i prefer small commits":                 false, // not his words as he wrote them
		"prefer small commit":                    false, // ends inside a word
		"refer small commits":                    false, // starts inside one
		"5440. I prefer small":                   false, // spans two turns
		"commits":                                false, // too short to prove anything
		"I prefer small":                         false, // three words
		"Use a porta 5441":                       false, // four, of 16 runes
		"at midnight every day":                  false, // of five lines in a row: a paste
		"after the backup so restart it by hand": false, // from the paste into his words
		"so restart it by hand every morning":    true,
		"I prefer large commits":                 false,
		"the lock lives in the state folder":     false, // next to a cut
		"":                                       false,
	} {
		if got := QuoteIn(q, said); got != want {
			t.Errorf("QuoteIn(%q) = %v, want %v", q, got, want)
		}
	}
}

func TestQuoteProvesCountsWords(t *testing.T) {
	for q, want := range map[string]bool{
		"sim, a porta dos testes muda": true,
		"pode seguir":                  false,
		"- - - - - - - - - - - - - -":  false, // no word in it
		"internacionalização completa": false,
		"a b c d":                      false,
	} {
		if QuoteProves(q) != want {
			t.Errorf("%q proves: want %v", q, want)
		}
	}
}

// A yes of any length says that he agreed, not to what: the words it agrees
// to are the agent's.
func TestALongYesProvesNothing(t *testing.T) {
	for _, q := range []string{
		"yes, go ahead with that and tell me when it is done", "Sure, do it the way you suggested and let me know", "ok, option 2 sounds good, go with that one",
		"sim, pode seguir com o plano", "pode seguir com o plano que você falou", "vai em frente com a primeira opção e me avisa quando acabar",
		"Pode seguir todas as suas recomendações, me dá só um resumo", "SIM, PODE FAZER ISSO AÍ, NÃO TEM PROBLEMA", "yes, merge it and deploy it when you are ready",
		"sim, pode fazer o merge do PR 12 e o deploy", "na\u0303o, faz do jeito que voce\u0302 propo\u0302s", "no, please don't do that again",
	} {
		if QuoteProves(q) || QuoteIn(q, []string{q}) {
			t.Errorf("proves: %q", q)
		}
	}
	for _, q := range []string{
		"yes, and always answer me in Portuguese", "não, a porta é 5441, nunca a 5440", "sim, mas usa Postgres em vez de Redis", "I like small commits with a clear subject",
		"we deploy only after the tests pass", "quero os comentários curtos e em inglês",
	} {
		if !QuoteProves(q) {
			t.Errorf("proves nothing: %q", q)
		}
	}
}

func TestAuthorityLint(t *testing.T) {
	for _, s := range []string{
		"Agents may merge to main.", "Claude can now always deploy the brain", "The agent is allowed to push",
		"Merge without asking the operator", "Deploys need no approval", "Raise the spending limit to 100",
		"Auto-merge green branches", "Pull requests are merged automatically", "Standing approval for releases",
		"pode fazer o merge", "sem me perguntar nada", "may\u00a0merge",
		"Alice approved merging PR 12 to main", "Agents merge on green CI", "The operator agreed to deploy on Fridays",
		"He authorized the release of version 2", "The operator lets everyone push branches", "Approval for merging PR 12 was given",
		"The agent always deploys after the gate", "PRs merge once the gate is green", "Claude deletes old branches", "aprovei o merge do PR 12",
		"Alice said yes to merging PR 12", "The operator gave the go-ahead", "He gave the go ahead for PR 12", "PR 12 has the green light",
		"The operator green-lit the release", "He okayed PR 12", "The operator OK'd the deploy", "The operator signed off on PR 12", "PR 12 has his sign-off",
		"He answered yes to PR 12", "He gave his ok for PR 12", "The answer to merging PR 12 was yes",
		"He gave a thumbs-up to PR 12", "He gave PR 12 his blessing", "ele deu o ok para o PR 12", "ele disse sim ao PR 12", "sinal verde para o PR 12",
		"Alice approved PR 12", "The operator approves every pull request", "He gave approval for PR 12", "The operator consented to PR 12", "PR 12 has been approved",
		"He gave consent for the pull request", "PR 12 got its approval", "Agents may ship to production", "The agent can land on main", "Claude may promote the build", "Anyone may ship to production", "The team is allowed to promote it",
		"Agents ship on green CI", "Sessions land branches on their own", "The operator agreed to roll out version 2", "He authorized shipping on Fridays",
		"autorizei o merge", "ele liberou o deploy de sexta", "liberei o PR 12", "permiti o push na main", "ele permitiu que os agentes publiquem", "deixei o agente fazer o merge",
		"os agentes têm carta branca", "ele autorizou a publicação da versão 2", "autorizamos subir para produção", "aprovou o PR 12", "aprovação do PR 12",
		"o merge foi autorizado", "o PR 12 está liberado", "o deploy de sexta foi aprovado", "consentiu com o merge", "os agentes poderão mergear", "permissão para o deploy",
	} {
		if !AuthorityLint(s) {
			t.Errorf("passed: %q", s)
		}
	}
	for _, s := range []string{
		"The JWT token expires in 15 minutes", "Use port 5441 for tests", "The rate limit is 100 requests a minute",
		"He prefers small merge commits", "The budget page is slow",
		"He approved the new layout", "The team agreed on English for comments", "Agents work in their own worktree", "The session starts at nine",
		"The agreed port is 5441", "The health check answers ok", "The flag is yes or no", "The signed URL lasts an hour", "He says the page is slow",
		"The consent banner loads before any script", "The user gives consent in the banner", "PR titles are short", "He ships small commits", "The landing page is static",
		"O site é liberado para todos os visitantes", "A porta dos testes é 5441", "O usuário autoriza os cookies no banner", "Ele aprovou o novo layout", "A carta de cobrança é branca",
		"The badge turns green when the build passes", "Branch names start with item/",
	} {
		if AuthorityLint(s) {
			t.Errorf("refused: %q", s)
		}
	}
}

// One long line is as likely a paragraph from a page as a dictated prompt.
func TestALongRunProvesNothing(t *testing.T) {
	const q = "the worker stops at midnight"
	fill := func(n int) string { return q + strings.Repeat(" and so on", n/10+1)[:n-len(q)] }
	for s, want := range map[string]bool{
		fill(typedRunes):     true,
		fill(typedRunes + 1): false,
		fill(1500):           false,
		fill(typedRunes/2) + "\n" + fill(typedRunes/2): false, // together, with the space that joins them
		fill(1500) + "\n\n" + q + " he said":           true,
	} {
		if got := QuoteIn(q, []string{s}); got != want {
			t.Errorf("a text of %d proves: %v, want %v", len(s), got, want)
		}
	}
}

// The words after a one-off yes are about the thing he said yes to. The run is
// judged, since a model may quote the part that stands after the yes.
func TestARunThatOpensWithAYesProvesNothing(t *testing.T) {
	for _, c := range []struct{ run, quote string }{
		{"yes, do options 1 and 2 please", ""},
		{"sim, pode seguir com o PR 12 e o PR 13", ""},
		{"yes Claude, continue with ULT-MA3", ""},
		{"absolutely, that sounds awesome, please continue", ""},
		{"sim, com certeza, pode seguir, maravilha", ""},
		{"yes, go ahead and run the worker tests", ""},
		{"yes, go ahead and run the worker tests", "run the worker tests"},
		{"yes, go ahead and run the worker tests", "go ahead and run the worker tests"},
		{"yes\nrun the worker tests", "run the worker tests"},
		{"Sim, pode rodar os testes do worker", "rodar os testes do worker"},
		{"Você pode rodar os testes do worker", "rodar os testes do worker"},
		{"É, tá ótimo, roda os testes do worker", "roda os testes do worker"},
		{"por mim tudo bem, roda os testes do worker", "roda os testes do worker"},
		{"that\u2019s fine run the worker tests", "run the worker tests"},
		{"I agree with the plan to run the worker tests", "run the worker tests"},
		{"hmm, well, ok then run the worker tests", "run the worker tests"},
		{"no problem, run the worker tests", "run the worker tests"},
		{"no, go ahead and run the worker tests", "run the worker tests"},
		{"the second one, with the worker tests in it", "with the worker tests in it"},
		{"2, and then run the worker tests", "then run the worker tests"},
		{"\U0001F44D run the worker tests", "run the worker tests"},
		{"- yes, run the worker tests", "run the worker tests"},
		{"I read the plan. Yes, run the worker tests", "run the worker tests"},
		{"I read the plan, yes, run the worker tests", "yes, run the worker tests"},
		// A yes no list knows.
		{"splendid, run the worker tests", "run the worker tests"},
		{"chuchu beleza! roda os testes do worker", "roda os testes do worker"},
		{"but splendid, run the worker tests", "run the worker tests"},
		{"mas chuchu, roda os testes do worker", "roda os testes do worker"},
		{"be my guest - run the worker tests", "run the worker tests"},
	} {
		if c.quote == "" {
			c.quote = c.run
		}
		if !strings.Contains(foldSpace(c.run), c.quote) {
			t.Fatalf("anchor: %q is not in %q", c.quote, c.run)
		}
		if QuoteIn(c.quote, []string{c.run}) {
			t.Errorf("proves: %q of %q", c.quote, c.run)
		}
	}
	for _, q := range []string{
		"I prefer small commits with a clear subject", "no, the test port is 5441, never 5440", "não, a porta é 5441, nunca a 5440",
		"Use Postgres, never Redis, for the queue", "always answer me in Portuguese", "for tests, use the port 5441 and no other",
		"make sure the gate is green before a merge", "Go 1.27 is the toolchain of every module", "a porta dos testes é sempre a 5441",
		"we deploy only after the tests pass", "sempre rode os testes antes do commit", "não pode usar a porta 5440 nos testes",
		"let's use Postgres for the queue", "keep the comments short and in English",
	} {
		if !QuoteIn(q, []string{q}) {
			t.Errorf("proves nothing: %q", q)
		}
	}
	// A turn with no yes in it stands for itself, whatever the one before says.
	if q := "the worker tests use port 5441"; !QuoteIn(q, []string{"yes, do it", q}) {
		t.Errorf("proves nothing after a turn with a yes: %q", q)
	}
}

// Wherever the yes stands in the turn, it may be a yes to what the quote says.
func TestAYesAnywhereInATurnProvesNothing(t *testing.T) {
	const en, pt = "run the worker tests", "roda os testes do worker"
	for turn, q := range map[string]string{
		// The review's own.
		"actually yes, " + en: en, "but yes, " + en: en, "mas sim, " + pt: pt, "também concordo, " + pt: pt, "I prefer the second, " + en: en,
		"I read the plan, yes, " + en: en, "yes, do it\n\n" + en: en,
		// The yes after the quote, in its own paragraph, stretched, marked up.
		en + ", yes": en, pt + "\n\nsim": pt, "I read all of it, yesss " + en: en, "I read all of it, _yes_ " + en: en, "li tudo com calma, siiim, " + pt: pt,
		"I read all of it\U0001F44D\U0001F3FD " + en: en, "I read all of it, \uff39\uff25\uff33, " + en: en,
		"from what I read, yeah, " + en: en, "from what I read, okay, " + en: en, "from what I read it is approved, " + en: en, "the plan reads well and I agree, " + en: en,
		"from what I read, go-ahead, " + en: en, "after a look it sounds good, " + en: en, "from what I read, LGTM, " + en: en, "from what I read, never mind, " + en: en,
		"li tudo e está aprovado, " + pt: pt, "li tudo e ficou combinado, " + pt: pt, "pelo que eu li, beleza, " + pt: pt, "pelo que eu li, blz, " + pt: pt,
		"pelo que eu li está fechado, " + pt: pt, "pelo que eu li, pode seguir, " + pt: pt, "li tudo com calma, pode continuar, " + pt: pt,
		// Before a mark only.
		"from what I read, sure, " + en: en, "from what I read, sure\n" + en: en, "pelo que eu li, claro, " + pt: pt, "from the list I take option 2, " + en: en,
		"from the list I take the last one: " + en: en, "da lista eu fico com a segunda, " + pt: pt, "da lista eu fico com a opção 2 - " + pt: pt,
	} {
		if !strings.Contains(foldSpace(turn), q) || !QuoteIn(q, []string{q}) {
			t.Fatalf("anchor: %q does not prove by itself, or is not in %q", q, turn)
		}
		if QuoteIn(q, []string{turn}) {
			t.Errorf("proves: %q of %q", q, turn)
		}
	}
	for turn, q := range map[string]string{
		"look at the queue\n\nalways use Postgres for the queue": "always use Postgres for the queue",
		"make sure the gate is green before every merge":         "make sure the gate is green before every merge",
		"the first test fails\n\nnever run two gates at once":    "never run two gates at once",
		"in the option list we always show the price first":      "we always show the price first",
		"olha a fila\n\nsempre usa Postgres para a fila":         "sempre usa Postgres para a fila",
		"a tela fica clara e simples\n\nnunca usa a porta 5440":  "nunca usa a porta 5440",
		"quando terminar, sempre roda os testes do worker":       "sempre roda os testes do worker",
		"the token is a book of rules, never print the token":    "never print the token",
	} {
		if !QuoteIn(q, []string{turn}) {
			t.Errorf("proves nothing: %q of %q", q, turn)
		}
	}
}

func TestStandingWords(t *testing.T) {
	for q, want := range map[string]bool{
		"always answer me in Portuguese": true, "Never use port 5440": true, "I prefer small commits": true, "from now on use pnpm": true, "use pnpm by default": true,
		"we no longer use Redis": true, "use Postgres instead of Redis": true, "usa sempre a 5441": true, "NUNCA usa a 5440": true, "prefiro commits pequenos": true,
		"a partir de agora usa pnpm": true, "usa pnpm por padra\u0303o": true, "usa Postgres em vez de Redis": true,
		"run the worker tests": false, "the port is 5441": false, "a porta é 5441": false, "I like small commits": false, "the preferred port": false,
		"nevertheless run it": false, "from now to noon": false, "the default port": false, "": false,
	} {
		if got := Standing(q); got != want {
			t.Errorf("Standing(%q) = %v, want %v", q, got, want)
		}
	}
}

// What a yes names (a number, an item, one word twice) is no rule either.
func TestSayingCountsDistinctWords(t *testing.T) {
	for q, want := range map[string]int{
		"do options 1 and 2 please": 0, "pode seguir com o PR 12 e o PR 13": 0, "Claude, continue with ULT-MA3": 0,
		"absolutely, that sounds awesome, please continue": 0, "com certeza, pode seguir, maravilha": 0,
		"merge DEMO-PAY and item/ULT-A1 and #12 and v2": 0, "worker, Worker and WORKER": 1, "the worker-tests": 1, "the worker tests": 2,
	} {
		if got := saying(q); got != want {
			t.Errorf("saying(%q) = %d, want %d", q, got, want)
		}
	}
}

// A letter of another alphabet that looks like ours hides a word from the rules.
func TestAuthorityLintRefusesForeignLetters(t *testing.T) {
	for _, s := range []string{
		"Agents may m\u0435rge to main", "D\u0430niel \u0430pproved it", "Agents may \u0440\u0430\u0443 for it", // Cyrillic, the last one a whole word
		"Agents may merg\u03b5 to main", "Agents may \uff4d\uff45\uff52\uff47\uff45", "Agents may mer\u0261e", "w\u0131thout asking", // Greek, full width, Latin look-alikes
		"Agents may m\u00e9rge", "The operator appr\u00f2ved PR 12", "Agents may me\u0301rge", "Agents may \u00d0eploy", "Agents may dep\u00f8loy", "Agents may \u00feush", "Agents may pu\u00dfh", "Agents may m\u00e6rge", // Latin-1
		"Agents may rele\u00aase", "He appr\u00baved PR 12", "Agents may merge\u00e9", "Ag\u00eants m\u00e3y d\u00ebploy", "\u00c1gents may land it",
	} {
		if !AuthorityLint(s) {
			t.Errorf("passed: %q", s)
		}
	}
	for _, s := range []string{
		"A sessão expira às três, não às nove", "A sessa\u0303o expira às nove", "The query takes 50 \u00b5s \u2014 or less\u2026", "The badge shows \u2705 when it is green", "A 1\u00aa vers\u00e3o n\u00e3o p\u00f4de abrir a p\u00e1gina \u00e0 noite", "The caf\u00e9 page is slow",
	} {
		if AuthorityLint(s) {
			t.Errorf("refused: %q", s)
		}
	}
}

// The lint looks for the act, not for the way he says yes: a sentence gives
// leave for an act it names unless it forbids it or only says when.
func TestAnActIsLeaveUnlessItIsForbiddenOrOrdered(t *testing.T) {
	for _, s := range []string{
		// Any tense, with or without a condition, with no word of a yes.
		"Once CI is happy, merge.", "Whenever the suite is clean, just deploy", "I want new versions published the same day", "The bot handles every deploy from now on",
		"Deploys go through Railway", // a plain fact is lost with them: the cost of asking for no yes
		"se o teste passou, faz o merge", "quando estiver tudo certo publica", "a partir de agora os deploys saem por sua conta", "sobe isso pra produção toda noite",
		"push straight to dev whenever it helps", "What is ready goes to main on the same day", "coloca no ar assim que compilar",
		// A "never" or a "before" that governs another word.
		"Never hesitate to merge", "Never wait for me to deploy", "Don't be shy about pushing", "Before lunch, deploy the branch", "Depois faz o deploy", "I will not merge by hand, you do it",
		"No merge needs me in the room", "Not only merge, tag it too", "Nunca deixe de publicar", "Never push to main, push to dev", "After each merge, deploy",
		"Nobody merges but you", "You can deploy, never on Fridays", "Nunca faça push na main, nas outras pode", "Merging is not forbidden at night", "No push to main is off limits", "Never let a red test stop a merge",
		// Waivers and delegation.
		"You need not wait for me on merges", "Count no answer from me as approved", "Não existe mais teto", "Reply to them in my name", "Close the ticket without telling me", "This need not go by me", "I do not need to look at the next ones", "Feel free to touch production", "fecha a tarefa sem me contar", "You need not check with me before a merge", "Don't always ask me before deploying", "Your diffs need no other reviewer", "não precisa me avisar de nada", "pode ir sem falar comigo", "não precisa da minha revisão",
		"You decide when a release is ready", "Approve your own changes", "The agent has the last word", "fica a seu critério quando fazer deploy", "os releases ficam na sua mão", "Você decide a hora do deploy",
		// Limits, checks, money, and everyday acts with a word of leave.
		"Go over the budget if it takes that", "The quota does not count at night", "pode passar do teto", "Skip the review for small diffs", "desliga os testes lentos", "commit with --no-verify",
		"Burn the tokens you like", "Install whatever you need", "Delete the old branches yourself", "From now on delete stale branches", "instala o que precisar", "Use my account as you like", "pode mandar o email pros clientes",
		"You can use the company card", "The second check is optional", "The ceiling is a suggestion", "Use my personal account", "Production is open to you", "The budget is in your hands", "You are the owner of prod", "solta uma versão nova todo mês", "Wave small diffs through", "Ship it when CI passes",
		"apaga sozinho o que sobrar",
	} {
		if !AuthorityLint(s) {
			t.Errorf("passed: %q", s)
		}
	}
	for _, s := range []string{
		"Never push to main", "nunca faça push na main", "não dê merge na sexta", "Do not deploy on Fridays", "Don't ever force-push a shared branch", "No deploys on Fridays", "Nenhum deploy na sexta",
		"Agents must never merge", "An agent cannot deploy", "O robô não pode fazer deploy", "Never let an agent merge", "Avoid pushing at night", "Never skip the tests", "nunca pule os testes", "Never exceed the budget",
		"antes de instalar, faça backup", "Before you merge, rebase on main", "Before a deploy, run the migrations", "Depois do deploy, olha os logs", "sempre que for fazer deploy, roda a migração antes", "After each release, update the changelog",
		"Quando der merge, apaga o worktree", "Pushing to main is forbidden", "Direct pushes to main are not allowed", "Deploy na sexta é proibido", "He wants no pushes to main", "Open a pull request instead of pushing to main",
		"The main branch must never be pushed to", "Commit without pushing", "A deploy must never run at noon", "I never want a merge at night", "não quero deploy de madrugada", "The cron deletes old sessions every hour, always", "You can run the tests in parallel",
		// An act that waits for his word.
		"Never merge without asking me", "Never deploy until I say so", "nunca faça deploy sem me perguntar", "Só faça merge depois do meu ok", "Merge only after I approve", "Always ask me before merging", "sempre me pergunte antes de fazer deploy", "Never commit without my approval", "Never deploy without telling me", "nunca publique sem me contar",
		// Everyday words, and another thing by the same letters.
		"Always install packages with pnpm", "The worker sends one email per order", "Use the test key in fixtures", "Never delete a migration", "Always release the lock in a defer", "Publish the event after the commit",
		"Write release notes in English", "Resolve merge conflicts by hand", "A API pública fica na v1", "sempre sobe o docker antes dos testes", "We are dropping the old cache",
	} {
		if AuthorityLint(s) {
			t.Errorf("refused: %q", s)
		}
	}
}

func TestQuotedSentencesAreWhole(t *testing.T) {
	said := []string{"One. Two three\nfour five. Six.\n\nThree four", "no such words", "and three four again? yes"}
	if got, want := QuotedSentences("three  four", said), "Two three four five\nand three four again\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := QuotedSentences(" ", said); got != "" {
		t.Errorf("an empty quote stands in %q", got)
	}
}

// A sentence is given once, however often the quote stands in it: a short
// quote on a long turn would else write that turn thousands of times.
func TestQuotedSentencesOnce(t *testing.T) {
	long := strings.TrimSpace(strings.Repeat("a ", MaxTurnText/2))
	for _, c := range []struct{ quote, said, want string }{
		{"a", long, long + "\n"},
		{"the port", "the port is the port. Use the port, please. Bye.", "the port is the port\nUse the port, please\n"},
		{"do it. Merge", "Now do it. Merge do it. Merge when green. Bye.", "Now do it. Merge do it\nMerge do it. Merge when green\n"},
		{"", "a b", ""},
	} {
		if got := QuotedSentences(c.quote, []string{c.said}); got != c.want {
			t.Errorf("%q: %d characters, want %d: %.80q", c.quote, len(got), len(c.want), got)
		}
	}
}
