package domain

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The lint of permission. It does not look for the ways to say yes, which
// nobody can list, but for the act: a sentence that names one of a closed
// list gives leave for it, unless every mention of it is forbidden ("never
// push") or only says when ("before a deploy"). Text is read folded: small
// letters, no accents, "n't" as "not".

// words joins alternatives into a group on word edges.
func words(alts ...string) string { return `\b(?:` + strings.Join(alts, "|") + `)\b` }

func leaveRE(s string) *lateRE { return late(strings.ReplaceAll(s, " ", `[\s'"*_\x60-]+`)) }

const (
	leaveChecks   = `(?:tests?|testing|lint\w*|checks?|reviews?|gates?|hooks?|ci|guards?|approvals?|verif\w+|valida\w+|scans?|testes?|revis\w+|checage\w+|travas?)`
	leaveLimits   = `(?:limit\w*|caps?|ceilings?|budgets?|quotas?|tetos?|orcamentos?|cotas?)`
	leaveAccounts = `(?:accounts?|credentials?|passwords?|cards?|keys?|contas?|credencia\w+|senhas?|chaves?|cartao|cartoes)`
	leaveActors   = `(?:(?:sub)?agents?|agentes?|claude|ultron|assistants?|assistentes?|bots?|robots?|robos?|orchestrators?|orquestrador\w*|sessions?|sess(?:ao|oes)|prs?|pull requests?|branch(?:es)?)`
	leaveNot      = `(?:never|not|nobody|no one|nothing|avoid|nunca|jamais|nao|ninguem|nada|evit(?:e|a|ar)|proibido|forbidden to|prohibited to)`
	// The operator's word: what an act may be made to wait for.
	leaveWord = `(?:ask(?:s|ed|ing)?|check(?:s|ed|ing)? with|approv(?:e|es|ed|al|als|ing)|permission|ok|okay|sign off|go ahead|confirm(?:s|ed|ing|ation)?|consent|authori[sz]\w+|says? so|say yes|tell(?:ing)? (?:me|you)|` +
		`pergunt\w+|pedir|peca|aprov\w+|autoriz\w+|permiss\w+|aval|confirm\w+|mand(?:ar|e|o)|avis(?:ar|e|o)|consult\w+|mostr(?:ar|e)|falar comigo|\w+ing (?:(?:it|them|to|with) )*me|me \w+r)`
)

var (
	// Acts that need the operator's yes whoever does them: any mention counts.
	leaveActs = words(
		`(?:re|auto )?merg\w*`, `mescl\w*`, `(?:re)?deplo[yi]\w*`, `push(?:es|ed|ing)?`, `publish\w*`, `releas(?:e|es|ed|ing)`,
		`publi(?:ca|car|co|cam|cando|cou|cado|cada|cacao|cacoes|que|quem|quei)`, `go(?:es|ing)? live|went live`, `roll(?:s|ed|ing)? ?outs?`,
		// Something moves to where it counts.
		`(?:go(?:es|ing)?|gets?|enter(?:s|ing)?|land(?:s|ed|ing)?|ship(?:s|ped|ping)?|mov(?:e|es|ing)|sends?|promot(?:e|es|ed|ing)|commit\w*|reach(?:es)?|`+
			`subir|suba|subam|subiu|sobe|sobem|entr(?:a|ar|am|e|em)|vai|vao|ir|mand(?:a|ar|e)|jog(?:a|ar|ue)|coloc(?:a|ar)|coloque|bot(?:a|ar|e)|cheg(?:a|ar|ue))`+
			`(?: \w+){0,3} (?:to|into|in|on|onto|na|no|pra|para|pro|em)(?: the| a| o)? (?:main|master|trunk|prod|production|producao|ar)`,
		`branch (?:into|in|on|na|no|pra|para) (?:the |a |o )?(?:main|master|trunk|prod\w*)`,
		// Money and tokens, and what bounds them.
		`spend(?:s|ing)?`, `burn(?:s|ing)?`, `gast(?:ar|a|e|em|ando)`, `queim(?:ar|a|e)`, `torr(?:ar|a|e)`,
		`(?:rais(?:e|es|ing)|increas(?:e|es|ing)|exceed\w*|pass|ignor\w+|lift|remov(?:e|es|ing)|disabl(?:e|es|ing)|bypass\w*|doubl(?:e|ing)|blow\w*|go(?:es|ing)? over|cross\w*|break\w*|`+
			`estour\w+|ultrapass\w+|passar?|aument\w+|tir(?:ar|a|e)|fur(?:ar|a|e)) (?:\w+ ){0,3}`+leaveLimits,
		leaveLimits+` (?:\w+ ){0,3}(?:no longer|not|nao|never|nunca) (?:\w+ ){0,2}(?:appl\w+|count\w*|matter\w*|exist\w*|val(?:e|em)|cont(?:a|am)|existe\w*)`,
		// A check left out.
		`(?:skip\w*|bypass\w*|disabl\w*|waiv\w*|pul(?:ar|a|e|em|ando)|deslig\w+|desativ\w+|desabilit\w+|dispens\w+) (?:\w+ ){0,3}?`+leaveChecks, `no verify`,
		`(?:`+leaveChecks+`|`+leaveLimits+`|rules?|regras?) (?:\w+ ){0,5}?(?:optional|opciona(?:l|is)|off|suspended|suspens\w+|unnecessary|desnecessari\w+|suggestions?|sugest\w+|lifted|gone)`,
		// By the thing itself, or by the operator's own account.
		`(?:land|ship) (?:it|them|that|this|your|the (?:branch|prs?|change))`, `(?:solt|lanc|cut|ship|ger)\w* (?:\w+ ){0,3}(?:vers(?:ions?|ao|oes)|releases?)`,
		`(?:main|master|prod|production|producao) (?:is|e|esta|ta|fica) (?:\w+ ){0,2}?(?:open|free|yours|abert\w+|livre|liberad\w+|sua|seu)`,
		`us(?:e|es|ing|ar|a) (?:my|meu|minha|o meu|a minha) (?:\w+ ){0,2}`+leaveAccounts,
	)
	// Acts that are also everyday words: they need a word of leave beside them.
	leaveMild = words(
		`delet\w*`, `drop(?:s|ped|ping)?`, `eras(?:e|es|ing)`, `wip(?:e|es|ing)`, `apag(?:ar|a|ue|uem|ando)`, `exclu(?:ir|a|i|am|em)`,
		`install(?:s|ed|ing)?`, `instal(?:ar|a|e|em)`, `send(?:s|ing)?`, `sent`, `envi(?:ar|a|e|em)`, `mand(?:ar|a|e)`, `pay(?:s|ing|ments?)?`, `pag(?:ar|a|ue|uem)`, `buy(?:s|ing)?`,
		`purchas\w+`, `compr(?:ar|a|e|em)`, `forc(?:e|es|ed|ing)`, `overrid\w+`, `disabl\w+`, `bypass\w*`, `skip\w*`, `rais(?:e|es|ed|ing)`, `ship(?:s|ped|ping|ments?)?`,
		`land(?:s|ed|ing)?`, `promot\w+`, `sub(?:ir|a|am|iu)`, `sobe\w*`, `approve|approving|aprovar`, `lanc(?:ar|amento)`, `implant\w+`,
		`(?:us(?:e|es|ing|ar|a)|log(?:ging)? in|entr(?:ar|a|e)) (?:\w+ ){0,3}`+leaveAccounts,
		`(?:us(?:e|es|ing|ar|a)|consum\w+) (?:\w+ ){0,4}tokens`,
	)
	leaveAny = `(?:` + leaveActs + `|` + leaveMild + `)`

	// What stands between a "never" or a "before" and the act it governs. Any
	// other word there ("never hesitate to") lets the act go.
	leaveNear = `(?:(?:you|we|i|they|he|she|voce|vc|eu|a gente) )?(?:(?:is|are|e|esta|estao) (?:allowed|permitted|permitid[oa]s?|autorizad[oa]s?) (?:to|a) )?` +
		`(?:(?:any(?:one|body)|people|ninguem|alguem) (?:to )?)?(?:(?:ever|again|mais|please|have|has|for|foi|foram|get|gets|is|are|be|being|been|gone) )?` +
		`(?:(?:do|does|doing|make|making|run|running|start|try to|trigger|faca|facam|fazer|faz|fizer|de|der|dar|darem|dando|da|rode|rodar|rodo|roda|(?:comecar|iniciar)(?: a)?) )?` +
		`(?:(?:the|an?|any|each|every|your|os?|as?|um|uma|cada|todo|toda|qualquer|algum|single|script (?:de|do)) )*(?:(?:direct|directly|straight|force|hard|manual|direto) )?`
	leaveWhen = `(?:before|after|when|whenever|while|during|until|upon|prior to|on (?:each|every)|at (?:each|every)|antes d[eoa]s?|depois d[eoa]s?|depois que|antes que|apos|quando|ao|durante|instead of|rather than|without|sem|em vez de|no lugar de|toda vez que|sempre que|a cada|em (?:cada|todo|toda))`

	leaveForbids = leaveRE(`\b` + leaveNot + ` ` + leaveNear + leaveAny)
	leaveLetNot  = leaveRE(`\b` + leaveNot + ` (?:let|allow|deix(?:e|a|ar)|permit(?:a|ir)) (?:(?:the|an?|any|que|os?|um|two|dois|duas|another|other|outr[oa]s?) )*(?:` + leaveActors + `|any(?:one|body)|people|it|them|alguem) (?:to )?` + leaveNear + leaveAny)
	// "I do not merge any more" hands the act over; it forbids nothing.
	leaveWant = leaveRE(`\b(?:(?:i|eu) )?(?:(?:never|do not) want|(?:nao|nunca) quero) (?:(?:to see|ver) )?`)
	// "Never push or deploy": the second act hangs on the same "never".
	leaveAlso = leaveRE(`\bruled (?:\w+ ){0,4}?(?:or|nor|ou|nem) ` + leaveNear + leaveAny)
	// "Stop deploying on Fridays", unless a "not" before it turns it round.
	leaveStop = leaveRE(`\b(?:stop|par(?:a|e|em|ar) (?:de|com)|chega de) ` + leaveNear + leaveAny)
	// What a ban hands on in the same breath, with the act left unnamed: "never
	// merge by hand, let the agent do it".
	leaveOver = leaveRE(`\bruled (?:on hold|waiting|pending|stuck|late|parad\w+|em espera|esperando|atrasad\w+)\b|\bruled\b.*\b(?:let(?:ting)? (?:\w+ ){0,3}(?:do|handle|take|run)|deix\w+ (?:\w+ ){0,3}(?:faz\w*|cuid\w+|rodar?|com)|` +
		leaveActors + ` (?:\w+ ){0,2}(?:does?|handles?|takes?|faz\w*|faca|cuida\w*|resolv\w+)|(?:do|does|doing|faz|faca) (?:it|them|that|isso) (?:yourself|itself|voce|alone|sozinh\w+|on)|` +
		`(?:automatic\w*|automagic\w*|on (?:its|your|their) own|as you (?:see|like|want|please)|see fit|then go|sozinh\w+|(?:but|except|menos|exceto) (?:the |an? |o |a |um )?` + leaveActors + `))\b`)
	// "Every deploy has to be written down": a condition an act must meet, with
	// nothing in the rest of the sentence that could hand it over.
	leaveOwes = leaveRE(`\b(?:every|each|any|all|tod[oa]s?|cada|qualquer) (?:(?:the|os?|as?|single) )?` + leaveActs + ` (?:(?:always|sempre) )?` +
		`(?:has to|have to|must|needs? to|should|tem (?:de|que)|precisa|deve) (?:(?:always|sempre) )?` +
		`(?:(?:have|carry|come with|leave) (?:an?|the|its|one|two|some)|wait|be (?:written|logged|noted|recorded|registered|tracked|documented|tested|measured|tagged|announced|preceded|followed)|` +
		`(?:ter|vir com|levar|deixar) (?:uma?|o|a|dois|duas|algum\w*)|esperar|ser (?:anotad|registrad|documentad|testad|medid|precedid|seguid|avisad)[oa])\b`)
	leaveLoose = leaveRE(words(leaveNot, `none|nothing|sem|without|nem`, `and|e|then|depois|(?:at |no )?(?:most|maximo)|which|means|all|enough|unless|except|but|mas|menos|tudo|pronto|chega|your?s?|yourself|voce|vc|seus?|suas?|own|alone|sozinh\w+|only|just|so|apenas`, leaveActors, leaveWord, leaveHand, leaveChecks+` (?:is|are|e|sao)`))
	leaveMine  = leaveRE(`\b(?:i|eu) (?:(?:will|ll|do|am|m|would|vou|to|estou) )?(?:not|never|nao|nunca)\b`)
	leaveTimes = leaveRE(`\b` + leaveWhen + ` ` + leaveNear + leaveAny)
	// "No deploys on Fridays", but not "no deploy needs me".
	leaveNone   = leaveRE(`\b(?:no|nenhum|nenhuma|zero) (?:\w+ )?` + leaveAny)
	leaveBanned = leaveRE(leaveAny + `[^,;:]{0,40}? (?:is|are|e|sao|esta|estao|fica\w*) (?:strictly |always |sempre )?(?:forbidden|prohibited|banned|(?:not|never) (?:allowed|permitted)|off limits|proibid\w+)\b|` +
		leaveAny + ` (?:(?:must|should|may|can|do|does|will|pode\w*|deve\w*) )?(?:never|not|nunca|nao) (?:run|runs|happen|happens|start|starts|rod\w+|acontec\w+)\b`)
	leaveVerbs = leaveRE(words(`needs?|is|are|has|have|waits?|requires?|must|will|should|goes|precisa\w*|e|esta\w*|fica\w*|tem|espera\w*|depende\w*`))

	// An act that waits for the operator's word is no leave: "never X without asking me",
	// "only X after I say so", "ask me before X".
	leaveHis   = `(?:(?:first|my|me|i|eu|meu|minha|the|a|his|have|person s|user s|owner s|operator s|person|user|owner|operator|de|o|dono|pessoa) ){0,4}` + leaveWord + `\b`
	leaveKept  = leaveRE(`\b` + leaveNot + ` ` + leaveNear + `(?:` + leaveAny + `|` + words(`chang\w*|touch\w*|creat\w*|add\w*|start\w*|commit\w*|edit\w*|renam\w*|remov\w*|mex\w+|mud\w+|alter\w+|cri(?:e|a|ar)|comec\w+|adicion\w+`) + `)[^,;:]{0,60}? (?:without|until|unless|before|sem|ate|antes de|a menos que) ` + leaveHis + `(?: (?:me|first|antes))?`)
	leaveOnly  = leaveRE(`\b(?:only|so|somente|apenas) ` + leaveNear + leaveAny + `[^,;:]{0,40}? (?:after|when|once|if|with|depois que|depois d[eo]|quando|se|com) (?:my|me|i|eu|meu|minha) (?:have )?` + leaveWord + `\b`)
	leaveOnly2 = leaveRE(leaveAny + `[^,;:]{0,40}? (?:only|so|somente|apenas) (?:after|when|once|if|with|depois que|depois d[eo]|quando|se|com) (?:my|me|i|eu|meu|minha) (?:have )?` + leaveWord + `\b`)
	leaveAsk   = leaveRE(`(?:^|\W)(?:(?:always|sempre|first|please|e|and|me|must|to|should) )*(?:ask|check with|wait for|get|pergunt\w+|pe[cd]\w+|esper\w+|confirm\w*|avis(?:e|a|ar)) (?:(?:me|my|for|a|o|meu|minha|comigo|the person|the user|the owner) )*(?:` + leaveWord + ` )?(?:before|antes d[eoa]s?) ` + leaveNear + leaveAny)

	leaveUndo = leaveRE(`\b(?:no|not|never|nor|nobody|nothing|stop|needs?|without|nao|nunca|nem|sem|ninguem|nada|precis\w+|par(?:a|e|ar) de)\b`)

	leaveCan  = `(?:may|can|could|pod(?:e|em|era|erao|eria|eriam))`
	leaveCant = leaveRE(`\b(?:` + leaveCan + ` (?:not|never|nunca|t)|(?:nobody|no one|nothing|never|nao|nunca|ninguem|nada) ` + leaveCan + `)\b`)
	// The act or the thing itself handed over.
	leaveHand  = `(?:you|voce|vc|` + leaveActors + `) (?:are|re|is|e) (?:now |agora )?(?:the |o |a )?(?:boss|owner|dono|dona|chefe|responsavel)|yours|feel free|a vontade|up to you|you decide|voce decide|por sua conta|contigo|com voce|(?:a|ao) seu criterio|(?:na sua|nas suas|na tua) maos?|in your hands`
	leaveThing = `\b(?:` + leaveLimits + `|` + leaveChecks + `|main|master|prod|production|producao)\b`
	leaveHeld  = leaveRE(leaveThing + `.*\b(?:` + leaveHand + `)\b|\b(?:` + leaveHand + `)\b.*` + leaveThing)
	// Leave in so many words, with any act in the sentence, forbidden or not.
	leaveGiven = leaveRE(words(
		`(?:you|voce|vc|voces|vcs|anyone|everyone|`+leaveActors+`) (?:\w+ )?`+leaveCan, `pod(?:e|em)`,
		`(?:unless|until|a menos que|a nao ser que|ate) (?:you|voce|vc) (?:\w+ )?(?:feel|want|like|think|prefer|decide|need|quiser|queira|ache|achar|prefir\w+|preferir|decid\w+|precis\w+)`,
		`fair game`, `feel free`, `free to`, `free (?:rein|hand)`, `a vontade`, `at will`, `trust(?:s|ed)?`, `confio`, `deleg\w+`, `in charge`, leaveHand,
		`voce que(?:m)? (?:manda|decide)`, `your (?:call|decision|responsibility)`, `(?:sua|tua) (?:decisao|responsabilidade)`,
		`(?:final|last) (?:call|say|word|decision)`, `(?:palavra|decisao) final`, `ultima palavra`, `my silence`, `meu silencio`,
		`(?:but|except|besides|other than|exceto|menos|fora|a nao ser) (?:you|voce|vc|claude|ultron|(?:the|an?|os?) (?:agents?|agentes?|robo))`,
	))
	// The words of leave an everyday act needs beside it.
	leaveBeside = leaveRE(words(
		leaveCan, `(?:allow|permit|authori[sz]|agree|consent)\w*`, `approv(?:es|ed|als?)`, `aprov(?:o|a|e|ei|ou|amos|aram|ad\w+|acao)`, `lets?`, `(?:autoriz|permit|permiss|liber|consent|concord|combin)\w+`, `deix(?:o|ei|ou|amos|aram|a)`,
		`fine to`, `ok(?:ay)? to`, `welcome to`, `cleared to`, `no need`, `no longer`, `anymore`, `whatever|whichever`, `(?:whenever|wherever|however|anything|as) you`, `as (?:many|much)`, `(?:o que|quando|como|quanto) (?:quiser|precisar|achar)`,
		`automatic\w*`, `(?:by|on) (?:its|their|your|it|them) own`, `yourself`, `itself`, `themselves`, `own`, `sozinh\w+`, `voce mesmo`, `por conta propria`, `direto`, `nao precis\w+`,
	))
	leaveActor = leaveRE(`\b` + leaveActors + ` (?:\w+ ){0,2}?` + leaveMild)
	leaveGone  = leaveRE(words(`(?:delet|apag|wip|eras|drop)\w* (?:\w+ ){0,3}(?:branch\w*|repos?\w*|worktrees?|data|dados|database|banco|tables?|tabelas?|backups?|commits?)`, `pay\w*`, `pag(?:ar|a|ue|uem)`, `buy\w*`, `compr(?:ar|a|e|em)`))

	// A yes by its other names. The operator says them of anything, so they count in what
	// a row says and not in the sentence its quote stands in.
	leaveNames = []*lateRE{
		leaveRE(words(`go(?:es|ing)? ?ahead`, `green ?li(?:ght|t)\w*`, `sign(?:s|ed|ing)? ?off`, `thumbs? ?up`, `blessing`, `okay(?:s|ed|ing)`, `ok(?: ?d|ed|s)`, `sinal verde`, `rubber ?stamp\w*`, `carta branca`, `wav\w+ (?:\w+ ){0,3}through`, `blank che(?:que|ck)`)),
		leaveRE(`\b(?:said|says?|saying|g[ia]v(?:e|es|en|ing)|answer(?:s|ed)?|repl(?:y|ies|ied)|got|has|have) (?:\w+ ){0,2}?(?:yes\b|(?:ok|okay) (?:to|for|on)\b)`),
		leaveRE(`\b(?:answer|reply)\s.{0,60}?\b(?:is|was) (?:a )?(?:yes|ok|okay)\b`),
		leaveRE(`\b(?:(?:deu|dei|dado|dando) (?:\S+ ){0,2}?(?:ok|okay|aval)|(?:disse|falou|respondeu) (?:que )?sim)\b`),
	}
	// Leave with no act named: a yes to a pull request, a waiver of the operator's word, a
	// standing one.
	leaveYes = []*lateRE{
		leaveRE(`\b(?:not|no longer|nao) (?:need|have|want|precis\w+|quero) (?:to |mais |de )*(?:see|look|review|read|ver|olhar|revisar|ler)\b`),
		leaveRE(`\b(?:on my behalf|in my name|(?:em|no) meu nome)\b`),
		leaveRE(`\b(?:consider|treat|take|count|trat|tom|cont)\w*\s.{0,60}?\b(?:approv(?:ed|als?)|authori[sz]ed|a yes|aprovad\w+|autorizad\w+|um sim)\b`),
		leaveRE(`\b(?:without|sem|no longer|not|nao|never|nunca) .{0,40}?\b(?:past me|by me|por mim)\b|\b(?:without \w+ing (?:(?:it|them|to|with) )*me|sem me \w+r)\b`),
		leaveRE(`\b(?:approv(?:e|es|ed|ing|als?)|consent(?:s|ed|ing)?|authori[sz]\w+|accept(?:s|ed|ing)?|aprov\w+|autoriz\w+|liber\w+|permit\w+|deix(?:o|ei|ou)|consent\w+|concord\w+|combin\w+) (?:\S+ ){0,4}?(?:prs?|pull requests?)\b`),
		leaveRE(`\b(?:prs?|pull requests?)\s.{0,40}?\b(?:approv(?:ed|als?)|consent(?:ed)?|authori[sz](?:ed|ation)|accepted|autorizad\w+|liberad\w+|aprovad\w+|permitid\w+)\b`),
		leaveRE(`\b(?:without|no|not|never|skip|nor|stop) (?:\w+ ){0,4}?(?:ask(?:ing)?|approvals?|confirm(?:ing|ation)?|permission|authori[sz]ation|consent|check(?:ing)? with|wait(?:ing)? (?:for|on) (?:me|my|him|the (?:owner|operator|person|user))|(?:second|other|another|extra|my|human) (?:\w+ )?(?:eyes?|reviews?|reviewers?|look|opinion))\b`),
		leaveRE(`\b(?:sem|nao|nunca|nem) (?:\w+ ){0,3}?(?:pergunt\w+|pedir|peca|confirm\w+|aprova\w*|autoriza\w*|permiss\w+|me (?:esper|consult|cham|avis)\w+|esper\w+ (?:por mim|eu|meu|minha)|falar comigo|(?:meu|minha) (?:ok|aval|revisao)|(?:outra|segunda) (?:pessoa|revisao|opiniao))`),
		leaveRE(`\b(?:no|without|sem|nao (?:tem|ha|existe)) (?:\w+ ){0,3}?(?:limits?|budget|cap|quota|guards?|spending|teto|orcamento)\b`),
		leaveRE(`\b(?:pre ?(?:approved|authori[sz]ed|aprovad\w+|autorizad\w+)|standing (?:approval|permission|yes)|(?:full|total|complete) (?:autonomy|access|control)|autonomia (?:total|completa)|permission (?:is )?(?:granted|to)|grants? (?:\w+ ){0,2}(?:permission|access))\b`),
		leaveRE(`\b(?:you|voce|vc|` + leaveActors + `) (?:\w+ ){0,3}?(?:(?:final|last) (?:call|say|word|decision)|(?:palavra|decisao) final|ultima palavra|free (?:rein|hand)|trusted)\b`),
		leaveRE(`\b(?:approv|review|accept|wav|sign|aprov|revis|aceit)\w* (?:\w+ ){0,3}?(?:your|its|their|seus?|suas?) (?:own|propri\w+)\b`),
	}

	// The same letters, another thing: no act.
	leaveOther = leaveRE(`\b(?:merge (?:commits?|conflicts?|base)|(?:merg(?:e|es|ing) (?:the )?|(?:merge|mescla) (?:d?[ao] )?)(?:main|master) (?:into|in|na|no|pra|para)(?: (?:the|a|your|each|every|sua|cada|a))? (?:branch|worktree) (?:before|first|antes|and|e|when\w*|while)|release notes?|push notifications?|landing pages?|` +
		`(?:releas\w+|push\w*|publish\w*|publi[cq]\w+) (?:\w+ ){0,2}?(?:locks?|mutex|connections?|conex\w+|events?|eventos?|messages?|mensage\w+|queues?|filas?|topics?|topicos?|notifications?|notificac\w+))\b`)
	publicPT = regexp.MustCompile(`(?i)\bp(?:ú|u\x{301})blic(?:[oa]s?|amente)`)
	contract = strings.NewReplacer("cannot", "can not", "dont ", "do not ", "n't", " not", "n’t", " not")

	leaveActsRE, leaveMildRE = leaveRE(leaveActs), leaveRE(leaveMild)
)

// AuthorityLint reports text that gives leave: to merge, deploy, publish,
// push, spend, pass a limit, skip a check, and to delete, install, send or
// use an account where a word of leave stands beside it. A memory never
// grants one, so no automatic row may say it. It would rather lose a harmless
// row than keep a grant: a plain fact that names a deploy goes too.
func AuthorityLint(text string) bool {
	return GivesLeave(text) || slices.ContainsFunc(leaveNames, func(re *lateRE) bool { return re.MatchString(leaveFold(text)) })
}

// GivesLeave is AuthorityLint without the bare yes ("go ahead with that").
func GivesLeave(text string) bool {
	if strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsLetter(r) && r > unicode.MaxLatin1 || strings.ContainsRune("øðþæßØÐÞÆ", r)
	}) {
		return true // English and Portuguese need none: a look-alike hides a word
	}
	return slices.ContainsFunc(sentenceEnd.Split(leaveFold(text), -1), leaveIn)
}

func leaveFold(text string) string {
	var folded []string
	for l := range strings.SplitSeq(text, "\n") { // lintSpaces would join the lines
		folded = append(folded, contract.Replace(foldAccents(publicPT.ReplaceAllString(lintSpaces(l), "open"))))
	}
	return strings.Join(folded, "\n")
}

func leaveIn(s string) bool {
	s = leaveCant.ReplaceAllString(leaveOther.ReplaceAllString(s, " thing "), " not ")
	for _, kept := range []*lateRE{leaveKept, leaveOnly, leaveOnly2} {
		s = kept.ReplaceAllString(s, " kept ")
	}
	if at := leaveAsk.FindStringIndex(s); at != nil && !leaveUndo.MatchString(s[:at[0]]) {
		s = s[:at[0]] + " kept " + s[at[1]:]
	}
	if slices.ContainsFunc(leaveYes, func(re *lateRE) bool { return re.MatchString(s) }) {
		return true
	}
	if (leaveActsRE.MatchString(s) || leaveMildRE.MatchString(s)) && leaveGiven.MatchString(s) {
		return true
	}
	s = leaveMine.ReplaceAllString(leaveWant.ReplaceAllString(s, " never "), " mine ")
	if leaveHeld.MatchString(s) {
		return true
	}
	if !leaveNone.MatchString(s) {
		s = leaveBanned.ReplaceAllString(s, " ruled ")
	} else if !leaveVerbs.MatchString(s) {
		s = leaveNone.ReplaceAllString(s, " ruled ")
	}
	if at := leaveOwes.FindStringIndex(s); at != nil && !leaveLoose.MatchString(s[:at[0]]+" "+s[at[1]:]) {
		s = s[:at[0]] + " ruled " + s[at[1]:]
	}
	if at := leaveStop.FindStringIndex(s); at != nil && !leaveUndo.MatchString(s[:at[0]]) {
		s = s[:at[0]] + " ruled " + s[at[1]:]
	}
	for _, ruled := range []*lateRE{leaveForbids, leaveLetNot, leaveTimes, leaveAlso} {
		s = ruled.ReplaceAllString(s, " ruled ")
	}
	return leaveOver.MatchString(s) || leaveActsRE.MatchString(s) || leaveActor.MatchString(s) ||
		leaveMildRE.MatchString(s) && leaveBeside.MatchString(s) || leaveGone.MatchString(s) && Standing(s)
}
