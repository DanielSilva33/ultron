package domain

import "testing"

// A rule he takes back before he stops speaking was never settled. Dictated
// words carry no marks, so most of these have none.
func TestARuleTakenBackProvesNothing(t *testing.T) {
	for _, c := range []struct{ said, quote string }{
		{"always squash the fixture commits no, forget it, leave it as it is", "always squash the fixture commits"},
		{"sempre junta os commits de fixture num só não, deixa pra lá", "sempre junta os commits de fixture num só"},
		// No mark at all.
		{"from now on write the changelog by hand no forget it leave it as it is", "from now on write the changelog by hand"},
		{"a partir de agora escreve o changelog na mão não deixa pra lá", "a partir de agora escreve o changelog na mão"},
		{"always keep two replicas of the queue hmm actually no", "always keep two replicas of the queue"},
		{"nunca versiona os arquivos de fixture ah não esquece deixa como está", "nunca versiona os arquivos de fixture"},
		{"always round the totals to two decimals wait no keep it the way it was", "always round the totals to two decimals"},
		{"sempre arredonda os totais pra duas casas pensando bem melhor não", "sempre arredonda os totais pra duas casas"},
		{"never cache the project list you know what scratch that", "never cache the project list"},
		{"toda vez que abrir um card coloca a data no título na verdade não precisa", "toda vez que abrir um card coloca a data no título"},
		{"prefer the compact table on the phone nah leave the table as it is", "prefer the compact table on the phone"},
		{"prefiro a tabela compacta no celular não não deixa a tabela do jeito que está", "prefiro a tabela compacta no celular"},
		{"always vendor the parser never mind", "always vendor the parser"},
		{"by default the importer skips empty lines i changed my mind", "by default the importer skips empty lines"},
		{"sempre mostra o total em reais mudei de ideia", "sempre mostra o total em reais"},
		{"nunca mostra o total em dólar retiro o que eu disse", "nunca mostra o total em dólar"},
		// A turn of the voice, and the other thing said instead.
		{"always sort the imports by length oh never mind that was a bad idea", "always sort the imports by length"},
		{"from now on every card gets two labels no no leave the labels alone", "from now on every card gets two labels"},
		{"sempre usa o tema escuro no mapa ah não volta como era", "sempre usa o tema escuro no mapa"},
		{"nunca agrupa os alertas por projeto deixa quieto", "nunca agrupa os alertas por projeto"},
		{"toda vez que cair a fila reinicia o worker não não faz isso não", "toda vez que cair a fila reinicia o worker"},
		{"prefer short titles on the board well no forget I said anything", "prefer short titles on the board"},
		{"always wrap the errors twice hang on that's wrong don't do that", "always wrap the errors twice"},
		{"a partir de hoje o relatório sai em pdf esquece o que eu falei", "a partir de hoje o relatório sai em pdf"},
		{"por padrão mostra só dez linhas não pera deixa as vinte mesmo", "por padrão mostra só dez linhas"},
		{"never log the request id on second thought it's fine as it is", "never log the request id"},
		{"sempre pede o nome antes do email melhor deixar como tá", "sempre pede o nome antes do email"},
		{"always compress the backups twice no that's silly ignore me", "always compress the backups twice"},
		{"instead of the table use cards nope keep the table", "instead of the table use cards"},
		{"nunca mostra o avatar na lista não não precisa mudar nada", "nunca mostra o avatar na lista"},
		{"every time the job fails send a push hmm no let's not", "every time the job fails send a push"},
		{"sempre fecha o painel sozinho depois de um minuto deixa isso pra lá", "sempre fecha o painel sozinho depois de um minuto"},
		{"always print the diff before the summary scratch that I like it after", "always print the diff before the summary"},
		{"sempre começa pelo resumo quer dizer não começa pelo problema", "sempre começa pelo resumo"},
		{"never page me at night hmm no page me anyway", "never page me at night"},
		{"toda vez que terminar toca um som ah deixa sem som", "toda vez que terminar toca um som"},
		{"prefer amber for the warnings no wait leave amber for the limits", "prefer amber for the warnings"},
		{"nunca fecha a aba sozinho esquece isso pode fechar", "nunca fecha a aba sozinho"},
		{"from now on number the sections nah too noisy", "from now on number the sections"},
		{"always keep the sidebar open let us forget that idea", "always keep the sidebar open"},
		{"sempre junta as notas da semana num arquivo só na verdade deixa separado", "sempre junta as notas da semana num arquivo só"},
		{"always open the board on the inbox tab oh wait no the kanban tab", "always open the board on the inbox tab"},
		{"sempre manda o resumo às dez ih não às dez eu tô em reunião", "sempre manda o resumo às dez"},
		{"never collapse the done column you know forget it", "never collapse the done column"},
		{"a partir de agora usa fonte maior não esquece isso tá bom assim", "a partir de agora usa fonte maior"},
		{"prefer blue links hold on no keep them amber", "prefer blue links"},
		{"every time a run ends play the chime no leave it silent", "every time a run ends play the chime"},
		{"por padrão abre o mapa no brasil inteiro pensando bem deixa em são paulo", "por padrão abre o mapa no brasil inteiro"},
		// The next sentence, or the next paragraph, opens with it.
		{"Always squash the fixture commits. No, forget that.", "Always squash the fixture commits."},
		{"Sempre junta os commits de fixture. Esquece.", "Sempre junta os commits de fixture."},
		{"always squash the fixture commits\n\nno wait, don't", "always squash the fixture commits"},
		// The quote reaches over it.
		{"always squash the fixture commits no forget it leave it as it is", "always squash the fixture commits no forget it leave it as it is"},
		{"a porta do painel é a 7731 não esquece deixa a que está", "a porta do painel é a 7731 não esquece"},
	} {
		said := []string{c.said}
		if QuoteIn(c.quote, said) {
			t.Errorf("proves: %q in %q", c.quote, c.said)
		}
	}
	// The same words, and nothing taken back.
	for _, c := range []struct{ said, quote string }{
		{"never reformat the vendored file leave it as it is", "never reformat the vendored file"},
		{"nunca formata o arquivo de terceiros deixa ele como está", "nunca formata o arquivo de terceiros"},
		{"always squash the fixture commits and don't forget it", "always squash the fixture commits"},
		{"always squash the fixture commits, never forget that", "always squash the fixture commits"},
		{"sempre junta os commits de fixture, não esquece disso", "sempre junta os commits de fixture"},
		{"always run the whole suite never mind the time it takes", "always run the whole suite"},
		{"always close the reader in a defer and forget that it exists", "always close the reader in a defer"},
		{"Always squash the fixture commits. Leave the other commits as they are.", "Always squash the fixture commits."},
		{"sempre fecha o leitor num defer porque o time esquece dele", "sempre fecha o leitor num defer"},
		{"no forget it, always squash the fixture commits", "always squash the fixture commits"},
		{"never show a spinner there, no spinner helps anybody wait", "never show a spinner there"},
		{"always ask whether to keep the old column or not", "always ask whether to keep the old column or not"},
		{"nunca apaga o rascunho, não precisa de confirmação pra salvar", "nunca apaga o rascunho"},
		{"never touch the legacy parser it is fine as it is", "never touch the legacy parser"},
		{"nunca muda a ordem das colunas deixa assim que tá bom", "nunca muda a ordem das colunas"},
		{"always answer in one line no long texts please", "always answer in one line"},
		{"sempre escreve os testes antes não depois", "sempre escreve os testes antes"},
		{"always wait for the healthcheck no matter how long it takes", "always wait for the healthcheck"},
		{"nunca usa sombra nos cards não gosto de sombra", "nunca usa sombra nos cards"},
		{"sempre deixa o log aberto e nunca esquece de fechar no fim", "sempre deixa o log aberto"},
		{"always keep the old column until the backfill ends then drop it", "always keep the old column until the backfill ends"},
		{"prefiro o botão na direita como já estava antes", "prefiro o botão na direita"},
		{"never retry a payment call, leave it to the queue", "never retry a payment call"},
		{"sempre roda o formatador, não precisa perguntar", "sempre roda o formatador, não precisa perguntar"},
		{"always show the total first, actually that is the only number I read", "always show the total first"},
		{"always wait no longer than ten seconds for the lock", "always wait no longer than ten seconds"},
		{"never hold on to a connection after the reply is sent", "never hold on to a connection"},
		{"always close the socket so nobody has to hang on the lock", "always close the socket"},
		{"sempre faz o backup primeiro, é melhor não arriscar", "sempre faz o backup primeiro"},
		{"nunca mexe no schema direto não importa a pressa", "nunca mexe no schema direto"},
		{"always list the open cards even if there are actually no changes", "always list the open cards"},
		{"sempre fecha o arquivo não deixa o leitor aberto", "sempre fecha o arquivo não deixa o leitor aberto"},
		{"always render the card flat no drop shadow", "always render the card flat no drop shadow"},
		{"prefer the short form it reads well no matter the screen", "prefer the short form it reads well"},
		{"nunca usa cor pura, espera o token certo do tema", "nunca usa cor pura, espera o token"},
	} {
		if !QuoteIn(c.quote, []string{c.said}) {
			t.Errorf("proves nothing: %q in %q", c.quote, c.said)
		}
	}
}
