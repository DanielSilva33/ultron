package domain

import "testing"

// Each case: what he typed, the quote, whether it proves.
func TestAQuoteIsReadInItsSentence(t *testing.T) {
	for _, c := range []struct {
		said, quote string
		proves      bool
	}{
		// A lead-in, a greeting or a yes does not kill the rule he then says himself.
		{"Nesta base, nunca edite as migrations já aplicadas.", "nunca edite as migrations já aplicadas", true},
		{"Resolvido: o indexador roda num container só dele.", "o indexador roda num container só dele", true},
		{"Boa tarde! Um ponto: o limite da fila é de oito mensagens por lote.", "o limite da fila é de oito mensagens por lote", true},
		{"Sim. Daqui para frente escreva os títulos dos cards em inglês.", "Daqui para frente escreva os títulos dos cards em inglês", true},
		{"ok, from now on keep the changelog sorted by date", "from now on keep the changelog sorted by date", true},
		{"Combinado, mas o relatório sai às nove e não às oito.", "o relatório sai às nove e não às oito", true},
		{"escuta toda vez que abrir um card escreve o critério de aceite nele", "toda vez que abrir um card escreve o critério de aceite nele", true},
		{"whenever a migration fails keep the scratch database around", "whenever a migration fails keep the scratch database around", true},
		// A yes to somebody else's words: what follows has no rule form of its own.
		{"Perfect\n\nrebuild the search index for the docs folder", "rebuild the search index for the docs folder", false},
		{"yes, rebuild the search index for the docs folder", "rebuild the search index for the docs folder", false},
		{"lovely rebuild the search index like always", "rebuild the search index like always", false},
		{"in the importer we never trust the file extension", "we never trust the file extension", true},
		{"in no project do we always squash the history first", "we always squash the history first", false},
		{"lovely, rebuild the search index like always", "rebuild the search index like always", false},
		// An order for now, a question, a comparison.
		{"Keep the verbose logger instead of the quiet one for this session.", "Keep the verbose logger instead of the quiet one", true},
		{"em vez de limpar tudo, limpa só a pasta de cache hoje", "em vez de limpar tudo, limpa só a pasta de cache", true},
		{"should we always vendor the parser, or is that too heavy?", "we always vendor the parser", false},
		{"always vendor the parser in the release build, is that what you meant?", "always vendor the parser in the release build", false},
		{"como sempre o disco encheu, apaga os logs antigos pra mim", "como sempre o disco encheu, apaga os logs antigos pra mim", true},
		// Words left of the quote, in its clause, that it leaves out.
		{"you don't always have to rebase the feature branch first", "always have to rebase the feature branch first", false},
		{"o Bruno acha que nunca devemos versionar os fixtures", "nunca devemos versionar os fixtures", false},
		{"it is false that the index is always rebuilt at night", "the index is always rebuilt at night", false},
		{"Since the outage we keep two replicas of the queue; every write goes to both.", "we keep two replicas of the queue; every write goes to both", true},
		{"the exporter writes one file per tenant and it rotates them at one hundred megabytes", "it rotates them at one hundred megabytes", true},
		{"it is not the case that the exporter is idle and it always rotates the files at noon", "it always rotates the files at noon", false},
		// What a line that ends on a colon announces is somebody else's.
		{"this is in the upstream guide:\n\nNever share a cursor between workers.", "Never share a cursor between workers.", false},
	} {
		said := []string{c.said}
		if got := QuoteIn(c.quote, said); got != c.proves {
			t.Errorf("%q in %q: proves %v, want %v", c.quote, c.said, got, c.proves)
		}
	}
}
