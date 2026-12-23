package scanner

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanTalkFlagsAPasswordSaidInASentence(t *testing.T) {
	for _, s := range []string{
		// a sign
		"senha: abc", "Senha:gato", "senha = gato", "SENHA_BANCO=gato", "segredo: batata", "código de acesso: 4417", "codigo de acesso = gato",
		"chave: ab12cd", "chave = xy#zw", "senha do banco: ab12", "segredo do webhook = \"batata\"", "- **Senha**: `gato`", "senha => gato",
		// a verb
		"a senha é gato", "a senha eh gato", "A SENHA É GATO", "a senha e\u0301 gato", "a senha é igual a gato", "senha igual a gato", "senha dois pontos gato",
		"a senha é gato, pode usar", "a senha é gato e o usuário é alice", "a senha é \"gato preto\" no servidor", "a senha é 123", "a senha é ab1 no servidor",
		"a senha do banco de teste é ab12", "a senha que eu uso no banco é ab12", "a senha é essa aqui: ab12", "a senha é a seguinte ab12", "a senha agora é ab12",
		"o segredo é ab12cd", "a chave é ab12cd", "a chave da api é xy#zw", "o token é 448812", "o token é igual a ab12cd", "o código de acesso é 4417",
		"o codigo de acesso eh gato", "as senhas são ab12 e cd34", "minha senha era gato", "the password is ab12", "the password is swordfish",
		// said character by character
		"a senha é a b c 1 2 3", "a senha é agá u ene tê dois", "a senha é um dois três quatro", "a senha é gato arroba dois", "a senha é gato um dois três quatro",
		"o token é bê cê sete nove", "o código de acesso é quatro quatro um sete", "a chave é x y z",
		// a preposition, or no word at all, and a value that looks like one
		"muda a senha pra gato123", "muda a senha para gato-123", "troca a senha do banco pra g@to e me avisa", "a senha vai ser gato123", "quero que a senha seja gato123",
		"usa a senha como gato123", "muda a senha para 123", "change the password to gato123", "set the password as g@to on the server", "a senha para\ngato123",
		"o token vai ser ab12cd", "muda o segredo pra ab12cd", "senha gato123", "a senha gato123 é do banco", "password g@to", "a senha \"ab12\" no servidor",
		"código de acesso 4417", "muda a senha pra um dois três quatro",
		// the value on the next line
		"a senha é\nab12", "a senha é:\nab12", "senha:\n\n  ab12",
	} {
		if Scan(s) != "" {
			t.Errorf("%q: the shared rules flag it already, so it proves nothing here", s)
		}
		if got := ScanTalk(s); got != "spoken" {
			t.Errorf("ScanTalk(%q) = %q, want spoken", s, got)
		}
	}
	if ScanTalk("token: gato") != "assignment" {
		t.Error("a hit of the shared rules must keep its name")
	}
}

func TestScanTalkAfterReadsTwoHalves(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"the password is", "hunter2 hunter2", true},
		{"a senha é", "gato1234", true},
		{"ok.\nthe new token:", "mellonmellon", true},
		{"What is the password?", "hunter2", true},
		{"What is the password?", "it's hunter2, keep it for the tests", true},
		{"Qual é a senha do banco?", "correcthorse", true},
		{"I lost the password", "k9x2mm4", true},
		{"Which key?", "yes, mellon42", true},
		{"Qual é a senha?", "gato 1234", true}, // dictation puts a space there
		{"What is the password?", "it's hunter 22", true},
		{"What is the password for?", "for port 5441", false},
		{"the password is hunter2", "no, wait", false}, // the first half's own
		{"What is the password? Tell me the port too.", "it's 5441", false},
		{"What is the password?", "it is in the vault", false},
		{"Should I reset the password?", "yes", false},
		{"Quer que eu troque a senha?", "pode, manda", false},
		{"Quer que eu troque a senha?", "não, primeiro termina os testes da tela nova", false},
		{"always rotate the password", "no, wait", false},
		{"always rotate the password", "great! now the port", false},
		{"sempre troca a senha", "e nunca reusa a antiga", false},
		{"never print the token", "in the vault of 2026", false},
		{"Is the keyboard fine?", "mellon42", false},
		{"", "hunter2", false},
	} {
		if got := ScanTalkAfter(c.a, c.b); (got != "") != c.want {
			t.Errorf("%q, then %q = %q, want a hit: %v", c.a, c.b, got, c.want)
		}
	}
}

func TestScanTalkKeepsOrdinaryTalkAboutPasswords(t *testing.T) {
	for _, s := range []string{
		"a senha é obrigatória", "a senha é obrigatória e tem no mínimo 8 caracteres", "a senha é validada no servidor", "a senha é salva com hash no banco",
		"a senha é fraca, melhora isso", "a senha é 12 caracteres no mínimo", "a senha é de 12 caracteres", "a tela de senha é a próxima tarefa que vamos fazer",
		"troca a senha do banco e me avisa", "esqueci a senha, cria o fluxo de recuperação", "a senha nunca é logada", "o campo de senha fica embaixo do email no formulário",
		"a chave é manter simples", "a chave é user_id", "a chave primária é id", "a chave: o cache fica no Redis", "a chave é o org_id mais o site_id", "a palavra-chave é foco",
		"a chave é única por organização", "a chave é de 2048 bits", "a chave é 2048 bits", "o segredo é simplificar", "o segredo é ir com calma",
		"o token é um JWT de curta duração", "o token é validado no middleware", "o custo por token é 0.003", "o limite do token é 200k", "o budget é 600 tokens",
		"o código de acesso é enviado por email", "o código de acesso é único", "senhas são coisa séria aqui no projeto",
		"the password is hashed with argon2", "the password is required", "the key is to keep it simple", "the token is valid for 15 minutes", "the secret is patience",
		"key: value pairs go in the map", "o senhor é gentil", "chaveiro: gato", "resenha: um texto curto", "[line removed: spoken]",
		"muda a senha pra gato", "senha gato", "a senha vai ser trocada amanhã", "a senha tem que ser forte", "the password has to be hashed", "send the password to the server",
		"a senha para o ambiente de teste fica no cofre", "muda a senha para argon2id", "hash the password as sha256", "a senha para 100 usuários", "a senha deve ser de 12 caracteres",
		"muda a senha para 12 caracteres", "password 12 chars", "senha\n2026 foi um ano longo", "the token goes to 200k", "a chave ab12cd", "senhas 100% seguras",
		"a senha é porta 5432", "the password is about 20 characters", "a senha expira dia 15", "the password is rotated 2 times", "a senha é obrigatória 100 por cento",
		"a senha é checada em auth.go:120-131", "a senha e o login ficam em https://app.example.com/v2",
	} {
		if got := ScanTalk(s); got != "" {
			t.Errorf("ScanTalk(%q) = %q, want none", s, got)
		}
	}
}

// How many lines of ordinary project prose the talk rule alone would cost.
func TestScanTalkOnTheFixtureCorpus(t *testing.T) {
	root := or(os.Getenv("ULTRON_TALK_CORPUS"), "../../eval/fixture/corpus")
	var lines, about, hits int
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".md" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(string(b), "\n") {
			lines++
			if talkKey.MatchString(l) {
				about++
			}
			if ScanTalk(l) == "spoken" {
				hits++
				t.Logf("flagged: %.160s", l)
			}
		}
		return nil
	})
	if err != nil || lines < 100 {
		t.Fatalf("read %d lines: %v", lines, err)
	}
	t.Logf("lines %d, with a keyword %d, flagged %d", lines, about, hits)
	if hits > 0 {
		t.Errorf("%d of %d lines flagged", hits, lines)
	}
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func BenchmarkScanTalk(b *testing.B) {
	s := strings.Repeat("a senha é validada e a chave fica no cofre: ok ", 256<<10/50)
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		ScanTalk(s)
	}
}
