package searchleg

import (
	"context"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/memory"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// everyday is what a software project keeps, on subjects that no question of
// the fixture asks about, in the words that such questions use too.
var everyday = [][2]string{
	{"Use pnpm, never npm", "The lock file is still the one pnpm writes; a change made with npm breaks the build."},
	{"Tests run in random order", "A test that needs another one to run first is wrong. The seed stands in the log."},
	{"Reports are sent on Monday", "The sheets still use floats, and nobody rounds them."},
	{"Keep functions under forty lines", "A longer one is split when somebody has to change it."},
	{"Error pages have no stack trace", "The user sees a short message and a number to quote."},
	{"The build runs on the small machine", "It takes four minutes; a long test goes to the night run."},
	{"Feature flags live in one file", "Delete a flag a month after it is on for every customer."},
	{"Icons come from one set", "Do not add a component for a single icon; change the set."},
	{"The staging site asks for a password", "Ask the owner. It is not the one of the database."},
	{"Names in the code are English", "The page may say it in another language; the type and the table may not."},
	{"One review before a merge", "A small change still needs a second pair of eyes."},
	{"Time is stored in UTC", "The page shows it in the zone of the customer."},
	{"Images are cut to three sizes", "The original is kept for a month."},
	{"Support answers in one working day", "A customer who writes twice gets one answer."},
	{"The mobile app is frozen until spring", "Only a crash is fixed there. The current version stays in the store."},
	{"Search on the site ignores accents", "The query is folded before it runs."},
	{"Dependencies are updated on Fridays", "A new version waits a week, then the whole suite runs."},
	{"The design file is the source of colours", "A token that is not in it is a mistake."},
	{"Queue workers stop on a signal", "A job in hand ends first; how long it may take is set per queue."},
	{"The public API keeps two versions", "An old one is blocked half a year after the new one."},
	{"Meeting notes go to the wiki", "Who was there, what was decided, and which question stays open."},
	{"Local setup is one command", "It makes the database, the key and a first user. Run it again to start fresh."},
	{"Cookies only for the language", "No banner is needed for that."},
	{"Uploads are checked for viruses", "A file that fails the check is moved away, never opened."},
	{"O horário do plantão é das nove às seis", "Depois disso, só um problema que pare o sistema."},
	{"Textos da tela em um arquivo só", "Quem muda uma chave muda nos dois idiomas."},
	{"O contrato com o fornecedor vence em março", "Qual será o próximo ainda não foi decidido."},
	{"Relatório do mês sai no dia dois", "O banco fecha o extrato um dia antes."},
	{"Nada de emoji nos textos", "Nem na tela, nem em mensagem de erro."},
	{"O formulário tem no máximo cinco campos", "O que falta é pedido depois, quando for preciso."},
	{"Tabelas grandes são paginadas", "Cinquenta linhas por página; o limite é do sistema."},
	{"Fotos do time ficam na pasta comum", "Onde cada um pode usar a sua."},
	{"O painel abre na última semana", "Quem quer mais dados escolhe a data."},
	{"Treinamento novo toda segunda", "A sessão dura uma hora e é gravada."},
	{"Teclas de atalho só no painel", "Login e cadastro ficam sem elas."},
	{"O nome do produto não se traduz", "Com maiúscula, hoje e sempre."},
	{"Endereço do cliente é opcional", "Posso vender sem ele; a nota pede só o documento."},
	{"Testes de carga rodam de madrugada", "Com que frequência: uma vez por semana."},
	{"O logotipo tem margem fixa", "Quebrou a margem, volta para o design."},
	{"Avisos por e-mail têm um resumo", "O tema do aviso vem no assunto."},
}

// ULTRON-47: a memory that has nothing to do with a question takes no place
// from a document that has. One does, a known limit of a rule that compares
// words: "use" stands in its title and "still" in its body.
func TestNoQuestionOfTheFixtureGetsAnUnrelatedMemory(t *testing.T) {
	ctx := context.Background()
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	ix, err := NewIndex(ctx, c, &Embedder{Model: "fake", E: Fake{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ix.Close)
	mem := &memory.Service{Store: postgres.Memory{Pool: ix.Pool()}, Dir: t.TempDir()}
	if err := mem.Open(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mem.Close)
	for _, m := range everyday {
		if _, err := mem.Remember(ctx, domain.ClassOperator, api.MemoryRequest{Kind: domain.KindDecision, Scope: "shared:demo", Title: m[0], Body: m[1]}); err != nil {
			t.Fatal(err)
		}
	}
	leg, err := ix.Ranker(ctx, Config{Name: "live", Vector: true})
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]string{"is MySQL still used for sessions": "Use pnpm, never npm"}
	placed, seen := 0, 0
	for _, q := range src.Set.Queries {
		hits, err := leg.svc.Rank(ctx, search.Query{Text: q.Query, Scopes: q.Scope, K: api.SearchMaxK})
		if err != nil {
			t.Fatal(err)
		}
		for i, h := range hits {
			if h.Doc == "" {
				seen++
			}
			if h.Placed {
				placed++
				if known[q.Query] != h.Title {
					t.Errorf("%q: line %d is %q", q.Query, i+1, h.Title)
				}
			}
		}
	}
	t.Logf("%d of %d questions gave a place to one of %d memories", placed, len(src.Set.Queries), len(everyday))
	if seen == 0 {
		t.Error("no question found a memory at all: nothing was tried")
	}
}
